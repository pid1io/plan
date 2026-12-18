package tools

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDownloadVerifiesChecksum(t *testing.T) {
	body := []byte("tool bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	defer srv.Close()
	sum := sha256.Sum256(body)
	dir := t.TempDir()
	p, err := download(srv.URL+"/tool.zip", hex.EncodeToString(sum[:]), dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != string(body) {
		t.Fatal("content")
	}
	_, err = download(srv.URL+"/other.zip", strings.Repeat("0", 64), dir)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("want checksum error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "other.zip")); !os.IsNotExist(err) {
		t.Fatal("bad download should be deleted")
	}
}

func TestUnzipKeepsExecBitAndRejectsSlip(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.zip")
	f, _ := os.Create(good)
	zw := zip.NewWriter(f)
	h := &zip.FileHeader{Name: "pkg/bin/tool"}
	h.SetMode(0o755)
	w, _ := zw.CreateHeader(h)
	w.Write([]byte("#!/bin/sh\n"))
	zw.Close()
	f.Close()
	out := filepath.Join(dir, "out")
	if err := unzip(good, out); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(out, "pkg", "bin", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o100 == 0 {
		t.Fatal("exec bit lost")
	}

	bad := filepath.Join(dir, "bad.zip")
	f, _ = os.Create(bad)
	zw = zip.NewWriter(f)
	w, _ = zw.Create("../../evil")
	w.Write([]byte("x"))
	zw.Close()
	f.Close()
	if err := unzip(bad, filepath.Join(dir, "out2")); err == nil {
		t.Fatal("zip slip accepted")
	}
}

func TestUntgzSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "a.tar.gz")
	f, _ := os.Create(p)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "sdk/bin/real", Mode: 0o755, Size: 2, Typeflag: tar.TypeReg})
	tw.Write([]byte("hi"))
	tw.WriteHeader(&tar.Header{Name: "sdk/bin/link", Linkname: "real", Typeflag: tar.TypeSymlink})
	tw.Close()
	gz.Close()
	f.Close()
	out := filepath.Join(dir, "out")
	if err := untgz(p, out); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "sdk", "bin", "link")); err != nil || string(b) != "hi" {
		t.Fatalf("symlink: %q %v", b, err)
	}

	p2 := filepath.Join(dir, "evil.tar.gz")
	f, _ = os.Create(p2)
	gz = gzip.NewWriter(f)
	tw = tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "x", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
	tw.Close()
	gz.Close()
	f.Close()
	if err := untgz(p2, filepath.Join(dir, "out2")); err == nil {
		t.Fatal("escaping symlink accepted")
	}
}

func TestResolveUsesLaunchFile(t *testing.T) {
	Dir = t.TempDir()
	exe := filepath.Join(Dir, "az-1", "venv", "bin", "python")
	os.MkdirAll(filepath.Dir(exe), 0o755)
	os.WriteFile(exe, nil, 0o755)
	if err := writeLaunch("az", launch{Exe: rel(exe), Args: []string{"-m", "azure.cli"}, Env: map[string]string{"X": "{tools}/y"}}); err != nil {
		t.Fatal(err)
	}
	got, prefix, env, ok := Resolve("az")
	if !ok || got != exe || strings.Join(prefix, " ") != "-m azure.cli" || env[0] != "X="+Dir+"/y" {
		t.Fatalf("%v %v %v %v", got, prefix, env, ok)
	}
	if _, _, _, ok := Resolve("gcloud"); ok {
		t.Fatal("gcloud isn't installed")
	}
}

func TestGoVersionFromToolchainLine(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "go.mod"), []byte("module x\n\ngo 1.22\n\ntoolchain go1.23.4\n"), 0o644)
	if v, err := goVersionFor(d); err != nil || v != "1.23.4" {
		t.Fatalf("%q %v", v, err)
	}
	os.WriteFile(filepath.Join(d, "go.mod"), []byte("module x\n\ngo 1.24.2\n"), 0o644)
	if v, _ := goVersionFor(d); v != "1.24.2" {
		t.Fatalf("%q", v)
	}
	if !versionLess("1.22.9", "1.22.10") || versionLess("1.23.0", "1.22.10") {
		t.Fatal("versionLess")
	}
}

func TestEveryPlatformHasPins(t *testing.T) {
	for _, p := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64"} {
		for name, pins := range map[string]map[string]pin{"aws": awsPins, "gcloud": gcloudPins, "uv": uvPins} {
			if len(pins[p].sha256) != 64 {
				t.Errorf("%s has no pin for %s", name, p)
			}
		}
	}
}
