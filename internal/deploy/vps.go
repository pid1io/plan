package deploy

// Shared parts of the providers that create a server but have no secret
// manager the server could read with its own identity: DigitalOcean and
// Hetzner. Both are reached through their JSON APIs with the standard
// library (no CLI to install). The API token is never saved: it comes from
// an environment variable or is asked for (hidden) once per run, and is
// sent only in the Authorization header.

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/ui"
)

// pollEvery is how often a new server is checked while it starts.
var pollEvery = 5 * time.Second

// apiClient calls a provider's JSON API with a bearer token.
type apiClient struct {
	label string // DigitalOcean, Hetzner
	base  string // https://api.digitalocean.com/v2
	token *apiToken
	http  *http.Client
}

// apiError is a failed API call. Its message never contains the token.
type apiError struct {
	Status  int
	Method  string
	Path    string
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Message)
}

// isNotFound reports whether err is an API 404.
func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// call sends in (if not nil) as JSON and decodes the answer into out (if not nil).
func (a *apiClient) call(method, path string, in, out any) error {
	tok, err := a.token.get()
	if err != nil {
		return err
	}
	return a.callWith(tok, method, path, in, out)
}

func (a *apiClient) callWith(tok, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := a.http
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s API: %w", a.label, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("%s API: %w", a.label, err)
	}
	if resp.StatusCode >= 300 {
		p := path
		if i := strings.IndexByte(p, '?'); i >= 0 {
			p = p[:i]
		}
		return &apiError{Status: resp.StatusCode, Method: method, Path: a.label + " " + p, Message: apiMessage(b, resp.Status)}
	}
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("%s API: reading the answer to %s %s: %w", a.label, method, path, err)
		}
	}
	return nil
}

// apiMessage pulls the readable message out of an error body: DigitalOcean
// sends {"id","message"}, Hetzner {"error":{"code","message"}}.
func apiMessage(b []byte, status string) string {
	var e struct {
		ID      string `json:"id"`
		Message string `json:"message"`
		Error   struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil {
		switch {
		case e.Error.Message != "":
			return e.Error.Message + " (" + e.Error.Code + ")"
		case e.Message != "":
			return e.Message
		}
	}
	return status
}

// apiToken is a provider's API token, kept in memory for this run only.
type apiToken struct {
	label   string
	envs    []string // environment variables that may hold it
	setup   []string // how to get one
	link    string   // where it's created
	signup  string   // where an account is created
	check   func(tok string) error
	value   string
	checked bool
}

// get returns the token: from the environment, or asked for (hidden). It's
// checked against the API once.
func (t *apiToken) get() (string, error) {
	if t.value != "" {
		return t.value, nil
	}
	for _, env := range t.envs {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			if err := t.check(v); err != nil {
				return "", fmt.Errorf("the %s API token in $%s doesn't work: %w", t.label, env, err)
			}
			ui.OK("%s: using the API token from $%s", t.label, env)
			t.value = v
			return v, nil
		}
	}
	if !ui.Interactive {
		return "", fmt.Errorf("a %s API token is needed: set $%s", t.label, t.envs[0])
	}
	ui.Info("pid1 Plan needs a %s API token. It's used only while pid1 Plan runs and is never", t.label)
	ui.Info("saved: paste it when asked (keep it in your password manager), or set $%s in your shell.", t.envs[0])
	if t.signup != "" {
		ui.Info("No %s account yet? Create one first: %s", t.label, t.signup)
	}
	for _, l := range t.setup {
		ui.Info("  %s", l)
	}
	ui.Info("Create it here: %s", t.link)
	for {
		v, err := ui.Secret(t.label + " API token")
		if err != nil {
			return "", err
		}
		v = strings.TrimSpace(v)
		err = t.check(v)
		if err == nil {
			ui.OK("%s: the API token works", t.label)
			t.value = v
			return v, nil
		}
		ui.Fail("%s didn't accept that token: %v", t.label, err)
		if ui.Choose("What now?", []string{"Enter the token again", "Stop here"}, 0) == 1 {
			return "", fmt.Errorf("no working %s API token: %w", t.label, ui.ErrStopped)
		}
	}
}

// keyFingerprint is the MD5 fingerprint ("aa:bb:...") both APIs use to
// identify an SSH public key.
func keyFingerprint(pub string) (string, error) {
	f := strings.Fields(pub)
	if len(f) < 2 {
		return "", fmt.Errorf("not an SSH public key")
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return "", fmt.Errorf("not an SSH public key: %w", err)
	}
	sum := md5.Sum(blob)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02x", b)
	}
	return strings.Join(parts, ":"), nil
}

// cloudInit is the user data for a new server: a deploy user with the SSH
// key and passwordless sudo, and no root or password logins.
func cloudInit(user, pub string) string {
	q, _ := json.Marshal(pub) // a JSON string is a valid YAML scalar
	return "#cloud-config\n" +
		"users:\n" +
		"  - name: " + user + "\n" +
		"    groups: sudo\n" +
		"    shell: /bin/bash\n" +
		"    sudo: \"ALL=(ALL) NOPASSWD:ALL\"\n" +
		"    ssh_authorized_keys:\n" +
		"      - " + string(q) + "\n" +
		"disable_root: true\n" +
		"ssh_pwauth: false\n"
}

// SizeOption is a server type a provider offers in a region.
type SizeOption struct {
	Name     string  // s-1vcpu-2gb, cx23
	VCPU     int     //
	MemGB    float64 //
	Monthly  float64 // the most it costs in a month
	Currency string  // $ or €
	Arch     string  // amd64 or arm64
}

func (s SizeOption) String() string {
	return fmt.Sprintf("%s: %d vCPU, %s GB RAM, %s", s.Name, s.VCPU, strconv.FormatFloat(s.MemGB, 'f', -1, 64), s.Price())
}

// Price is the monthly price, e.g. "$12/month".
func (s SizeOption) Price() string {
	if s.Monthly <= 0 {
		return "price unknown"
	}
	return s.Currency + strconv.FormatFloat(s.Monthly, 'f', 2, 64) + "/month"
}

// sizeMins are the least each server.size needs.
var sizeMins = sizeTable{
	"small":  {1, 2},
	"medium": {2, 4},
	"large":  {2, 8},
}

type sizeTable map[string]struct {
	vcpu int
	mem  float64
}

// pickSize is the cheapest option of the architecture that meets size's
// minimums (more memory wins a tie).
func pickSize(opts []SizeOption, size, arch string) (SizeOption, bool) {
	return pickFrom(sizeMins, opts, size, arch)
}

func pickFrom(mins sizeTable, opts []SizeOption, size, arch string) (SizeOption, bool) {
	min, ok := mins[size]
	if !ok {
		return SizeOption{}, false
	}
	var fit []SizeOption
	for _, o := range opts {
		if o.Arch == arch && o.VCPU >= min.vcpu && o.MemGB >= min.mem && o.Monthly > 0 {
			fit = append(fit, o)
		}
	}
	if len(fit) == 0 {
		return SizeOption{}, false
	}
	sort.SliceStable(fit, func(i, j int) bool {
		if fit[i].Monthly != fit[j].Monthly {
			return fit[i].Monthly < fit[j].Monthly
		}
		return fit[i].MemGB > fit[j].MemGB
	})
	return fit[0], true
}

// vps is what the wizard needs from DigitalOcean and Hetzner.
type vps interface {
	Regions() ([]Region, error)
	Sizes(arch string) ([]SizeOption, error)
}

// Region is a place a server can be created.
type Region struct{ ID, Label string }

func newVPS(c *config.Config) vps {
	if c.Provider == "hetzner" {
		return &Hetzner{c: c}
	}
	return &DigitalOcean{c: c}
}

// VPSRegions lists the regions of DigitalOcean or Hetzner where servers can
// be created now.
func VPSRegions(c *config.Config) ([]Region, error) { return newVPS(c).Regions() }

// VPSSize is the server type each size would get in c's region, or nil
// where nothing fits.
func VPSSize(c *config.Config, arch string) (map[string]*SizeOption, error) {
	opts, err := newVPS(c).Sizes(arch)
	if err != nil {
		return nil, err
	}
	out := map[string]*SizeOption{}
	mins := minsFor(c)
	for size := range mins {
		if o, ok := pickFrom(mins, opts, size, arch); ok {
			out[size] = &o
		}
	}
	return out, nil
}

// minsFor is the size table for the spec: App Platform's or the servers'.
func minsFor(c *config.Config) sizeTable {
	if c.Managed() {
		return appSizeMins
	}
	return sizeMins
}

// resolveSize picks the server type for the spec, or checks the one it names.
func resolveSize(c *config.Config, opts []SizeOption, where string) (SizeOption, error) {
	return resolveSizeWith(c, opts, sizeMins, where)
}

func resolveSizeWith(c *config.Config, opts []SizeOption, mins sizeTable, where string) (SizeOption, error) {
	if t := c.Server.InstanceType; t != "" {
		for _, o := range opts {
			if o.Name == t {
				return o, nil
			}
		}
		return SizeOption{}, fmt.Errorf("server.instance_type %s isn't available in %s (for %s); leave it out to pick one by server.size", t, where, c.Server.Arch)
	}
	o, ok := pickFrom(mins, opts, c.Server.Size, c.Server.Arch)
	if !ok {
		return SizeOption{}, fmt.Errorf("no %s server type for size %s is available in %s right now: try another region, or set server.instance_type", c.Server.Arch, c.Server.Size, where)
	}
	return o, nil
}

// waitFor polls until ready reports true, for up to limit.
func waitFor(what string, limit time.Duration, ready func() (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		ok, err := ready()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: still not ready after %s", what, limit)
		}
		time.Sleep(pollEvery)
	}
}

// webPorts are the ports the cloud firewall lets in.
var webPorts = []string{"22", "80", "443"}
