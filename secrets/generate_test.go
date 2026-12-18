package secrets

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"regexp"
	"strings"
	"testing"
)

func TestPasswordHasEveryClass(t *testing.T) {
	for i := 0; i < 200; i++ {
		p, err := Password(24, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != 24 {
			t.Fatalf("len %d", len(p))
		}
		for _, set := range []string{lower, upper, digits, symbols} {
			if !strings.ContainsAny(p, set) {
				t.Fatalf("%q missing a char from %q", p, set)
			}
		}
	}
	p, _ := Password(32, false)
	if strings.ContainsAny(p, symbols) {
		t.Fatalf("alnum password has symbols: %q", p)
	}
}

func TestEncodings(t *testing.T) {
	h, _ := Hex(32)
	if b, err := hex.DecodeString(h); err != nil || len(b) != 32 {
		t.Fatalf("hex: %q %v", h, err)
	}
	k, _ := AES256()
	if b, err := base64.StdEncoding.DecodeString(k); err != nil || len(b) != 32 {
		t.Fatalf("aes: %q %v", k, err)
	}
	u, _ := UUID()
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(u) {
		t.Fatalf("uuid %q", u)
	}
	pemStr, _ := Ed25519PEM()
	blk, _ := pem.Decode([]byte(pemStr))
	if blk == nil {
		t.Fatal("no pem block")
	}
	if _, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err != nil {
		t.Fatal(err)
	}
}

func TestEveryKindGenerates(t *testing.T) {
	a, b := map[string]string{}, map[string]string{}
	for _, k := range Kinds {
		v1, err := k.Gen()
		if err != nil || v1 == "" {
			t.Fatalf("%s: %v", k.ID, err)
		}
		v2, _ := k.Gen()
		a[k.ID], b[k.ID] = v1, v2
		if v1 == v2 {
			t.Fatalf("%s produced the same value twice", k.ID)
		}
	}
}
