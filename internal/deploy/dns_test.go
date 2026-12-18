package deploy

import (
	"strings"
	"testing"

	"github.com/pid1io/plan/config"
)

func spec(provider, dns string) *config.Config {
	c := &config.Config{
		Environment: "dev",
		Provider:    provider,
		App:         config.App{Name: "web", Port: 8080},
		SSH:         &config.SSHHost{Host: "203.0.113.9"},
		Server:      config.Server{User: "u"},
		GCP:         &config.GCP{Project: "p-123456"},
		Domain:      &config.Domain{Name: "web.example.com", DNS: dns, Zone: "example.com"},
	}
	c.Defaults()
	return c
}

func names(d *Deployment) []string {
	var out []string
	for _, s := range append(d.supportSteps(), d.dnsSteps()...) {
		out = append(out, s.Name)
	}
	return out
}

func TestDNSStepsFollowTheDNSProvider(t *testing.T) {
	cases := []struct {
		provider, dns string
		want          []string
		support       []string
	}{
		{"ssh", "aws", []string{"Route 53 A record web.example.com"}, []string{"aws"}},
		{"azure", "aws", []string{"Route 53 A record web.example.com"}, []string{"aws"}},
		{"aws", "gcp", []string{"Google Cloud APIs (dns.googleapis.com)", "Cloud DNS A record web.example.com"}, []string{"gcp"}},
		{"ssh", "azure", []string{"Azure DNS A record web.example.com"}, []string{"azure"}},
		{"aws", "aws", []string{"Route 53 A record web.example.com"}, nil},
		{"aws", "manual", nil, nil},
	}
	// An SSH server with its secrets in Google Secret Manager: Google Cloud
	// is signed in to and the API turned on, with no DNS record.
	c := spec("ssh", "manual")
	c.Secrets = config.Secrets{Store: "gcp", Items: []config.Secret{{Name: "K"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	d := &Deployment{Cfg: c, prov: NewProvider(c)}
	if got := names(d); strings.Join(got, "|") != "Google Cloud APIs (secretmanager.googleapis.com)" {
		t.Errorf("ssh + gcp secrets: %q", got)
	}
	if s := supportClouds(c); len(s) != 1 || s[0] != "gcp" || roles(c, "gcp") != "the secrets" || !copiedSecrets(c) {
		t.Errorf("ssh + gcp secrets: support %v, role %q", s, roles(c, "gcp"))
	}
	for _, tc := range cases {
		c := spec(tc.provider, tc.dns)
		if err := c.Validate(); err != nil {
			t.Fatalf("%s/%s: %v", tc.provider, tc.dns, err)
		}
		d := &Deployment{Cfg: c, prov: NewProvider(c)}
		got := names(d)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s hosting, %s DNS: steps %q, want %q", tc.provider, tc.dns, got, tc.want)
		}
		if s := supportClouds(c); strings.Join(s, ",") != strings.Join(tc.support, ",") {
			t.Errorf("%s hosting, %s DNS: support clouds %v, want %v", tc.provider, tc.dns, s, tc.support)
		}
	}
}

func TestGCPHostingKeepsOneAPIsStep(t *testing.T) {
	c := spec("gcp", "gcp")
	d := &Deployment{Cfg: c, prov: NewProvider(c)}
	if got := names(d); len(got) != 1 || !strings.HasPrefix(got[0], "Cloud DNS") {
		t.Fatalf("steps %q: the hosting APIs step already turns on Cloud DNS", got)
	}
	if apis := strings.Join(d.gcp.apis(), " "); apis != "compute.googleapis.com dns.googleapis.com" {
		t.Fatalf("apis %q", apis)
	}
}

func TestRecordIP(t *testing.T) {
	for host, want := range map[string]string{"": "", "203.0.113.9": "203.0.113.9", "localhost": "127.0.0.1"} {
		d := &Deployment{Host: host}
		got, err := d.recordIP()
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", host, got, err, want)
		}
	}
	if _, err := (&Deployment{Host: "2001:db8::1"}).recordIP(); err == nil {
		t.Error("an IPv6 address can't go in an A record")
	}
}
