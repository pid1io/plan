package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestForgetAccessKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "credentials")
	orig := "[other]\naws_access_key_id = AKIAOTHER\naws_secret_access_key = keep\n\n[default]\naws_access_key_id = AKIAMINE\naws_secret_access_key = s3cret\n"
	os.WriteFile(p, []byte(orig), 0o600)

	if removed, err := forgetAccessKey(p, "default", "AKIADIFFERENT"); err != nil || removed {
		t.Fatalf("a different key must be left alone: %v %v", removed, err)
	}
	if removed, err := forgetAccessKey(p, "default", "AKIAMINE"); err != nil || !removed {
		t.Fatalf("removed = %v, %v", removed, err)
	}
	b, _ := os.ReadFile(p)
	want := "[other]\naws_access_key_id = AKIAOTHER\naws_secret_access_key = keep\n"
	if string(b) != want {
		t.Fatalf("got %q\nwant %q", b, want)
	}
}
