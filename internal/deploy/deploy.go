// Package deploy turns a spec into a running service on a Linux server:
// cloud resources (server, firewall, static IP, DNS), secrets in a secret
// manager, and on the server a systemd unit behind a Caddy reverse proxy.
package deploy

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
	"github.com/pid1io/plan/secrets"
)

// Provider provisions infrastructure.
type Provider interface {
	Name() string
	// Preflight makes sure the provider's CLI is installed and signed in,
	// offering to fix it interactively.
	Preflight() error
	// Steps returns the infrastructure steps. They must set d.Host (and may
	// set d.Arch) once the server exists.
	Steps(d *Deployment) []engine.Step
}

// Deployment is the shared state of one run.
type Deployment struct {
	Cfg   *config.Config
	Store secrets.Store
	Host  string // public IP or hostname of the server, once known
	URL   string // with hosting: managed, the service's public address
	Arch  string // server CPU architecture (amd64/arm64)

	prov      Provider
	gcp       *GCP // the Google Cloud steps DNS and secrets wait on, when Google Cloud is used
	reachable bool
	replace   map[string]string // secrets the user chose to overwrite, with their new values
}

// Options control a run.
type Options struct {
	PlanOnly bool // show the plan and stop
	Yes      bool // don't ask before applying
}

// NewProvider returns the provider named in the spec.
func NewProvider(c *config.Config) Provider {
	switch c.Provider {
	case "aws":
		return &AWS{c: c}
	case "gcp":
		return &GCP{c: c}
	case "azure":
		return &Azure{c: c}
	case "digitalocean":
		return &DigitalOcean{c: c}
	case "hetzner":
		return &Hetzner{c: c}
	default:
		return &SSH{c: c}
	}
}

// Run checks the destination, shows the plan and applies it.
func Run(c *config.Config, o Options) error {
	d := &Deployment{Cfg: c, Arch: c.Server.Arch}
	d.prov = NewProvider(c)
	d.Store = d.newStore()

	ui.Header("Deploying %s to %s (%s)", c.App.Name, d.prov.Name(), c.Environment)
	if err := d.prov.Preflight(); err != nil {
		return err
	}
	for _, cl := range supportClouds(c) {
		ui.Info("%s is also used, for %s", map[string]string{"aws": "AWS", "gcp": "Google Cloud", "azure": "Microsoft Azure"}[cl], roles(c, cl))
		if err := NewProvider(&config.Config{Provider: cl, App: c.App, Server: c.Server, AWS: c.AWS, GCP: c.GCP, Azure: c.Azure}).Preflight(); err != nil {
			return fmt.Errorf("%s (for %s): %w", cl, roles(c, cl), err)
		}
	}
	if copiedSecrets(c) {
		where := "the server"
		if c.Managed() {
			where = config.ManagedName(c.Provider)
		}
		ui.Info("The secrets are kept in %s. %s can't read it itself, so this deploy copies", secretManagerName(c.Secrets.Store), strings.ToUpper(where[:1])+where[1:])
		ui.Info("their current values to %s. Values changed later reach it at the next deploy.", where)
	}
	if !c.Managed() {
		if !run.Has("ssh") || !run.Has("ssh-keygen") {
			return fmt.Errorf("the OpenSSH client is needed to reach the server. %s", sshHint())
		}
		if err := ensureSSHKey(c.Server.SSHKey); err != nil {
			return err
		}
	}

	steps := d.prov.Steps(d)
	if b := budgetStep(c); b != nil {
		// Before anything that costs money; on Google Cloud after the APIs
		// step, which turns on the Budget API.
		at := 0
		if c.Provider == "gcp" {
			at = 1
		}
		steps = append(steps[:at], append([]engine.Step{*b}, steps[at:]...)...)
	}
	if err := d.reviewSecrets(o); err != nil {
		return err
	}
	steps = append(steps, d.supportSteps()...)
	steps = append(steps, d.dnsSteps()...)
	steps = append(steps, d.secretSteps()...)
	steps = append(steps, d.accessSteps()...)
	if m, ok := d.prov.(managedHost); ok && c.Managed() {
		// The build and release come last: the service needs its secrets
		// stored, and readable by its identity, before it starts.
		steps = append(steps, m.ReleaseSteps(d)...)
	} else {
		remote := d.remoteSteps()
		if RuntimeSecrets(c) {
			remote = insertAfter(remote, "environment file ", d.loaderStep())
		}
		steps = append(steps, remote...)
	}

	res, err := engine.Plan(steps)
	if err != nil {
		return activationHint(err)
	}
	create, update, keep := engine.Summary(res)
	fmt.Printf("\n   %d to create, %d to update, %d already in place\n", create, update, keep)
	paid := engine.PaidSteps(res)
	question := "Apply this plan? Nothing has been created yet."
	if len(paid) > 0 {
		ui.Warn("These can cost money once you say yes:")
		for _, r := range paid {
			ui.Info("  - %s (%s)", r.Step.Name, strings.TrimPrefix(r.Step.Cost, ui.CostsPrefix))
		}
		question = fmt.Sprintf("Apply this plan? Nothing has been created yet; %d of its steps can cost money (listed above).", len(paid))
	} else if create > 0 {
		ui.OK("Nothing in this plan costs money.")
	}
	if o.PlanOnly {
		return nil
	}
	if !o.Yes {
		if !ui.Interactive {
			return fmt.Errorf("not applying without confirmation: rerun with --yes, or interactively")
		}
		if !ui.Confirm(question, true) {
			return fmt.Errorf("cancelled")
		}
	}
	if err := engine.Apply(steps); err != nil {
		return activationHint(err)
	}
	if m, ok := d.prov.(managedHost); ok && c.Managed() {
		m.Summary(d)
		return nil
	}
	d.summary()
	return nil
}

// managedHost is a provider that can also run the app's container on its
// own container service (hosting: managed).
type managedHost interface {
	// ReleaseSteps build the image and roll out the new version.
	ReleaseSteps(d *Deployment) []engine.Step
	Summary(d *Deployment)
}

// newStore is where the secrets are kept: the hosting cloud's secret
// manager, or the server itself.
func (d *Deployment) newStore() secrets.Store {
	if d.Cfg.Secrets.Store == "server" {
		if o, ok := d.prov.(*DigitalOcean); ok && d.Cfg.Managed() {
			return &appStore{o: o}
		}
		return &serverStore{d: d}
	}
	return secrets.NewStore(d.Cfg)
}

// keepsOld says what happens to a replaced value.
func (d *Deployment) keepsOld() string {
	if d.Cfg.Secrets.Store == "server" {
		return "the old value isn't kept anywhere"
	}
	return "the store keeps the old one as a previous version"
}

// secretSteps ensure every declared secret has a value in the store,
// prompting (or generating) only for the ones that don't.
func (d *Deployment) secretSteps() []engine.Step {
	var steps []engine.Step
	if len(d.Cfg.Secrets.Items) > 0 && d.Cfg.Secrets.Store == "azure" {
		steps = append(steps, azureVaultStep(d.Cfg))
	}
	for _, item := range d.Cfg.Secrets.Items {
		steps = append(steps, d.secretStep(item))
	}
	if d.Cfg.Secrets.Store == "gcp" && d.gcp != nil {
		for i := range steps {
			steps[i] = d.gcp.afterAPIs(steps[i])
		}
	}
	return steps
}

// secretCost is what keeping one secret in the store can cost.
func secretCost(store string) string {
	switch store {
	case "aws":
		return ui.Costs("about $0.40 a month per secret in AWS Secrets Manager")
	case "gcp":
		return ui.Costs("Secret Manager's first 6 secret versions are free, then about $0.06 a month each")
	case "azure":
		return ui.Costs("a few cents: Key Vault bills about $0.03 per 10,000 secret reads")
	}
	return ui.Free
}

// secretStep makes sure one secret has a value in the store.
func (d *Deployment) secretStep(item config.Secret) engine.Step {
	return engine.Step{
		Name: "secret " + item.Name,
		Cost: secretCost(d.Cfg.Secrets.Store),
		Check: func() (engine.Status, string, error) {
			if d.Cfg.Secrets.Store == "azure" && !vaultExists(d.Cfg) {
				return engine.Missing, "in " + d.Store.Describe(), nil
			}
			if _, ok := d.replace[item.Name]; ok {
				return engine.Always, "overwrite the stored value (" + d.keepsOld() + ")", nil
			}
			ok, err := d.Store.Exists(item.Name)
			if err != nil {
				return 0, "", err
			}
			if ok {
				return engine.Exists, "in " + d.Store.Describe(), nil
			}
			return engine.Missing, "you'll be asked to enter or generate it", nil
		},
		Apply: func() error {
			if v, ok := d.replace[item.Name]; ok {
				delete(d.replace, item.Name)
				return d.Store.Put(item.Name, v)
			}
			v, err := secrets.Obtain(item)
			if err != nil {
				return err
			}
			return d.Store.Put(item.Name, v)
		},
	}
}

// reviewSecrets runs before the plan on interactive runs. Secrets that
// already have a value in the store are kept unless the user chooses to
// replace one, and replacing says plainly that the stored value will be
// overwritten. Unattended (--yes) and plan-only runs never replace.
func (d *Deployment) reviewSecrets(o Options) error {
	c := d.Cfg
	if len(c.Secrets.Items) == 0 || o.Yes || o.PlanOnly || !ui.Interactive {
		return nil
	}
	if c.Secrets.Store == "azure" && !vaultExists(c) {
		return nil // no vault yet, so nothing is stored
	}
	var stored []config.Secret
	for _, item := range c.Secrets.Items {
		ok, err := d.Store.Exists(item.Name)
		if err != nil {
			return fmt.Errorf("checking secret %s: %w", item.Name, err)
		}
		if ok {
			stored = append(stored, item)
		}
	}
	if len(stored) == 0 {
		return nil
	}
	names := make([]string, len(stored))
	for i, s := range stored {
		names[i] = s.Name
	}
	ui.Header("Secrets already stored")
	ui.Info("These already have values in %s:", d.Store.Describe())
	ui.Info("  %s", strings.Join(names, ", "))
	ui.Info("They're kept and reused as they are unless you choose to replace them.")
	if ui.Confirm("Keep all of the stored values?", true) {
		return nil
	}
	d.replace = map[string]string{}
	for _, item := range stored {
		if ui.Choose(item.Name+" already has a stored value. What should happen to it?", []string{
			"Keep the stored value",
			"Replace it with a new value (overwrites the stored one)",
		}, 0) == 0 {
			continue
		}
		ui.Warn("Replacing %s overwrites its current value in %s.", item.Name, d.Store.Describe())
		ui.Warn("Anything still using the old value (other servers, local runs, people who copied it) stops working with it.")
		if c.Secrets.Store == "server" {
			ui.Warn("The old value isn't kept anywhere, so it can't be recovered afterwards.")
		} else {
			ui.Info("The store keeps the old value as a previous version, so it can be recovered there if needed.")
		}
		if !ui.Confirm("Overwrite the stored value of "+item.Name+"?", false) {
			ui.Info("keeping %s", item.Name)
			continue
		}
		v, err := secrets.Obtain(item)
		if err != nil {
			return err
		}
		d.replace[item.Name] = v
		ui.OK("%s will be overwritten when the plan is applied", item.Name)
	}
	return nil
}

func (d *Deployment) summary() {
	c := d.Cfg
	ui.Header("Deployed")
	if c.Domain != nil {
		ui.Info("URL:    %s", ui.Bold("https://"+c.Domain.Name+"/"))
		if c.DNSProvider() == "" {
			ui.Warn("create a DNS A record: %s -> %s (HTTPS starts working once it resolves)", c.Domain.Name, d.Host)
		}
	}
	ui.Info("Server: %s", ui.Bold("http://"+d.Host+"/"))
	ui.Info("SSH:    ssh -i %s %s", c.Server.SSHKey, d.sshTarget())
	ui.Info("Logs:   ssh %s sudo journalctl -u %s -f", d.sshTarget(), c.App.Name)
	ui.Info("The service is enabled in systemd: it restarts on crash and starts on boot.")
	ui.Info("Redeploy any time with the same command; only missing pieces are created.")
}

func (d *Deployment) sshTarget() string {
	return d.Cfg.Server.User + "@" + d.Host
}

// ensureSSHKey offers to create the deploy key if it doesn't exist.
func ensureSSHKey(path string) error {
	_, errPriv := os.Stat(path)
	_, errPub := os.Stat(path + ".pub")
	if errPriv == nil && errPub == nil {
		return nil
	}
	ui.Warn("SSH key %s (and .pub) not found; it is used to reach the server", path)
	ui.Creating("an SSH key at "+path+" on this computer", ui.Free)
	if !ui.Confirm("Create the key now?", true) {
		return fmt.Errorf("an SSH key is required: set server.ssh_key")
	}
	if !run.Has("ssh-keygen") {
		return fmt.Errorf("ssh-keygen not found; install OpenSSH")
	}
	if err := os.MkdirAll(strings.TrimSuffix(path, "/"+lastElem(path)), 0o700); err != nil {
		return err
	}
	return run.Interactive("ssh-keygen", "-t", "ed25519", "-f", path, "-C", "deployablerepo")
}

func lastElem(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func readPub(c *config.Config) (string, error) {
	b, err := os.ReadFile(c.Server.SSHKey + ".pub")
	return strings.TrimSpace(string(b)), err
}

func sshHint() string {
	switch runtime.GOOS {
	case "windows":
		return "On Windows 10/11 it is built in but may be turned off: Settings > System > Optional features > OpenSSH Client, or in an admin PowerShell: Add-WindowsCapability -Online -Name OpenSSH.Client~~~~0.0.1.0"
	case "darwin":
		return "It ships with macOS; check that /usr/bin/ssh exists."
	}
	return "Install your distribution's openssh-client package (e.g. sudo apt install openssh-client)."
}
