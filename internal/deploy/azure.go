package deploy

import (
	"fmt"
	"strings"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// Azure provisions a resource group, an Ubuntu 24.04 VM with a static
// Standard public IP, an NSG rule for HTTP/HTTPS and an optional Azure DNS record.
type Azure struct {
	c *config.Config

	dnsGroup  string
	principal string // the VM's managed identity, once known
}

func (z *Azure) Name() string {
	return "Microsoft Azure (" + z.c.Azure.Location + ", group " + z.c.Azure.ResourceGroup + ")"
}

// AzureCLI describes az.
func AzureCLI() CLI {
	return CLI{
		Bin:   "az",
		Label: "Microsoft Azure",
		Docs:  "https://learn.microsoft.com/cli/azure/install-azure-cli",
		Install: map[string]string{
			"linux":   "curl -fsSL https://aka.ms/InstallAzureCLIDeb | sudo bash",
			"darwin":  "brew install azure-cli",
			"windows": "winget install -e --id Microsoft.AzureCLI",
		},
		Identity: func() (string, error) {
			return run.Out("az", "account", "show", "--query", "user.name", "-o", "tsv")
		},
		// Only the expiry time is printed, never the token.
		Verify: func() error {
			_, err := run.Out("az", "account", "get-access-token", "--query", "expiresOn", "-o", "tsv")
			return err
		},
		Logins: []Login{
			{Label: "Sign in in the browser", Args: []string{"login"}},
			{Label: "Sign in on another device (device code)", Args: []string{"login", "--use-device-code"}},
		},
	}
}

func (z *Azure) Preflight() error {
	if err := AzureCLI().Ensure(); err != nil {
		return err
	}
	if z.c.Azure.Subscription != "" {
		if _, err := run.Out("az", "account", "show", "--subscription", z.c.Azure.Subscription, "-o", "none"); err != nil {
			return fmt.Errorf("subscription %s not accessible: %w", z.c.Azure.Subscription, err)
		}
	}
	return nil
}

func azCmd(c *config.Config, args ...string) (string, error) {
	if c.Azure != nil && c.Azure.Subscription != "" {
		args = append(args, "--subscription", c.Azure.Subscription)
	}
	out, err := run.Out("az", append(args, "--only-show-errors")...)
	return out, err
}

func (z *Azure) az(args ...string) (string, error) { return azCmd(z.c, args...) }

func groupStep(c *config.Config) engine.Step {
	rg, loc := c.Azure.ResourceGroup, c.Azure.Location
	return engine.Step{
		Name: "resource group " + rg,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			out, err := azCmd(c, "group", "exists", "--name", rg)
			if err != nil {
				return 0, "", err
			}
			if out == "true" {
				return engine.Exists, "", nil
			}
			return engine.Missing, loc, nil
		},
		Apply: func() error {
			_, err := azCmd(c, "group", "create", "--name", rg, "--location", loc, "--tags", "managed-by=deployablerepo", "-o", "none")
			return err
		},
	}
}

func vaultExists(c *config.Config) bool {
	_, err := azCmd(c, "keyvault", "show", "--name", c.Azure.KeyVault, "--query", "id", "-o", "tsv")
	return err == nil
}

// azureVaultStep creates the Key Vault that holds the app's secrets. It uses
// access policies (not RBAC) so the signed-in user who creates it can
// immediately read and write secrets.
func azureVaultStep(c *config.Config) engine.Step {
	return engine.Step{
		Name: "Key Vault " + c.Azure.KeyVault,
		Cost: ui.Costs("a few cents: Key Vault bills about $0.03 per 10,000 secret reads"),
		Check: func() (engine.Status, string, error) {
			if vaultExists(c) {
				return engine.Exists, "", nil
			}
			return engine.Missing, "holds the app's secrets", nil
		},
		Apply: func() error {
			if st, _, err := groupStep(c).Check(); err == nil && st == engine.Missing {
				if err := groupStep(c).Apply(); err != nil {
					return err
				}
			}
			_, err := azCmd(c, "keyvault", "create", "--name", c.Azure.KeyVault, "--resource-group", c.Azure.ResourceGroup,
				"--location", c.Azure.Location, "--enable-rbac-authorization", "false", "--tags", "managed-by=deployablerepo", "-o", "none")
			if err != nil && strings.Contains(err.Error(), "already in use") {
				return fmt.Errorf("key vault name %s is taken globally; set azure.key_vault to another name: %w", c.Azure.KeyVault, err)
			}
			return err
		},
	}
}

func (z *Azure) Steps(d *Deployment) []engine.Step {
	name := z.c.Server.Name
	rg := z.c.Azure.ResourceGroup
	nsg := name + "NSG" // the NSG `az vm create` makes
	image := "Canonical:ubuntu-24_04-lts:server:latest"
	if z.c.Server.Arch == "arm64" {
		image = "Canonical:ubuntu-24_04-lts:server-arm64:latest"
	}
	steps := []engine.Step{
		groupStep(z.c),
		{
			Name: "VM " + name + " (" + z.c.InstanceType() + ", Ubuntu 24.04 " + z.c.Server.Arch + ", static public IP)",
			Cost: ui.Costs("billed by the minute while it exists, at Azure's price for " + z.c.InstanceType() + ", plus about $3.65 a month for its static public IP"),
			Check: func() (engine.Status, string, error) {
				out, err := z.az("vm", "show", "--show-details", "--resource-group", rg, "--name", name, "--query", "[powerState,publicIps]", "-o", "tsv")
				if run.NotFound(err) {
					return engine.Missing, "", nil
				}
				if err != nil {
					return 0, "", err
				}
				lines := strings.Split(out, "\n")
				if len(lines) == 2 {
					d.Host = strings.TrimSpace(lines[1])
				}
				if !strings.Contains(lines[0], "running") {
					return engine.Always, lines[0] + "; will start it", nil
				}
				return engine.Exists, d.Host, nil
			},
			Apply: func() error {
				if _, err := z.az("vm", "show", "--resource-group", rg, "--name", name, "-o", "none"); err == nil {
					if _, err := z.az("vm", "start", "--resource-group", rg, "--name", name); err != nil {
						return err
					}
				} else {
					if _, err := z.az("vm", "create", "--resource-group", rg, "--name", name,
						"--image", image,
						"--size", z.c.InstanceType(),
						"--admin-username", z.c.Server.User,
						"--ssh-key-values", z.c.Server.SSHKey+".pub",
						"--public-ip-sku", "Standard",
						"--public-ip-address-allocation", "static",
						"--os-disk-size-gb", fmt.Sprint(z.c.Server.DiskGB),
						"--tags", "managed-by=deployablerepo", "environment="+z.c.Environment,
						"-o", "none"); err != nil {
						return err
					}
				}
				out, err := z.az("vm", "show", "--show-details", "--resource-group", rg, "--name", name, "--query", "publicIps", "-o", "tsv")
				d.Host = out
				return err
			},
		},
		{
			Name: "network security rule: allow TCP 80, 443",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				_, err := z.az("network", "nsg", "rule", "show", "--resource-group", rg, "--nsg-name", nsg, "--name", "deployablerepo-web", "-o", "none")
				if run.NotFound(err) {
					return engine.Missing, "", nil
				}
				if err != nil {
					return 0, "", err
				}
				return engine.Exists, "", nil
			},
			Apply: func() error {
				_, err := z.az("network", "nsg", "rule", "create", "--resource-group", rg, "--nsg-name", nsg,
					"--name", "deployablerepo-web", "--priority", "900", "--access", "Allow", "--protocol", "Tcp",
					"--direction", "Inbound", "--destination-port-ranges", "80", "443", "-o", "none")
				return err
			},
		},
	}
	if RuntimeSecrets(z.c) {
		steps = insertAfter(steps, "VM ", z.identityStep())
	}
	return steps
}

func (z *Azure) dnsStep(d *Deployment) engine.Step {
	dom := z.c.Domain
	zone := strings.TrimSuffix(dom.Zone, ".")
	rel := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(dom.Name, "."), zone), ".")
	if rel == "" {
		rel = "@"
	}
	return engine.Step{
		Name: "Azure DNS A record " + dom.Name,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			if z.dnsGroup == "" {
				out, err := z.az("network", "dns", "zone", "list", "--query", "[?name=='"+zone+"'].resourceGroup | [0]", "-o", "tsv")
				if err != nil {
					return 0, "", err
				}
				if out == "" {
					return 0, "", fmt.Errorf("no Azure DNS zone %s in this subscription: create it, or set domain.dns to manual to manage DNS yourself", zone)
				}
				z.dnsGroup = out
			}
			out, err := z.az("network", "dns", "record-set", "a", "show", "--resource-group", z.dnsGroup, "--zone-name", zone, "--name", rel,
				"--query", "ARecords[].ipv4Address", "-o", "tsv")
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
			if ip != "" && strings.TrimSpace(out) == ip {
				return engine.Exists, ip, nil
			}
			return engine.Missing, "point at the server's address", nil
		},
		Apply: func() error {
			ip, err := d.recordIP()
			if err != nil {
				return err
			}
			// Replace whatever is there with exactly the server's address.
			_, _ = z.az("network", "dns", "record-set", "a", "delete", "--resource-group", z.dnsGroup, "--zone-name", zone, "--name", rel, "--yes")
			_, err = z.az("network", "dns", "record-set", "a", "add-record", "--resource-group", z.dnsGroup, "--zone-name", zone,
				"--record-set-name", rel, "--ipv4-address", ip, "--ttl", "300", "-o", "none")
			return err
		},
	}
}
