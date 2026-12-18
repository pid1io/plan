// Package config defines the deployment spec: the plan file pid1 Plan
// applies, made by the web app (with internal/plan). It never holds secret values: only
// the names of secrets, which live in a secret manager.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// PlanFile is where a plan from the web app is kept in the project.
// DefaultDevFile and DefaultProdFile are where earlier versions wrote specs;
// they're still applied.
const (
	PlanFile        = "deployablerepo.yaml"
	DefaultDevFile  = "deployablerepo.dev.yaml"
	DefaultProdFile = "deployablerepo.prod.yaml"
)

type Config struct {
	Environment string `yaml:"environment"` // dev or prod; informational, used in resource tags
	App         App    `yaml:"app"`
	Provider    string `yaml:"provider"` // aws, gcp, azure, digitalocean, hetzner or ssh
	// Hosting is server (a Linux server with the app behind Caddy, the
	// default) or managed: the app's container image runs on the provider's
	// container service, Cloud Run (gcp) or App Platform (digitalocean).
	Hosting      string        `yaml:"hosting,omitempty"`
	AWS          *AWS          `yaml:"aws,omitempty"`
	GCP          *GCP          `yaml:"gcp,omitempty"`
	Azure        *Azure        `yaml:"azure,omitempty"`
	DigitalOcean *DigitalOcean `yaml:"digitalocean,omitempty"`
	Hetzner      *Hetzner      `yaml:"hetzner,omitempty"`
	SSH          *SSHHost      `yaml:"ssh,omitempty"`
	Server       Server        `yaml:"server"`
	Domain       *Domain       `yaml:"domain,omitempty"`
	Secrets      Secrets       `yaml:"secrets"`
	Budget       *Budget       `yaml:"budget,omitempty"`

	// Dir is the directory the YAML file was loaded from; app.path is relative to it.
	Dir string `yaml:"-"`
}

type App struct {
	Name       string            `yaml:"name"`
	Path       string            `yaml:"path,omitempty"`       // project directory, default "."
	Runtime    string            `yaml:"runtime"`              // go, command or docker
	Dockerfile string            `yaml:"dockerfile,omitempty"` // docker: relative to path, default Dockerfile
	Main       string            `yaml:"main,omitempty"`       // go: package to build
	Build      string            `yaml:"build,omitempty"`      // command: run on the server after upload
	Start      string            `yaml:"start,omitempty"`      // command: how to start the app
	Packages   []string          `yaml:"packages,omitempty"`   // apt packages the app needs on the server
	Port       int               `yaml:"port"`
	HealthPath string            `yaml:"health_path,omitempty"`
	Env        map[string]string `yaml:"env,omitempty"`
}

type AWS struct {
	Region  string `yaml:"region"`
	Profile string `yaml:"profile,omitempty"`
}

type GCP struct {
	Project string `yaml:"project"`
	// CreateProject: when the project doesn't exist yet, pid1 Plan
	// creates it (and links a billing account) before showing the plan.
	CreateProject bool   `yaml:"create_project,omitempty"`
	Region        string `yaml:"region"`
	Zone          string `yaml:"zone"`
}

type Azure struct {
	Subscription  string `yaml:"subscription,omitempty"`
	Location      string `yaml:"location"`
	ResourceGroup string `yaml:"resource_group"`
	KeyVault      string `yaml:"key_vault,omitempty"`
}

// DigitalOcean hosts the server on a Droplet. The API token is never in the
// spec: it comes from $DIGITALOCEAN_TOKEN or is asked for on each run.
type DigitalOcean struct {
	Region string `yaml:"region"` // e.g. nyc3, sfo3, ams3, fra1, lon1, sgp1
}

// Hetzner hosts the server on Hetzner Cloud. The API token (one per Hetzner
// project) comes from $HCLOUD_TOKEN or is asked for on each run.
type Hetzner struct {
	Location string `yaml:"location"` // e.g. fsn1, nbg1, hel1, ash, hil, sin
}

type SSHHost struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port,omitempty"`
}

type Server struct {
	Name         string `yaml:"name"`
	Size         string `yaml:"size,omitempty"` // small, medium, large
	InstanceType string `yaml:"instance_type,omitempty"`
	Arch         string `yaml:"arch,omitempty"` // amd64 or arm64
	User         string `yaml:"user,omitempty"`
	SSHKey       string `yaml:"ssh_key,omitempty"` // private key path; the .pub next to it is installed on the server
	DiskGB       int    `yaml:"disk_gb,omitempty"`
}

type Domain struct {
	Name string `yaml:"name"` // app.example.com
	// DNS is where the domain's DNS is hosted: aws (Route 53), gcp (Cloud
	// DNS), azure (Azure DNS), or manual (you create the A record yourself).
	// It doesn't have to be the hosting provider. Default: the hosting
	// provider's when zone is set, otherwise manual.
	DNS   string `yaml:"dns,omitempty"`
	Zone  string `yaml:"zone,omitempty"`  // example.com; the zone the A record is created in
	Email string `yaml:"email,omitempty"` // contact for Let's Encrypt
}

// StoreFor is where a hosting provider's secrets are kept: its own cloud's
// secret manager, or on the server itself when it has no cloud identity.
func StoreFor(provider string) string {
	if IsCloud(provider) {
		return provider
	}
	return "server"
}

// Clouds are the providers that offer DNS and secret managers.
var Clouds = []string{"aws", "gcp", "azure"}

// IsCloud reports whether p is aws, gcp or azure.
func IsCloud(p string) bool { return p == "aws" || p == "gcp" || p == "azure" }

// IsVPS reports whether p creates its server but offers no secret manager
// the server could read with its own identity (digitalocean, hetzner).
func IsVPS(p string) bool { return p == "digitalocean" || p == "hetzner" }

// Managed reports whether the app runs on the provider's container service
// (Cloud Run, App Platform) rather than on a server.
func (c *Config) Managed() bool { return c.Hosting == "managed" }

// ManagedName is the container service a provider offers, or "".
func ManagedName(provider string) string {
	return map[string]string{"gcp": "Cloud Run", "digitalocean": "App Platform"}[provider]
}

// Providers are the hosting providers, in the order the wizard offers them.
var Providers = []string{"aws", "gcp", "azure", "digitalocean", "hetzner", "ssh"}

// DNSProvider is the cloud that manages the domain's A record, or "" when
// there is no domain or its DNS is managed by hand.
// Clone returns a deep copy of c.
func (c *Config) Clone() *Config {
	b, err := json.Marshal(c)
	if err != nil {
		panic(err) // plain data: can't happen
	}
	var out Config
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return &out
}

func (c *Config) DNSProvider() string {
	if c.Domain == nil || !IsCloud(c.Domain.DNS) {
		return ""
	}
	return c.Domain.DNS
}

// SecretsProvider is the cloud whose secret manager keeps the values, or ""
// when there are no secrets or they're asked for on every deploy.
func (c *Config) SecretsProvider() string {
	if len(c.Secrets.Items) == 0 || !IsCloud(c.Secrets.Store) {
		return ""
	}
	return c.Secrets.Store
}

// Uses reports whether any part of the deployment (hosting, DNS, secrets)
// is in the given cloud.
func (c *Config) Uses(cloud string) bool {
	return c.Provider == cloud || c.DNSProvider() == cloud || c.SecretsProvider() == cloud
}

// Budget is a monthly spending alert set up in the cloud's billing service.
// Clouds don't offer a simple hard cap: this emails you as spending
// approaches and passes the amount (and when it's forecast to).
type Budget struct {
	MonthlyAmount int    `yaml:"monthly_amount"`  // in the billing account's currency (USD on AWS)
	Email         string `yaml:"email,omitempty"` // who is alerted (AWS, Azure); Google alerts billing admins
}

type Secrets struct {
	// Store is where values live. A cloud server uses its own cloud's
	// secret manager (aws, gcp, azure) and reads the values itself with its
	// own identity, whenever it starts or is replaced. A server with no cloud
	// identity (ssh, digitalocean, hetzner) can't read a secret manager: either its secrets live
	// only on the server (server, in its root-only environment file), or
	// they're kept in any of the three secret managers and copied to the
	// server on each deploy. "prompt" is the old name for server. Default:
	// the hosting cloud's, or server.
	Store string   `yaml:"store,omitempty"`
	Items []Secret `yaml:"items,omitempty"`
}

type Secret struct {
	Name        string `yaml:"name"`                  // environment variable name
	Generate    string `yaml:"generate,omitempty"`    // suggested generator, see secrets.Kinds
	Description string `yaml:"description,omitempty"` // shown when asking for the value
}

var (
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}$`)
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Load reads, defaults and validates a spec.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b, path)
}

// Parse reads, defaults and validates a spec read from path (which names
// it in errors, and whose directory is the project's).
func Parse(b []byte, path string) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	abs, _ := filepath.Abs(path)
	c.Dir = filepath.Dir(abs)
	c.Defaults()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// Save writes the spec with a header comment.
func (c *Config) Save(path string) error {
	cp := *c
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(cp.Server.SSHKey, h+string(filepath.Separator)) {
		cp.Server.SSHKey = "~/" + filepath.ToSlash(strings.TrimPrefix(cp.Server.SSHKey, h+string(filepath.Separator)))
	}
	b, err := yaml.Marshal(&cp)
	if err != nil {
		return err
	}
	head := "# pid1 Plan deployment spec. Safe to commit: it holds secret NAMES only;\n" +
		"# values live in the secret manager named under secrets.store.\n" +
		"# Apply with:  pid1plan apply " + filepath.Base(path) + "\n"
	return os.WriteFile(path, append([]byte(head), b...), 0o644)
}

// AppDir is the absolute project directory.
func (c *Config) AppDir() string {
	p := c.App.Path
	if p == "" {
		p = "."
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.Dir, p)
}

// Defaults fills in everything optional.
func (c *Config) Defaults() {
	if c.Environment == "" {
		c.Environment = "prod"
	}
	if c.App.Runtime == "" {
		c.App.Runtime = "go"
	}
	if c.App.Runtime == "go" && c.App.Main == "" {
		c.App.Main = "."
	}
	if c.App.Runtime == "docker" && c.App.Dockerfile == "" {
		c.App.Dockerfile = "Dockerfile"
	}
	if c.Hosting == "" {
		c.Hosting = "server"
	}
	if c.App.Port == 0 {
		c.App.Port = 8080
	}
	if c.Server.Name == "" && c.App.Name != "" {
		c.Server.Name = c.App.Name + "-" + c.Environment
	}
	if c.Server.Size == "" {
		c.Server.Size = "small"
	}
	if c.Server.Arch == "" {
		c.Server.Arch = "amd64"
	}
	if c.Server.SSHKey == "" {
		c.Server.SSHKey = "~/.ssh/id_ed25519"
	}
	c.Server.SSHKey = ExpandHome(c.Server.SSHKey)
	if c.Server.DiskGB == 0 {
		c.Server.DiskGB = 20
	}
	if c.Server.User == "" {
		switch c.Provider {
		case "aws":
			c.Server.User = "ubuntu"
		case "gcp", "azure", "digitalocean", "hetzner":
			c.Server.User = "deploy"
		}
	}
	if c.Secrets.Store == "prompt" {
		c.Secrets.Store = "server"
	}
	if c.Secrets.Store == "" {
		c.Secrets.Store = StoreFor(c.Provider)
	}
	if c.Domain != nil && c.Domain.Name == "" {
		c.Domain = nil
	}
	if c.Domain != nil && c.Domain.DNS == "" {
		c.Domain.DNS = "manual"
		if c.Domain.Zone != "" && IsCloud(c.Provider) {
			c.Domain.DNS = c.Provider
		}
	}
	// Each cloud's settings are filled in when anything uses it: the server,
	// the DNS record or the secrets can each be in a different one.
	if c.Uses("aws") {
		if c.AWS == nil {
			c.AWS = &AWS{}
		}
		if c.AWS.Region == "" {
			c.AWS.Region = "us-east-1"
		}
	}
	if c.Provider == "gcp" {
		if c.GCP == nil {
			c.GCP = &GCP{}
		}
		if c.GCP.Region == "" {
			c.GCP.Region = "us-central1"
		}
		if c.GCP.Zone == "" {
			c.GCP.Zone = c.GCP.Region + "-a"
		}
	}
	if c.Provider == "azure" || c.Secrets.Store == "azure" {
		if c.Azure == nil {
			c.Azure = &Azure{}
		}
		if c.Azure.Location == "" {
			c.Azure.Location = "eastus"
		}
		if c.Azure.ResourceGroup == "" {
			c.Azure.ResourceGroup = c.Server.Name + "-rg"
		}
		if c.Azure.KeyVault == "" && c.App.Name != "" {
			sum := sha256.Sum256([]byte(c.Azure.Subscription + "/" + c.Azure.ResourceGroup + "/" + c.App.Name))
			base := strings.ReplaceAll(c.App.Name, "--", "-")
			if len(base) > 14 {
				base = strings.TrimRight(base[:14], "-")
			}
			c.Azure.KeyVault = "kv-" + base + "-" + hex.EncodeToString(sum[:])[:5]
		}
	}
	if c.DNSProvider() == "azure" && c.Azure == nil {
		c.Azure = &Azure{}
	}
	if c.Provider == "digitalocean" {
		if c.DigitalOcean == nil {
			c.DigitalOcean = &DigitalOcean{}
		}
		if c.DigitalOcean.Region == "" {
			c.DigitalOcean.Region = "nyc3"
		}
	}
	if c.Provider == "hetzner" {
		if c.Hetzner == nil {
			c.Hetzner = &Hetzner{}
		}
		if c.Hetzner.Location == "" {
			c.Hetzner.Location = "fsn1"
		}
	}
	if c.Provider == "ssh" {
		if c.SSH == nil {
			c.SSH = &SSHHost{}
		}
		if c.SSH.Port == 0 {
			c.SSH.Port = 22
		}
	}
}

// Validate reports the first problem with the spec.
func (c *Config) Validate() error {
	if !nameRe.MatchString(c.App.Name) {
		return fmt.Errorf("app.name %q must be lowercase letters, digits and dashes, starting with a letter (max 30)", c.App.Name)
	}
	if !nameRe.MatchString(c.Server.Name) {
		return fmt.Errorf("server.name %q must be lowercase letters, digits and dashes, starting with a letter (max 30)", c.Server.Name)
	}
	switch c.App.Runtime {
	case "go":
	case "command":
		if c.App.Start == "" {
			return fmt.Errorf("app.start is required when app.runtime is command")
		}
	case "docker":
		df := filepath.ToSlash(filepath.Clean(c.App.Dockerfile))
		if filepath.IsAbs(c.App.Dockerfile) || df == ".." || strings.HasPrefix(df, "../") {
			return fmt.Errorf("app.dockerfile %q must be a path inside the project", c.App.Dockerfile)
		}
	default:
		return fmt.Errorf("app.runtime must be go, command or docker, not %q", c.App.Runtime)
	}
	switch c.Hosting {
	case "server":
	case "managed":
		if ManagedName(c.Provider) == "" {
			return fmt.Errorf("hosting: managed runs the container on Cloud Run (provider gcp) or App Platform (provider digitalocean), not on provider %s", c.Provider)
		}
		if c.App.Runtime != "docker" {
			return fmt.Errorf("hosting: managed needs app.runtime docker: %s runs the container image built from the project's Dockerfile", ManagedName(c.Provider))
		}
		if c.Domain != nil && c.Provider == "gcp" {
			return fmt.Errorf("domain: custom domains on Cloud Run aren't set up by pid1 Plan yet; leave domain out and use the service's run.app address")
		}
		if c.Domain != nil && c.Domain.DNS != "manual" {
			return fmt.Errorf("domain.dns must be manual with App Platform: you create a CNAME record pointing at the app's ondigitalocean.app address, which is shown after the deploy")
		}
	default:
		return fmt.Errorf("hosting must be server or managed, not %q", c.Hosting)
	}
	if c.App.Port < 1 || c.App.Port > 65535 {
		return fmt.Errorf("app.port %d is out of range", c.App.Port)
	}
	if (c.App.Port == 80 || c.App.Port == 443) && !c.Managed() {
		return fmt.Errorf("app.port cannot be 80 or 443: the server's reverse proxy (Caddy) listens there and forwards to the app")
	}
	for k := range c.App.Env {
		if !envKeyRe.MatchString(k) {
			return fmt.Errorf("app.env key %q is not a valid environment variable name", k)
		}
	}
	switch c.Provider {
	case "aws", "gcp", "azure", "hetzner":
	case "digitalocean":
		if c.Server.Arch != "amd64" {
			return fmt.Errorf("server.arch must be amd64 on DigitalOcean: it has no ARM Droplets")
		}
	case "ssh":
		if c.SSH.Host == "" {
			return fmt.Errorf("ssh.host is required when provider is ssh")
		}
		if c.Server.User == "" {
			return fmt.Errorf("server.user is required when provider is ssh")
		}
	default:
		return fmt.Errorf("provider must be aws, gcp, azure, digitalocean, hetzner or ssh, not %q", c.Provider)
	}
	if b := c.Budget; b != nil {
		if !IsCloud(c.Provider) {
			return fmt.Errorf("budget: needs a cloud provider (aws, gcp or azure); remove it for provider %s", c.Provider)
		}
		if b.MonthlyAmount < 1 {
			return fmt.Errorf("budget.monthly_amount must be a whole amount of at least 1")
		}
		if (c.Provider == "aws" || c.Provider == "azure") && !strings.Contains(b.Email, "@") {
			return fmt.Errorf("budget.email is required on %s: it's where the alerts are sent", c.Provider)
		}
	}
	if c.Provider == "gcp" && c.GCP.Project == "" {
		return fmt.Errorf("gcp.project is required")
	}
	switch c.Server.Arch {
	case "amd64", "arm64":
	default:
		return fmt.Errorf("server.arch must be amd64 or arm64")
	}
	switch c.Server.Size {
	case "small", "medium", "large":
	default:
		return fmt.Errorf("server.size must be small, medium or large (or set server.instance_type)")
	}
	switch want := StoreFor(c.Provider); {
	case c.Secrets.Store == want:
	case !IsCloud(c.Provider) && IsCloud(c.Secrets.Store):
		// Kept in a secret manager, copied to the server at each deploy.
	case IsCloud(c.Provider):
		return fmt.Errorf("secrets.store must be %s, the same cloud as the server: the server reads its secrets from its own cloud's secret manager with its own identity, so they're there whenever it starts or is replaced (leave secrets.store out to use it)", want)
	default:
		return fmt.Errorf("secrets.store must be server, aws, gcp or azure for provider %s, not %q", c.Provider, c.Secrets.Store)
	}
	if c.Secrets.Store == "gcp" && (c.GCP == nil || c.GCP.Project == "") {
		return fmt.Errorf("secrets.store gcp needs a gcp.project")
	}
	if c.Secrets.Store == "azure" && (c.Azure == nil || c.Azure.KeyVault == "" || c.Azure.ResourceGroup == "") {
		return fmt.Errorf("secrets.store azure needs azure.key_vault and azure.resource_group")
	}
	seen := map[string]bool{}
	for _, s := range c.Secrets.Items {
		if !envKeyRe.MatchString(s.Name) {
			return fmt.Errorf("secret name %q is not a valid environment variable name", s.Name)
		}
		if seen[s.Name] {
			return fmt.Errorf("secret %q listed twice", s.Name)
		}
		if _, clash := c.App.Env[s.Name]; clash {
			return fmt.Errorf("%q is both a secret and a plain app.env value", s.Name)
		}
		seen[s.Name] = true
	}
	if d := c.Domain; d != nil {
		switch d.DNS {
		case "manual":
		case "aws", "gcp", "azure":
			if d.Zone == "" {
				return fmt.Errorf("domain.zone is required when domain.dns is %s: it's the hosted zone the record goes in (e.g. example.com)", d.DNS)
			}
		default:
			return fmt.Errorf("domain.dns must be aws (Route 53), gcp (Cloud DNS), azure (Azure DNS) or manual, not %q", d.DNS)
		}
		if d.Zone != "" && d.Name != strings.TrimSuffix(d.Zone, ".") && !strings.HasSuffix(d.Name, "."+strings.TrimSuffix(d.Zone, ".")) {
			return fmt.Errorf("domain.name %q is not inside domain.zone %q", d.Name, d.Zone)
		}
		if d.DNS == "gcp" && (c.GCP == nil || c.GCP.Project == "") {
			return fmt.Errorf("domain.dns gcp needs gcp.project: the Google Cloud project that has the Cloud DNS zone")
		}
	}
	return nil
}

// InstanceType resolves server.size to a provider machine type. On
// DigitalOcean and Hetzner it's "" unless set: their sizes change, so the
// cheapest one that fits is looked up when deploying.
func (c *Config) InstanceType() string {
	if c.Server.InstanceType != "" || IsVPS(c.Provider) {
		return c.Server.InstanceType
	}
	sizes := map[string]map[string][3]string{
		"aws":   {"amd64": {"t3.small", "t3.medium", "t3.large"}, "arm64": {"t4g.small", "t4g.medium", "t4g.large"}},
		"gcp":   {"amd64": {"e2-small", "e2-medium", "e2-standard-2"}, "arm64": {"t2a-standard-1", "t2a-standard-2", "t2a-standard-4"}},
		"azure": {"amd64": {"Standard_B1s", "Standard_B2s", "Standard_B2ms"}, "arm64": {"Standard_B2pts_v2", "Standard_B2ps_v2", "Standard_B4ps_v2"}},
	}
	idx := map[string]int{"small": 0, "medium": 1, "large": 2}[c.Server.Size]
	return sizes[c.Provider][c.Server.Arch][idx]
}

// ExpandHome expands a leading ~/.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[1:])
		}
	}
	return p
}
