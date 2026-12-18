package deploy

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/tools"
	"github.com/pid1io/plan/internal/ui"
)

// ---- ssh helpers ----

func (d *Deployment) sshArgs(timeout int) []string {
	port := "22"
	if d.Cfg.SSH != nil && d.Cfg.SSH.Port != 0 {
		port = strconv.Itoa(d.Cfg.SSH.Port)
	}
	return []string{
		"-i", d.Cfg.Server.SSHKey, "-p", port,
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-o", "ConnectTimeout=" + strconv.Itoa(timeout),
		"-o", "ServerAliveInterval=15",
		d.sshTarget(),
	}
}

// sh runs a shell script on the server and returns its stdout.
func (d *Deployment) sh(stdin io.Reader, script string) (string, error) {
	return run.OutOpts(run.Opts{Stdin: stdin}, "ssh", append(d.sshArgs(15), "sh -c "+run.Q(script))...)
}

// shStream runs a script with its output shown (apt, builds).
func (d *Deployment) shStream(script string) error {
	return run.Stream(run.Opts{}, "ssh", append(d.sshArgs(15), "sh -c "+run.Q(script))...)
}

// putFile writes content to path on the server atomically via stdin.
func (d *Deployment) putFile(path, mode, owner, content string) error {
	script := fmt.Sprintf(`set -e
sudo mkdir -p %[1]s
sudo sh -c 'umask 077; cat > %[2]s.tmp'
sudo chown %[3]s %[2]s.tmp
sudo chmod %[4]s %[2]s.tmp
sudo mv %[2]s.tmp %[2]s`, filepath.ToSlash(filepath.Dir(path)), path, owner, mode)
	_, err := d.sh(strings.NewReader(content), script)
	return err
}

// needHost guards checks that need to look at a server that may not exist yet.
func (d *Deployment) needHost() (engine.Status, string, bool) {
	if d.Host == "" {
		return engine.Missing, "after the server is created", false
	}
	if !d.reachable {
		return engine.Missing, "after the server is reachable", false
	}
	return 0, "", true
}

// ---- remote steps ----

func (d *Deployment) remoteSteps() []engine.Step {
	c := d.Cfg
	name := c.App.Name
	return []engine.Step{
		{
			Name: "server reachable over SSH",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				if d.Host == "" {
					return engine.Always, "after the server is created", nil
				}
				if !d.reachable {
					if _, err := run.Out("ssh", append(d.sshArgs(5), "true")...); err == nil {
						d.reachable = true
						d.detectArch()
					}
				}
				return engine.Always, d.sshTarget(), nil
			},
			Apply: d.waitSSH,
		},
		{
			Name: "server packages (" + strings.Join(d.packages(), ", ") + ")",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				if st, why, ok := d.needHost(); !ok {
					return st, why, nil
				}
				_, err := d.sh(nil, "for p in "+strings.Join(d.packages(), " ")+"; do dpkg-query -W -f='${Status}' $p 2>/dev/null | grep -q 'install ok installed' || exit 1; done")
				if err == nil {
					return engine.Exists, "installed", nil
				}
				return engine.Missing, "apt install", nil
			},
			Apply: func() error {
				return d.shStream(`set -e
if ! command -v apt-get >/dev/null; then echo "pid1 Plan supports Debian/Ubuntu servers (apt-get not found)" >&2; exit 1; fi
sudo DEBIAN_FRONTEND=noninteractive apt-get update -q
sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q ` + strings.Join(d.packages(), " "))
			},
		},
		{
			Name: "service user " + name,
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				if st, why, ok := d.needHost(); !ok {
					return st, why, nil
				}
				if _, err := d.sh(nil, "id -u "+name); err == nil {
					return engine.Exists, "", nil
				}
				return engine.Missing, "system user, no login shell", nil
			},
			Apply: func() error {
				_, err := d.sh(nil, fmt.Sprintf(`set -e
sudo useradd --system --home-dir /var/lib/%[1]s --create-home --shell /usr/sbin/nologin %[1]s
sudo mkdir -p /opt/%[1]s/releases /etc/%[1]s`, name))
				return err
			},
		},
		{
			Name: "upload new release of " + name,
			Cost: ui.Free,
			Check: always(map[bool]string{false: "build, upload to /opt/" + name + "/releases, switch current",
				true: "upload to /opt/" + name + "/releases, build the container image there, switch current"}[c.App.Runtime == "docker"]),
			Apply: d.uploadRelease,
		},
		d.envStep(),
		{
			Name:  "systemd service " + name + ".service",
			Cost:  ui.Free,
			Check: always("enabled at boot, restarts on failure"),
			Apply: d.writeUnit,
		},
		{
			Name:  "Caddy reverse proxy " + d.siteAddress() + " -> 127.0.0.1:" + strconv.Itoa(c.App.Port),
			Cost:  ui.Free,
			Check: always(map[bool]string{true: "automatic HTTPS certificate", false: "plain HTTP; add a domain for HTTPS"}[c.Domain != nil]),
			Apply: d.writeCaddy,
		},
		{
			Name: "server firewall (ufw)",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				if st, why, ok := d.needHost(); !ok {
					return st, why, nil
				}
				out, err := d.sh(nil, "sudo ufw status 2>/dev/null || echo 'Status: inactive'")
				if err != nil {
					return 0, "", err
				}
				if !strings.Contains(out, "Status: active") {
					return engine.Exists, "ufw inactive; the cloud firewall applies", nil
				}
				if strings.Contains(out, "80/tcp") && strings.Contains(out, "443") {
					return engine.Exists, "80 and 443 allowed", nil
				}
				return engine.Missing, "allow 80 and 443", nil
			},
			Apply: func() error {
				_, err := d.sh(nil, "sudo ufw allow OpenSSH && sudo ufw allow 80/tcp && sudo ufw allow 443")
				return err
			},
		},
		{
			Name:  "health check",
			Cost:  ui.Free,
			Check: always("app answers on the server and through the proxy"),
			Apply: d.verify,
		},
	}
}

func always(detail string) func() (engine.Status, string, error) {
	return func() (engine.Status, string, error) { return engine.Always, detail, nil }
}

func (d *Deployment) packages() []string {
	p := []string{"caddy", "curl"}
	if d.Cfg.App.Runtime == "docker" {
		p = append(p, "docker.io") // Ubuntu's own Docker package
	}
	return append(p, d.Cfg.App.Packages...)
}

func (d *Deployment) waitSSH() error {
	if d.Host == "" {
		return fmt.Errorf("server address unknown")
	}
	ui.Info("waiting for %s to accept SSH (new servers take a minute)…", d.Host)
	deadline := time.Now().Add(6 * time.Minute)
	for {
		_, err := run.Out("ssh", append(d.sshArgs(8), "true")...)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("server never accepted SSH: %w", err)
		}
		time.Sleep(5 * time.Second)
	}
	d.reachable = true
	// Fresh cloud images run cloud-init, which holds the apt lock for a while.
	_, _ = d.sh(nil, "command -v cloud-init >/dev/null && sudo cloud-init status --wait >/dev/null 2>&1 || true")
	if _, err := d.sh(nil, "sudo -n true"); err != nil {
		return fmt.Errorf("%s needs passwordless sudo on the server: %w", d.Cfg.Server.User, err)
	}
	d.detectArch()
	return nil
}

func (d *Deployment) detectArch() {
	out, err := d.sh(nil, "uname -m")
	if err != nil {
		return
	}
	switch out {
	case "x86_64":
		d.Arch = "amd64"
	case "aarch64", "arm64":
		d.Arch = "arm64"
	}
}

// uploadRelease builds (Go: cross-compiled here) and streams a tarball to a
// new release directory, then atomically points /opt/<app>/current at it.
func (d *Deployment) uploadRelease() error {
	c := d.Cfg
	name := c.App.Name
	pr, pw := io.Pipe()
	var bin string
	if c.App.Runtime == "go" {
		if err := tools.EnsureGo(c.AppDir(), run.Has); err != nil {
			return err
		}
		tmp, err := os.MkdirTemp("", "deployablerepo-build-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		bin = filepath.Join(tmp, name)
		ui.Info("building %s for linux/%s", c.App.Main, d.Arch)
		err = run.Stream(run.Opts{Dir: c.AppDir(), Env: []string{"GOOS=linux", "GOARCH=" + d.Arch, "CGO_ENABLED=0"}},
			"go", "build", "-trimpath", "-ldflags=-s -w", "-o", bin, c.App.Main)
		if err != nil {
			return fmt.Errorf("go build: %w", err)
		}
	}
	go func() {
		tw := tar.NewWriter(pw)
		var err error
		if bin != "" {
			err = addFile(tw, bin, name, 0o755)
		} else {
			err = addTree(tw, c.AppDir())
		}
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()

	release := time.Now().UTC().Format("20060102-150405")
	dir := "/opt/" + name + "/releases/" + release
	ui.Info("uploading release %s", release)
	if _, err := d.sh(pr, fmt.Sprintf("set -e; sudo mkdir -p %[1]s; sudo tar -x -C %[1]s; sudo chown -R %[2]s:%[2]s %[1]s", dir, name)); err != nil {
		return err
	}
	if c.App.Runtime == "docker" {
		img := name + ":" + release
		ui.Info("building the container image on the server (%s)", c.App.Dockerfile)
		err := d.shStream(fmt.Sprintf("set -e; cd %s; sudo docker build --pull -t %s -f %s .", dir, img, run.Q(c.App.Dockerfile)))
		if err != nil {
			return fmt.Errorf("docker build: %w", err)
		}
		// current is what the service runs; keep the 3 newest builds.
		_, err = d.sh(nil, "set -e; sudo docker tag "+img+" "+name+":current\n"+
			"sudo docker image ls "+name+" --format '{{.Tag}}' | grep -v '^current$' | sort -r | tail -n +4 | xargs -r -I{} sudo docker rmi "+name+":{} >/dev/null\n"+
			"sudo docker image prune -f >/dev/null")
		if err != nil {
			return err
		}
	}
	if c.App.Runtime == "command" && c.App.Build != "" {
		ui.Info("building on the server: %s", c.App.Build)
		err := d.shStream(fmt.Sprintf("set -e; cd %s; sudo -u %s env HOME=/var/lib/%s sh -c %s", dir, name, name, run.Q(c.App.Build)))
		if err != nil {
			return fmt.Errorf("remote build: %w", err)
		}
	}
	_, err := d.sh(nil, fmt.Sprintf(`set -e
sudo ln -sfn %[1]s /opt/%[2]s/current.new
sudo mv -T /opt/%[2]s/current.new /opt/%[2]s/current
ls -1dt /opt/%[2]s/releases/* | tail -n +4 | xargs -r sudo rm -rf`, dir, name))
	return err
}

func addFile(tw *tar.Writer, path, name string, mode int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: st.Size(), ModTime: st.ModTime()}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// skipDirs are never uploaded; .env files are skipped too so local secrets
// don't leak onto the server (secrets come from the secret store instead).
var skipDirs = map[string]bool{".git": true, "node_modules": true, ".venv": true, "venv": true, "__pycache__": true, ".deployablerepo": true, ".idea": true, ".vscode": true}

func addTree(tw *tar.Writer, root string) error {
	return filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		if e.IsDir() {
			if skipDirs[e.Name()] {
				return filepath.SkipDir
			}
			return tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel) + "/", Mode: 0o755, Typeflag: tar.TypeDir})
		}
		if strings.HasPrefix(e.Name(), ".env") || !e.Type().IsRegular() {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		mode := int64(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		return addFile(tw, p, filepath.ToSlash(rel), mode)
	})
}

// EnvFile renders a systemd EnvironmentFile.
func EnvFile(vals map[string]string) string {
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# Written by pid1 Plan on every deploy. Do not edit: change the spec or the secret store.\n")
	for _, k := range keys {
		v := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(vals[k])
		fmt.Fprintf(&b, "%s=\"%s\"\n", k, v)
	}
	return b.String()
}

func (d *Deployment) envStep() engine.Step {
	c := d.Cfg
	detail := fmt.Sprintf("PORT, %d env values, %d secrets; root-only 0600", len(c.App.Env), len(c.Secrets.Items))
	if RuntimeSecrets(c) {
		detail = fmt.Sprintf("PORT and %d env values; no secrets (the server reads those itself)", len(c.App.Env))
	} else if copiedSecrets(c) {
		detail = fmt.Sprintf("PORT, %d env values, %d secrets copied from %s; root-only 0600", len(c.App.Env), len(c.Secrets.Items), secretManagerName(c.Secrets.Store))
	}
	return engine.Step{Name: "environment file /etc/" + c.App.Name + "/" + c.App.Name + ".env", Cost: ui.Free, Check: always(detail), Apply: d.writeEnv}
}

func (d *Deployment) writeEnv() error {
	c := d.Cfg
	vals := map[string]string{"PORT": strconv.Itoa(c.App.Port)}
	for k, v := range c.App.Env {
		vals[k] = v
	}
	if RuntimeSecrets(c) {
		// Secrets stay out of the file: dr-secrets fetches them at start.
		return d.putFile("/etc/"+c.App.Name+"/"+c.App.Name+".env", "600", "root:root", EnvFile(vals))
	}
	for _, item := range c.Secrets.Items {
		v, err := d.Store.Get(item.Name)
		if err != nil {
			return fmt.Errorf("reading secret %s: %w", item.Name, err)
		}
		vals[item.Name] = v
	}
	path := "/etc/" + c.App.Name + "/" + c.App.Name + ".env"
	return d.putFile(path, "600", "root:root", EnvFile(vals))
}

// Unit renders the systemd unit for the app. With loader, the app is
// started through dr-secrets, which fetches its secrets first.
func Unit(name, runtime, start string, loader bool) string {
	execStart := "/opt/" + name + "/current/" + name
	if runtime == "command" {
		execStart = "/bin/sh -c " + strconv.Quote("exec "+start)
	}
	if loader {
		execStart = loaderPath(name) + " /etc/" + name + "/secrets.json -- " + execStart
	}
	return fmt.Sprintf(`# Written by pid1 Plan.
[Unit]
Description=%[1]s (deployed by pid1 Plan)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=%[1]s
Group=%[1]s
WorkingDirectory=/opt/%[1]s/current
EnvironmentFile=/etc/%[1]s/%[1]s.env
ExecStart=%[2]s
Restart=always
RestartSec=3
# Writable state lives in /var/lib/%[1]s ($STATE_DIRECTORY).
StateDirectory=%[1]s
NoNewPrivileges=true
ProtectSystem=full
ProtectHome=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
`, name, execStart)
}

// ContainerUnit renders the systemd unit for an app that runs as a
// container. The values in the environment file (and, with loader, the
// secrets dr-secrets fetches) reach the container by name with -e, so they
// never appear on a command line. The port is published on 127.0.0.1 only:
// Caddy is the way in.
func ContainerUnit(name string, port int, envKeys []string, loader bool) string {
	args := []string{"/usr/bin/docker", "run", "--rm", "--init", "--name", name, "--pull", "never",
		"--security-opt", "no-new-privileges", "-p", fmt.Sprintf("127.0.0.1:%d:%d", port, port)}
	for _, k := range envKeys {
		args = append(args, "-e", k)
	}
	execStart := strings.Join(append(args, name+":current"), " ")
	if loader {
		execStart = loaderPath(name) + " /etc/" + name + "/secrets.json -- " + execStart
	}
	return fmt.Sprintf(`# Written by pid1 Plan.
[Unit]
Description=%[1]s container (deployed by pid1 Plan)
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
Type=simple
EnvironmentFile=/etc/%[1]s/%[1]s.env
ExecStartPre=-/usr/bin/docker rm -f %[1]s
ExecStart=%[2]s
ExecStop=/usr/bin/docker stop -t 10 %[1]s
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
`, name, execStart)
}

// envKeys are the names of every value the app gets: PORT, app.env and the secrets.
func envKeys(c *config.Config) []string {
	keys := []string{"PORT"}
	for k := range c.App.Env {
		keys = append(keys, k)
	}
	for _, s := range c.Secrets.Items {
		keys = append(keys, s.Name)
	}
	sort.Strings(keys[1:])
	return keys
}

func (d *Deployment) writeUnit() error {
	c := d.Cfg
	unit := Unit(c.App.Name, c.App.Runtime, c.App.Start, RuntimeSecrets(c))
	if c.App.Runtime == "docker" {
		unit = ContainerUnit(c.App.Name, c.App.Port, envKeys(c), RuntimeSecrets(c))
	}
	if err := d.putFile("/etc/systemd/system/"+c.App.Name+".service", "644", "root:root", unit); err != nil {
		return err
	}
	_, err := d.sh(nil, fmt.Sprintf("set -e; sudo systemctl daemon-reload; sudo systemctl enable %[1]s >/dev/null 2>&1; sudo systemctl restart %[1]s", c.App.Name))
	return err
}

func (d *Deployment) siteAddress() string {
	if d.Cfg.Domain != nil {
		return d.Cfg.Domain.Name
	}
	return ":80"
}

// Caddyfile renders the app's Caddy site block.
func Caddyfile(site string, port int, email string) string {
	tls := ""
	if email != "" {
		tls = "\ttls " + email + "\n"
	}
	return fmt.Sprintf("# Written by pid1 Plan.\n%s {\n%s\tencode zstd gzip\n\treverse_proxy 127.0.0.1:%d\n}\n", site, tls, port)
}

func (d *Deployment) writeCaddy() error {
	c := d.Cfg
	email := ""
	if c.Domain != nil {
		email = c.Domain.Email
	}
	if err := d.putFile("/etc/caddy/sites/"+c.App.Name+".caddy", "644", "root:root", Caddyfile(d.siteAddress(), c.App.Port, email)); err != nil {
		return err
	}
	// Make the main Caddyfile import our sites; replace the stock welcome page.
	_, err := d.sh(nil, `set -e
F=/etc/caddy/Caddyfile
LINE='import /etc/caddy/sites/*.caddy'
if ! sudo grep -qF "$LINE" $F 2>/dev/null; then
  if [ ! -s $F ] || sudo grep -q '/usr/share/caddy' $F; then
    echo "$LINE" | sudo tee $F >/dev/null
  else
    echo "$LINE" | sudo tee -a $F >/dev/null
  fi
fi
sudo caddy validate --config $F --adapter caddyfile >/dev/null 2>&1 || sudo caddy validate --config $F --adapter caddyfile
sudo systemctl enable caddy >/dev/null 2>&1
sudo systemctl reload-or-restart caddy`)
	return err
}

func (d *Deployment) verify() error {
	c := d.Cfg
	path := c.App.HealthPath
	if path == "" {
		path = "/"
	}
	out, err := d.sh(nil, fmt.Sprintf(`for i in $(seq 1 30); do
  c=$(curl -s -o /dev/null -w '%%{http_code}' http://127.0.0.1:%d%s || true)
  case "$c" in 000|5*) sleep 1;; *) echo "$c"; exit 0;; esac
done
echo "$c"; exit 1`, c.App.Port, path))
	if err != nil {
		ui.Fail("the app is not answering on port %d. Last log lines:", c.App.Port)
		logs, _ := d.sh(nil, "sudo journalctl -u "+c.App.Name+" -n 30 --no-pager")
		fmt.Println(logs)
		if c.App.Runtime == "docker" {
			return fmt.Errorf("health check failed (make sure the app listens on $PORT on 0.0.0.0 inside the container, not on localhost)")
		}
		return fmt.Errorf("health check failed (make sure the app listens on $PORT)")
	}
	ui.OK("app answered HTTP %s on the server", out)

	url := "http://" + d.Host + path
	if c.Domain != nil {
		url = "https://" + c.Domain.Name + path
	}
	client := &http.Client{Timeout: 10 * time.Second}
	for i := 0; i < 12; i++ {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				ui.OK("%s answered HTTP %d", url, resp.StatusCode)
				return nil
			}
		}
		time.Sleep(5 * time.Second)
	}
	ui.Warn("%s isn't answering from here yet (DNS or certificate may still be propagating)", url)
	return nil
}
