package deploy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/ui"
)

const testPub = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGl0IGlzIGEgdGVzdCBrZXkgZm9yIGRlcGxveWFibGU= me@laptop"

func TestKeyFingerprintMatchesSSHKeygen(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	key := filepath.Join(t.TempDir(), "k")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	out, err := exec.Command("ssh-keygen", "-l", "-E", "md5", "-f", key+".pub").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimPrefix(strings.Fields(string(out))[1], "MD5:")
	pub, _ := os.ReadFile(key + ".pub")
	got, err := keyFingerprint(string(pub))
	if err != nil || got != want {
		t.Fatalf("got %q (%v), want %q", got, err, want)
	}
	if _, err := keyFingerprint("not a key"); err == nil {
		t.Fatal("no error for a bad key")
	}
}

func TestCloudInitMakesTheDeployUser(t *testing.T) {
	ud := cloudInit("deploy", `ssh-ed25519 AAAA x: "quoted" # comment`)
	if !strings.HasPrefix(ud, "#cloud-config\n") {
		t.Fatal("missing #cloud-config header")
	}
	var v struct {
		Users []struct {
			Name string   `yaml:"name"`
			Sudo string   `yaml:"sudo"`
			Keys []string `yaml:"ssh_authorized_keys"`
		} `yaml:"users"`
		DisableRoot bool `yaml:"disable_root"`
		SSHPwauth   bool `yaml:"ssh_pwauth"`
	}
	if err := yaml.Unmarshal([]byte(ud), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Users) != 1 || v.Users[0].Name != "deploy" || v.Users[0].Sudo != "ALL=(ALL) NOPASSWD:ALL" ||
		len(v.Users[0].Keys) != 1 || v.Users[0].Keys[0] != `ssh-ed25519 AAAA x: "quoted" # comment` || !v.DisableRoot || v.SSHPwauth {
		t.Fatalf("%+v", v)
	}
}

func TestPickSize(t *testing.T) {
	opts := []SizeOption{
		{Name: "tiny", VCPU: 1, MemGB: 1, Monthly: 4, Arch: "amd64"},
		{Name: "a2", VCPU: 1, MemGB: 2, Monthly: 12, Arch: "amd64"},
		{Name: "b2", VCPU: 2, MemGB: 4, Monthly: 12, Arch: "amd64"}, // same price, more memory
		{Name: "c8", VCPU: 2, MemGB: 8, Monthly: 40, Arch: "amd64"},
		{Name: "arm4", VCPU: 2, MemGB: 4, Monthly: 6, Arch: "arm64"},
		{Name: "free", VCPU: 8, MemGB: 32, Monthly: 0, Arch: "amd64"}, // no price: never picked
	}
	for size, want := range map[string]string{"small": "b2", "medium": "b2", "large": "c8"} {
		if o, ok := pickSize(opts, size, "amd64"); !ok || o.Name != want {
			t.Errorf("%s: got %q, want %q", size, o.Name, want)
		}
	}
	if o, _ := pickSize(opts, "small", "arm64"); o.Name != "arm4" {
		t.Errorf("arm small: %q", o.Name)
	}
	if _, ok := pickSize(opts, "large", "arm64"); ok {
		t.Error("large arm should not fit")
	}
	c := &config.Config{Server: config.Server{Size: "small", Arch: "amd64", InstanceType: "c8"}}
	if o, err := resolveSize(c, opts, "here"); err != nil || o.Name != "c8" {
		t.Errorf("instance_type: %v %v", o, err)
	}
	c.Server.InstanceType = "nope"
	if _, err := resolveSize(c, opts, "here"); err == nil {
		t.Error("an unknown instance_type should fail")
	}
}

// fakeAPI is a provider API in memory. Every request must carry the token.
type fakeAPI struct {
	t     *testing.T
	token string
	mu    sync.Mutex
	calls []string
	route func(method, path string, body map[string]any) (int, any)
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(401)
		io.WriteString(w, `{"id":"unauthorized","message":"Unable to authenticate you","error":{"code":"unauthorized","message":"unable to authenticate"}}`)
		return
	}
	var body map[string]any
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		if err := json.Unmarshal(b, &body); err != nil {
			f.t.Errorf("%s %s: bad JSON: %v", r.Method, r.URL, err)
		}
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	code, out := f.route(r.Method, r.URL.RequestURI(), body)
	w.WriteHeader(code)
	if out != nil {
		json.NewEncoder(w).Encode(out)
	}
}

func (f *fakeAPI) did(call string) bool {
	for _, c := range f.calls {
		if c == call {
			return true
		}
	}
	return false
}

// vpsSpec is a spec for provider with a real-looking public key on disk.
func vpsSpec(t *testing.T, provider string) *config.Config {
	key := filepath.Join(t.TempDir(), "id")
	os.WriteFile(key, []byte("private"), 0o600)
	os.WriteFile(key+".pub", []byte(testPub+"\n"), 0o644)
	c := &config.Config{Provider: provider, App: config.App{Name: "web"}, Environment: "dev",
		Server: config.Server{Name: "web-dev", SSHKey: key}}
	c.Defaults()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func quiet(t *testing.T) *scriptedQuiet {
	q := &scriptedQuiet{}
	withBackend(t, q)
	old := pollEvery
	pollEvery = time.Millisecond
	t.Cleanup(func() { pollEvery = old })
	return q
}

// scriptedQuiet records status lines and answers prompts from a queue.
type scriptedQuiet struct {
	printed []string
	answers []string
}

func (s *scriptedQuiet) Print(kind, text string) { s.printed = append(s.printed, text) }
func (s *scriptedQuiet) Reveal(string, string)   {}
func (s *scriptedQuiet) Roadmap([]string)        {}
func (s *scriptedQuiet) Ask(p ui.Prompt) string {
	if len(s.answers) == 0 {
		panic("unexpected prompt: " + p.Question)
	}
	v := s.answers[0]
	s.answers = s.answers[1:]
	return v
}

func planAll(t *testing.T, steps []engine.Step) (create, update, keep int) {
	t.Helper()
	res, err := engine.Plan(steps)
	if err != nil {
		t.Fatal(err)
	}
	return engine.Summary(res)
}

func TestDigitalOceanCreatesDropletKeyAndFirewall(t *testing.T) {
	quiet(t)
	fp, _ := keyFingerprint(testPub)
	var (
		keyAdded bool
		droplet  map[string]any
		polls    int
		firewall map[string]any
	)
	f := &fakeAPI{t: t, token: "do-token"}
	f.route = func(method, path string, body map[string]any) (int, any) {
		switch {
		case method == "GET" && path == "/v2/account":
			return 200, map[string]any{"account": map[string]any{"status": "active"}}
		case method == "GET" && strings.HasPrefix(path, "/v2/sizes"):
			return 200, map[string]any{"sizes": []map[string]any{
				{"slug": "s-1vcpu-1gb", "memory": 1024, "vcpus": 1, "price_monthly": 6, "regions": []string{"nyc3"}, "available": true},
				{"slug": "s-1vcpu-2gb", "memory": 2048, "vcpus": 1, "price_monthly": 12, "regions": []string{"nyc3"}, "available": true},
				{"slug": "s-2vcpu-2gb", "memory": 2048, "vcpus": 2, "price_monthly": 10, "regions": []string{"sfo3"}, "available": true},
			}}
		case method == "GET" && path == "/v2/account/keys/"+fp:
			if keyAdded {
				return 200, map[string]any{"ssh_key": map[string]any{"fingerprint": fp}}
			}
			return 404, map[string]any{"id": "not_found", "message": "The resource you were accessing could not be found."}
		case method == "POST" && path == "/v2/account/keys":
			if body["public_key"] != testPub {
				t.Errorf("public key %v", body["public_key"])
			}
			keyAdded = true
			return 201, map[string]any{"ssh_key": map[string]any{"id": 1}}
		case method == "GET" && strings.HasPrefix(path, "/v2/droplets?"):
			if !strings.Contains(path, "name=web-dev") {
				t.Errorf("droplet lookup %s", path)
			}
			if droplet == nil {
				return 200, map[string]any{"droplets": []any{}}
			}
			return 200, map[string]any{"droplets": []any{droplet}}
		case method == "POST" && path == "/v2/droplets":
			if body["size"] != "s-1vcpu-2gb" || body["region"] != "nyc3" || body["image"] != "ubuntu-24-04-x64" {
				t.Errorf("droplet %v", body)
			}
			if keys := body["ssh_keys"].([]any); len(keys) != 1 || keys[0] != fp {
				t.Errorf("ssh_keys %v", keys)
			}
			if ud, _ := body["user_data"].(string); !strings.Contains(ud, "name: deploy") {
				t.Errorf("user_data %q", ud)
			}
			droplet = map[string]any{"id": 42, "name": "web-dev", "status": "new"}
			return 202, map[string]any{"droplet": droplet}
		case method == "GET" && path == "/v2/droplets/42":
			if polls++; polls > 1 {
				droplet["status"] = "active"
				droplet["networks"] = map[string]any{"v4": []any{
					map[string]any{"ip_address": "10.0.0.5", "type": "private"},
					map[string]any{"ip_address": "203.0.113.9", "type": "public"},
				}}
			}
			return 200, map[string]any{"droplet": droplet}
		case method == "GET" && strings.HasPrefix(path, "/v2/firewalls"):
			if firewall == nil {
				return 200, map[string]any{"firewalls": []any{}}
			}
			return 200, map[string]any{"firewalls": []any{firewall}}
		case method == "POST" && path == "/v2/firewalls":
			firewall = body
			firewall["id"] = "fw-1"
			return 202, map[string]any{"firewall": firewall}
		}
		t.Errorf("unexpected %s %s", method, path)
		return 500, nil
	}
	ts := httptest.NewServer(f)
	defer ts.Close()
	old := doAPI
	doAPI = ts.URL + "/v2"
	defer func() { doAPI = old }()
	doToken.value = ""
	t.Setenv("DIGITALOCEAN_TOKEN", "do-token")

	c := vpsSpec(t, "digitalocean")
	o := NewProvider(c).(*DigitalOcean)
	if err := o.Preflight(); err != nil {
		t.Fatal(err)
	}
	if o.size.Name != "s-1vcpu-2gb" {
		t.Fatalf("size %+v (the cheaper 2 GB one is in another region)", o.size)
	}
	d := &Deployment{Cfg: c}
	steps := o.Steps(d)
	if create, _, _ := planAll(t, steps); create != 3 {
		t.Fatalf("plan: %d to create, want 3", create)
	}
	if err := engine.Apply(steps); err != nil {
		t.Fatal(err)
	}
	if d.Host != "203.0.113.9" {
		t.Fatalf("host %q", d.Host)
	}
	in := firewall["inbound_rules"].([]any)
	if len(in) != 3 || firewall["tags"].([]any)[0] != "deployablerepo-web-dev" {
		t.Fatalf("firewall %v", firewall)
	}
	for _, r := range firewall["outbound_rules"].([]any) {
		if p := r.(map[string]any)["protocol"]; p == "icmp" && r.(map[string]any)["ports"] != nil {
			t.Errorf("icmp rule with ports: %v", r)
		}
	}
	// A second run changes nothing.
	d = &Deployment{Cfg: c}
	if create, update, keep := planAll(t, o.Steps(d)); create+update != 0 || keep != 3 || d.Host != "203.0.113.9" {
		t.Fatalf("second plan: %d create, %d update, %d keep, host %q", create, update, keep, d.Host)
	}
}

func TestHetznerCreatesServerKeyAndFirewall(t *testing.T) {
	quiet(t)
	fp, _ := keyFingerprint(testPub)
	var (
		key      map[string]any
		server   map[string]any
		firewall map[string]any
	)
	f := &fakeAPI{t: t, token: "hz-token"}
	page := func(path string) string {
		if strings.Contains(path, "page=2") {
			return "2"
		}
		return "1"
	}
	f.route = func(method, path string, body map[string]any) (int, any) {
		switch {
		case method == "GET" && strings.HasPrefix(path, "/v1/locations"):
			return 200, map[string]any{"locations": []any{map[string]any{"name": "fsn1", "city": "Falkenstein", "country": "DE"}}}
		case method == "GET" && strings.HasPrefix(path, "/v1/datacenters"):
			return 200, map[string]any{"datacenters": []any{
				map[string]any{"location": map[string]any{"name": "fsn1"}, "server_types": map[string]any{"available": []int{1, 2, 3}}},
				map[string]any{"location": map[string]any{"name": "ash"}, "server_types": map[string]any{"available": []int{9}}},
			}}
		case method == "GET" && strings.HasPrefix(path, "/v1/server_types"):
			price := func(loc, net string) []any {
				return []any{map[string]any{"location": loc, "price_monthly": map[string]any{"net": net, "gross": "99"}}}
			}
			// Two pages: the cheap one is on the second.
			if page(path) == "1" {
				return 200, map[string]any{"server_types": []any{
					map[string]any{"id": 1, "name": "cpx22", "cores": 2, "memory": 4, "architecture": "x86", "prices": price("fsn1", "19.49")},
					map[string]any{"id": 2, "name": "cx22", "cores": 2, "memory": 4, "architecture": "x86", "prices": price("fsn1", "3.79"),
						"deprecation": map[string]any{"announced": "2025-01-01"}},
				}, "meta": map[string]any{"pagination": map[string]any{"next_page": 2}}}
			}
			return 200, map[string]any{"server_types": []any{
				map[string]any{"id": 3, "name": "cx23", "cores": 2, "memory": 4, "architecture": "x86", "prices": price("fsn1", "5.49")},
				map[string]any{"id": 9, "name": "cx13", "cores": 1, "memory": 2, "architecture": "x86", "prices": price("ash", "1.00")},
			}, "meta": map[string]any{"pagination": map[string]any{"next_page": nil}}}
		case method == "GET" && strings.HasPrefix(path, "/v1/ssh_keys?"):
			if !strings.Contains(path, "fingerprint="+strings.ReplaceAll(fp, ":", "%3A")) {
				t.Errorf("key lookup %s", path)
			}
			if key == nil {
				return 200, map[string]any{"ssh_keys": []any{}}
			}
			return 200, map[string]any{"ssh_keys": []any{key}}
		case method == "POST" && path == "/v1/ssh_keys":
			key = map[string]any{"id": 7, "name": body["name"]}
			return 201, map[string]any{"ssh_key": key}
		case method == "GET" && strings.HasPrefix(path, "/v1/firewalls?"):
			if firewall == nil {
				return 200, map[string]any{"firewalls": []any{}}
			}
			return 200, map[string]any{"firewalls": []any{firewall}}
		case method == "POST" && path == "/v1/firewalls":
			firewall = map[string]any{"id": 5, "name": body["name"], "rules": body["rules"], "applied_to": body["apply_to"]}
			return 201, map[string]any{"firewall": firewall}
		case method == "GET" && strings.HasPrefix(path, "/v1/servers?"):
			if server == nil {
				return 200, map[string]any{"servers": []any{}}
			}
			return 200, map[string]any{"servers": []any{server}}
		case method == "POST" && path == "/v1/servers":
			if body["server_type"] != "cx23" || body["location"] != "fsn1" || body["image"] != "ubuntu-24.04" {
				t.Errorf("server %v", body)
			}
			if keys := body["ssh_keys"].([]any); len(keys) != 1 || keys[0] != float64(7) {
				t.Errorf("ssh_keys %v", keys)
			}
			if l := body["labels"].(map[string]any); l["deployablerepo-server"] != "web-dev" {
				t.Errorf("labels %v", l)
			}
			server = map[string]any{"id": 11, "name": "web-dev", "status": "initializing", "public_net": map[string]any{"ipv4": nil}}
			return 201, map[string]any{"server": server}
		case method == "GET" && path == "/v1/servers/11":
			server["status"] = "running"
			server["public_net"] = map[string]any{"ipv4": map[string]any{"ip": "198.51.100.4"}}
			return 200, map[string]any{"server": server}
		}
		t.Errorf("unexpected %s %s", method, path)
		return 500, nil
	}
	ts := httptest.NewServer(f)
	defer ts.Close()
	old := hetznerAPI
	hetznerAPI = ts.URL + "/v1"
	defer func() { hetznerAPI = old }()
	hetznerToken.value = ""
	t.Setenv("HCLOUD_TOKEN", "hz-token")

	c := vpsSpec(t, "hetzner")
	h := NewProvider(c).(*Hetzner)
	if err := h.Preflight(); err != nil {
		t.Fatal(err)
	}
	if h.size.Name != "cx23" || h.size.Monthly != 5.49 {
		t.Fatalf("size %+v (cx22 is deprecated, cx13 is in another location)", h.size)
	}
	d := &Deployment{Cfg: c}
	steps := h.Steps(d)
	if !strings.HasPrefix(steps[1].Name, "firewall ") {
		t.Fatalf("the firewall should come before the server: %s", steps[1].Name)
	}
	if create, _, _ := planAll(t, steps); create != 3 {
		t.Fatalf("plan: %d to create", create)
	}
	if err := engine.Apply(steps); err != nil {
		t.Fatal(err)
	}
	if d.Host != "198.51.100.4" {
		t.Fatalf("host %q", d.Host)
	}
	sel := firewall["applied_to"].([]any)[0].(map[string]any)["label_selector"].(map[string]any)["selector"]
	if sel != "deployablerepo-server=web-dev" || len(firewall["rules"].([]any)) != 3 {
		t.Fatalf("firewall %v", firewall)
	}
	d = &Deployment{Cfg: c}
	if create, update, keep := planAll(t, h.Steps(d)); create+update != 0 || keep != 3 {
		t.Fatalf("second plan: %d create, %d update, %d keep", create, update, keep)
	}
}

func TestTokenIsAskedForCheckedAndNeverShown(t *testing.T) {
	q := quiet(t)
	f := &fakeAPI{t: t, token: "good-token"}
	f.route = func(method, path string, body map[string]any) (int, any) {
		return 200, map[string]any{"locations": []any{}}
	}
	ts := httptest.NewServer(f)
	defer ts.Close()
	old := hetznerAPI
	hetznerAPI = ts.URL
	defer func() { hetznerAPI = old }()
	hetznerToken.value = ""
	t.Setenv("HCLOUD_TOKEN", "")

	q.answers = []string{"bad-token", "0", "good-token"} // wrong, "Enter the token again", right
	tok, err := hetznerToken.get()
	if err != nil || tok != "good-token" {
		t.Fatalf("%q %v", tok, err)
	}
	if again, _ := hetznerToken.get(); again != tok || len(q.answers) != 0 {
		t.Fatal("asked twice in one run")
	}
	for _, l := range q.printed {
		if strings.Contains(l, "token") && (strings.Contains(l, "good-token") || strings.Contains(l, "bad-token")) {
			t.Fatalf("token printed: %q", l)
		}
	}
	if !strings.Contains(strings.Join(q.printed, "\n"), "never") {
		t.Errorf("should say the token is never saved: %q", q.printed)
	}

	// From the environment, unchecked tokens are refused.
	hetznerToken.value = ""
	t.Setenv("HCLOUD_TOKEN", "bad-token")
	if _, err := hetznerToken.get(); err == nil || strings.Contains(err.Error(), "bad-token") {
		t.Fatalf("err %v", err)
	}
	hetznerToken.value = ""
}

func TestVPSValidation(t *testing.T) {
	c := &config.Config{Provider: "digitalocean", App: config.App{Name: "web"}, Server: config.Server{Arch: "arm64"}}
	c.Defaults()
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "no ARM") {
		t.Fatalf("arm64 on DigitalOcean: %v", err)
	}
	c = &config.Config{Provider: "hetzner", App: config.App{Name: "web"}, Budget: &config.Budget{MonthlyAmount: 5}}
	c.Defaults()
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("budget on Hetzner: %v", err)
	}
	c = &config.Config{Provider: "hetzner", App: config.App{Name: "web"}, Secrets: config.Secrets{Store: "aws", Items: []config.Secret{{Name: "K"}}}}
	c.Defaults()
	if err := c.Validate(); err != nil || c.Server.User != "deploy" || c.Hetzner.Location != "fsn1" || !copiedSecrets(c) {
		t.Fatalf("hetzner with AWS secrets: %v, user %q, %+v", err, c.Server.User, c.Hetzner)
	}
	c = &config.Config{Provider: "digitalocean", App: config.App{Name: "web"}}
	c.Defaults()
	if c.Secrets.Store != "server" || c.InstanceType() != "" || c.DigitalOcean.Region != "nyc3" {
		t.Fatalf("defaults %+v %q", c.Secrets, c.InstanceType())
	}
}
