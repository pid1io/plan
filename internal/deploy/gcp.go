package deploy

import (
	"fmt"
	"strings"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// GCP provisions a Compute Engine VM (Ubuntu 24.04) with a firewall rule,
// reserved static IP and optional Cloud DNS record.
type GCP struct {
	c *config.Config

	zoneName string
	apisOff  bool // some APIs are disabled, so describing resources would fail
}

func (g *GCP) Name() string {
	if g.c.Managed() {
		return "Cloud Run (" + g.c.GCP.Project + ", " + g.c.GCP.Region + ")"
	}
	return "Google Cloud (" + g.c.GCP.Project + ", " + g.c.GCP.Zone + ")"
}

// GCPCLI describes gcloud.
func GCPCLI() CLI {
	return CLI{
		Bin:   "gcloud",
		Label: "Google Cloud",
		Docs:  "https://cloud.google.com/sdk/docs/install",
		Install: map[string]string{
			"linux":   "curl -fsSL https://sdk.cloud.google.com | bash -s -- --disable-prompts && echo 'Open a new terminal so gcloud is on PATH'",
			"darwin":  "brew install --cask google-cloud-sdk",
			"windows": "winget install -e --id Google.CloudSDK",
		},
		Identity: func() (string, error) {
			return run.Out("gcloud", "auth", "list", "--filter=status:ACTIVE", "--format=value(account)")
		},
		// Refreshing the token fails when the sign-in has expired or Google
		// wants the user to sign in again. The token itself is discarded.
		Verify: func() error {
			_, err := run.Out("gcloud", "auth", "print-access-token", "--quiet")
			return err
		},
		Logins: []Login{
			{Label: "Sign in with your Google account in the browser", Args: []string{"auth", "login"}},
			{Label: "Sign in on another device (no browser here)", Args: []string{"auth", "login", "--no-launch-browser"}},
		},
	}
}

func (g *GCP) Preflight() error {
	if err := GCPCLI().Ensure(); err != nil {
		return err
	}
	if _, err := run.Out("gcloud", "projects", "describe", g.c.GCP.Project, "--format=value(projectId)"); err != nil {
		return fmt.Errorf("project %s not accessible (create it with `gcloud projects create %s`): %w", g.c.GCP.Project, g.c.GCP.Project, err)
	}
	out, err := run.Out("gcloud", "billing", "projects", "describe", g.c.GCP.Project, "--format=value(billingEnabled)")
	if err == nil && strings.EqualFold(out, "false") {
		return fmt.Errorf("billing is not enabled on project %s: link a billing account with `gcloud billing projects link %s --billing-account=ACCOUNT_ID` (see `gcloud billing accounts list`)", g.c.GCP.Project, g.c.GCP.Project)
	}
	return nil
}

func (g *GCP) gcloud(args ...string) (string, error) {
	return run.Out("gcloud", append(args, "--project", g.c.GCP.Project, "--quiet")...)
}

func (g *GCP) apis() []string {
	var apis []string
	switch {
	case g.c.Provider == "gcp" && g.c.Managed():
		apis = append(apis, "run.googleapis.com", "cloudbuild.googleapis.com", "artifactregistry.googleapis.com", "iam.googleapis.com")
	case g.c.Provider == "gcp":
		apis = append(apis, "compute.googleapis.com")
	}
	if g.c.SecretsProvider() == "gcp" {
		apis = append(apis, "secretmanager.googleapis.com")
	}
	if g.c.DNSProvider() == "gcp" {
		apis = append(apis, "dns.googleapis.com")
	}
	if g.c.Budget != nil && g.c.Provider == "gcp" {
		apis = append(apis, "billingbudgets.googleapis.com")
	}
	if RuntimeSecrets(g.c) && !g.c.Managed() {
		apis = append(apis, "iam.googleapis.com")
	}
	return apis
}

// apisStep turns on the Google Cloud APIs the deployment uses.
func (g *GCP) apisStep() engine.Step {
	return engine.Step{
		Name: "Google Cloud APIs (" + strings.Join(g.apis(), ", ") + ")",
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			out, err := g.gcloud("services", "list", "--enabled", "--format=value(config.name)")
			if err != nil {
				return 0, "", err
			}
			var missing []string
			for _, api := range g.apis() {
				if !strings.Contains(out, api) {
					missing = append(missing, api)
				}
			}
			g.apisOff = len(missing) > 0
			if !g.apisOff {
				return engine.Exists, "enabled", nil
			}
			return engine.Missing, "enable " + strings.Join(missing, ", "), nil
		},
		Apply: func() error {
			_, err := g.gcloud(append([]string{"services", "enable"}, g.apis()...)...)
			if err == nil {
				g.apisOff = false
			}
			return err
		},
	}
}

func (g *GCP) Steps(d *Deployment) []engine.Step {
	if g.c.Managed() {
		return g.runSteps()
	}
	name := g.c.Server.Name
	region, zone := g.c.GCP.Region, g.c.GCP.Zone
	steps := []engine.Step{
		g.apisStep(),
		{
			Name: "firewall rule " + name + "-web (TCP 22, 80, 443)",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				return g.exists("compute", "firewall-rules", "describe", name+"-web", "--format=value(name)")
			},
			Apply: func() error {
				_, err := g.gcloud("compute", "firewall-rules", "create", name+"-web",
					"--allow=tcp:22,tcp:80,tcp:443", "--target-tags="+name, "--source-ranges=0.0.0.0/0",
					"--description=deployablerepo "+name)
				return err
			},
		},
		{
			Name: "static IP " + name + "-ip",
			Cost: ui.Costs("about $3.65 a month while the VM uses it, about twice that if it's left unused"),
			Check: func() (engine.Status, string, error) {
				out, err := g.gcloud("compute", "addresses", "describe", name+"-ip", "--region", region, "--format=value(address)")
				if run.NotFound(err) {
					return engine.Missing, "", nil
				}
				if err != nil {
					return 0, "", err
				}
				d.Host = out
				return engine.Exists, out, nil
			},
			Apply: func() error {
				if _, err := g.gcloud("compute", "addresses", "create", name+"-ip", "--region", region); err != nil {
					return err
				}
				out, err := g.gcloud("compute", "addresses", "describe", name+"-ip", "--region", region, "--format=value(address)")
				d.Host = out
				return err
			},
		},
		{
			Name: "VM " + name + " (" + g.c.InstanceType() + ", Ubuntu 24.04 " + g.c.Server.Arch + ")",
			Cost: ui.Costs("billed by the second while it exists, at Compute Engine's price for " + g.c.InstanceType()),
			Check: func() (engine.Status, string, error) {
				out, err := g.gcloud("compute", "instances", "describe", name, "--zone", zone, "--format=value(status)")
				if run.NotFound(err) {
					return engine.Missing, "", nil
				}
				if err != nil {
					return 0, "", err
				}
				if out == "TERMINATED" || out == "STOPPED" || out == "SUSPENDED" {
					return engine.Always, "is " + out + "; will start it", nil
				}
				return engine.Exists, out, nil
			},
			Apply: func() error {
				st, _, _ := g.exists("compute", "instances", "describe", name, "--zone", zone, "--format=value(name)")
				if st == engine.Exists {
					_, err := g.gcloud("compute", "instances", "start", name, "--zone", zone)
					return err
				}
				pub, err := readPub(g.c)
				if err != nil {
					return err
				}
				// The server gets its own service account when it reads
				// secrets itself; otherwise no identity at all (not the
				// project's default account, which can edit everything).
				identity := []string{"--no-service-account", "--no-scopes"}
				if RuntimeSecrets(g.c) {
					identity = []string{"--service-account", gcpServiceAccountEmail(g.c), "--scopes", "cloud-platform"}
				}
				_, err = g.gcloud(append([]string{"compute", "instances", "create", name,
					"--zone", zone,
					"--machine-type", g.c.InstanceType(),
					"--image-family", "ubuntu-2404-lts-" + g.c.Server.Arch,
					"--image-project", "ubuntu-os-cloud",
					"--boot-disk-size", fmt.Sprintf("%dGB", g.c.Server.DiskGB),
					"--tags", name,
					"--address", d.Host,
					"--labels", "managed-by=deployablerepo,environment=" + g.c.Environment,
					"--metadata", "ssh-keys=" + g.c.Server.User + ":" + pub}, identity...)...)
				return err
			},
		},
	}
	if RuntimeSecrets(g.c) {
		steps = insertAfter(steps, "VM ", g.vmIdentityStep())
		steps = append(steps[:1], append([]engine.Step{g.serviceAccountStep()}, steps[1:]...)...)
	}
	for i := 1; i < len(steps); i++ {
		steps[i] = g.afterAPIs(steps[i])
	}
	return steps
}

// afterAPIs makes a step wait for the APIs step: while an API is off,
// describing its resources fails, so the step is planned as missing.
func (g *GCP) afterAPIs(s engine.Step) engine.Step {
	check := s.Check
	s.Check = func() (engine.Status, string, error) {
		if g.apisOff {
			return engine.Missing, "after the APIs are enabled", nil
		}
		return check()
	}
	return s
}

func (g *GCP) exists(args ...string) (engine.Status, string, error) {
	_, err := g.gcloud(args...)
	if run.NotFound(err) {
		return engine.Missing, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	return engine.Exists, "", nil
}

func (g *GCP) dnsStep(d *Deployment) engine.Step {
	dom := g.c.Domain
	fqdn := strings.TrimSuffix(dom.Name, ".") + "."
	return engine.Step{
		Name: "Cloud DNS A record " + dom.Name,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			if g.zoneName == "" {
				out, err := g.gcloud("dns", "managed-zones", "list", "--filter=dnsName="+strings.TrimSuffix(dom.Zone, ".")+".", "--format=value(name)")
				if err != nil {
					return 0, "", err
				}
				if out == "" {
					return 0, "", fmt.Errorf("no Cloud DNS zone for %s in project %s: create one, or set domain.dns to manual to manage DNS yourself", dom.Zone, g.c.GCP.Project)
				}
				g.zoneName = strings.Fields(out)[0]
			}
			out, err := g.gcloud("dns", "record-sets", "describe", fqdn, "--type=A", "--zone="+g.zoneName, "--format=value(rrdatas)")
			if run.NotFound(err) {
				return engine.Missing, "", nil
			}
			if err != nil {
				return 0, "", err
			}
			ip, err := d.recordIP()
			if err != nil {
				return 0, "", err
			}
			if ip != "" && strings.Trim(out, "[]'\"") == ip {
				return engine.Exists, ip, nil
			}
			return engine.Missing, "update to the server's address", nil
		},
		Apply: func() error {
			ip, err := d.recordIP()
			if err != nil {
				return err
			}
			verb := "create"
			if _, err := g.gcloud("dns", "record-sets", "describe", fqdn, "--type=A", "--zone="+g.zoneName); err == nil {
				verb = "update"
			}
			_, err = g.gcloud("dns", "record-sets", verb, fqdn, "--type=A", "--ttl=300", "--rrdatas="+ip, "--zone="+g.zoneName)
			return err
		},
	}
}
