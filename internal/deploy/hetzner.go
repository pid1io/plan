package deploy

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/ui"
)

// hetznerAPI is the Hetzner Cloud API (a test server in tests).
var hetznerAPI = "https://api.hetzner.cloud/v1"

var hetznerToken = &apiToken{
	label:  "Hetzner",
	envs:   []string{"HCLOUD_TOKEN"},
	signup: "https://accounts.hetzner.com/signUp",
	link:   "https://console.hetzner.com/projects",
	setup: []string{
		"In the Hetzner Console, open (or create) the project the server should be in, then",
		"Security > API tokens > Generate API token, with Read & Write permission.",
		"A token belongs to one project: the server is created in that project.",
	},
}

func init() {
	hetznerToken.check = func(tok string) error {
		return (&apiClient{label: "Hetzner", base: hetznerAPI}).callWith(tok, "GET", "/locations", nil, nil)
	}
}

// Hetzner provisions a Hetzner Cloud server (Ubuntu 24.04) with the SSH
// key, a firewall that lets in only SSH and web traffic, and a deploy user
// made by cloud-init. The server's primary IPv4 address stays with it for
// as long as the server exists.
type Hetzner struct {
	c *config.Config

	size     SizeOption
	keyID    int
	serverID int
	status   string
}

func (h *Hetzner) api() *apiClient {
	return &apiClient{label: "Hetzner", base: hetznerAPI, token: hetznerToken}
}

func (h *Hetzner) Name() string { return "Hetzner Cloud (" + h.c.Hetzner.Location + ")" }

// selector picks the server the firewall applies to, by its label.
func (h *Hetzner) selector() string { return "deployablerepo-server=" + h.c.Server.Name }

func (h *Hetzner) labels() map[string]string {
	return map[string]string{"managed-by": "deployablerepo", "deployablerepo-server": h.c.Server.Name, "environment": h.c.Environment}
}

func (h *Hetzner) Preflight() error {
	if _, err := hetznerToken.get(); err != nil {
		return err
	}
	opts, err := h.Sizes(h.c.Server.Arch)
	if err != nil {
		return err
	}
	h.size, err = resolveSize(h.c, opts, "Hetzner location "+h.c.Hetzner.Location)
	return err
}

// list fetches every page of a list (Hetzner pages hold at most 50).
func (h *Hetzner) list(path, key string, each func(json.RawMessage) error) error {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; page > 0; {
		var out map[string]json.RawMessage
		if err := h.api().call("GET", path+sep+"per_page=50&page="+strconv.Itoa(page), nil, &out); err != nil {
			return err
		}
		var items []json.RawMessage
		if err := json.Unmarshal(out[key], &items); err != nil {
			return fmt.Errorf("Hetzner API: reading %s: %w", key, err)
		}
		for _, it := range items {
			if err := each(it); err != nil {
				return err
			}
		}
		var meta struct {
			Pagination struct {
				NextPage *int `json:"next_page"`
			} `json:"pagination"`
		}
		_ = json.Unmarshal(out["meta"], &meta)
		page = 0
		if meta.Pagination.NextPage != nil {
			page = *meta.Pagination.NextPage
		}
	}
	return nil
}

// Regions lists Hetzner's locations.
func (h *Hetzner) Regions() ([]Region, error) {
	var rs []Region
	err := h.list("/locations", "locations", func(m json.RawMessage) error {
		var l struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			City        string `json:"city"`
			Country     string `json:"country"`
		}
		if err := json.Unmarshal(m, &l); err != nil {
			return err
		}
		label := l.City + ", " + l.Country
		if l.City == "" {
			label = l.Description
		}
		rs = append(rs, Region{ID: l.Name, Label: label})
		return nil
	})
	sort.Slice(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	return rs, err
}

// Sizes lists the server types that can be ordered in the location now.
func (h *Hetzner) Sizes(arch string) ([]SizeOption, error) {
	loc := h.c.Hetzner.Location
	available := map[int]bool{}
	err := h.list("/datacenters", "datacenters", func(m json.RawMessage) error {
		var dc struct {
			Location struct {
				Name string `json:"name"`
			} `json:"location"`
			ServerTypes struct {
				Available []int `json:"available"`
			} `json:"server_types"`
		}
		if err := json.Unmarshal(m, &dc); err != nil {
			return err
		}
		if dc.Location.Name == loc {
			for _, id := range dc.ServerTypes.Available {
				available[id] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	want := map[string]string{"amd64": "x86", "arm64": "arm"}[arch]
	var opts []SizeOption
	err = h.list("/server_types", "server_types", func(m json.RawMessage) error {
		var t struct {
			ID           int             `json:"id"`
			Name         string          `json:"name"`
			Cores        int             `json:"cores"`
			Memory       float64         `json:"memory"`
			Architecture string          `json:"architecture"`
			Deprecation  json.RawMessage `json:"deprecation"`
			Prices       []struct {
				Location     string `json:"location"`
				PriceMonthly struct {
					Net string `json:"net"`
				} `json:"price_monthly"`
			} `json:"prices"`
		}
		if err := json.Unmarshal(m, &t); err != nil {
			return err
		}
		if !available[t.ID] || t.Architecture != want || (len(t.Deprecation) > 0 && string(t.Deprecation) != "null") {
			return nil
		}
		for _, p := range t.Prices {
			if p.Location == loc {
				price, _ := strconv.ParseFloat(p.PriceMonthly.Net, 64)
				opts = append(opts, SizeOption{Name: t.Name, VCPU: t.Cores, MemGB: t.Memory, Monthly: price, Currency: "€", Arch: arch})
			}
		}
		return nil
	})
	return opts, err
}

type hzServer struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"` // initializing, starting, running, stopping, off, ...
	PublicNet struct {
		IPv4 *struct {
			IP string `json:"ip"`
		} `json:"ipv4"`
	} `json:"public_net"`
}

func (s hzServer) ip() string {
	if s.PublicNet.IPv4 == nil {
		return ""
	}
	return s.PublicNet.IPv4.IP
}

type hzRule struct {
	Direction   string   `json:"direction"`
	Protocol    string   `json:"protocol"`
	Port        string   `json:"port,omitempty"`
	SourceIPs   []string `json:"source_ips"`
	Description string   `json:"description,omitempty"`
}

type hzApplyTo struct {
	Type          string `json:"type"`
	LabelSelector *struct {
		Selector string `json:"selector"`
	} `json:"label_selector,omitempty"`
}

type hzFirewall struct {
	ID        int         `json:"id"`
	Name      string      `json:"name"`
	Rules     []hzRule    `json:"rules"`
	AppliedTo []hzApplyTo `json:"applied_to"`
}

func (h *Hetzner) findFirewall() (*hzFirewall, error) {
	var out struct {
		Firewalls []hzFirewall `json:"firewalls"`
	}
	if err := h.api().call("GET", "/firewalls?name="+url.QueryEscape(h.c.Server.Name), nil, &out); err != nil {
		return nil, err
	}
	for _, fw := range out.Firewalls {
		if fw.Name == h.c.Server.Name {
			return &fw, nil
		}
	}
	return nil, nil
}

func (h *Hetzner) wantRules() []hzRule {
	var rules []hzRule
	for _, p := range webPorts {
		rules = append(rules, hzRule{Direction: "in", Protocol: "tcp", Port: p, SourceIPs: anywhere, Description: "deployablerepo"})
	}
	return rules
}

// missingPorts are the web ports an existing firewall doesn't let in.
func missingHzPorts(fw *hzFirewall) []string {
	open := map[string]bool{}
	for _, r := range fw.Rules {
		if r.Direction == "in" && r.Protocol == "tcp" {
			open[r.Port] = true
		}
	}
	var missing []string
	for _, p := range webPorts {
		if !open[p] {
			missing = append(missing, p)
		}
	}
	return missing
}

func (h *Hetzner) appliedHere(fw *hzFirewall) bool {
	for _, a := range fw.AppliedTo {
		if a.Type == "label_selector" && a.LabelSelector != nil && a.LabelSelector.Selector == h.selector() {
			return true
		}
	}
	return false
}

func (h *Hetzner) findServer() (*hzServer, error) {
	var out struct {
		Servers []hzServer `json:"servers"`
	}
	if err := h.api().call("GET", "/servers?name="+url.QueryEscape(h.c.Server.Name), nil, &out); err != nil {
		return nil, err
	}
	for _, s := range out.Servers {
		if s.Name == h.c.Server.Name {
			return &s, nil
		}
	}
	return nil, nil
}

func (h *Hetzner) Steps(d *Deployment) []engine.Step {
	c := h.c
	name := c.Server.Name
	return []engine.Step{
		{
			Name: "SSH key for " + name,
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				pub, err := readPub(c)
				if err != nil {
					return 0, "", err
				}
				fp, err := keyFingerprint(pub)
				if err != nil {
					return 0, "", fmt.Errorf("%s.pub: %w", c.Server.SSHKey, err)
				}
				var out struct {
					Keys []struct {
						ID int `json:"id"`
					} `json:"ssh_keys"`
				}
				if err := h.api().call("GET", "/ssh_keys?fingerprint="+url.QueryEscape(fp), nil, &out); err != nil {
					return 0, "", err
				}
				if len(out.Keys) > 0 {
					h.keyID = out.Keys[0].ID
					return engine.Exists, fp, nil
				}
				return engine.Missing, "add " + c.Server.SSHKey + ".pub to the project", nil
			},
			Apply: func() error {
				pub, err := readPub(c)
				if err != nil {
					return err
				}
				fp, _ := keyFingerprint(pub)
				var out struct {
					Key struct {
						ID int `json:"id"`
					} `json:"ssh_key"`
				}
				// Key names are unique in a project: the fingerprint keeps them apart.
				err = h.api().call("POST", "/ssh_keys", map[string]any{
					"name": name + "-" + strings.ReplaceAll(fp, ":", "")[:8], "public_key": pub, "labels": h.labels(),
				}, &out)
				h.keyID = out.Key.ID
				return err
			},
		},
		{
			// Before the server: it applies to the server by its label as soon as the server exists.
			Name: "firewall " + name + " (TCP 22, 80, 443 in)",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				fw, err := h.findFirewall()
				if err != nil {
					return 0, "", err
				}
				if fw == nil {
					return engine.Missing, "everything else is blocked", nil
				}
				if m := missingHzPorts(fw); len(m) > 0 {
					return engine.Missing, "open TCP " + strings.Join(m, ", "), nil
				}
				if !h.appliedHere(fw) {
					return engine.Missing, "apply it to the server", nil
				}
				return engine.Exists, "", nil
			},
			Apply: func() error {
				fw, err := h.findFirewall()
				if err != nil {
					return err
				}
				applyTo := []map[string]any{{"type": "label_selector", "label_selector": map[string]string{"selector": h.selector()}}}
				if fw == nil {
					return h.api().call("POST", "/firewalls", map[string]any{
						"name": name, "labels": h.labels(), "rules": h.wantRules(), "apply_to": applyTo,
					}, nil)
				}
				if len(missingHzPorts(fw)) > 0 {
					// Keep the rules that are there, add what's missing.
					rules := append(fw.Rules, h.wantRules()...)
					if err := h.api().call("POST", fmt.Sprintf("/firewalls/%d/actions/set_rules", fw.ID), map[string]any{"rules": rules}, nil); err != nil {
						return err
					}
				}
				if !h.appliedHere(fw) {
					return h.api().call("POST", fmt.Sprintf("/firewalls/%d/actions/apply_to_resources", fw.ID), map[string]any{"apply_to": applyTo}, nil)
				}
				return nil
			},
		},
		{
			Name: fmt.Sprintf("server %s (%s, Ubuntu 24.04, %s)", name, h.size, c.Hetzner.Location),
			Cost: ui.Costs("up to " + h.size.Price() + " plus VAT and a little for its public IPv4 address, billed by the hour while it exists"),
			Check: func() (engine.Status, string, error) {
				s, err := h.findServer()
				if err != nil {
					return 0, "", err
				}
				if s == nil {
					return engine.Missing, "with a deploy user that has your SSH key", nil
				}
				h.serverID, h.status = s.ID, s.Status
				d.Host = s.ip()
				if s.Status == "off" {
					return engine.Always, "it's off; will power it on", nil
				}
				return engine.Exists, d.Host, nil
			},
			Apply: func() error { return h.ensureServer(d) },
		},
	}
}

func (h *Hetzner) ensureServer(d *Deployment) error {
	c := h.c
	if h.serverID != 0 && h.status == "off" {
		if err := h.api().call("POST", fmt.Sprintf("/servers/%d/actions/poweron", h.serverID), nil, nil); err != nil {
			return err
		}
	} else if h.serverID == 0 {
		pub, err := readPub(c)
		if err != nil {
			return err
		}
		body := map[string]any{
			"name":        c.Server.Name,
			"server_type": h.size.Name,
			"image":       "ubuntu-24.04",
			"location":    c.Hetzner.Location,
			"ssh_keys":    []int{h.keyID},
			"user_data":   cloudInit(c.Server.User, pub),
			"labels":      h.labels(),
			"public_net":  map[string]bool{"enable_ipv4": true, "enable_ipv6": true},
		}
		var out struct {
			Server hzServer `json:"server"`
		}
		if err := h.api().call("POST", "/servers", body, &out); err != nil {
			return err
		}
		h.serverID = out.Server.ID
	}
	return waitFor("server "+c.Server.Name, 6*time.Minute, func() (bool, error) {
		var out struct {
			Server hzServer `json:"server"`
		}
		if err := h.api().call("GET", fmt.Sprintf("/servers/%d", h.serverID), nil, &out); err != nil {
			return false, err
		}
		d.Host = out.Server.ip()
		return out.Server.Status == "running" && d.Host != "", nil
	})
}
