package wizard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/ui"
)

func TestFetchPlan(t *testing.T) {
	// A plan as the web app sends it.
	const good = `# Deployment plan, made in the pid1 Plan web app.
environment: prod
app:
    name: notes
    runtime: go
    main: .
    port: 8080
    health_path: /
provider: hetzner
hosting: server
hetzner:
    location: hel1
server:
    name: notes-prod
    size: small
    arch: amd64
    ssh_key: ~/.ssh/id_ed25519
secrets:
    store: server
`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/apply/K7QX-2MPD":
			w.Header().Set("X-DR-Plan-Name", "My%20notes")
			w.Write([]byte(good))
		case "/api/apply/BROKEN":
			w.Write([]byte("provider: [nonsense"))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":"No plan has that code."}`))
		}
	}))
	defer srv.Close()

	b, name, err := FetchPlan(srv.URL, " K7QX-2MPD ")
	if err != nil || name != "My notes" || !strings.Contains(string(b), "hel1") {
		t.Fatalf("got %q %v", name, err)
	}
	if _, _, err := FetchPlan(srv.URL, "NOPE"); err == nil || err.Error() != "No plan has that code." {
		t.Fatalf("the web app's message should be shown as it is: %v", err)
	}
	if _, _, err := FetchPlan(srv.URL, "BROKEN"); err == nil || !strings.Contains(err.Error(), "can't apply") {
		t.Fatalf("a plan this version can't read must be refused: %v", err)
	}

	// Saved in the project, announced the first time; a different local copy
	// is replaced only when the user agrees.
	dir := t.TempDir()
	ans := &answers{queue: []string{"no"}}
	ui.Use(ans)
	defer ui.Use(nil)
	p, err := savePlan(dir, b)
	if err != nil || p != filepath.Join(dir, config.PlanFile) {
		t.Fatal(p, err)
	}
	if !strings.Contains(strings.Join(ans.printed, "\n"), "create: You're about to create the file deployablerepo.yaml") {
		t.Errorf("not announced: %v", ans.printed)
	}
	os.WriteFile(p, []byte("# edited\n"+string(b)), 0o644)
	if _, err := savePlan(dir, b); err == nil {
		t.Fatal("a different local plan must not be replaced without asking")
	}
}
