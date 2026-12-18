// Package tools downloads the command-line tools pid1 Plan drives (the
// AWS, Google Cloud and Azure CLIs, and a Go toolchain) into a private folder,
// by default <project>/.deployablerepo/tools. Nothing is installed
// system-wide, nothing needs admin rights, and PATH is never touched: commands
// are launched by absolute path through run.Resolve.
//
// Every download is pinned to a version and checked against a SHA-256 that is
// either compiled in (manifest.go) or published by the vendor over HTTPS (Go).
package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// Dir is where tools live. Set by main; override with $PID1PLAN_TOOLS (or the older $DEPLOYABLEREPO_TOOLS)
// to share one copy between projects.
var Dir string

// SetProjectDir points Dir at <project>/.deployablerepo/tools unless the
// environment overrides it.
func SetProjectDir(project string) {
	if env := EnvDir(); env != "" {
		Dir, _ = filepath.Abs(env)
		return
	}
	abs, _ := filepath.Abs(project)
	Dir = filepath.Join(abs, ".deployablerepo", "tools")
}

// launch is how to start an installed tool. Paths are relative to Dir and
// env values may contain {tools}, so the folder can be moved.
type launch struct {
	Exe  string            `json:"exe"`
	Args []string          `json:"args,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
}

func launchFile(name string) string { return filepath.Join(Dir, name+".launch.json") }

func expand(s string) string { return strings.ReplaceAll(s, "{tools}", Dir) }

// Resolve returns how to run a command if it is installed in Dir. It is
// plugged into run.Resolve so every external command prefers the private copy.
func Resolve(name string) (exe string, prefix, env []string, ok bool) {
	if Dir == "" {
		return "", nil, nil, false
	}
	b, err := os.ReadFile(launchFile(name))
	if err != nil {
		return "", nil, nil, false
	}
	var l launch
	if json.Unmarshal(b, &l) != nil {
		return "", nil, nil, false
	}
	exe = filepath.Join(Dir, filepath.FromSlash(l.Exe))
	if _, err := os.Stat(exe); err != nil {
		return "", nil, nil, false
	}
	for _, a := range l.Args {
		prefix = append(prefix, expand(a))
	}
	for k, v := range l.Env {
		env = append(env, k+"="+expand(v))
	}
	return exe, prefix, env, true
}

func writeLaunch(name string, l launch) error {
	b, _ := json.MarshalIndent(l, "", "  ")
	return os.WriteFile(launchFile(name), b, 0o644)
}

// rel makes an absolute path under Dir relative, with forward slashes.
func rel(p string) string {
	r, err := filepath.Rel(Dir, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(r)
}

// Tool is something that can be installed privately.
type Tool struct {
	Name    string // command name: aws, gcloud, az, go
	Label   string
	Version string
	SizeMB  int // rough download size, for the prompt
	install func(dest string) (launch, error)
}

var registry = map[string]*Tool{}

func register(t *Tool) { registry[t.Name] = t }

// Lookup returns the installable tool for a command on this OS/arch.
func Lookup(name string) (*Tool, bool) {
	t, ok := registry[name]
	return t, ok && t.install != nil
}

// ErrUnsupported means there is no private build for this OS/arch.
var ErrUnsupported = errors.New("no private install available for " + runtime.GOOS + "/" + runtime.GOARCH)

// Install downloads and unpacks a tool into Dir. A half-finished install is
// never used: it is built in a temp folder and renamed into place at the end.
func Install(name string) error {
	t, ok := Lookup(name)
	if !ok {
		return ErrUnsupported
	}
	if Dir == "" {
		return errors.New("tools directory not set")
	}
	if err := os.MkdirAll(Dir, 0o755); err != nil {
		return err
	}
	ensureGitignore()
	final := filepath.Join(Dir, t.Name+"-"+t.Version)
	tmp := final + ".partial"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	ui.Step("installing %s %s into %s", t.Label, t.Version, ui.Dim(Dir))
	l, err := t.install(tmp)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("installing %s: %w", t.Label, err)
	}
	_ = os.RemoveAll(final)
	if err := os.Rename(tmp, final); err != nil {
		return err
	}
	// The installer reported paths inside tmp; point them at final.
	l.Exe = strings.Replace(l.Exe, filepath.Base(tmp), filepath.Base(final), 1)
	for i, a := range l.Args {
		l.Args[i] = strings.Replace(a, filepath.Base(tmp), filepath.Base(final), 1)
	}
	for k, v := range l.Env {
		l.Env[k] = strings.Replace(v, filepath.Base(tmp), filepath.Base(final), 1)
	}
	if err := writeLaunch(t.Name, l); err != nil {
		return err
	}
	removeOldVersions(t)
	ui.OK("%s %s installed (private to this project)", t.Label, t.Version)
	return nil
}

func removeOldVersions(t *Tool) {
	matches, _ := filepath.Glob(filepath.Join(Dir, t.Name+"-*"))
	keep := t.Name + "-" + t.Version
	for _, m := range matches {
		if b := filepath.Base(m); b != keep && !strings.HasSuffix(b, ".json") {
			if info, err := os.Stat(m); err == nil && info.IsDir() {
				_ = os.RemoveAll(m)
			}
		}
	}
}

// ensureGitignore keeps the tools folder out of git when it lives in the project.
func ensureGitignore() {
	stateDir := filepath.Dir(Dir)
	if filepath.Base(stateDir) != ".deployablerepo" {
		return
	}
	p := filepath.Join(stateDir, ".gitignore")
	if _, err := os.Stat(p); err == nil {
		return
	}
	_ = os.WriteFile(p, []byte("# Created by pid1 Plan: build output, logs and private tools.\n*\n"), 0o644)
}

func exeName(n string) string {
	if runtime.GOOS == "windows" {
		return n + ".exe"
	}
	return n
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// List prints what is installed privately (running each to prove it works)
// and what could be. It fails if an installed tool doesn't run.
func List() error {
	failed := false
	ui.Header("Private tools in %s", Dir)
	for _, name := range []string{"go", "aws", "gcloud", "az", "uv"} {
		t, ok := Lookup(name)
		exe, _, _, installed := Resolve(name)
		switch {
		case installed:
			args := map[string][]string{"go": {"version"}, "aws": {"--version"}, "gcloud": {"version"}, "az": {"version", "--output", "tsv"}, "uv": {"--version"}}[name]
			// Point the CLIs' config at a scratch folder so a version check
			// doesn't create ~/.azure or ~/.config/gcloud.
			probe := filepath.Join(Dir, ".probe")
			out, err := run.OutOpts(run.Opts{Env: []string{
				"AZURE_CONFIG_DIR=" + filepath.Join(probe, "azure"),
				"CLOUDSDK_CONFIG=" + filepath.Join(probe, "gcloud"),
			}}, name, args...)
			if err != nil {
				ui.Fail("%-7s %s: does not run: %v", name, exe, err)
				failed = true
				continue
			}
			ui.OK("%-7s %s  %s", name, firstLine(out), ui.Dim(exe))
		case ok:
			ver := t.Version
			if ver == "" {
				ver = "version from go.mod"
			}
			ui.Info("  %-7s not installed (%s %s, ~%d MB)", name, t.Label, ver, t.SizeMB)
		default:
			ui.Info("  %-7s not available for %s", name, platform)
		}
	}
	ui.Info("%s", ui.Dim("ssh comes from the operating system and is never downloaded."))
	if failed {
		return errors.New("some private tools don't run")
	}
	return nil
}

// InstallList installs a comma-separated list of tools ("all" for every one).
func InstallList(list, projectDir string) error {
	names := strings.Split(list, ",")
	if strings.TrimSpace(list) == "all" {
		names = []string{"go", "aws", "gcloud", "az"}
	}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if _, _, _, ok := Resolve(n); ok {
			ui.OK("%s already installed", n)
			continue
		}
		if n == "go" {
			v, err := goVersionFor(projectDir)
			if err != nil {
				return err
			}
			registry["go"].Version = v
		}
		if _, ok := Lookup(n); !ok {
			return fmt.Errorf("unknown or unsupported tool %q (choose from go, aws, gcloud, az)", n)
		}
		if err := Install(n); err != nil {
			return err
		}
	}
	return nil
}

// EnvDir is the tools folder set in the environment, if any.
func EnvDir() string {
	if v := os.Getenv("PID1PLAN_TOOLS"); v != "" {
		return v
	}
	return os.Getenv("DEPLOYABLEREPO_TOOLS")
}
