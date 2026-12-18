package deploy

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/ui"
)

// memStore is a secret store in memory.
type memStore struct{ vals map[string]string }

func (m *memStore) Describe() string { return "the test store" }
func (m *memStore) Exists(n string) (bool, error) {
	_, ok := m.vals[n]
	return ok, nil
}
func (m *memStore) Get(n string) (string, error) { return m.vals[n], nil }
func (m *memStore) Put(n, v string) error        { m.vals[n] = v; return nil }

// byKind answers prompts from a queue, recording each prompt and message.
type byKind struct {
	answers []string
	asked   []string
	printed []string
}

func (b *byKind) Print(level, msg string) { b.printed = append(b.printed, level+": "+msg) }
func (b *byKind) Reveal(string, string)   {}
func (b *byKind) Roadmap([]string)        {}
func (b *byKind) Ask(p ui.Prompt) string {
	b.asked = append(b.asked, p.Kind+": "+p.Question)
	if len(b.answers) == 0 {
		panic("unexpected prompt " + p.Question)
	}
	a := b.answers[0]
	b.answers = b.answers[1:]
	return a
}

func secretsCfg(store string) *config.Config {
	return &config.Config{
		Provider:    "aws",
		Environment: "dev",
		App:         config.App{Name: "web"},
		AWS:         &config.AWS{Region: "eu-west-1"},
		Secrets: config.Secrets{Store: store, Items: []config.Secret{
			{Name: "DB_PASSWORD"}, {Name: "API_KEY"}, {Name: "NEW_ONE"},
		}},
	}
}

func TestReviewSecretsKeepAll(t *testing.T) {
	b := &byKind{answers: []string{"yes"}}
	withBackend(t, b)
	st := &memStore{vals: map[string]string{"DB_PASSWORD": "old", "API_KEY": "old"}}
	d := &Deployment{Cfg: secretsCfg("aws"), Store: st}
	if err := d.reviewSecrets(Options{}); err != nil {
		t.Fatal(err)
	}
	if len(b.asked) != 1 || len(d.replace) != 0 {
		t.Fatalf("asked %v, replace %v", b.asked, d.replace)
	}
	all := strings.Join(b.printed, "\n")
	if !strings.Contains(all, "DB_PASSWORD, API_KEY") || strings.Contains(all, "NEW_ONE") {
		t.Errorf("should list only the stored secrets:\n%s", all)
	}
	// Stored ones are kept by the plan; the missing one will be asked for.
	steps := d.secretSteps()
	for i, want := range []engine.Status{engine.Exists, engine.Exists, engine.Missing} {
		st, _, _ := steps[i].Check()
		if st != want {
			t.Errorf("%s: %d, want %d", steps[i].Name, st, want)
		}
	}
}

func TestReviewSecretsReplaceWarnsThenOverwrites(t *testing.T) {
	b := &byKind{answers: []string{
		"no",              // keep all? no
		"1",               // DB_PASSWORD: replace
		"yes",             // really overwrite? yes
		"0",               // type a value
		"new-db-password", // the value (the browser confirms it itself)
		"1",               // API_KEY: replace
		"no",              // ...changed my mind
	}}
	withBackend(t, b)
	st := &memStore{vals: map[string]string{"DB_PASSWORD": "old", "API_KEY": "old-key"}}
	d := &Deployment{Cfg: secretsCfg("aws"), Store: st}
	if err := d.reviewSecrets(Options{}); err != nil {
		t.Fatalf("%v (asked %v)", err, b.asked)
	}
	all := strings.Join(b.printed, "\n")
	if !strings.Contains(all, "overwrites its current value") {
		t.Errorf("no overwrite warning:\n%s", all)
	}
	if st.vals["DB_PASSWORD"] != "old" {
		t.Fatal("nothing may be written before the plan is applied")
	}
	steps := d.secretSteps()
	if s, detail, _ := steps[0].Check(); s != engine.Always || !strings.Contains(detail, "overwrite") {
		t.Errorf("DB_PASSWORD plan: %d %s", s, detail)
	}
	if s, _, _ := steps[1].Check(); s != engine.Exists {
		t.Errorf("API_KEY should be kept, got %d", s)
	}
	if err := steps[0].Apply(); err != nil {
		t.Fatal(err)
	}
	if st.vals["DB_PASSWORD"] != "new-db-password" || st.vals["API_KEY"] != "old-key" {
		t.Errorf("store = %v", st.vals)
	}
}

func TestReviewSecretsNeverAsksUnattended(t *testing.T) {
	withBackend(t, &byKind{}) // panics on any prompt
	d := &Deployment{Cfg: secretsCfg("aws"), Store: &memStore{vals: map[string]string{"DB_PASSWORD": "x"}}}
	for _, o := range []Options{{Yes: true}, {PlanOnly: true}} {
		if err := d.reviewSecrets(o); err != nil || d.replace != nil {
			t.Errorf("%+v: %v %v", o, err, d.replace)
		}
	}
}

func TestRuntimeSecrets(t *testing.T) {
	for _, tc := range []struct {
		provider, store string
		want            bool
	}{{"aws", "aws", true}, {"gcp", "gcp", true}, {"azure", "azure", true}, {"aws", "gcp", false}, {"ssh", "aws", false}, {"aws", "prompt", false}} {
		c := secretsCfg(tc.store)
		c.Provider = tc.provider
		if got := RuntimeSecrets(c); got != tc.want {
			t.Errorf("%s/%s = %v", tc.provider, tc.store, got)
		}
	}
	c := secretsCfg("aws")
	c.Secrets.Items = nil
	if RuntimeSecrets(c) {
		t.Error("no secrets, no loader")
	}
}

func TestLoaderConfigHasNoValues(t *testing.T) {
	c := secretsCfg("aws")
	var v struct {
		Provider, Region string
		Secrets          []struct{ Env, ID string }
	}
	if err := json.Unmarshal([]byte(loaderConfig(c)), &v); err != nil {
		t.Fatal(err)
	}
	if v.Provider != "aws" || v.Region != "eu-west-1" || len(v.Secrets) != 3 || v.Secrets[0].ID != "web/dev/DB_PASSWORD" {
		t.Errorf("%+v", v)
	}
	c.Provider, c.Secrets.Store, c.Azure = "azure", "azure", &config.Azure{KeyVault: "kv-web"}
	if s := loaderConfig(c); !strings.Contains(s, `"vault": "kv-web"`) || !strings.Contains(s, `"id": "db-password"`) {
		t.Errorf("azure config:\n%s", s)
	}
}

func TestIdentityNames(t *testing.T) {
	c := secretsCfg("gcp")
	c.App.Name = "a-really-long-application-name"
	c.GCP = &config.GCP{Project: "p"}
	if id := gcpServiceAccount(c); len(id) > 30 || strings.HasSuffix(id, "-") || !strings.HasPrefix(id, "dr-") {
		t.Errorf("service account id %q", id)
	}
	if awsRoleName(secretsCfg("aws")) != "deployablerepo-web-dev" {
		t.Error("role name must start with deployablerepo- to match the deployer policy")
	}
	p := awsReadPolicy(secretsCfg("aws"))
	if !strings.Contains(p, `"arn:aws:secretsmanager:eu-west-1:*:secret:web/dev/*"`) || strings.Contains(p, "PutSecretValue") {
		t.Errorf("policy %s", p)
	}
	var doc map[string]any
	if json.Unmarshal([]byte(AWSDeployerPolicy), &doc) != nil {
		t.Error("deployer policy is not valid JSON")
	}
}

func TestHasBinding(t *testing.T) {
	pol := `{"bindings":[{"role":"roles/secretmanager.secretAccessor","members":["serviceAccount:a@p.iam.gserviceaccount.com"]}]}`
	if !hasBinding(pol, "roles/secretmanager.secretAccessor", "serviceAccount:a@p.iam.gserviceaccount.com") {
		t.Error("binding not found")
	}
	if hasBinding(pol, "roles/secretmanager.admin", "serviceAccount:a@p.iam.gserviceaccount.com") || hasBinding("{}", "x", "y") {
		t.Error("false positive")
	}
}

func TestBuildLoader(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a binary")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no Go on PATH")
	}
	bin, cleanup, err := buildLoader(t.TempDir(), "amd64")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if !strings.HasSuffix(bin, "dr-secrets") {
		t.Error(bin)
	}
}
