package deploy

import (
	"fmt"
	"strings"

	"github.com/pid1io/plan/config"
)

// serverStore keeps secret values only on the server, in its root-only
// environment file. It's for servers with no cloud identity to read a secret
// manager with (an existing server over SSH). Each deploy reads the values
// back from the server, so they're asked for once, not on every deploy, and
// they survive restarts and reboots. They don't survive the server being
// rebuilt or replaced: then they're asked for again.
type serverStore struct {
	d      *Deployment
	values map[string]string
	loaded bool
}

func (s *serverStore) path() string {
	n := s.d.Cfg.App.Name
	return "/etc/" + n + "/" + n + ".env"
}

func (s *serverStore) Describe() string {
	return "the server's root-only file " + s.path()
}

// load reads the values already on the server, once. A server that doesn't
// exist yet, or has no file yet, has none.
func (s *serverStore) load() error {
	if s.loaded {
		return nil
	}
	s.values = map[string]string{}
	if s.d.Host == "" {
		s.loaded = true
		return nil
	}
	out, err := s.d.sh(nil, "if sudo test -f "+s.path()+"; then sudo cat "+s.path()+"; fi")
	if err != nil {
		return fmt.Errorf("reading the secrets kept on the server (%s): %w", s.d.sshTarget(), err)
	}
	want := map[string]bool{}
	for _, item := range s.d.Cfg.Secrets.Items {
		want[item.Name] = true
	}
	for k, v := range ParseEnvFile(out) {
		if want[k] && v != "" {
			s.values[k] = v
		}
	}
	s.loaded = true
	return nil
}

func (s *serverStore) Exists(name string) (bool, error) {
	if err := s.load(); err != nil {
		return false, err
	}
	_, ok := s.values[name]
	return ok, nil
}

// Put keeps the value for this deploy; the environment file step writes it
// to the server.
func (s *serverStore) Put(name, value string) error {
	if err := s.load(); err != nil {
		return err
	}
	s.values[name] = value
	return nil
}

func (s *serverStore) Get(name string) (string, error) {
	if err := s.load(); err != nil {
		return "", err
	}
	if v, ok := s.values[name]; ok {
		return v, nil
	}
	return "", fmt.Errorf("secret %s has no value", name)
}

// ParseEnvFile reads what EnvFile writes: KEY="value" with \\ and \"
// escaped; values may span lines. Comments and other lines are skipped.
func ParseEnvFile(text string) map[string]string {
	vals := map[string]string{}
	i := 0
	for i < len(text) {
		end := strings.IndexByte(text[i:], '\n')
		line := text[i:]
		if end >= 0 {
			line = text[i : i+end]
		}
		eq := strings.Index(line, `="`)
		if eq <= 0 || strings.HasPrefix(strings.TrimSpace(line), "#") {
			if end < 0 {
				break
			}
			i += end + 1
			continue
		}
		key := strings.TrimSpace(line[:eq])
		j := i + eq + 2
		var b strings.Builder
		closed := false
		for j < len(text) {
			ch := text[j]
			if ch == '\\' && j+1 < len(text) {
				b.WriteByte(text[j+1])
				j += 2
				continue
			}
			if ch == '"' {
				closed = true
				j++
				break
			}
			b.WriteByte(ch)
			j++
		}
		if closed {
			vals[key] = b.String()
		}
		if k := strings.IndexByte(text[j:], '\n'); k >= 0 {
			i = j + k + 1
		} else {
			break
		}
	}
	return vals
}

// copiedSecrets reports whether the secrets are kept in a secret manager the
// server can't read itself, so each deploy copies them to the server.
func copiedSecrets(c *config.Config) bool {
	return c.SecretsProvider() != "" && !RuntimeSecrets(c)
}

func secretManagerName(cloud string) string {
	return map[string]string{"aws": "AWS Secrets Manager", "gcp": "Google Secret Manager", "azure": "Azure Key Vault"}[cloud]
}
