package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func put(t *testing.T, dir, name, body string) {
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetectGo(t *testing.T) {
	d := t.TempDir()
	put(t, d, "go.mod", "module github.com/acme/Order_Service\n\ngo 1.22\n")
	put(t, d, "internal/x/x.go", "package x\n")
	put(t, d, "cmd/tool/main.go", "package main\nfunc main(){}\n")
	put(t, d, "cmd/server/main.go", "package main\nimport \"net/http\"\nfunc main(){ http.ListenAndServe(\":9090\", nil) }\n")
	info := Detect(d)
	if info.Kind != "go" || info.Name != "order-service" || info.Main != "./cmd/server" || info.Port != 9090 {
		t.Fatalf("%+v", info)
	}
}

func TestDetectNode(t *testing.T) {
	d := t.TempDir()
	put(t, d, "package.json", `{"name":"@acme/web","scripts":{"start":"node server.js","build":"tsc"}}`)
	put(t, d, "server.js", "app.listen(4000)\n")
	info := Detect(d)
	if info.Kind != "node" || info.Name != "acme-web" || info.Start != "npm start" || info.Port != 4000 || info.Build != "npm ci && npm run build" {
		t.Fatalf("%+v", info)
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{"My App!": "my-app", "123": "app-123", "": "app-", "a__b": "a-b"} {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFindGoMains(t *testing.T) {
	d := t.TempDir()
	put(t, d, "go.mod", "module example.com/app\n")
	put(t, d, "main.go", "package main\n\nfunc main() {}\n")
	put(t, d, "cmd/migrate/main.go", "package main\n\nfunc main() {}\n")
	put(t, d, "cmd/api/main.go", "package main\n\nfunc main() {}\n")
	put(t, d, "tools/deep/nested/gen/main.go", "package main\n\nfunc main() {}\n")
	put(t, d, "scripts/gen.go", "//go:build ignore\n\npackage main\n\nfunc main() {}\n")
	put(t, d, "lib/lib.go", "package lib\n")
	put(t, d, "testonly/x_test.go", "package main\n\nfunc main() {}\n")
	put(t, d, "vendor/v/main.go", "package main\n\nfunc main() {}\n")
	put(t, d, ".hidden/main.go", "package main\n\nfunc main() {}\n")
	put(t, d, "other/go.mod", "module example.com/other\n")
	put(t, d, "other/main.go", "package main\n\nfunc main() {}\n")
	got := strings.Join(FindGoMains(d), " ")
	if got != ". ./cmd/api ./cmd/migrate ./tools/deep/nested/gen" {
		t.Errorf("got %q", got)
	}
	if Detect(d).Main != "." {
		t.Error("the module root should be the first guess")
	}
}

func TestDetectDockerfile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/web\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM golang:1.24\n# EXPOSE 1\n expose 9090\nEXPOSE 7000\n"), 0o644)
	info := Detect(dir)
	if info.Kind != "go" || info.Dockerfile != "Dockerfile" || info.DockerPort != 9090 {
		t.Fatalf("%+v", info)
	}
}

// The web app runs detection on a repository it downloaded, held in memory.
func TestDetectFS(t *testing.T) {
	fsys := fstest.MapFS{
		"go.mod":              {Data: []byte("module example.com/shop\n")},
		"cmd/api/main.go":     {Data: []byte("package main\nfunc main(){ _ = \":7070\" }\nvar a = http.Server{Addr: \":7070\"}\n")},
		"cmd/migrate/main.go": {Data: []byte("package main\nfunc main(){}\n")},
		"Dockerfile":          {Data: []byte("FROM scratch\nEXPOSE 7070\n")},
	}
	info := DetectFS(fsys, "Shop Repo")
	if info.Kind != "go" || info.Name != "shop" || info.Main != "./cmd/api" || len(info.Mains) != 2 || info.Port != 7070 || info.DockerPort != 7070 {
		t.Fatalf("%+v", info)
	}
	f := info.Fields()
	if f["main"] != "./cmd/api" || f["dockerfile"] != "Dockerfile" || f["dockerport"] != "7070" || f["port"] != "7070" || f["start"] != "" {
		t.Fatalf("%v", f)
	}
	if n := DetectFS(fstest.MapFS{}, "My Thing").Name; n != "my-thing" {
		t.Fatalf("fallback name %q", n)
	}
}
