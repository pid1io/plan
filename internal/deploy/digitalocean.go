package deploy

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/ui"
)

// doAPI is DigitalOcean's API (a test server in tests).
var doAPI = "https://api.digitalocean.com/v2"

var doToken = &apiToken{
	label:  "DigitalOcean",
	envs:   []string{"DIGITALOCEAN_TOKEN", "DIGITALOCEAN_ACCESS_TOKEN"},
	signup: "https://cloud.digitalocean.com/registrations/new",
	link:   "https://cloud.digitalocean.com/account/api/tokens",
	setup: []string{
		"In the DigitalOcean control panel: API > Tokens > Generate New Token.",
		"Give it a name and an expiry, and Full Access (or custom scopes: account, droplet, firewall,",
		"regions, sizes, ssh_key and tag, with create, read and update; for App Platform also app and",
		"registry, with create, read, update and delete).",
	},
}

func init() {
	doToken.check = func(tok string) error {
		var out struct {
			Account struct {
				Status        string `json:"status"`
				StatusMessage string `json:"status_message"`
			} `json:"account"`
		}
		if err := (&apiClient{label: "DigitalOcean", base: doAPI}).callWith(tok, "GET", "/account", nil, &out); err != nil {
			return err
		}
		if out.Account.Status == "locked" {
			return fmt.Errorf("the account is locked: %s", out.Account.StatusMessage)
		}
		return nil
	}
}

// DigitalOcean provisions a Droplet (Ubuntu 24.04) with the SSH key, a
// cloud firewall that lets in only SSH and web traffic, and a deploy user
// made by cloud-init. The Droplet's own public IPv4 address is kept for as
// long as the Droplet exists.
type DigitalOcean struct {
	c *config.Config

	size      SizeOption
	fp        string // the SSH key's fingerprint
	dropletID int
	status    string

	registry string // hosting: managed: the account's container registry
	app      *doApp
}

func (o *DigitalOcean) api() *apiClient {
	return &apiClient{label: "DigitalOcean", base: doAPI, token: doToken}
}

func (o *DigitalOcean) Name() string {
	if o.c.Managed() {
		return "DigitalOcean App Platform (" + appRegion(o.c.DigitalOcean.Region) + ")"
	}
	return "DigitalOcean (" + o.c.DigitalOcean.Region + ")"
}

// tag marks the Droplet; the firewall applies to Droplets with it.
func (o *DigitalOcean) tag() string { return "deployablerepo-" + o.c.Server.Name }

func (o *DigitalOcean) Preflight() error {
	if o.c.Managed() {
		return o.appPreflight()
	}
	if _, err := doToken.get(); err != nil {
		return err
	}
	opts, err := o.Sizes(o.c.Server.Arch)
	if err != nil {
		return err
	}
	o.size, err = resolveSize(o.c, opts, "DigitalOcean region "+o.c.DigitalOcean.Region)
	return err
}

type doRegion struct {
	Slug      string `json:"slug"`
	Name      string `json:"name"`
	Available bool   `json:"available"`
}

// Regions lists the regions where Droplets can be created now.
func (o *DigitalOcean) Regions() ([]Region, error) {
	if o.c.Managed() {
		return o.appRegions()
	}
	var out struct {
		Regions []doRegion `json:"regions"`
	}
	if err := o.api().call("GET", "/regions?per_page=200", nil, &out); err != nil {
		return nil, err
	}
	var rs []Region
	for _, r := range out.Regions {
		if r.Available {
			rs = append(rs, Region{ID: r.Slug, Label: r.Name})
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	return rs, nil
}

// Sizes lists the Droplet sizes available in the region. DigitalOcean has
// no ARM Droplets.
func (o *DigitalOcean) Sizes(arch string) ([]SizeOption, error) {
	if o.c.Managed() {
		return o.appSizes(arch)
	}
	var out struct {
		Sizes []struct {
			Slug         string   `json:"slug"`
			Memory       int      `json:"memory"` // MB
			VCPUs        int      `json:"vcpus"`
			PriceMonthly float64  `json:"price_monthly"`
			Regions      []string `json:"regions"`
			Available    bool     `json:"available"`
		} `json:"sizes"`
	}
	if err := o.api().call("GET", "/sizes?per_page=200", nil, &out); err != nil {
		return nil, err
	}
	if arch != "amd64" {
		return nil, nil
	}
	var opts []SizeOption
	for _, s := range out.Sizes {
		if !s.Available || !contains(s.Regions, o.c.DigitalOcean.Region) {
			continue
		}
		opts = append(opts, SizeOption{Name: s.Slug, VCPU: s.VCPUs, MemGB: float64(s.Memory) / 1024, Monthly: s.PriceMonthly, Currency: "$", Arch: "amd64"})
	}
	return opts, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

type doDroplet struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"` // new, active, off, archive
	Networks struct {
		V4 []struct {
			IP   string `json:"ip_address"`
			Type string `json:"type"`
		} `json:"v4"`
	} `json:"networks"`
}

func (dr doDroplet) publicIP() string {
	for _, n := range dr.Networks.V4 {
		if n.Type == "public" {
			return n.IP
		}
	}
	return ""
}

func (o *DigitalOcean) findDroplet() (*doDroplet, error) {
	var out struct {
		Droplets []doDroplet `json:"droplets"`
	}
	if err := o.api().call("GET", "/droplets?per_page=200&name="+url.QueryEscape(o.c.Server.Name), nil, &out); err != nil {
		return nil, err
	}
	for _, dr := range out.Droplets {
		if dr.Name == o.c.Server.Name {
			return &dr, nil
		}
	}
	return nil, nil
}

func (o *DigitalOcean) getDroplet(id int) (*doDroplet, error) {
	var out struct {
		Droplet doDroplet `json:"droplet"`
	}
	if err := o.api().call("GET", fmt.Sprintf("/droplets/%d", id), nil, &out); err != nil {
		return nil, err
	}
	return &out.Droplet, nil
}

type doRule struct {
	Protocol     string     `json:"protocol"`
	Ports        string     `json:"ports,omitempty"`
	Sources      *doTargets `json:"sources,omitempty"`
	Destinations *doTargets `json:"destinations,omitempty"`
}

type doTargets struct {
	Addresses []string `json:"addresses,omitempty"`
}

type doFirewall struct {
	ID            string   `json:"id,omitempty"`
	Name          string   `json:"name"`
	InboundRules  []doRule `json:"inbound_rules"`
	OutboundRules []doRule `json:"outbound_rules"`
	Tags          []string `json:"tags"`
}

var anywhere = []string{"0.0.0.0/0", "::/0"}

func (o *DigitalOcean) wantFirewall() doFirewall {
	fw := doFirewall{Name: o.c.Server.Name, Tags: []string{o.tag()}}
	for _, p := range webPorts {
		fw.InboundRules = append(fw.InboundRules, doRule{Protocol: "tcp", Ports: p, Sources: &doTargets{Addresses: anywhere}})
	}
	// Without outbound rules nothing could leave the Droplet (apt, Let's Encrypt).
	fw.OutboundRules = []doRule{
		{Protocol: "tcp", Ports: "1-65535", Destinations: &doTargets{Addresses: anywhere}},
		{Protocol: "udp", Ports: "1-65535", Destinations: &doTargets{Addresses: anywhere}},
		{Protocol: "icmp", Destinations: &doTargets{Addresses: anywhere}},
	}
	return fw
}

func (o *DigitalOcean) findFirewall() (*doFirewall, error) {
	var out struct {
		Firewalls []doFirewall `json:"firewalls"`
	}
	if err := o.api().call("GET", "/firewalls?per_page=200", nil, &out); err != nil {
		return nil, err
	}
	for _, fw := range out.Firewalls {
		if fw.Name == o.c.Server.Name {
			return &fw, nil
		}
	}
	return nil, nil
}

// firewallOK says what's missing from an existing firewall, or "".
func (o *DigitalOcean) firewallOK(fw *doFirewall) string {
	open := map[string]bool{}
	for _, r := range fw.InboundRules {
		if r.Protocol == "tcp" {
			open[r.Ports] = true
		}
	}
	var missing []string
	for _, p := range webPorts {
		if !open[p] {
			missing = append(missing, p)
		}
	}
	switch {
	case len(missing) > 0:
		return "open TCP " + strings.Join(missing, ", ")
	case !contains(fw.Tags, o.tag()):
		return "apply it to the Droplet"
	}
	return ""
}

func (o *DigitalOcean) Steps(d *Deployment) []engine.Step {
	if o.c.Managed() {
		return o.appSteps()
	}
	c := o.c
	name := c.Server.Name
	return []engine.Step{
		{
			Name: "SSH key " + name + "-key",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				pub, err := readPub(c)
				if err != nil {
					return 0, "", err
				}
				if o.fp, err = keyFingerprint(pub); err != nil {
					return 0, "", fmt.Errorf("%s.pub: %w", c.Server.SSHKey, err)
				}
				err = o.api().call("GET", "/account/keys/"+o.fp, nil, nil)
				switch {
				case err == nil:
					return engine.Exists, o.fp, nil
				case isNotFound(err):
					return engine.Missing, "add " + c.Server.SSHKey + ".pub to the account", nil
				}
				return 0, "", err
			},
			Apply: func() error {
				pub, err := readPub(c)
				if err != nil {
					return err
				}
				return o.api().call("POST", "/account/keys", map[string]string{"name": name + "-key", "public_key": pub}, nil)
			},
		},
		{
			Name: fmt.Sprintf("Droplet %s (%s, Ubuntu 24.04, %s)", name, o.size, c.DigitalOcean.Region),
			Cost: ui.Costs("up to " + o.size.Price() + ", billed by the hour while it exists"),
			Check: func() (engine.Status, string, error) {
				dr, err := o.findDroplet()
				if err != nil {
					return 0, "", err
				}
				if dr == nil {
					return engine.Missing, "with a deploy user that has your SSH key", nil
				}
				o.dropletID, o.status = dr.ID, dr.Status
				d.Host = dr.publicIP()
				if dr.Status == "off" {
					return engine.Always, "it's off; will power it on", nil
				}
				return engine.Exists, d.Host, nil
			},
			Apply: func() error { return o.ensureDroplet(d) },
		},
		{
			Name: "cloud firewall " + name + " (TCP 22, 80, 443 in)",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				fw, err := o.findFirewall()
				if err != nil {
					return 0, "", err
				}
				if fw == nil {
					return engine.Missing, "everything else is blocked", nil
				}
				if why := o.firewallOK(fw); why != "" {
					return engine.Missing, why, nil
				}
				return engine.Exists, "", nil
			},
			Apply: func() error {
				fw, err := o.findFirewall()
				if err != nil {
					return err
				}
				want := o.wantFirewall()
				if fw == nil {
					return o.api().call("POST", "/firewalls", want, nil)
				}
				// Keep the rules that are there, add what's missing.
				want.InboundRules = append(fw.InboundRules, want.InboundRules...)
				if len(fw.OutboundRules) > 0 {
					want.OutboundRules = fw.OutboundRules
				}
				if !contains(fw.Tags, o.tag()) {
					want.Tags = append(fw.Tags, o.tag())
				} else {
					want.Tags = fw.Tags
				}
				return o.api().call("PUT", "/firewalls/"+fw.ID, want, nil)
			},
		},
	}
}

func (o *DigitalOcean) ensureDroplet(d *Deployment) error {
	c := o.c
	if o.dropletID != 0 && o.status == "off" {
		if err := o.api().call("POST", fmt.Sprintf("/droplets/%d/actions", o.dropletID), map[string]string{"type": "power_on"}, nil); err != nil {
			return err
		}
	} else if o.dropletID == 0 {
		pub, err := readPub(c)
		if err != nil {
			return err
		}
		var out struct {
			Droplet doDroplet `json:"droplet"`
		}
		err = o.api().call("POST", "/droplets", map[string]any{
			"name":       c.Server.Name,
			"region":     c.DigitalOcean.Region,
			"size":       o.size.Name,
			"image":      "ubuntu-24-04-x64",
			"ssh_keys":   []string{o.fp},
			"user_data":  cloudInit(c.Server.User, pub),
			"tags":       []string{"deployablerepo", o.tag()},
			"ipv6":       true,
			"monitoring": true,
		}, &out)
		if err != nil {
			return err
		}
		o.dropletID = out.Droplet.ID
	}
	return waitFor("Droplet "+c.Server.Name, 6*time.Minute, func() (bool, error) {
		dr, err := o.getDroplet(o.dropletID)
		if err != nil {
			return false, err
		}
		d.Host = dr.publicIP()
		return dr.Status == "active" && d.Host != "", nil
	})
}
