//go:build !windows

package wizard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/ui"
)

// fakeGcloud puts a gcloud on PATH that answers from the cases given and
// logs every call.
func fakeGcloud(t *testing.T, cases string) string {
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"$*\" >> \"" + dir + "/calls.log\"\ncase \"$*\" in\n" + cases + "\n*) echo \"unexpected $*\" >&2; exit 2;;\nesac\n"
	os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func calls(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "calls.log"))
	return string(b)
}

// A plan that asks for a new project gets it created, announced, and
// linked to the only billing account after asking which.
func TestEnsureGCPProjectCreatesIt(t *testing.T) {
	dir := fakeGcloud(t, `"projects describe fresh-id-123"*) echo "ERROR: not found" >&2; exit 1;;
"projects create fresh-id-123"*) echo "Create in progress" >&2;;
"billing projects describe"*) echo False;;
"billing accounts list"*) printf 'billingAccounts/0X0X0X-0X0X0X-0X0X0X\tMy billing\n';;
"billing projects link fresh-id-123 --billing-account=0X0X0X-0X0X0X-0X0X0X") ;;`)
	a := &answers{queue: []string{"0"}} // the billing account
	ui.Use(a)
	defer ui.Use(nil)
	c := &config.Config{App: config.App{Name: "web"}, GCP: &config.GCP{Project: "fresh-id-123", CreateProject: true}}
	if err := ensureGCPProject(c); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(a.printed, "\n")
	if !strings.Contains(all, `create: You're about to create a Google Cloud project "fresh-id-123"`) {
		t.Errorf("the project wasn't announced:\n%s", all)
	}
	if !strings.Contains(calls(dir), "billing projects link fresh-id-123") {
		t.Errorf("billing wasn't linked:\n%s", calls(dir))
	}
}

// An existing project that isn't there is an error that says what to do,
// and nothing is created.
func TestEnsureGCPProjectMissing(t *testing.T) {
	dir := fakeGcloud(t, `"projects describe typo-proj-1"*) echo "ERROR: not found" >&2; exit 1;;`)
	ui.Use(&answers{})
	defer ui.Use(nil)
	c := &config.Config{App: config.App{Name: "web"}, GCP: &config.GCP{Project: "typo-proj-1"}}
	err := ensureGCPProject(c)
	if err == nil || !strings.Contains(err.Error(), "web app") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(calls(dir), "create") {
		t.Error("nothing should be created for an existing project that isn't there")
	}
}

func TestEnsureGCPProjectTakenID(t *testing.T) {
	fakeGcloud(t, `"projects describe taken-id-123"*) exit 1;;
"projects create taken-id-123"*) echo "ERROR: (gcloud.projects.create) Project creation failed. The project ID you specified is already in use by another project. Please try an alternative ID." >&2; exit 1;;`)
	ui.Use(&answers{})
	defer ui.Use(nil)
	c := &config.Config{App: config.App{Name: "web"}, GCP: &config.GCP{Project: "taken-id-123", CreateProject: true}}
	err := ensureGCPProject(c)
	if err == nil || !strings.Contains(err.Error(), "already in use") || !strings.Contains(err.Error(), "try another one") {
		t.Fatalf("err = %v", err)
	}
}
