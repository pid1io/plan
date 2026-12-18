//go:build !windows

package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGcloud is a gcloud whose configured account has expired until the
// user signs in again.
func fakeGcloud(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/sh
echo "$*" >> "` + dir + `/calls.log"
case "$*" in
"auth list"*) echo alex@example.com;;
"auth print-access-token"*) [ -f "` + dir + `/fresh" ] && { echo ya29.token; exit 0; }
  echo "ERROR: (gcloud.auth.print-access-token) There was a problem refreshing your current auth tokens: Reauthentication failed. cannot prompt during non-interactive execution." >&2; exit 1;;
"auth login"*) touch "` + dir + `/fresh";;
*) echo "unexpected $*" >&2; exit 2;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestExpiredSignInAsksToSignInAgain(t *testing.T) {
	dir := fakeGcloud(t)
	b := &byKind{answers: []string{"0"}} // "Sign in with your Google account in the browser"
	withBackend(t, b)
	cli := GCPCLI()

	if _, ok := cli.SignedIn(); ok {
		t.Fatal("an expired sign-in must not count as signed in")
	}
	fresh, err := startingPoint(cli)
	if err != nil || fresh {
		t.Fatalf("expired sign-in should go to signing in again, not the new-account checklist: fresh=%v err=%v", fresh, err)
	}
	if len(b.asked) != 0 {
		t.Errorf("no question expected yet, got %v", b.asked)
	}
	if err := cli.SignIn(); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(b.printed, "\n")
	if !strings.Contains(all, "the sign-in for alex@example.com has expired") {
		t.Errorf("expected an expiry message:\n%s", all)
	}
	if strings.Contains(all, "ya29") {
		t.Error("the access token must never be shown")
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls.log"))
	if !strings.Contains(string(calls), "auth login") {
		t.Errorf("gcloud auth login was not run:\n%s", calls)
	}
	if _, ok := cli.SignedIn(); !ok {
		t.Error("signed in after logging in again")
	}
}
