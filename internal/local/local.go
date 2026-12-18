// Package local runs the project on this machine in the background, opens
// the firewall for it and advertises it on the LAN over mDNS.
package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/mdns"
	"github.com/pid1io/plan/internal/project"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/tools"
	"github.com/pid1io/plan/internal/ui"
	"github.com/pid1io/plan/secrets"
)

// StateDir is the per-project working folder (build output, logs, pid state).
const StateDir = ".deployablerepo"

// State describes a running local app; the supervisor reads it to know what to run.
type State struct {
	Name          string   `json:"name"`
	Dir           string   `json:"dir"`
	Command       []string `json:"command"`
	Port          int      `json:"port"`
	MDNSName      string   `json:"mdnsName"`
	LogFile       string   `json:"logFile"`
	SupervisorPID int      `json:"supervisorPid"`
	AppPID        int      `json:"appPid"`
	Started       string   `json:"started"`
}

func statePath(dir string) string { return filepath.Join(dir, StateDir, "local.json") }

func readState(dir string) (*State, error) {
	b, err := os.ReadFile(statePath(dir))
	if err != nil {
		return nil, err
	}
	var s State
	return &s, json.Unmarshal(b, &s)
}

func (s *State) save() error {
	b, _ := json.MarshalIndent(s, "", "  ")
	tmp := statePath(s.Dir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, statePath(s.Dir))
}

// Running returns the state if the app's supervisor is alive.
func Running(dir string) *State {
	s, err := readState(dir)
	if err != nil || s.SupervisorPID == 0 || !alive(s.SupervisorPID) {
		return nil
	}
	return s
}

// Options for Run.
type Options struct {
	Dir    string
	Config *config.Config // optional: app settings and secret names from a spec
}

// Run builds and starts the app in the background.
func Run(o Options) error {
	dir, _ := filepath.Abs(o.Dir)
	ui.Header("Local mode")

	if s := Running(dir); s != nil {
		ui.Warn("%s is already running (pid %d)", s.Name, s.SupervisorPID)
		if !ui.Confirm("Restart it?", true) {
			printURLs(s)
			return nil
		}
		if err := Stop(dir); err != nil {
			return err
		}
	}

	app := appSettings(dir, o.Config)
	ui.Info("Project type: %s", ui.Bold(app.Runtime))
	app.Name = project.SafeName(ui.Ask("App name (also its mDNS name)", app.Name))
	app.Port = choosePort(app.Port)

	if _, err := os.Stat(filepath.Join(dir, StateDir)); os.IsNotExist(err) {
		ui.Creating("a "+StateDir+" folder in your project for the build and its logs (left out of git)", ui.Free)
	}
	if err := os.MkdirAll(filepath.Join(dir, StateDir, "bin"), 0o755); err != nil {
		return err
	}
	ensureGitignore(dir)

	command, err := build(dir, app)
	if err != nil {
		return err
	}

	env := []string{"PORT=" + strconv.Itoa(app.Port)}
	for k, v := range app.Env {
		env = append(env, k+"="+v)
	}
	secretEnv, err := localSecrets(o.Config)
	if err != nil {
		return err
	}
	env = append(env, secretEnv...)
	if app.Runtime == "docker" {
		command = dockerRun(app, env)
	}

	openFirewall(app.Name, app.Port, command[0])

	st := &State{
		Name:     app.Name,
		Dir:      dir,
		Command:  command,
		Port:     app.Port,
		MDNSName: app.Name + ".local",
		LogFile:  filepath.Join(dir, StateDir, app.Name+".log"),
		Started:  time.Now().Format(time.RFC3339),
	}
	if err := st.save(); err != nil {
		return err
	}
	pid, err := startSupervisor(st, env)
	if err != nil {
		return err
	}
	ui.OK("started in the background (supervisor pid %d, restarts the app if it crashes)", pid)

	if !waitPort("127.0.0.1", app.Port, 30*time.Second) {
		ui.Warn("nothing is listening on port %d yet. Recent log output:", app.Port)
		tail(st.LogFile, 15)
		ui.Info("Make sure the app reads its port from the PORT environment variable (or listens on %d).", app.Port)
		return nil
	}
	ui.OK("listening on port %d", app.Port)
	if ip := mdns.LANIP(); ip != nil && !waitPort(ip.String(), app.Port, 2*time.Second) {
		ui.Warn("the app only answers on localhost; to reach it from other devices make it listen on 0.0.0.0 (e.g. \":%d\")", app.Port)
	}
	printURLs(st)
	return nil
}

func appSettings(dir string, c *config.Config) config.App {
	if c != nil {
		return c.App
	}
	info := project.Detect(dir)
	app := config.App{Name: info.Name, Port: info.Port, Main: info.Main, Build: info.Build, Start: info.Start}
	if info.Dockerfile != "" {
		def := 1
		if run.Has("docker") || info.Kind == "unknown" {
			def = 0
		}
		if ui.Choose("This project has a "+info.Dockerfile+". How should it run?", []string{
			"Build the " + info.Dockerfile + " and run the container (needs Docker)",
			"Run it directly, without a container",
		}, def) == 0 {
			app.Runtime, app.Dockerfile = "docker", info.Dockerfile
			if info.DockerPort > 0 {
				app.Port = info.DockerPort
			}
			return app
		}
	}
	if info.Kind == "go" {
		app.Runtime = "go"
		app.Main = PickGoMain(dir, info.Mains, "")
		return app
	}
	app.Runtime = "command"
	if info.Kind == "unknown" {
		ui.Warn("couldn't tell what kind of project this is")
	}
	app.Build = ui.Ask("Build command (blank for none)", app.Build)
	for app.Start == "" {
		app.Start = ui.Ask("Start command", "")
		if !ui.Interactive {
			break
		}
	}
	return app
}

func choosePort(port int) int {
	for {
		port = ui.AskInt("Port the app listens on", port)
		if portFree(port) {
			return port
		}
		next := port + 1
		for !portFree(next) && next < port+100 {
			next++
		}
		ui.Warn("port %d is already in use; %d is free", port, next)
		if !ui.Interactive {
			return next
		}
		port = next
	}
}

func portFree(p int) bool {
	l, err := net.Listen("tcp", ":"+strconv.Itoa(p))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

// containerName is the local container's name.
func containerName(app string) string { return "deployablerepo-" + app }

// dockerRun is the command that runs the locally built image. Values reach
// the container by name (-e KEY), from the supervisor's environment.
func dockerRun(app config.App, env []string) []string {
	cmd := []string{"docker", "run", "--rm", "--init", "--name", containerName(app.Name),
		"-p", strconv.Itoa(app.Port) + ":" + strconv.Itoa(app.Port)}
	for _, kv := range env {
		cmd = append(cmd, "-e", strings.SplitN(kv, "=", 2)[0])
	}
	return append(cmd, containerName(app.Name)+":local")
}

func build(dir string, app config.App) ([]string, error) {
	if app.Runtime == "docker" {
		if !run.Has("docker") {
			return nil, fmt.Errorf("docker isn't installed: get Docker from https://docs.docker.com/get-docker/ (or run it without a container)")
		}
		if _, err := run.Out("docker", "info", "--format", "{{.ServerVersion}}"); err != nil {
			return nil, fmt.Errorf("Docker is installed but not running (start Docker Desktop, or the docker service): %w", err)
		}
		_, _ = run.Out("docker", "rm", "-f", containerName(app.Name))
		ui.Creating("a Docker image "+containerName(app.Name)+":local on this computer", "free: it only uses disk space")
		ui.Step("docker build -f %s", app.Dockerfile)
		if err := run.Stream(run.Opts{Dir: dir}, "docker", "build", "-t", containerName(app.Name)+":local", "-f", app.Dockerfile, "."); err != nil {
			return nil, fmt.Errorf("docker build failed: %w", err)
		}
		return nil, nil // the run command needs the environment: see dockerRun
	}
	if app.Runtime == "go" {
		if err := tools.EnsureGo(dir, run.Has); err != nil {
			return nil, err
		}
		out := filepath.Join(dir, StateDir, "bin", app.Name)
		if runtime.GOOS == "windows" {
			out += ".exe"
		}
		ui.Step("go build %s", app.Main)
		if err := run.Stream(run.Opts{Dir: dir}, "go", "build", "-o", out, app.Main); err != nil {
			return nil, fmt.Errorf("build failed: %w", err)
		}
		ui.OK("built %s", out)
		return []string{out}, nil
	}
	if app.Build != "" {
		ui.Step("%s", app.Build)
		sh, flag := shell()
		if err := run.Stream(run.Opts{Dir: dir}, sh, flag, app.Build); err != nil {
			return nil, fmt.Errorf("build failed: %w", err)
		}
	}
	sh, flag := shell()
	return []string{sh, flag, app.Start}, nil
}

func shell() (string, string) {
	if runtime.GOOS == "windows" {
		return "cmd", "/C"
	}
	return "sh", "-c"
}

// localSecrets gathers secret env vars for a local run. Values are handed to
// the background process through its environment only.
func localSecrets(c *config.Config) ([]string, error) {
	if c == nil || len(c.Secrets.Items) == 0 {
		return nil, nil
	}
	ui.Header("Secrets for the local run")
	var store secrets.Store
	if config.IsCloud(c.Secrets.Store) {
		s := secrets.NewStore(c)
		if ui.Confirm("Load secret values from "+s.Describe()+"?", true) {
			store = s
		}
	}
	var env []string
	for _, item := range c.Secrets.Items {
		var v string
		var err error
		if store != nil {
			if v, err = store.Get(item.Name); err != nil {
				ui.Warn("couldn't read %s: %v", item.Name, err)
			}
		}
		if v == "" {
			if v, err = secrets.Obtain(item); err != nil {
				return nil, err
			}
		}
		env = append(env, item.Name+"="+v)
	}
	return env, nil
}

func startSupervisor(st *State, env []string) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	logf, err := os.OpenFile(st.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer logf.Close()
	cmd := exec.Command(self, "__supervise", statePath(st.Dir))
	cmd.Dir = st.Dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = detachAttrs()
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	// Reap it if it ever exits while this process is still running (the
	// browser interface stays open after starting it).
	go cmd.Wait()
	return pid, nil
}

// Stop ends a running local app.
func Stop(dir string) error {
	dir, _ = filepath.Abs(dir)
	s, err := readState(dir)
	if errors.Is(err, os.ErrNotExist) || (err == nil && s.SupervisorPID == 0) {
		ui.Info("nothing is running from %s", dir)
		return nil
	}
	if err != nil {
		return err
	}
	if s.SupervisorPID > 0 && alive(s.SupervisorPID) {
		_ = terminate(s.SupervisorPID)
	}
	if runtime.GOOS == "windows" && s.AppPID > 0 && alive(s.AppPID) {
		_ = kill(s.AppPID) // no process-tree signal on Windows
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && ((s.SupervisorPID > 0 && alive(s.SupervisorPID)) || (s.AppPID > 0 && alive(s.AppPID))) {
		time.Sleep(200 * time.Millisecond)
	}
	if s.AppPID > 0 && alive(s.AppPID) {
		_ = kill(s.AppPID)
	}
	if s.SupervisorPID > 0 && alive(s.SupervisorPID) {
		_ = kill(s.SupervisorPID)
	}
	if len(s.Command) > 0 && s.Command[0] == "docker" {
		_, _ = run.Out("docker", "rm", "-f", containerName(s.Name)) // in case stopping the client left it running
	}
	s.SupervisorPID, s.AppPID = 0, 0
	_ = s.save()
	ui.OK("stopped %s", s.Name)
	return nil
}

// Status prints the state of the local app.
func Status(dir string) {
	dir, _ = filepath.Abs(dir)
	s := Running(dir)
	if s == nil {
		ui.Info("no local app is running from %s", dir)
		return
	}
	ui.OK("%s is running since %s (supervisor pid %d, app pid %d)", s.Name, s.Started, s.SupervisorPID, s.AppPID)
	printURLs(s)
}

func printURLs(s *State) {
	ui.Header("Open it")
	ui.Info("On this machine:      %s", ui.Bold(fmt.Sprintf("http://localhost:%d/", s.Port)))
	ui.Info("Other devices (mDNS): %s", ui.Bold(fmt.Sprintf("http://%s:%d/", s.MDNSName, s.Port)))
	if h, err := os.Hostname(); err == nil {
		h = strings.TrimSuffix(strings.ToLower(h), ".local")
		ui.Info("                      http://%s.local:%d/  %s", h, s.Port, ui.Dim("(this computer's own mDNS name, if Bonjour/Avahi is running)"))
	}
	if ip := mdns.LANIP(); ip != nil {
		ui.Info("By IP address:        http://%s:%d/", ip, s.Port)
	}
	ui.Info("%s", ui.Dim("mDNS names work on macOS, iOS, Windows 10+, and Linux with Avahi; Android 12+ resolves .local in most browsers."))
	ui.Info("Logs: %s", s.LogFile)
	ui.Info("Stop: pid1plan --stop")
}

func waitPort(host string, port int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 500*time.Millisecond)
		if err == nil {
			c.Close()
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func tail(path string, n int) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for _, l := range lines {
		fmt.Println("     " + l)
	}
}

func ensureGitignore(dir string) {
	p := filepath.Join(dir, ".gitignore")
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	for _, l := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(l); t == StateDir || t == StateDir+"/" || t == "/"+StateDir+"/" {
			return
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	if len(b) > 0 && !strings.HasSuffix(string(b), "\n") {
		f.WriteString("\n")
	}
	f.WriteString(StateDir + "/\n")
	ui.Info("added %s/ to .gitignore", StateDir)
}
