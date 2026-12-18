// Package secrets generates strong secret values and stores them in a cloud
// secret manager. Values are never written to local files and never passed
// as command-line arguments (they would show up in `ps`); they travel over
// stdin to the provider CLI.
package secrets

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
)

// Kind is a generator the user can pick.
type Kind struct {
	ID          string
	Description string
	Gen         func() (string, error)
}

// Kinds lists the generators, in menu order.
var Kinds = []Kind{
	{"password", "Password: 24 chars, upper/lower/digits/symbols", func() (string, error) { return Password(24, true) }},
	{"alnum", "Password without symbols: 32 chars (safe in URLs and connection strings)", func() (string, error) { return Password(32, false) }},
	{"hex32", "Hex token, 128-bit (32 hex chars)", func() (string, error) { return Hex(16) }},
	{"hex64", "Hex token, 256-bit (64 hex chars), e.g. session/cookie keys", func() (string, error) { return Hex(32) }},
	{"token", "URL-safe base64 token, 256-bit (API keys, bearer tokens)", func() (string, error) { return Base64URL(32) }},
	{"jwt", "JWT HMAC (HS256/HS512) signing secret, 512-bit base64url", func() (string, error) { return Base64URL(64) }},
	{"aes256", "AES-256 encryption key, standard base64 (32 bytes)", AES256},
	{"uuid", "Random UUID v4", UUID},
	{"ed25519", "Ed25519 private key, PKCS#8 PEM (JWT EdDSA signing, etc.)", Ed25519PEM},
}

// KindByID finds a generator.
func KindByID(id string) (Kind, bool) {
	for _, k := range Kinds {
		if k.ID == id {
			return k, true
		}
	}
	return Kind{}, false
}

const (
	lower   = "abcdefghijkmnopqrstuvwxyz" // no l
	upper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"  // no I, O
	digits  = "23456789"                  // no 0, 1
	symbols = "!#%+-.:=?@^_~"             // no quotes, $, \, /, & or spaces: safe in .env, YAML and shells
)

func randInt(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, err
	}
	return int(v.Int64()), nil
}

// Password returns a random password with at least one character of every class.
func Password(n int, withSymbols bool) (string, error) {
	classes := []string{lower, upper, digits}
	if withSymbols {
		classes = append(classes, symbols)
	}
	if n < len(classes) {
		return "", fmt.Errorf("password length %d too short", n)
	}
	all := strings.Join(classes, "")
	out := make([]byte, n)
	for i := range out {
		set := all
		if i < len(classes) {
			set = classes[i]
		}
		j, err := randInt(len(set))
		if err != nil {
			return "", err
		}
		out[i] = set[j]
	}
	for i := len(out) - 1; i > 0; i-- { // Fisher-Yates so the guaranteed chars aren't at the front
		j, err := randInt(i + 1)
		if err != nil {
			return "", err
		}
		out[i], out[j] = out[j], out[i]
	}
	return string(out), nil
}

func randBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return b, err
}

// Hex returns n random bytes hex-encoded.
func Hex(n int) (string, error) {
	b, err := randBytes(n)
	return hex.EncodeToString(b), err
}

// Base64URL returns n random bytes, unpadded URL-safe base64.
func Base64URL(n int) (string, error) {
	b, err := randBytes(n)
	return base64.RawURLEncoding.EncodeToString(b), err
}

// AES256 returns a 32-byte key in standard base64.
func AES256() (string, error) {
	b, err := randBytes(32)
	return base64.StdEncoding.EncodeToString(b), err
}

// UUID returns a random version-4 UUID.
func UUID() (string, error) {
	b, err := randBytes(16)
	if err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// Ed25519PEM returns a new Ed25519 private key as PKCS#8 PEM.
func Ed25519PEM() (string, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}
