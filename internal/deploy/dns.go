package deploy

import (
	"fmt"
	"net"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
)

// The domain's DNS record picks its own provider, separately from hosting:
// a server on your own machine or on Azure can have its record in Route 53.
// Secrets follow a cloud server; a server with no cloud identity may keep
// them in any secret manager, copied over at each deploy.

// dnsNames are the DNS services, by cloud.
var dnsNames = map[string]string{"aws": "Route 53", "gcp": "Cloud DNS", "azure": "Azure DNS"}

// DNSName is the name of a cloud's DNS service.
func DNSName(cloud string) string { return dnsNames[cloud] }

// supportClouds are the clouds used for DNS or secrets but not for the
// server: each is checked and signed in to before the plan.
func supportClouds(c *config.Config) []string {
	var out []string
	for _, cl := range config.Clouds {
		if cl != c.Provider && c.Uses(cl) {
			out = append(out, cl)
		}
	}
	return out
}

// roles says what a cloud that isn't hosting the server is used for.
func roles(c *config.Config, cloud string) string {
	switch {
	case c.DNSProvider() == cloud && c.SecretsProvider() == cloud:
		return "the DNS record and the secrets"
	case c.DNSProvider() == cloud:
		return "the DNS record"
	}
	return "the secrets"
}

// supportSteps are the steps for a cloud that isn't hosting the server: on
// Google Cloud the Cloud DNS and Secret Manager APIs must be on first. The returned GCP is the
// one whose APIs step those depend on (nil if Google Cloud isn't used).
func (d *Deployment) supportSteps() []engine.Step {
	c := d.Cfg
	if g, ok := d.prov.(*GCP); ok {
		d.gcp = g
		return nil
	}
	if c.Provider != "gcp" && c.Uses("gcp") {
		d.gcp = &GCP{c: c}
		return []engine.Step{d.gcp.apisStep()}
	}
	return nil
}

// dnsSteps create or update the A record, in whichever cloud hosts the
// domain's DNS. With manual DNS there is nothing to do here: the summary
// says which address to point the record at.
func (d *Deployment) dnsSteps() []engine.Step {
	c := d.Cfg
	switch c.DNSProvider() {
	case "aws":
		return []engine.Step{(&AWS{c: c}).dnsStep(d)}
	case "gcp":
		return []engine.Step{d.gcp.afterAPIs(d.gcp.dnsStep(d))}
	case "azure":
		return []engine.Step{(&Azure{c: c}).dnsStep(d)}
	}
	return nil
}

// recordIP is the address the A record points at: the server's IP, or for
// an existing server given by name, its IPv4 address. Empty until the
// server exists.
func (d *Deployment) recordIP() (string, error) {
	if d.Host == "" {
		return "", nil
	}
	if ip := net.ParseIP(d.Host); ip != nil {
		if ip.To4() == nil {
			return "", fmt.Errorf("the server's address %s is IPv6: an A record needs an IPv4 address, so manage this DNS record yourself (domain.dns: manual)", d.Host)
		}
		return d.Host, nil
	}
	ips, err := net.LookupIP(d.Host)
	if err != nil {
		return "", fmt.Errorf("looking up %s for the DNS record: %w", d.Host, err)
	}
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			return v4.String(), nil
		}
	}
	return "", fmt.Errorf("%s has no IPv4 address for the A record", d.Host)
}
