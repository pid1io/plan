// Package project looks at a project's files and guesses what kind of app
// it is and how to build and start it: the folder pid1plan runs in, or a
// repository the pid1 Plan web app reads from GitHub or GitLab. Both use the
// same rules, through DetectFS.
package project

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Info is what detection found. Everything is a suggestion the user can override.
type Info struct {
	Kind     string // go, node, python or unknown
	Name     string
	Main     string   // Go package to build, e.g. "." or "./cmd/server"
	Mains    []string // every package with func main, best guess first
	Port     int
	Build    string // shell build command for non-Go runtimes
	Start    string // shell start command for non-Go runtimes
	Packages []string
	// Dockerfile is the project's Dockerfile (or Containerfile), if it has one.
	Dockerfile string
	DockerPort int // the first port it EXPOSEs, or 0
}

var (
	goPortRe   = regexp.MustCompile(`(?:Addr:\s*|Listen(?:AndServe)?(?:TLS)?\(\s*(?:"tcp",\s*)?)"[^"]*:(\d{2,5})"`)
	goPortRe2  = regexp.MustCompile(`"(?:0\.0\.0\.0|localhost|127\.0\.0\.1)?:(\d{4,5})"`)
	jsPortRe   = regexp.MustCompile(`(?:listen\(\s*|PORT\s*\|\|\s*)(\d{4,5})`)
	pyPortRe   = regexp.MustCompile(`port\s*=\s*(\d{4,5})`)
	nameCleanR = regexp.MustCompile(`[^a-z0-9-]+`)
)

// SafeName turns anything into a name usable for a Linux user, systemd unit,
// cloud resource and mDNS label: lowercase letters, digits and dashes.
func SafeName(s string) string {
	s = strings.ToLower(s)
	s = nameCleanR.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		s = "app-" + s
	}
	if len(s) > 30 {
		s = strings.TrimRight(s[:30], "-")
	}
	return s
}

// Detect inspects dir.
func Detect(dir string) Info {
	abs, _ := filepath.Abs(dir)
	return DetectFS(os.DirFS(dir), filepath.Base(abs))
}

// DetectFS inspects the project whose top folder is fsys. name is the
// fallback app name, such as the folder or repository name; files that
// name the project (go.mod, package.json) take precedence.
func DetectFS(fsys fs.FS, name string) Info {
	info := Info{Kind: "unknown", Name: SafeName(name), Port: 8080}
	for _, f := range []string{"Dockerfile", "Containerfile"} {
		if st, err := fs.Stat(fsys, f); err == nil && st.Mode().IsRegular() {
			info.Dockerfile = f
			info.DockerPort = exposedPort(fsys, f)
			break
		}
	}

	if b, err := fs.ReadFile(fsys, "go.mod"); err == nil {
		info.Kind = "go"
		for _, line := range strings.Split(string(b), "\n") {
			if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
				info.Name = SafeName(path.Base(f[1]))
			}
		}
		info.Mains = findGoMains(fsys)
		info.Main = "."
		if len(info.Mains) > 0 {
			info.Main = info.Mains[0]
		}
		if p := scanPort(fsys, ".go", goPortRe, goPortRe2); p > 0 {
			info.Port = p
		}
		return info
	}

	if b, err := fs.ReadFile(fsys, "package.json"); err == nil {
		info.Kind = "node"
		info.Port = 3000
		var pkg struct {
			Name    string            `json:"name"`
			Main    string            `json:"main"`
			Scripts map[string]string `json:"scripts"`
		}
		_ = json.Unmarshal(b, &pkg)
		if pkg.Name != "" {
			info.Name = SafeName(pkg.Name)
		}
		info.Build = "npm ci"
		if _, ok := pkg.Scripts["build"]; ok {
			info.Build += " && npm run build"
		}
		switch {
		case pkg.Scripts["start"] != "":
			info.Start = "npm start"
		case pkg.Main != "":
			info.Start = "node " + pkg.Main
		default:
			info.Start = "node index.js"
		}
		info.Packages = []string{"nodejs", "npm"}
		if p := scanPort(fsys, ".js", jsPortRe); p > 0 {
			info.Port = p
		}
		return info
	}

	for _, f := range []string{"requirements.txt", "pyproject.toml"} {
		if _, err := fs.Stat(fsys, f); err == nil {
			info.Kind = "python"
			info.Port = 8000
			info.Packages = []string{"python3", "python3-venv", "python3-pip"}
			if f == "requirements.txt" {
				info.Build = "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt"
			} else {
				info.Build = "python3 -m venv .venv && .venv/bin/pip install ."
			}
			for _, m := range []string{"app.py", "main.py", "server.py", "manage.py"} {
				if _, err := fs.Stat(fsys, m); err == nil {
					info.Start = ".venv/bin/python " + m
					if m == "manage.py" {
						info.Start += " runserver 0.0.0.0:$PORT"
					}
					break
				}
			}
			if p := scanPort(fsys, ".py", pyPortRe); p > 0 {
				info.Port = p
			}
			return info
		}
	}
	return info
}

// Fields is what was found, in the form the web app's new-plan link and
// its repository reader use: the same keys, so both fill in a plan the
// same way.
func (info Info) Fields() map[string]string {
	f := map[string]string{"name": info.Name, "kind": info.Kind, "port": strconv.Itoa(info.Port)}
	if info.Kind == "go" && info.Main != "" {
		f["main"] = info.Main
	}
	if info.Kind != "go" {
		f["build"] = info.Build
		f["start"] = info.Start
		f["packages"] = strings.Join(info.Packages, " ")
	}
	if info.Dockerfile != "" {
		f["dockerfile"] = info.Dockerfile
		if info.DockerPort > 0 {
			f["dockerport"] = strconv.Itoa(info.DockerPort)
		}
	}
	return f
}

var (
	pkgMainRe  = regexp.MustCompile(`(?m)^package main\b`)
	funcMainRe = regexp.MustCompile(`(?m)^func main\(\)`)
	ignoreRe   = regexp.MustCompile(`(?m)^//go:build ignore\b`)
)

// isMainPkg reports whether dir holds a buildable command: package main
// with a func main, not counting tests or `//go:build ignore` scripts.
func isMainPkg(fsys fs.FS, dir string) bool {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return false
	}
	pkg, fn := false, false
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil || ignoreRe.Match(b) || !pkgMainRe.Match(b) {
			continue
		}
		pkg = true
		fn = fn || funcMainRe.Match(b)
	}
	return pkg && fn
}

// FindGoMains lists every package under dir that has a func main, as
// "./"-relative import paths, best guess first: the module root, then
// anything that looks like a server, then the rest in path order. Hidden
// directories, vendor, testdata, node_modules and nested modules are skipped.
func FindGoMains(dir string) []string { return findGoMains(os.DirFS(dir)) }

func findGoMains(fsys fs.FS) []string {
	var found []string
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p != "." {
			n := d.Name()
			if strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") || n == "vendor" || n == "testdata" || n == "node_modules" {
				return fs.SkipDir
			}
			if _, err := fs.Stat(fsys, path.Join(p, "go.mod")); err == nil {
				return fs.SkipDir // another module: not built from here
			}
		}
		if isMainPkg(fsys, p) {
			if p == "." {
				found = append(found, ".")
			} else {
				found = append(found, "./"+p)
			}
		}
		return nil
	})
	rank := func(f string) int {
		switch {
		case f == ".":
			return 0
		case strings.Contains(f, "server") || strings.Contains(f, "api") || strings.Contains(f, "web"):
			return 1
		}
		return 2
	}
	sort.SliceStable(found, func(i, j int) bool { return rank(found[i]) < rank(found[j]) })
	return found
}

func scanPort(fsys fs.FS, ext string, res ...*regexp.Regexp) int {
	counts := map[int]int{}
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			n := d.Name()
			if p != "." && (strings.HasPrefix(n, ".") || n == "node_modules" || n == "vendor" || n == "testdata" || n == "dist") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ext) || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil
		}
		for _, re := range res {
			for _, m := range re.FindAllSubmatch(b, -1) {
				if n, err := strconv.Atoi(string(m[1])); err == nil && n > 0 && n < 65536 {
					counts[n]++
				}
			}
			if len(counts) > 0 {
				break
			}
		}
		return nil
	})
	best, bestN := 0, 0
	for p, n := range counts {
		if n > bestN || (n == bestN && p < best) {
			best, bestN = p, n
		}
	}
	return best
}

var exposeRe = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(\d{2,5})`)

// exposedPort is the first port a Dockerfile EXPOSEs, or 0.
func exposedPort(fsys fs.FS, name string) int {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return 0
	}
	if m := exposeRe.FindSubmatch(b); m != nil {
		p, _ := strconv.Atoi(string(m[1]))
		return p
	}
	return 0
}
