package deploy

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/tools"
	"github.com/pid1io/plan/internal/ui"
)

// The server-side secret loader, compiled for the server at deploy time.
//
//go:embed fetcher/main.go
var fetcherSrc string

// RuntimeSecrets reports whether the server reads its secrets itself, with
// its own cloud identity, each time the app starts. That needs the secrets
// in the same cloud as the server. Otherwise (an SSH server, prompt, or a
// store in another cloud) they're written to the root-only env file.
func RuntimeSecrets(c *config.Config) bool {
	switch c.Provider {
	case "aws", "gcp", "azure":
		return c.Secrets.Store == c.Provider && len(c.Secrets.Items) > 0
	}
	return false
}

// awsRoleName is the server's IAM role (and instance profile). The
// deployablerepo- prefix is what the IAM policy in the README scopes to.
func awsRoleName(c *config.Config) string {
	return "deployablerepo-" + c.App.Name + "-" + c.Environment
}

// gcpServiceAccount is the server's service account ID: 6-30 characters,
// lowercase letters, digits and dashes.
func gcpServiceAccount(c *config.Config) string {
	id := "dr-" + c.App.Name + "-" + c.Environment
	if len(id) > 30 {
		id = id[:30]
	}
	return strings.TrimRight(id, "-")
}

func gcpServiceAccountEmail(c *config.Config) string {
	return gcpServiceAccount(c) + "@" + c.GCP.Project + ".iam.gserviceaccount.com"
}

// secretID is the secret's name in the store, as the server asks for it.
func secretID(c *config.Config, name string) string {
	switch c.Secrets.Store {
	case "aws":
		return c.App.Name + "/" + c.Environment + "/" + name
	case "gcp":
		return c.App.Name + "-" + c.Environment + "-" + name
	case "azure":
		return strings.ToLower(strings.ReplaceAll(name, "_", "-"))
	}
	return name
}

// loaderConfig is /etc/<app>/secrets.json: where each secret is, no values.
func loaderConfig(c *config.Config) string {
	type secret struct {
		Env string `json:"env"`
		ID  string `json:"id"`
	}
	v := struct {
		Provider string   `json:"provider"`
		Region   string   `json:"region,omitempty"`
		Project  string   `json:"project,omitempty"`
		Vault    string   `json:"vault,omitempty"`
		Secrets  []secret `json:"secrets"`
	}{Provider: c.Provider}
	switch c.Provider {
	case "aws":
		v.Region = c.AWS.Region
	case "gcp":
		v.Project = c.GCP.Project
	case "azure":
		v.Vault = c.Azure.KeyVault
	}
	for _, s := range c.Secrets.Items {
		v.Secrets = append(v.Secrets, secret{s.Name, secretID(c, s.Name)})
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b) + "\n"
}

// loaderPath is where the loader lives on the server.
func loaderPath(app string) string { return "/opt/" + app + "/bin/dr-secrets" }

// loaderStep builds the loader for the server and installs it with its
// config. A hash of the source, architecture and config is kept next to it,
// so it's only rebuilt when something changed.
func (d *Deployment) loaderStep() engine.Step {
	c := d.Cfg
	name := c.App.Name
	want := func() string {
		h := sha256.Sum256([]byte(fetcherSrc + "\x00" + d.Arch + "\x00" + loaderConfig(c)))
		return hex.EncodeToString(h[:8])
	}
	return engine.Step{
		Name: "secret loader " + loaderPath(name) + " (reads secrets with the server's identity at each start)",
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			if st, why, ok := d.needHost(); !ok {
				return st, why, nil
			}
			have, _ := d.sh(nil, "cat "+loaderPath(name)+".version 2>/dev/null || true")
			if have == want() {
				return engine.Exists, "", nil
			}
			return engine.Missing, "build for linux/" + d.Arch + " and install", nil
		},
		Apply: func() error {
			bin, cleanup, err := buildLoader(c.AppDir(), d.Arch)
			if err != nil {
				return err
			}
			defer cleanup()
			f, err := os.Open(bin)
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err := d.sh(f, fmt.Sprintf(`set -e
sudo mkdir -p /opt/%[1]s/bin
sudo sh -c 'cat > %[2]s.tmp'
sudo chmod 755 %[2]s.tmp
sudo mv %[2]s.tmp %[2]s`, name, loaderPath(name))); err != nil {
				return err
			}
			if err := d.putFile("/etc/"+name+"/secrets.json", "644", "root:root", loaderConfig(c)); err != nil {
				return err
			}
			return d.putFile(loaderPath(name)+".version", "644", "root:root", want()+"\n")
		},
	}
}

// buildLoader compiles the embedded loader for linux/arch with the Go
// toolchain (a private copy if needed), outside the app's own module.
func buildLoader(projectDir, arch string) (string, func(), error) {
	if err := tools.EnsureGo(projectDir, run.Has); err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "dr-secrets-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	files := map[string]string{"go.mod": "module drsecrets\n\ngo 1.22\n", "main.go": fetcherSrc}
	for n, s := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	bin := filepath.Join(dir, "dr-secrets")
	ui.Info("building the secret loader for linux/%s", arch)
	if _, err := run.OutOpts(run.Opts{Dir: dir, Env: []string{"GOOS=linux", "GOARCH=" + arch, "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS="}},
		"go", "build", "-trimpath", "-ldflags=-s -w", "-o", bin, "."); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("building the secret loader: %w", err)
	}
	return bin, cleanup, nil
}

// --- AWS: an IAM role + instance profile that can read only this app's secrets ---

const ec2Trust = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"ec2.amazonaws.com"},"Action":"sts:AssumeRole"}]}`

func awsReadPolicy(c *config.Config) string {
	b, _ := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Effect":   "Allow",
			"Action":   []string{"secretsmanager:GetSecretValue", "secretsmanager:DescribeSecret"},
			"Resource": "arn:aws:secretsmanager:" + c.AWS.Region + ":*:secret:" + c.App.Name + "/" + c.Environment + "/*",
		}},
	})
	return string(b)
}

// AWSDeployerPolicy is what a deploying user needs on top of PowerUserAccess
// to create the server roles (shown in the account checklist and README).
const AWSDeployerPolicy = `{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": [
      "iam:GetRole", "iam:CreateRole", "iam:TagRole",
      "iam:GetRolePolicy", "iam:PutRolePolicy",
      "iam:GetInstanceProfile", "iam:CreateInstanceProfile", "iam:AddRoleToInstanceProfile",
      "iam:PassRole"
    ],
    "Resource": [
      "arn:aws:iam::*:role/deployablerepo-*",
      "arn:aws:iam::*:instance-profile/deployablerepo-*"
    ]
  }]
}`

func (a *AWS) roleStep() engine.Step {
	role := awsRoleName(a.c)
	policy := awsReadPolicy(a.c)
	parts := func() (haveRole, havePolicy, haveProfile bool, err error) {
		if _, err = a.aws("iam", "get-role", "--role-name", role); err == nil {
			haveRole = true
		} else if !run.NotFound(err) {
			return
		}
		if haveRole {
			out, perr := a.aws("iam", "get-role-policy", "--role-name", role, "--policy-name", "read-app-secrets", "--query", "PolicyName")
			havePolicy = perr == nil && out != ""
		}
		out, perr := a.aws("iam", "get-instance-profile", "--instance-profile-name", role, "--query", "InstanceProfile.Roles[0].RoleName")
		haveProfile = perr == nil && out == role
		return haveRole, havePolicy, haveProfile, nil
	}
	return engine.Step{
		Name: "server identity: IAM role " + role + " (reads only " + a.c.App.Name + "/" + a.c.Environment + "/* secrets)",
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			r, p, ip, err := parts()
			if err != nil {
				return 0, "", awsIAMHint(err)
			}
			if r && p && ip {
				return engine.Exists, "", nil
			}
			return engine.Missing, "role, read-only policy and instance profile", nil
		},
		Apply: func() error {
			r, _, ip, err := parts()
			if err != nil {
				return awsIAMHint(err)
			}
			if !r {
				if _, err := a.aws("iam", "create-role", "--role-name", role, "--assume-role-policy-document", ec2Trust,
					"--description", "pid1 Plan server for "+a.c.App.Name+" ("+a.c.Environment+")",
					"--tags", "Key=ManagedBy,Value=deployablerepo"); err != nil {
					return awsIAMHint(err)
				}
			}
			// Always (re)written, so it matches the spec's region and names.
			if _, err := a.aws("iam", "put-role-policy", "--role-name", role, "--policy-name", "read-app-secrets", "--policy-document", policy); err != nil {
				return awsIAMHint(err)
			}
			if !ip {
				if _, err := a.aws("iam", "get-instance-profile", "--instance-profile-name", role); run.NotFound(err) {
					if _, err := a.aws("iam", "create-instance-profile", "--instance-profile-name", role); err != nil {
						return awsIAMHint(err)
					}
				}
				if _, err := a.aws("iam", "add-role-to-instance-profile", "--instance-profile-name", role, "--role-name", role); err != nil &&
					!strings.Contains(err.Error(), "LimitExceeded") {
					return awsIAMHint(err)
				}
			}
			return nil
		},
	}
}

func awsIAMHint(err error) error {
	if err != nil && strings.Contains(err.Error(), "AccessDenied") {
		return fmt.Errorf("%w\n\nYour AWS user can't manage IAM roles. PowerUserAccess doesn't include that: add the pid1 Plan inline policy to your permission set (README: \"Server identity\"), or use AdministratorAccess", err)
	}
	return err
}

func (a *AWS) roleAttachStep() engine.Step {
	role := awsRoleName(a.c)
	return engine.Step{
		Name: "attach the server identity to instance " + a.c.Server.Name,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			if a.instanceID == "" {
				return engine.Missing, "after the instance is created", nil
			}
			out, err := a.aws("ec2", "describe-iam-instance-profile-associations", "--filters", "Name=instance-id,Values="+a.instanceID,
				"Name=state,Values=associated,associating", "--query", "IamInstanceProfileAssociations[0].[AssociationId,IamInstanceProfile.Arn]")
			if err != nil {
				return 0, "", err
			}
			if strings.HasSuffix(strings.TrimSpace(out), "/"+role) {
				return engine.Exists, "", nil
			}
			if f := strings.Fields(out); len(f) == 2 {
				return engine.Missing, "replace " + f[1], nil
			}
			return engine.Missing, "instance profile " + role, nil
		},
		Apply: func() error {
			out, err := a.aws("ec2", "describe-iam-instance-profile-associations", "--filters", "Name=instance-id,Values="+a.instanceID,
				"Name=state,Values=associated,associating", "--query", "IamInstanceProfileAssociations[0].AssociationId")
			if err != nil {
				return err
			}
			// A new instance profile takes a few seconds to be usable by EC2.
			deadline := time.Now().Add(90 * time.Second)
			for {
				if out != "" {
					_, err = a.aws("ec2", "replace-iam-instance-profile-association", "--association-id", out, "--iam-instance-profile", "Name="+role)
				} else {
					_, err = a.aws("ec2", "associate-iam-instance-profile", "--instance-id", a.instanceID, "--iam-instance-profile", "Name="+role)
				}
				if err == nil || time.Now().After(deadline) || !strings.Contains(err.Error(), "nvalid IAM Instance Profile") {
					return awsIAMHint(err)
				}
				time.Sleep(5 * time.Second)
			}
		},
	}
}

// --- Google Cloud: a service account with access to each of the app's secrets ---

func (g *GCP) serviceAccountStep() engine.Step {
	id, email := gcpServiceAccount(g.c), gcpServiceAccountEmail(g.c)
	return engine.Step{
		Name: "server identity: service account " + email,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			return g.exists("iam", "service-accounts", "describe", email, "--format=value(email)")
		},
		Apply: func() error {
			_, err := g.gcloud("iam", "service-accounts", "create", id,
				"--display-name", "pid1 Plan server for "+g.c.App.Name+" ("+g.c.Environment+")",
				"--description", "Reads only this app's secrets. Managed by pid1 Plan.")
			return err
		},
	}
}

func (g *GCP) vmIdentityStep() engine.Step {
	name, zone, email := g.c.Server.Name, g.c.GCP.Zone, gcpServiceAccountEmail(g.c)
	return engine.Step{
		Name: "VM " + name + " runs as " + email,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			out, err := g.gcloud("compute", "instances", "describe", name, "--zone", zone, "--format=value(serviceAccounts[0].email)")
			if run.NotFound(err) {
				return engine.Missing, "after the VM is created", nil
			}
			if err != nil {
				return 0, "", err
			}
			if out == email {
				return engine.Exists, "", nil
			}
			return engine.Missing, "switch from " + orNone(out) + " (stops the VM for about a minute)", nil
		},
		Apply: func() error {
			if _, err := g.gcloud("compute", "instances", "stop", name, "--zone", zone); err != nil {
				return err
			}
			if _, err := g.gcloud("compute", "instances", "set-service-account", name, "--zone", zone,
				"--service-account", email, "--scopes", "cloud-platform"); err != nil {
				return err
			}
			_, err := g.gcloud("compute", "instances", "start", name, "--zone", zone)
			return err
		},
	}
}

func orNone(s string) string {
	if s == "" {
		return "no identity"
	}
	return s
}

// gcpAccessSteps grant the service account read access to each secret
// (per secret, not project-wide).
func gcpAccessSteps(d *Deployment, g *GCP) []engine.Step {
	member := "serviceAccount:" + gcpServiceAccountEmail(g.c)
	var steps []engine.Step
	for _, item := range g.c.Secrets.Items {
		sid := secretID(g.c, item.Name)
		steps = append(steps, engine.Step{
			Name: "let the server read secret " + item.Name,
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				out, err := g.gcloud("secrets", "get-iam-policy", sid, "--format=json")
				if run.NotFound(err) || (err != nil && strings.Contains(err.Error(), "SERVICE_DISABLED")) {
					return engine.Missing, "after the secret is stored", nil
				}
				if err != nil {
					return 0, "", err
				}
				if hasBinding(out, "roles/secretmanager.secretAccessor", member) {
					return engine.Exists, "", nil
				}
				return engine.Missing, "Secret Accessor for the server's service account", nil
			},
			Apply: func() error {
				_, err := g.gcloud("secrets", "add-iam-policy-binding", sid, "--member", member, "--role", "roles/secretmanager.secretAccessor", "--condition=None")
				return err
			},
		})
	}
	return steps
}

func hasBinding(policyJSON, role, member string) bool {
	var p struct {
		Bindings []struct {
			Role    string   `json:"role"`
			Members []string `json:"members"`
		} `json:"bindings"`
	}
	if json.Unmarshal([]byte(policyJSON), &p) != nil {
		return false
	}
	for _, b := range p.Bindings {
		if b.Role == role {
			for _, m := range b.Members {
				if m == member {
					return true
				}
			}
		}
	}
	return false
}

// --- Azure: the VM's managed identity, allowed to read the Key Vault ---

func (z *Azure) identityStep() engine.Step {
	rg, name := z.c.Azure.ResourceGroup, z.c.Server.Name
	return engine.Step{
		Name: "server identity: managed identity for VM " + name,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			out, err := z.az("vm", "identity", "show", "--resource-group", rg, "--name", name, "--query", "principalId", "-o", "tsv")
			if run.NotFound(err) {
				return engine.Missing, "after the VM is created", nil
			}
			if err != nil {
				return 0, "", err
			}
			if z.principal = out; out != "" {
				return engine.Exists, "", nil
			}
			return engine.Missing, "system-assigned identity", nil
		},
		Apply: func() error {
			out, err := z.az("vm", "identity", "assign", "--resource-group", rg, "--name", name, "--query", "systemAssignedIdentity", "-o", "tsv")
			z.principal = out
			return err
		},
	}
}

func (z *Azure) vaultAccessStep() engine.Step {
	vault := z.c.Azure.KeyVault
	return engine.Step{
		Name: "let the server read secrets in Key Vault " + vault,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			if z.principal == "" {
				z.principal, _ = z.az("vm", "identity", "show", "--resource-group", z.c.Azure.ResourceGroup, "--name", z.c.Server.Name, "--query", "principalId", "-o", "tsv")
			}
			if z.principal == "" || !vaultExists(z.c) {
				return engine.Missing, "after the VM identity and the vault exist", nil
			}
			out, err := z.az("keyvault", "show", "--name", vault,
				"--query", "properties.accessPolicies[?objectId=='"+z.principal+"'].permissions.secrets[]", "-o", "tsv")
			if err != nil {
				return 0, "", err
			}
			if strings.Contains(out, "get") {
				return engine.Exists, "", nil
			}
			return engine.Missing, "get and list secrets, nothing else", nil
		},
		Apply: func() error {
			_, err := z.az("keyvault", "set-policy", "--name", vault, "--object-id", z.principal, "--secret-permissions", "get", "list", "-o", "none")
			return err
		},
	}
}

// insertAfter puts step right after the first step whose name starts with prefix.
func insertAfter(steps []engine.Step, prefix string, step engine.Step) []engine.Step {
	for i, s := range steps {
		if strings.HasPrefix(s.Name, prefix) {
			return append(steps[:i+1], append([]engine.Step{step}, steps[i+1:]...)...)
		}
	}
	return append(steps, step)
}

// accessSteps grant the server's identity read access to the stored
// secrets; they run after the secrets exist.
func (d *Deployment) accessSteps() []engine.Step {
	if !RuntimeSecrets(d.Cfg) {
		return nil
	}
	switch p := d.prov.(type) {
	case *GCP:
		return gcpAccessSteps(d, p)
	case *Azure:
		return []engine.Step{p.vaultAccessStep()}
	}
	return nil // AWS: the role's policy already covers <app>/<env>/*
}
