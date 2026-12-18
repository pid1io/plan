package secrets

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// Store is a place secret values live.
type Store interface {
	Describe() string
	Exists(name string) (bool, error)
	Get(name string) (string, error)
	Put(name, value string) error
}

// NewStore returns the store named by the spec.
func NewStore(c *config.Config) Store {
	switch c.Secrets.Store {
	case "aws":
		region, profile := "us-east-1", ""
		if c.AWS != nil {
			region, profile = c.AWS.Region, c.AWS.Profile
		}
		return &awsStore{prefix: c.App.Name + "/" + c.Environment + "/", region: region, profile: profile}
	case "gcp":
		return &gcpStore{prefix: c.App.Name + "-" + c.Environment + "-", project: c.GCP.Project}
	case "azure":
		return &azureStore{vault: c.Azure.KeyVault, subscription: c.Azure.Subscription}
	default:
		return &promptStore{values: map[string]string{}}
	}
}

// viaStdin hands value to a CLI that only accepts a file path. On Unix the
// path is /dev/stdin and the value is piped, so it never touches disk. On
// Windows there is no /dev/stdin, so a private temp file is used for the
// duration of the call and removed straight after.
func viaStdin(value string, call func(path string, o run.Opts) error) error {
	if runtime.GOOS != "windows" {
		return call("/dev/stdin", run.Opts{Stdin: strings.NewReader(value)})
	}
	f, err := os.CreateTemp("", "dr-secret-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(value); err != nil {
		f.Close()
		return err
	}
	f.Close()
	return call(f.Name(), run.Opts{})
}

// ---- AWS Secrets Manager ----

type awsStore struct{ prefix, region, profile string }

func (s *awsStore) Describe() string {
	return fmt.Sprintf("AWS Secrets Manager (%s, names %s*)", s.region, s.prefix)
}

func (s *awsStore) args(a ...string) []string {
	a = append([]string{"secretsmanager"}, a...)
	a = append(a, "--region", s.region)
	if s.profile != "" {
		a = append(a, "--profile", s.profile)
	}
	return a
}

func (s *awsStore) Exists(name string) (bool, error) {
	_, err := run.Out("aws", s.args("describe-secret", "--secret-id", s.prefix+name)...)
	if run.NotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *awsStore) Get(name string) (string, error) {
	out, err := run.Out("aws", s.args("get-secret-value", "--secret-id", s.prefix+name, "--query", "SecretString", "--output", "json")...)
	if err != nil {
		return "", err
	}
	var v string
	return v, json.Unmarshal([]byte(out), &v)
}

func (s *awsStore) Put(name, value string) error {
	exists, err := s.Exists(name)
	if err != nil {
		return err
	}
	return viaStdin(value, func(path string, o run.Opts) error {
		var a []string
		if exists {
			a = s.args("put-secret-value", "--secret-id", s.prefix+name, "--secret-string", "file://"+path)
		} else {
			a = s.args("create-secret", "--name", s.prefix+name, "--secret-string", "file://"+path,
				"--description", "Managed by pid1 Plan", "--tags", "Key=ManagedBy,Value=deployablerepo")
		}
		_, err := run.OutOpts(o, "aws", a...)
		return err
	})
}

// ---- Google Secret Manager ----

type gcpStore struct{ prefix, project string }

func (s *gcpStore) Describe() string {
	return fmt.Sprintf("Google Secret Manager (project %s, names %s*)", s.project, s.prefix)
}

func (s *gcpStore) Exists(name string) (bool, error) {
	_, err := run.Out("gcloud", "secrets", "describe", s.prefix+name, "--project", s.project, "--format=value(name)")
	if err != nil && (strings.Contains(err.Error(), "SERVICE_DISABLED") || strings.Contains(err.Error(), "has not been used in project")) {
		return false, nil // Secret Manager API not enabled yet: the deploy enables it first
	}
	if run.NotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *gcpStore) Get(name string) (string, error) {
	// Not trimmed: run.Out trims, which would eat a PEM's trailing newline. That's harmless.
	return run.Out("gcloud", "secrets", "versions", "access", "latest", "--secret", s.prefix+name, "--project", s.project)
}

func (s *gcpStore) Put(name, value string) error {
	exists, err := s.Exists(name)
	if err != nil {
		return err
	}
	o := run.Opts{Stdin: strings.NewReader(value)} // gcloud reads "-" as stdin on every OS
	if exists {
		_, err = run.OutOpts(o, "gcloud", "secrets", "versions", "add", s.prefix+name, "--project", s.project, "--data-file=-")
	} else {
		_, err = run.OutOpts(o, "gcloud", "secrets", "create", s.prefix+name, "--project", s.project,
			"--replication-policy=automatic", "--labels=managed-by=deployablerepo", "--data-file=-")
	}
	return err
}

// ---- Azure Key Vault ----

type azureStore struct{ vault, subscription string }

// Key Vault secret names allow only letters, digits and dashes.
func azName(name string) string { return strings.ToLower(strings.ReplaceAll(name, "_", "-")) }

func (s *azureStore) Describe() string { return "Azure Key Vault " + s.vault }

func (s *azureStore) args(a ...string) []string {
	a = append(append([]string{"keyvault", "secret"}, a...), "--vault-name", s.vault)
	if s.subscription != "" {
		a = append(a, "--subscription", s.subscription)
	}
	return a
}

func (s *azureStore) Exists(name string) (bool, error) {
	_, err := run.Out("az", s.args("show", "--name", azName(name), "--query", "id", "-o", "tsv")...)
	if run.NotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *azureStore) Get(name string) (string, error) {
	out, err := run.Out("az", s.args("show", "--name", azName(name), "--query", "value", "-o", "json")...)
	if err != nil {
		return "", err
	}
	var v string
	return v, json.Unmarshal([]byte(out), &v)
}

func (s *azureStore) Put(name, value string) error {
	return viaStdin(value, func(path string, o run.Opts) error {
		_, err := run.OutOpts(o, "az", s.args("set", "--name", azName(name), "--file", path, "--encoding", "utf-8",
			"--tags", "managed-by=deployablerepo", "--query", "id", "-o", "tsv")...)
		return err
	})
}

// ---- prompt: nothing stored; asked each run ----

type promptStore struct{ values map[string]string }

func (s *promptStore) Describe() string {
	return "prompt (not stored; you are asked on each deploy and the value lives only on the server)"
}
func (s *promptStore) Exists(name string) (bool, error) { _, ok := s.values[name]; return ok, nil }
func (s *promptStore) Put(name, value string) error     { s.values[name] = value; return nil }
func (s *promptStore) Get(name string) (string, error) {
	if v, ok := s.values[name]; ok {
		return v, nil
	}
	return "", fmt.Errorf("secret %s has no value", name)
}

// Obtain asks the user for a secret's value: type it in (hidden) or
// generate one with any of the generators.
func Obtain(item config.Secret) (string, error) {
	if !ui.Interactive {
		return "", fmt.Errorf("secret %s is missing: %w", item.Name, ui.ErrNotInteractive)
	}
	ui.Info("Secret %s%s", ui.Bold(item.Name), describe(item))
	opts := []string{"Type or paste a value (hidden)"}
	def := 0
	for i, k := range Kinds {
		opts = append(opts, "Generate: "+k.Description)
		if k.ID == item.Generate {
			def = i + 1
		}
	}
	choice := ui.Choose("How should "+item.Name+" be set?", opts, def)
	if choice == 0 {
		return ui.Secret(item.Name)
	}
	v, err := Kinds[choice-1].Gen()
	if err != nil {
		return "", err
	}
	ui.OK("generated a new %s for %s (not displayed)", Kinds[choice-1].ID, item.Name)
	if ui.Confirm("Show it once now so you can copy it somewhere safe?", false) {
		ui.Reveal(item.Name, v)
	}
	return v, nil
}

func describe(item config.Secret) string {
	if item.Description == "" {
		return ""
	}
	return ": " + item.Description
}
