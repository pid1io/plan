package deploy

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetINISection(t *testing.T) {
	p := filepath.Join(t.TempDir(), "aws", "config")
	orig := "[default]\nregion = eu-west-1\n\n[profile work]\nregion = us-west-2\nsso_role_name = Old\ncli_pager =\n\n[sso-session other]\nsso_region = us-east-1\n"
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte(orig), 0o644)

	if err := setINISection(p, "profile work", [][2]string{{"sso_role_name", "deployablerepo"}, {"output", "json"}}); err != nil {
		t.Fatal(err)
	}
	if err := setINISection(p, "sso-session deployablerepo", [][2]string{{"sso_start_url", "https://d-1.awsapps.com/start"}}); err != nil {
		t.Fatal(err)
	}
	// Running again changes nothing.
	setINISection(p, "sso-session deployablerepo", [][2]string{{"sso_start_url", "https://d-1.awsapps.com/start"}})
	b, _ := os.ReadFile(p)
	want := "[default]\nregion = eu-west-1\n\n[profile work]\nregion = us-west-2\ncli_pager =\nsso_role_name = deployablerepo\noutput = json\n\n" +
		"[sso-session other]\nsso_region = us-east-1\n\n[sso-session deployablerepo]\nsso_start_url = https://d-1.awsapps.com/start\n"
	if string(b) != want {
		t.Errorf("got:\n%s\nwant:\n%s", b, want)
	}
	// A new file is created, owner-only.
	q := filepath.Join(t.TempDir(), "new", "config")
	if err := setINISection(q, "default", [][2]string{{"region", "us-east-1"}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(q); string(b) != "[default]\nregion = us-east-1\n" {
		t.Errorf("new file %q", b)
	}
}

func TestPortalAccountsAndRoles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-amz-sso_bearer_token") != "tok" {
			http.Error(w, `{"message":"Session token not found or invalid"}`, 401)
			return
		}
		switch r.URL.Path {
		case "/assignment/accounts":
			if r.URL.Query().Get("next_token") == "" {
				w.Write([]byte(`{"accountList":[{"accountId":"111111111111","accountName":"prod","emailAddress":"a@example.com"}],"nextToken":"n2"}`))
			} else {
				w.Write([]byte(`{"accountList":[{"accountId":"222222222222","accountName":"sandbox","emailAddress":"b@example.com"}]}`))
			}
		case "/assignment/roles":
			if r.URL.Query().Get("account_id") != "222222222222" {
				w.Write([]byte(`{"roleList":[]}`))
				return
			}
			w.Write([]byte(`{"roleList":[{"roleName":"ReadOnly"},{"roleName":"deployablerepo"},{"roleName":"AdministratorAccess"}]}`))
		}
	}))
	defer srv.Close()

	b := &byKind{answers: []string{"1", "1"}} // sandbox; then accept the default
	withBackend(t, b)
	p := portal{token: "tok", base: srv.URL}
	acct, err := p.pickAccount()
	if err != nil || acct != "222222222222" {
		t.Fatalf("account %q %v", acct, err)
	}
	role, err := p.pickRole(acct)
	if err != nil || role != "deployablerepo" {
		t.Fatalf("role %q %v", role, err)
	}
	if _, err := p.pickRole("111111111111"); err == nil || !strings.Contains(err.Error(), "deployablerepo permission set") {
		t.Errorf("no roles: %v", err)
	}
	if _, err := (portal{token: "bad", base: srv.URL}).accounts(); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("bad token: %v", err)
	}
}

func TestAskPortalURL(t *testing.T) {
	b := &byKind{answers: []string{"not a url", "d-1234567890.awsapps.com/start/#/"}}
	withBackend(t, b)
	got, err := askPortalURL()
	if err != nil || got != "https://d-1234567890.awsapps.com/start" {
		t.Fatalf("%q %v", got, err)
	}
	if !strings.Contains(strings.Join(b.printed, "\n"), "doesn't look like a portal URL") {
		t.Error("no warning for the bad URL")
	}
}

func TestSSOToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if _, err := ssoToken("deployablerepo"); err == nil {
		t.Fatal("no cache file should be an error")
	}
	sum := sha1.Sum([]byte("deployablerepo"))
	dir := filepath.Join(home, ".aws", "sso", "cache")
	os.MkdirAll(dir, 0o700)
	b, _ := json.Marshal(map[string]string{"accessToken": "tok", "region": "us-east-1"})
	os.WriteFile(filepath.Join(dir, hex.EncodeToString(sum[:])+".json"), b, 0o600)
	if tok, err := ssoToken("deployablerepo"); err != nil || tok != "tok" {
		t.Errorf("%q %v", tok, err)
	}
}
