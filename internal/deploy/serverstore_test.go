//go:build !windows

package deploy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pid1io/plan/config"
)

func TestEnvFileRoundTrip(t *testing.T) {
	in := map[string]string{
		"PORT":        "8080",
		"QUOTES":      `say "hi" \ bye`,
		"PRIVATE_KEY": "-----BEGIN PRIVATE KEY-----\nMC4CAQ=\n-----END PRIVATE KEY-----",
		"EMPTY":       "",
		"EQUALS":      "a=b==",
	}
	out := ParseEnvFile(EnvFile(in))
	if len(out) != len(in) {
		t.Fatalf("got %d values, want %d: %q", len(out), len(in), out)
	}
	for k, v := range in {
		if out[k] != v {
			t.Errorf("%s: got %q, want %q", k, out[k], v)
		}
	}
}

// fakeSSH answers every ssh call by printing body: what `sudo cat` of the
// environment file would print on the server.
func fakeSSH(t *testing.T, body string) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "env"), []byte(body), 0o600)
	os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\ncat '"+filepath.Join(dir, "env")+"'\n"), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestServerStoreReadsBackFromTheServer(t *testing.T) {
	fakeSSH(t, EnvFile(map[string]string{"PORT": "8080", "DB_PASSWORD": "s3cret\"x", "LOG_LEVEL": "info"}))
	c := &config.Config{Provider: "ssh", App: config.App{Name: "web"}, Server: config.Server{User: "u"},
		Secrets: config.Secrets{Store: "server", Items: []config.Secret{{Name: "DB_PASSWORD"}, {Name: "API_TOKEN"}, {Name: "LOG_LEVEL"}}}}
	d := &Deployment{Cfg: c, Host: "203.0.113.9"}
	st := d.newStore()
	if ok, err := st.Exists("DB_PASSWORD"); !ok || err != nil {
		t.Fatalf("DB_PASSWORD on the server: %v %v", ok, err)
	}
	if v, _ := st.Get("DB_PASSWORD"); v != `s3cret"x` {
		t.Fatalf("value %q", v)
	}
	if ok, _ := st.Exists("API_TOKEN"); ok {
		t.Fatal("API_TOKEN isn't on the server yet")
	}
	if ok, _ := st.Exists("PORT"); ok {
		t.Fatal("only declared secrets are read back")
	}
	if err := st.Put("API_TOKEN", "t"); err != nil {
		t.Fatal(err)
	}
	if v, _ := st.Get("API_TOKEN"); v != "t" {
		t.Fatalf("API_TOKEN %q", v)
	}

	// A server that doesn't exist yet has nothing, and isn't contacted.
	d2 := &Deployment{Cfg: c}
	if ok, err := d2.newStore().Exists("DB_PASSWORD"); ok || err != nil {
		t.Fatalf("no server: %v %v", ok, err)
	}
}
