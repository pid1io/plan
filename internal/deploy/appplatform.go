package deploy

// DigitalOcean App Platform (hosting: managed on DigitalOcean). Docker
// builds the image here for linux/amd64, it's pushed to the account's
// DigitalOcean Container Registry (over the registry API, with the API token
// held in memory only), and the app runs it with HTTPS on an
// ondigitalocean.app address.
//
// App Platform has no identity the app could read a secret manager with:
// secrets are set as its encrypted SECRET environment values, either kept
// only there (store: server) or copied from a secret manager each deploy.
// Anyone on the DigitalOcean team with access to the app can reveal them.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// doRegistryHost is DigitalOcean Container Registry (a test server in tests).
var doRegistryHost = "https://registry.digitalocean.com"

// num reads a number the API may send as a JSON string ("0.5", "536870912").
type num float64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	*n = num(f)
	return err
}

// appSizeMins are the least each size gets on App Platform. Its instances
// are smaller than servers: nothing else runs beside the app.
var appSizeMins = sizeTable{
	"small":  {1, 0.5},
	"medium": {1, 1},
	"large":  {1, 2},
}

// appRegion is the App Platform region for a region slug (nyc3 -> nyc).
func appRegion(r string) string { return strings.TrimRight(r, "0123456789") }

// AppRegions lists App Platform's regions.
func (o *DigitalOcean) appRegions() ([]Region, error) {
	var out struct {
		Regions []struct {
			Slug     string `json:"slug"`
			Label    string `json:"label"`
			Disabled bool   `json:"disabled"`
		} `json:"regions"`
	}
	if err := o.api().call("GET", "/apps/regions", nil, &out); err != nil {
		return nil, err
	}
	var rs []Region
	for _, r := range out.Regions {
		if !r.Disabled {
			rs = append(rs, Region{ID: r.Slug, Label: r.Label})
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	return rs, nil
}

// appSizes lists App Platform's instance sizes (amd64 only).
func (o *DigitalOcean) appSizes(arch string) ([]SizeOption, error) {
	var out struct {
		Sizes []struct {
			Slug        string `json:"slug"`
			CPUs        num    `json:"cpus"`
			MemoryBytes num    `json:"memory_bytes"`
			USDPerMonth num    `json:"usd_per_month"`
			Deprecated  bool   `json:"deprecation_intent"`
		} `json:"instance_sizes"`
	}
	if err := o.api().call("GET", "/apps/tiers/instance_sizes", nil, &out); err != nil {
		return nil, err
	}
	if arch != "amd64" {
		return nil, nil
	}
	var opts []SizeOption
	for _, s := range out.Sizes {
		if s.Deprecated || s.Slug == "" {
			continue
		}
		opts = append(opts, SizeOption{Name: s.Slug, VCPU: int(s.CPUs), MemGB: float64(s.MemoryBytes) / (1 << 30), Monthly: float64(s.USDPerMonth), Currency: "$", Arch: "amd64"})
	}
	return opts, nil
}

// appPreflight checks the token, picks the instance size and makes sure
// Docker can build the image here.
func (o *DigitalOcean) appPreflight() error {
	if _, err := doToken.get(); err != nil {
		return err
	}
	opts, err := o.appSizes("amd64")
	if err != nil {
		return err
	}
	if o.size, err = resolveSizeWith(o.c, opts, appSizeMins, "App Platform"); err != nil {
		return err
	}
	return dockerReady()
}

// dockerReady checks that Docker is installed and running.
func dockerReady() error {
	if !run.Has("docker") {
		return fmt.Errorf("App Platform deploys need Docker here to build the image: install it from https://docs.docker.com/get-docker/")
	}
	if _, err := run.Out("docker", "info", "--format", "{{.ServerVersion}}"); err != nil {
		return fmt.Errorf("Docker is installed but not running (start Docker Desktop, or the docker service): %w", err)
	}
	if runtime.GOARCH != "amd64" {
		ui.Info("App Platform runs x86-64 (amd64) images, so Docker builds one under emulation on this %s machine.", runtime.GOARCH)
		ui.Info("Docker Desktop includes it; on Linux, if the build fails with \"exec format error\", run once:")
		ui.Info("  docker run --privileged --rm tonistiigi/binfmt --install amd64")
	}
	return nil
}

// registryName is the account's container registry: the existing one (an
// account has at most one) or a new one named after the account.
func (o *DigitalOcean) registryName() (name string, exists bool, err error) {
	if o.registry != "" {
		return o.registry, true, nil
	}
	var out struct {
		Registry struct {
			Name string `json:"name"`
		} `json:"registry"`
	}
	err = o.api().call("GET", "/registry", nil, &out)
	if err == nil && out.Registry.Name != "" {
		o.registry = out.Registry.Name
		return o.registry, true, nil
	}
	if err != nil && !isNotFound(err) {
		return "", false, err
	}
	var acct struct {
		Account struct {
			UUID string `json:"uuid"`
		} `json:"account"`
	}
	if err := o.api().call("GET", "/account", nil, &acct); err != nil {
		return "", false, err
	}
	sum := sha256.Sum256([]byte(acct.Account.UUID))
	return "deployablerepo-" + hex.EncodeToString(sum[:])[:8], false, nil
}

// registryRegions are where a registry can be, by App Platform region.
var registryRegions = map[string]string{"nyc": "nyc3", "sfo": "sfo3", "ams": "ams3", "sgp": "sgp1", "fra": "fra1", "syd": "syd1", "blr": "blr1", "tor": "tor1", "lon": "lon1"}

func (o *DigitalOcean) appSteps() []engine.Step {
	return []engine.Step{{
		Name: "DigitalOcean Container Registry",
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			name, ok, err := o.registryName()
			if err != nil {
				return 0, "", err
			}
			if ok {
				return engine.Exists, name, nil
			}
			return engine.Missing, name + " (Starter: free, 500 MB)", nil
		},
		Apply: func() error {
			name, ok, err := o.registryName()
			if err != nil || ok {
				return err
			}
			in := map[string]string{"name": name, "subscription_tier_slug": "starter"}
			if r := registryRegions[appRegion(o.c.DigitalOcean.Region)]; r != "" {
				in["region"] = r
			}
			if err := o.api().call("POST", "/registry", in, nil); err != nil {
				return err
			}
			o.registry = name
			return nil
		},
	}}
}

// doApp is the part of an App Platform app pid1 Plan reads.
type doApp struct {
	ID             string          `json:"id"`
	LiveURL        string          `json:"live_url"`
	DefaultIngress string          `json:"default_ingress"`
	Spec           json.RawMessage `json:"spec"`
}

type appEnv struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Type  string `json:"type,omitempty"`
	Scope string `json:"scope"`
}

func (o *DigitalOcean) findApp() (*doApp, error) {
	if o.app != nil {
		return o.app, nil
	}
	for page := 1; ; page++ {
		var out struct {
			Apps []doApp `json:"apps"`
		}
		if err := o.api().call("GET", fmt.Sprintf("/apps?per_page=100&page=%d", page), nil, &out); err != nil {
			return nil, err
		}
		for _, a := range out.Apps {
			var s struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(a.Spec, &s) == nil && s.Name == o.c.Server.Name {
				app := a
				o.app = &app
				return o.app, nil
			}
		}
		if len(out.Apps) < 100 {
			return nil, nil
		}
	}
}

// storedSecrets are the app's SECRET values as App Platform returns them:
// encrypted (EV[...]), which it accepts back unchanged.
func (o *DigitalOcean) storedSecrets() (map[string]string, error) {
	app, err := o.findApp()
	if err != nil || app == nil {
		return map[string]string{}, err
	}
	var spec struct {
		Services []struct {
			Envs []appEnv `json:"envs"`
		} `json:"services"`
	}
	json.Unmarshal(app.Spec, &spec)
	out := map[string]string{}
	for _, s := range spec.Services {
		for _, e := range s.Envs {
			if e.Type == "SECRET" && e.Value != "" {
				out[e.Key] = e.Value
			}
		}
	}
	return out, nil
}

// AppSpec is the App Platform app spec for the deployment.
// The image is in the account's own registry, which needs no name here.
func AppSpec(c *config.Config, tag, size string, secretValues map[string]string) map[string]any {
	envs := []appEnv{{Key: "PORT", Value: strconv.Itoa(c.App.Port), Scope: "RUN_TIME"}}
	keys := make([]string, 0, len(c.App.Env))
	for k := range c.App.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		envs = append(envs, appEnv{Key: k, Value: c.App.Env[k], Scope: "RUN_TIME"})
	}
	for _, s := range c.Secrets.Items {
		envs = append(envs, appEnv{Key: s.Name, Value: secretValues[s.Name], Type: "SECRET", Scope: "RUN_TIME"})
	}
	health := c.App.HealthPath
	if health == "" {
		health = "/"
	}
	spec := map[string]any{
		"name":   c.Server.Name,
		"region": appRegion(c.DigitalOcean.Region),
		"services": []any{map[string]any{
			"name":               c.App.Name,
			"image":              map[string]any{"registry_type": "DOCR", "repository": c.App.Name, "tag": tag},
			"http_port":          c.App.Port,
			"instance_count":     1,
			"instance_size_slug": size,
			"health_check":       map[string]any{"http_path": health},
			"envs":               envs,
		}},
		"ingress": map[string]any{"rules": []any{map[string]any{
			"component": map[string]string{"name": c.App.Name},
			"match":     map[string]any{"path": map[string]string{"prefix": "/"}},
		}}},
	}
	if c.Domain != nil {
		spec["domains"] = []any{map[string]string{"domain": c.Domain.Name, "type": "PRIMARY"}}
	}
	return spec
}

// ReleaseSteps build and push the image and roll out the app.
func (o *DigitalOcean) ReleaseSteps(d *Deployment) []engine.Step {
	c := o.c
	var tag string
	return []engine.Step{
		{
			Name:  "build the container image here (" + c.App.Dockerfile + ", linux/amd64) and push it to the registry",
			Cost:  ui.Free,
			Check: always("builds the project without its .git or .env files"),
			Apply: func() error {
				tag = releaseTag()
				return o.buildAndPush(tag)
			},
		},
		{
			Name: "App Platform app " + c.Server.Name + " (" + o.size.String() + ")",
			Cost: ui.Costs("up to " + o.size.Price() + ", billed by the second while it exists"),
			Check: func() (engine.Status, string, error) {
				app, err := o.findApp()
				if err != nil {
					return 0, "", err
				}
				if app == nil {
					return engine.Missing, "HTTPS on an ondigitalocean.app address", nil
				}
				return engine.Always, "deploy the new image", nil
			},
			Apply: func() error { return o.deployApp(d, tag) },
		},
		{
			Name:  "health check",
			Cost:  ui.Free,
			Check: always("the app answers on its HTTPS address"),
			Apply: func() error { return checkURL(d.URL, c.App.HealthPath, o.logsHint()) },
		},
		{
			Name:  "remove old images from the registry",
			Cost:  ui.Free,
			Check: always("keeps the 3 newest; frees space in the registry"),
			Apply: o.pruneImages,
		},
	}
}

// buildAndPush builds the image with the local Docker (from the same
// filtered build context the servers get) and pushes it.
func (o *DigitalOcean) buildAndPush(tag string) error {
	c := o.c
	reg, _, err := o.registryName()
	if err != nil {
		return err
	}
	local := "deployablerepo/" + c.App.Name + ":" + tag
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(writeContext(pw, c.AppDir())) }()
	ui.Info("building %s", local)
	if err := run.Stream(run.Opts{Stdin: pr}, "docker", "build", "--pull", "--platform", "linux/amd64", "-t", local, "-f", c.App.Dockerfile, "-"); err != nil {
		return fmt.Errorf("docker build: %w", err)
	}
	defer run.Out("docker", "rmi", local)
	tmp, err := os.MkdirTemp("", "deployablerepo-save-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	archive := tmp + string(os.PathSeparator) + "image.tar"
	if _, err := run.Out("docker", "save", "-o", archive, local); err != nil {
		return fmt.Errorf("docker save: %w", err)
	}
	img, err := loadSaved(archive)
	if err != nil {
		return err
	}
	defer img.Close()
	os.Remove(archive)
	tok, err := doToken.get()
	if err != nil {
		return err
	}
	ui.Info("pushing to registry.digitalocean.com/%s/%s:%s", reg, c.App.Name, tag)
	r := &registryClient{base: doRegistryHost, user: tok, pass: tok}
	return r.push(reg+"/"+c.App.Name, tag, img)
}

// deployApp creates or updates the app and waits for the deployment.
func (o *DigitalOcean) deployApp(d *Deployment, tag string) error {
	c := o.c
	if tag == "" {
		return fmt.Errorf("no image was pushed")
	}
	values := map[string]string{}
	for _, s := range c.Secrets.Items {
		v, err := d.Store.Get(s.Name)
		if err != nil {
			return fmt.Errorf("reading secret %s: %w", s.Name, err)
		}
		values[s.Name] = v
	}
	spec := AppSpec(c, tag, o.size.Name, values)
	app, err := o.findApp()
	if err != nil {
		return err
	}
	prev := ""
	var out struct {
		App doApp `json:"app"`
	}
	if app == nil {
		err = o.api().call("POST", "/apps", map[string]any{"spec": spec}, &out)
	} else {
		prev = o.latestDeployment(app.ID).ID
		err = o.api().call("PUT", "/apps/"+app.ID, map[string]any{"spec": spec}, &out)
	}
	if err != nil {
		return err
	}
	o.app = &out.App
	id := out.App.ID
	ui.Info("App Platform is deploying it (a few minutes)…")
	var dep appDeployment
	err = waitFor("App Platform deployment", 20*time.Minute, func() (bool, error) {
		dep = o.latestDeployment(id)
		if dep.ID == "" || dep.ID == prev {
			return false, nil
		}
		switch dep.Phase {
		case "ACTIVE":
			return true, nil
		case "ERROR", "CANCELED", "SUPERSEDED":
			o.printLogs(id, dep.ID)
			return false, fmt.Errorf("the App Platform deployment ended %s. %s", dep.Phase, o.logsHint())
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	var got struct {
		App doApp `json:"app"`
	}
	if err := o.api().call("GET", "/apps/"+id, nil, &got); err != nil {
		return err
	}
	o.app = &got.App
	d.URL = got.App.LiveURL
	if d.URL == "" {
		d.URL = got.App.DefaultIngress
	}
	d.Host = strings.TrimPrefix(strings.TrimPrefix(got.App.DefaultIngress, "https://"), "http://")
	d.Host = strings.TrimSuffix(d.Host, "/")
	return nil
}

type appDeployment struct {
	ID    string `json:"id"`
	Phase string `json:"phase"`
}

func (o *DigitalOcean) latestDeployment(appID string) appDeployment {
	var out struct {
		Deployments []appDeployment `json:"deployments"`
	}
	if o.api().call("GET", "/apps/"+appID+"/deployments?page=1&per_page=1", nil, &out) != nil || len(out.Deployments) == 0 {
		return appDeployment{}
	}
	return out.Deployments[0]
}

// printLogs shows the end of the failed deployment's logs, if App Platform
// has them.
func (o *DigitalOcean) printLogs(appID, depID string) {
	for _, kind := range []string{"DEPLOY", "RUN"} {
		var out struct {
			HistoricURLs []string `json:"historic_urls"`
		}
		path := "/apps/" + appID + "/deployments/" + depID + "/components/" + o.c.App.Name + "/logs?type=" + kind
		if o.api().call("GET", path, nil, &out) != nil || len(out.HistoricURLs) == 0 {
			continue
		}
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Get(out.HistoricURLs[0])
		if err != nil {
			continue
		}
		var lines []string
		sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		resp.Body.Close()
		if len(lines) > 30 {
			lines = lines[len(lines)-30:]
		}
		ui.Fail("last %s log lines:", strings.ToLower(kind))
		fmt.Println(strings.Join(lines, "\n"))
	}
}

func (o *DigitalOcean) logsHint() string {
	if o.app != nil && o.app.ID != "" {
		return "Logs: https://cloud.digitalocean.com/apps/" + o.app.ID + "/logs"
	}
	return "Logs: in the DigitalOcean control panel, under Apps"
}

// pruneImages deletes all but the 3 newest tags of the app's repository and
// starts the registry's garbage collection, which frees their space.
func (o *DigitalOcean) pruneImages() error {
	reg, _, err := o.registryName()
	if err != nil {
		return err
	}
	var out struct {
		Tags []struct {
			Tag string `json:"tag"`
		} `json:"tags"`
	}
	if err := o.api().call("GET", "/registry/"+reg+"/repositories/"+o.c.App.Name+"/tags?per_page=200", nil, &out); err != nil {
		return err
	}
	var tags []string
	for _, t := range out.Tags {
		tags = append(tags, t.Tag)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(tags))) // release tags sort by time
	if len(tags) <= 3 {
		return nil
	}
	for _, t := range tags[3:] {
		if err := o.api().call("DELETE", "/registry/"+reg+"/repositories/"+o.c.App.Name+"/tags/"+t, nil, nil); err != nil && !isNotFound(err) {
			return err
		}
	}
	if err := o.api().call("POST", "/registry/"+reg+"/garbage-collection", map[string]string{"type": "untagged manifests and unreferenced blobs"}, nil); err != nil {
		ui.Warn("couldn't start the registry's garbage collection (it may already be running): %v", err)
	}
	return nil
}

func (o *DigitalOcean) Summary(d *Deployment) {
	c := o.c
	ui.Header("Deployed")
	ui.Info("URL:    %s", ui.Bold(d.URL))
	if c.Domain != nil {
		ui.Info("Domain: create a DNS CNAME record %s -> %s", c.Domain.Name, d.Host)
		ui.Info("        App Platform gets its HTTPS certificate once the record resolves.")
	}
	ui.Info("%s", o.logsHint())
	ui.Info("Size:   %s (billed by the second, at most that a month)", o.size.String())
	ui.Info("Redeploy any time with the same command.")
}

// appStore keeps the secrets only in the app's encrypted settings on App
// Platform (store: server). Values already there come back encrypted and
// are sent back as they are; only new values pass through here.
type appStore struct {
	o      *DigitalOcean
	values map[string]string
	stored map[string]string
}

func (s *appStore) Describe() string {
	return "App Platform's encrypted settings for " + s.o.c.Server.Name
}

func (s *appStore) load() error {
	if s.stored != nil {
		return nil
	}
	st, err := s.o.storedSecrets()
	if err != nil {
		return err
	}
	s.stored, s.values = st, map[string]string{}
	return nil
}

func (s *appStore) Exists(name string) (bool, error) {
	if err := s.load(); err != nil {
		return false, err
	}
	_, a := s.values[name]
	_, b := s.stored[name]
	return a || b, nil
}

func (s *appStore) Put(name, value string) error {
	if err := s.load(); err != nil {
		return err
	}
	s.values[name] = value
	return nil
}

func (s *appStore) Get(name string) (string, error) {
	if err := s.load(); err != nil {
		return "", err
	}
	if v, ok := s.values[name]; ok {
		return v, nil
	}
	if v, ok := s.stored[name]; ok {
		return v, nil
	}
	return "", fmt.Errorf("secret %s has no value", name)
}
