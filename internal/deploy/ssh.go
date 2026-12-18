package deploy

import (
	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
)

// SSH deploys to a Linux server you already have (any cloud, a VPS, a Pi).
// Nothing is provisioned; the server must run Debian/Ubuntu and the user
// needs passwordless sudo.
type SSH struct{ c *config.Config }

func (s *SSH) Name() string { return "existing server " + s.c.SSH.Host }

func (s *SSH) Preflight() error {
	return nil // ssh itself is checked for every provider in Run
}

func (s *SSH) Steps(d *Deployment) []engine.Step {
	d.Host = s.c.SSH.Host
	return nil
}
