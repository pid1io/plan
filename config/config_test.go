package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExampleSpecLoads(t *testing.T) {
	c, err := Load("../cmd/pid1plan/examples/deployablerepo.prod.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.App.Name != "myapi" || c.Provider != "aws" || c.InstanceType() != "t4g.small" {
		t.Fatalf("unexpected: %+v %s", c.App, c.InstanceType())
	}
	if len(c.Secrets.Items) != 4 || c.Secrets.Store != "aws" {
		t.Fatalf("secrets: %+v", c.Secrets)
	}
}

func write(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "spec.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaultsAndErrors(t *testing.T) {
	c, err := Load(write(t, "app: {name: shop, port: 9000}\nprovider: azure\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.Name != "shop-prod" || c.Azure.ResourceGroup != "shop-prod-rg" || c.Secrets.Store != "azure" {
		t.Fatalf("defaults: %+v %+v", c.Server, c.Azure)
	}
	if len(c.Azure.KeyVault) < 3 || len(c.Azure.KeyVault) > 24 {
		t.Fatalf("vault name %q", c.Azure.KeyVault)
	}

	bad := map[string]string{
		"unknown field":   "app: {name: a}\nprovider: aws\nbogus: 1\n",
		"bad name":        "app: {name: My_App}\nprovider: aws\n",
		"port 443":        "app: {name: a, port: 443}\nprovider: aws\n",
		"ssh needs host":  "app: {name: a}\nprovider: ssh\nserver: {user: u}\n",
		"gcp needs proj":  "app: {name: a}\nprovider: gcp\n",
		"command start":   "app: {name: a, runtime: command}\nprovider: aws\n",
		"secret/env dupe": "app: {name: a, env: {X: y}}\nprovider: aws\nsecrets: {items: [{name: X}]}\n",
		"domain zone":     "app: {name: a}\nprovider: aws\ndomain: {name: a.example.org, zone: example.com}\n",
	}
	for label, body := range bad {
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("%s: expected an error", label)
		}
	}
}

func TestSaveRoundTripKeepsTilde(t *testing.T) {
	c, err := Load(write(t, "app: {name: a}\nprovider: aws\n"))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.yaml")
	if err := c.Save(out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	if !strings.Contains(string(b), "ssh_key: ~/.ssh/id_ed25519") {
		t.Fatalf("home dir leaked into saved spec:\n%s", b)
	}
	if _, err := Load(out); err != nil {
		t.Fatal(err)
	}
}

func TestBudgetValidation(t *testing.T) {
	base := func(provider string, b *Budget) *Config {
		c := &Config{Provider: provider, App: App{Name: "web", Runtime: "go", Port: 8080}, Server: Server{Name: "web-dev", User: "ubuntu"}, Budget: b}
		switch provider {
		case "aws":
			c.AWS = &AWS{Region: "us-east-1"}
		case "gcp":
			c.GCP = &GCP{Project: "p", Region: "us-central1", Zone: "us-central1-a"}
		case "ssh":
			c.SSH = &SSHHost{Host: "h"}
		}
		return c
	}
	cases := []struct {
		provider string
		b        *Budget
		ok       bool
	}{
		{"aws", &Budget{MonthlyAmount: 25, Email: "me@example.com"}, true},
		{"aws", &Budget{MonthlyAmount: 25}, false},               // AWS needs an email
		{"gcp", &Budget{MonthlyAmount: 25}, true},                // Google alerts billing admins
		{"gcp", &Budget{MonthlyAmount: 0}, false},                // amount required
		{"ssh", &Budget{MonthlyAmount: 25, Email: "a@b"}, false}, // no billing service
		{"aws", nil, true},
	}
	for _, tc := range cases {
		c := base(tc.provider, tc.b)
		c.Defaults()
		err := c.Validate()
		if (err == nil) != tc.ok {
			t.Errorf("%s %+v: err = %v", tc.provider, tc.b, err)
		}
	}
}

func TestDNSProviderIsSeparateFromHosting(t *testing.T) {
	// Old specs: a zone means the hosting cloud's DNS.
	c, err := Load(write(t, "app: {name: a}\nprovider: gcp\ngcp: {project: p-123456}\ndomain: {name: a.example.com, zone: example.com}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Domain.DNS != "gcp" || c.DNSProvider() != "gcp" {
		t.Fatalf("zone on gcp: dns %q", c.Domain.DNS)
	}
	// No zone: managed by hand.
	c, err = Load(write(t, "app: {name: a}\nprovider: aws\ndomain: {name: a.example.com}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Domain.DNS != "manual" || c.DNSProvider() != "" {
		t.Fatalf("no zone: dns %q", c.Domain.DNS)
	}
	// Your own server, with the record in Route 53.
	c, err = Load(write(t, "app: {name: a}\nprovider: ssh\nssh: {host: 203.0.113.9}\nserver: {user: u}\ndomain: {name: a.example.com, dns: aws, zone: example.com}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.AWS == nil || c.AWS.Region == "" || !c.Uses("aws") || c.Uses("gcp") {
		t.Fatalf("ssh + Route 53: aws %+v", c.AWS)
	}
	// Azure server (and its Key Vault), DNS in Cloud DNS.
	c, err = Load(write(t, "app: {name: a}\nprovider: azure\ngcp: {project: p-123456}\ndomain: {name: a.example.com, dns: gcp, zone: example.com}\nsecrets: {items: [{name: K}]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Uses("aws") || !c.Uses("gcp") || !c.Uses("azure") || c.GCP.Zone != "" || c.Secrets.Store != "azure" {
		t.Fatalf("azure + cloud dns: %+v %+v %q", c.AWS, c.GCP, c.Secrets.Store)
	}

	bad := map[string]string{
		"unknown dns":     "app: {name: a}\nprovider: aws\ndomain: {name: a.example.com, dns: cloudflare, zone: example.com}\n",
		"dns needs zone":  "app: {name: a}\nprovider: ssh\nssh: {host: h}\nserver: {user: u}\ndomain: {name: a.example.com, dns: aws}\n",
		"gcp dns project": "app: {name: a}\nprovider: aws\ndomain: {name: a.example.com, dns: gcp, zone: example.com}\n",
		"zone boundary":   "app: {name: a}\nprovider: aws\ndomain: {name: a.notexample.com, zone: example.com}\n",
	}
	for label, body := range bad {
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("%s: expected an error", label)
		}
	}
}

func TestSecretsFollowHosting(t *testing.T) {
	for provider, want := range map[string]string{"aws": "aws", "gcp": "gcp", "azure": "azure", "ssh": "server"} {
		c := &Config{Provider: provider, App: App{Name: "a"}, SSH: &SSHHost{Host: "h"}, GCP: &GCP{Project: "p-123456"}, Server: Server{User: "u"}}
		c.Defaults()
		if c.Secrets.Store != want {
			t.Errorf("%s: store %q, want %q", provider, c.Secrets.Store, want)
		}
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", provider, err)
		}
	}
	// The old name still loads.
	c, err := Load(write(t, "app: {name: a}\nprovider: ssh\nssh: {host: h}\nserver: {user: u}\nsecrets: {store: prompt}\n"))
	if err != nil || c.Secrets.Store != "server" {
		t.Fatalf("prompt: %v %+v", err, c)
	}
	// An SSH server can keep them in a secret manager; they're copied over on
	// each deploy.
	c, err = Load(write(t, "app: {name: a}\nprovider: ssh\nssh: {host: h}\nserver: {user: u}\nsecrets: {store: aws, items: [{name: K}]}\n"))
	if err != nil || !c.Uses("aws") || c.AWS == nil || c.AWS.Region == "" {
		t.Fatalf("ssh + aws secrets: %v %+v", err, c)
	}
	bad := map[string]string{
		"ssh gcp project": "app: {name: a}\nprovider: ssh\nssh: {host: h}\nserver: {user: u}\nsecrets: {store: gcp, items: [{name: K}]}\n",
		"other cloud":     "app: {name: a}\nprovider: azure\nsecrets: {store: aws, items: [{name: K}]}\n",
		"cloud on server": "app: {name: a}\nprovider: aws\nsecrets: {store: server}\n",
		"unknown store":   "app: {name: a}\nprovider: aws\nsecrets: {store: vault}\n",
	}
	for label, body := range bad {
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("%s: expected an error", label)
		}
	}
}
