package tools

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/pid1io/plan/internal/ui"
)

var platform = runtime.GOOS + "/" + runtime.GOARCH

func init() {
	if _, ok := awsPins[platform]; ok {
		register(&Tool{Name: "aws", Label: "AWS CLI", Version: awsVersion, SizeMB: 75, install: installAWS})
	}
	if _, ok := gcloudPins[platform]; ok {
		register(&Tool{Name: "gcloud", Label: "Google Cloud CLI", Version: gcloudVersion, SizeMB: 90, install: installGcloud})
	}
	if _, ok := uvPins[platform]; ok {
		register(&Tool{Name: "uv", Label: "uv (Python manager)", Version: uvVersion, SizeMB: 20, install: installUV})
		register(&Tool{Name: "az", Label: "Azure CLI", Version: azVersion, SizeMB: 150, install: installAz})
	}
	register(&Tool{Name: "go", Label: "Go toolchain", SizeMB: 75, install: installGo})
}

// ---- AWS CLI ----

func installAWS(dest string) (launch, error) {
	p := awsPins[platform]
	file, err := download(p.url, p.sha256, dest)
	if err != nil {
		return launch{}, err
	}
	defer os.Remove(file)
	var exe string
	switch runtime.GOOS {
	case "linux":
		// The zip's aws/dist folder is a self-contained build; the bundled
		// install script would only copy it elsewhere and needs root by default.
		if err := extract(file, dest); err != nil {
			return launch{}, err
		}
		exe = filepath.Join(dest, "aws", "dist", "aws")
	case "darwin":
		// Unpack the .pkg without installing it (no admin needed).
		out := filepath.Join(dest, "pkg")
		if b, err := exec.Command("pkgutil", "--expand-full", file, out).CombinedOutput(); err != nil {
			return launch{}, fmt.Errorf("pkgutil: %v: %s", err, b)
		}
		if exe, err = findFile(out, "aws"); err != nil {
			return launch{}, err
		}
	case "windows":
		// An "administrative install" just extracts the MSI's files; no admin needed.
		out := filepath.Join(dest, "msi")
		if b, err := exec.Command("msiexec", "/a", file, "/qn", "TARGETDIR="+out).CombinedOutput(); err != nil {
			return launch{}, fmt.Errorf("msiexec: %v: %s", err, b)
		}
		if exe, err = findFile(out, "aws.exe"); err != nil {
			return launch{}, err
		}
	}
	return launch{Exe: rel(exe)}, nil
}

// ---- Google Cloud CLI ----

func installGcloud(dest string) (launch, error) {
	p := gcloudPins[platform]
	file, err := download(p.url, p.sha256, dest)
	if err != nil {
		return launch{}, err
	}
	defer os.Remove(file)
	if err := extract(file, dest); err != nil {
		return launch{}, err
	}
	l := launch{Env: map[string]string{
		"CLOUDSDK_COMPONENT_MANAGER_DISABLE_UPDATE_CHECK": "1", // updates come from pid1 Plan's pins
	}}
	bin := filepath.Join(dest, "google-cloud-sdk", "bin")
	if runtime.GOOS == "windows" {
		l.Exe = rel(filepath.Join(bin, "gcloud.cmd")) // Python is bundled
	} else {
		l.Exe = rel(filepath.Join(bin, "gcloud")) // Linux archives bundle Python
	}
	if runtime.GOOS == "darwin" { // macOS archives don't: use a private one
		py, err := managedPython()
		if err != nil {
			return launch{}, err
		}
		l.Env["CLOUDSDK_PYTHON"] = "{tools}/" + rel(py)
	}
	return l, nil
}

// ---- uv and a private Python ----

func installUV(dest string) (launch, error) {
	p := uvPins[platform]
	file, err := download(p.url, p.sha256, dest)
	if err != nil {
		return launch{}, err
	}
	defer os.Remove(file)
	if err := extract(file, dest); err != nil {
		return launch{}, err
	}
	exe, err := findFile(dest, exeName("uv"))
	if err != nil {
		return launch{}, err
	}
	return launch{Exe: rel(exe)}, nil
}

// uv runs the private uv with everything it writes kept inside Dir and the
// user's own uv/pip configuration ignored.
func uv(args ...string) (string, error) {
	exe, _, _, ok := Resolve("uv")
	if !ok {
		if err := Install("uv"); err != nil {
			return "", err
		}
		exe, _, _, _ = Resolve("uv")
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(),
		"UV_PYTHON_INSTALL_DIR="+filepath.Join(Dir, "python"),
		"UV_CACHE_DIR="+filepath.Join(Dir, ".uv-cache"),
		"UV_PYTHON_PREFERENCE=only-managed",
		"UV_LINK_MODE=copy",
		"UV_NO_CONFIG=1",
		"PIP_CONFIG_FILE="+os.DevNull,
	)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr // uv shows its own progress
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func managedPython() (string, error) {
	ui.Info("getting a private Python %s (via uv)", pythonVersion)
	if _, err := uv("python", "install", pythonVersion); err != nil {
		return "", fmt.Errorf("uv python install: %w", err)
	}
	py, err := uv("python", "find", pythonVersion)
	if err != nil || py == "" {
		return "", fmt.Errorf("uv python find: %v", err)
	}
	return py, nil
}

// ---- Azure CLI ----

func installAz(dest string) (launch, error) {
	if runtime.GOOS == "windows" {
		file, err := download(azWindowsPin.url, azWindowsPin.sha256, dest)
		if err != nil {
			return launch{}, err
		}
		defer os.Remove(file)
		if err := extract(file, dest); err != nil {
			return launch{}, err
		}
		// Same as the zip's bin\az.cmd, without going through cmd.exe.
		return launch{Exe: rel(filepath.Join(dest, "python.exe")), Args: []string{"-IBm", "azure.cli"},
			Env: map[string]string{"AZ_INSTALLER": "ZIP"}}, nil
	}
	venv := filepath.Join(dest, "venv")
	ui.Info("installing azure-cli %s into a private Python environment (this takes a few minutes)", azVersion)
	if _, err := uv("venv", venv, "--python", pythonVersion); err != nil {
		return launch{}, fmt.Errorf("uv venv: %w", err)
	}
	py := filepath.Join(venv, "bin", "python")
	if _, err := uv("pip", "install", "--python", py, "azure-cli=="+azVersion); err != nil {
		return launch{}, fmt.Errorf("installing azure-cli: %w", err)
	}
	_ = os.RemoveAll(filepath.Join(Dir, ".uv-cache")) // packages were copied, the cache is just disk use
	return launch{Exe: rel(py), Args: []string{"-m", "azure.cli"}}, nil
}

// ---- Go toolchain ----

// EnsureGo makes sure a Go toolchain new enough for the project's go.mod is
// available, offering to download one privately if `go` isn't installed.
func EnsureGo(projectDir string, has func(string) bool) error {
	if has("go") {
		return nil
	}
	want, err := goVersionFor(projectDir)
	if err != nil {
		return err
	}
	registry["go"].Version = want
	ui.Warn("Go is not installed; it's needed to build this project")
	if !Offer("go") {
		return fmt.Errorf("go is required: install it from https://go.dev/dl/")
	}
	return nil
}

type goRelease struct {
	Version string `json:"version"`
	Stable  bool   `json:"stable"`
	Files   []struct {
		Filename string `json:"filename"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
		SHA256   string `json:"sha256"`
		Kind     string `json:"kind"`
	} `json:"files"`
}

func goReleases() ([]goRelease, error) {
	resp, err := client.Get("https://go.dev/dl/?mode=json&include=all")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var rels []goRelease
	return rels, json.NewDecoder(resp.Body).Decode(&rels)
}

// goVersionFor picks the toolchain from go.mod: its toolchain line, else its
// go line (newest patch release if the line has none), else the latest stable.
func goVersionFor(dir string) (string, error) {
	var goLine, toolchain string
	if f, err := os.Open(filepath.Join(dir, "go.mod")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fl := strings.Fields(sc.Text())
			if len(fl) == 2 && fl[0] == "go" {
				goLine = fl[1]
			}
			if len(fl) == 2 && fl[0] == "toolchain" {
				toolchain = strings.TrimPrefix(fl[1], "go")
			}
		}
		f.Close()
	}
	if toolchain != "" && toolchain != "default" {
		return toolchain, nil
	}
	if strings.Count(goLine, ".") >= 2 {
		return goLine, nil
	}
	rels, err := goReleases()
	if err != nil {
		return "", fmt.Errorf("listing Go releases: %w", err)
	}
	var cands []string
	for _, r := range rels {
		v := strings.TrimPrefix(r.Version, "go")
		if r.Stable && (goLine == "" || strings.HasPrefix(v, goLine+".")) {
			cands = append(cands, v)
		}
	}
	if len(cands) == 0 {
		return "", fmt.Errorf("no stable Go release matches go %s", goLine)
	}
	sort.Slice(cands, func(i, j int) bool { return versionLess(cands[j], cands[i]) })
	return cands[0], nil
}

func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return len(pa) < len(pb)
}

func installGo(dest string) (launch, error) {
	want := "go" + registry["go"].Version
	rels, err := goReleases()
	if err != nil {
		return launch{}, fmt.Errorf("listing Go releases: %w", err)
	}
	for _, r := range rels {
		if r.Version != want {
			continue
		}
		for _, f := range r.Files {
			if f.Kind == "archive" && f.OS == runtime.GOOS && f.Arch == runtime.GOARCH {
				file, err := download("https://go.dev/dl/"+f.Filename, f.SHA256, dest)
				if err != nil {
					return launch{}, err
				}
				defer os.Remove(file)
				if err := extract(file, dest); err != nil {
					return launch{}, err
				}
				return launch{
					Exe: rel(filepath.Join(dest, "go", "bin", exeName("go"))),
					Env: map[string]string{
						"GOTOOLCHAIN": "local",
						"GOPATH":      "{tools}/gopath",
						"GOCACHE":     "{tools}/gocache",
						"GOFLAGS":     "-modcacherw", // so the tools folder can be deleted normally
					},
				}, nil
			}
		}
	}
	return launch{}, fmt.Errorf("no Go %s download for %s", want, platform)
}

// Offer asks to install a tool privately (yes by default; automatic when not
// interactive) and installs it. Reports whether it is now available.
func Offer(name string) bool {
	t, ok := Lookup(name)
	if !ok {
		return false
	}
	ui.Creating(fmt.Sprintf("a private copy of %s %s in %s (about %d MB)", t.Label, t.Version, displayDir(), t.SizeMB), ui.Free)
	q := fmt.Sprintf("Download %s %s (~%d MB) into %s? Nothing is installed system-wide.", t.Label, t.Version, t.SizeMB, displayDir())
	if ui.Interactive && !ui.Confirm(q, true) {
		return false
	}
	if err := Install(name); err != nil {
		ui.Fail("%v", err)
		return false
	}
	return true
}

func displayDir() string {
	if wd, err := os.Getwd(); err == nil {
		if r, err := filepath.Rel(wd, Dir); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
	}
	return Dir
}
