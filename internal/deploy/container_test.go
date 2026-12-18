package deploy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
)

func TestContainerUnit(t *testing.T) {
	c := &config.Config{App: config.App{Name: "web", Port: 8080, Env: map[string]string{"MODE": "x"}},
		Secrets: config.Secrets{Items: []config.Secret{{Name: "API_KEY"}}}}
	u := ContainerUnit("web", 8080, envKeys(c), true)
	for _, want := range []string{
		"EnvironmentFile=/etc/web/web.env",
		"ExecStart=/opt/web/bin/dr-secrets /etc/web/secrets.json -- /usr/bin/docker run --rm --init --name web --pull never --security-opt no-new-privileges -p 127.0.0.1:8080:8080 -e PORT -e API_KEY -e MODE web:current\n",
		"Requires=docker.service",
		"ExecStop=/usr/bin/docker stop -t 10 web",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
	if strings.Contains(u, "=x") {
		t.Error("a value is on the command line")
	}
}

func TestManagedValidation(t *testing.T) {
	base := func(p, runtime string) *config.Config {
		c := &config.Config{Provider: p, Hosting: "managed", App: config.App{Name: "web", Runtime: runtime}, GCP: &config.GCP{Project: "p"}}
		c.Defaults()
		return c
	}
	if err := base("gcp", "docker").Validate(); err != nil {
		t.Fatal(err)
	}
	if c := base("digitalocean", "docker"); c.Validate() != nil || c.App.Dockerfile != "Dockerfile" {
		t.Fatal(c.Validate())
	}
	for _, tc := range []struct {
		c    *config.Config
		want string
	}{
		{base("aws", "docker"), "Cloud Run (provider gcp) or App Platform"},
		{base("gcp", "go"), "needs app.runtime docker"},
		{func() *config.Config {
			c := base("gcp", "docker")
			c.Domain = &config.Domain{Name: "a.example.com", DNS: "manual"}
			return c
		}(), "Cloud Run"},
		{func() *config.Config {
			c := base("digitalocean", "docker")
			c.Domain = &config.Domain{Name: "a.example.com", DNS: "aws", Zone: "example.com"}
			return c
		}(), "CNAME"},
		{func() *config.Config { c := base("gcp", "docker"); c.App.Dockerfile = "../Dockerfile"; return c }(), "inside the project"},
	} {
		if err := tc.c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s/%s: got %v, want %q", tc.c.Provider, tc.c.App.Runtime, err, tc.want)
		}
	}
}

func TestCloudRunDeployArgs(t *testing.T) {
	c := &config.Config{Provider: "gcp", Hosting: "managed", Environment: "dev", GCP: &config.GCP{Project: "proj", Region: "europe-west1"},
		App:     config.App{Name: "web", Runtime: "docker", Port: 3000, Env: map[string]string{"B": "x, y", "A": `"q"`, "PORT": "1"}},
		Secrets: config.Secrets{Items: []config.Secret{{Name: "API_KEY"}, {Name: "DB_URL"}}}}
	c.Defaults()
	args := strings.Join((&GCP{c: c}).RunDeployArgs("img:1", true), " ")
	for _, want := range []string{"run deploy web-dev --image img:1 --region europe-west1", "--service-account dr-web-dev@proj.iam.gserviceaccount.com",
		"--port 3000", "--cpu 1 --memory 512Mi", "--max-instances 3", "--set-secrets API_KEY=web-dev-API_KEY:latest,DB_URL=web-dev-DB_URL:latest", "--allow-unauthenticated"} {
		if !strings.Contains(args, want) {
			t.Errorf("args lack %q: %s", want, args)
		}
	}
	if strings.Contains(args, "clear-env") {
		t.Error("cleared the env vars it sets")
	}
	if got := runEnvFile(c.App.Env); got != "A: \"\\\"q\\\"\"\nB: \"x, y\"\n" {
		t.Errorf("env file %q", got)
	}
	c.Secrets.Items, c.App.Env = nil, nil
	args = strings.Join((&GCP{c: c}).RunDeployArgs("img:1", true), " ")
	if !strings.Contains(args, "--clear-secrets") || !strings.Contains(args, "--clear-env-vars") {
		t.Errorf("an existing service keeps old values: %s", args)
	}
	if args = strings.Join((&GCP{c: c}).RunDeployArgs("img:1", false), " "); strings.Contains(args, "--clear") {
		t.Errorf("clears on create: %s", args)
	}
}

// savedArchive writes a `docker save`-style archive: one uncompressed and
// one gzipped layer.
func savedArchive(t *testing.T) string {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("second layer"))
	zw.Close()
	files := []struct {
		name string
		body []byte
	}{
		{"manifest.json", []byte(`[{"Config":"blobs/sha256/cfg","RepoTags":["x:1"],"Layers":["blobs/sha256/l1","blobs/sha256/l2"]}]`)},
		{"blobs/sha256/cfg", []byte(`{"architecture":"amd64","os":"linux"}`)},
		{"blobs/sha256/l1", []byte("first layer, uncompressed")},
		{"blobs/sha256/l2", gz.Bytes()},
		{"../evil", []byte("stays inside")},
	}
	p := filepath.Join(t.TempDir(), "image.tar")
	f, _ := os.Create(p)
	tw := tar.NewWriter(f)
	for _, fl := range files {
		tw.WriteHeader(&tar.Header{Name: fl.name, Mode: 0o644, Size: int64(len(fl.body)), Typeflag: tar.TypeReg})
		tw.Write(fl.body)
	}
	tw.Close()
	f.Close()
	return p
}

// fakeRegistry speaks the parts of the registry API a push uses, with a
// bearer-token challenge like DigitalOcean's.
type fakeRegistry struct {
	t         *testing.T
	mu        sync.Mutex
	url       string
	blobs     map[string][]byte
	manifests map[string][]byte
	uploads   int
}

func (f *fakeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/token" {
		u, p, ok := r.BasicAuth()
		if !ok || u != "tok" || p != "tok" || r.URL.Query().Get("scope") != "repository:reg/web:pull,push" || r.URL.Query().Get("service") != "registry.test" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `{"token":"bearer-1"}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer bearer-1" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+f.url+`/token",service="registry.test"`)
		w.WriteHeader(401)
		return
	}
	switch {
	case r.URL.Path == "/v2/":
	case r.Method == "HEAD" && strings.HasPrefix(r.URL.Path, "/v2/reg/web/blobs/"):
		if _, ok := f.blobs[strings.TrimPrefix(r.URL.Path, "/v2/reg/web/blobs/")]; !ok {
			w.WriteHeader(404)
		}
	case r.Method == "POST" && r.URL.Path == "/v2/reg/web/blobs/uploads/":
		w.Header().Set("Location", "/v2/reg/web/blobs/uploads/u1?_state=abc")
		w.WriteHeader(202)
	case r.Method == "PUT" && r.URL.Path == "/v2/reg/web/blobs/uploads/u1":
		b, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(b)
		dg := r.URL.Query().Get("digest")
		if dg != "sha256:"+hex.EncodeToString(sum[:]) || r.URL.Query().Get("_state") != "abc" {
			w.WriteHeader(400)
			return
		}
		f.blobs[dg] = b
		f.uploads++
		w.WriteHeader(201)
	case r.Method == "PUT" && r.URL.Path == "/v2/reg/web/manifests/20260101-000000":
		if r.Header.Get("Content-Type") != mediaManifest {
			w.WriteHeader(400)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.manifests["20260101-000000"] = b
		w.WriteHeader(201)
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL)
		w.WriteHeader(500)
	}
}

func TestRegistryPushFromDockerSave(t *testing.T) {
	img, err := loadSaved(savedArchive(t))
	if err != nil {
		t.Fatal(err)
	}
	defer img.Close()
	if _, err := os.Stat(filepath.Join(filepath.Dir(img.dir), "evil")); err == nil {
		t.Fatal("an archive entry was written outside the image folder")
	}
	reg := &fakeRegistry{t: t, blobs: map[string][]byte{}, manifests: map[string][]byte{}}
	ts := httptest.NewServer(reg)
	defer ts.Close()
	reg.url = ts.URL
	r := &registryClient{base: ts.URL, user: "tok", pass: "tok"}
	if err := r.push("reg/web", "20260101-000000", img); err != nil {
		t.Fatal(err)
	}
	var m struct {
		Config struct{ Digest string }
		Layers []struct {
			MediaType, Digest string
			Size              int64
		}
	}
	json.Unmarshal(reg.manifests["20260101-000000"], &m)
	if len(m.Layers) != 2 || reg.uploads != 3 {
		t.Fatalf("manifest %+v, %d uploads", m, reg.uploads)
	}
	for _, l := range m.Layers {
		b := reg.blobs[l.Digest]
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil || int64(len(b)) != l.Size || l.MediaType != mediaLayer {
			t.Fatalf("layer %+v not a gzipped blob of its size: %v", l, err)
		}
		got, _ := io.ReadAll(zr)
		if s := string(got); s != "first layer, uncompressed" && s != "second layer" {
			t.Fatalf("layer content %q", s)
		}
	}
	if string(reg.blobs[m.Config.Digest]) != `{"architecture":"amd64","os":"linux"}` {
		t.Fatal("config blob")
	}
	// Pushing again uploads nothing new.
	r = &registryClient{base: ts.URL, user: "tok", pass: "tok"}
	if err := r.push("reg/web", "20260101-000000", img); err != nil || reg.uploads != 3 {
		t.Fatalf("second push: %v, %d uploads", err, reg.uploads)
	}
}

func TestChallengeParams(t *testing.T) {
	got := challengeParams(`Bearer realm="https://api.digitalocean.com/v2/registry/auth",service="registry.digitalocean.com", scope="repository:a/b:pull"`)
	if got["realm"] != "https://api.digitalocean.com/v2/registry/auth" || got["service"] != "registry.digitalocean.com" || got["scope"] != "repository:a/b:pull" {
		t.Fatalf("%v", got)
	}
}

func TestAppPlatformDeploysAndKeepsSecrets(t *testing.T) {
	q := quiet(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer site.Close()
	var (
		registry string
		spec     map[string]any
		appMade  bool
		deps     []string
		deleted  []string
		gc       bool
	)
	f := &fakeAPI{t: t, token: "do-token"}
	f.route = func(method, path string, body map[string]any) (int, any) {
		app := map[string]any{"id": "app-1", "live_url": site.URL, "default_ingress": "https://web-dev-x.ondigitalocean.app", "spec": spec}
		switch {
		case method == "GET" && path == "/v2/account":
			return 200, map[string]any{"account": map[string]any{"uuid": "u-1", "status": "active"}}
		case method == "GET" && path == "/v2/apps/tiers/instance_sizes":
			return 200, map[string]any{"instance_sizes": []any{
				map[string]any{"slug": "apps-s-1vcpu-0.5gb", "cpus": "1", "memory_bytes": "536870912", "usd_per_month": "5.00"},
				map[string]any{"slug": "apps-s-1vcpu-1gb", "cpus": "1", "memory_bytes": "1073741824", "usd_per_month": "12.00"},
				map[string]any{"slug": "old", "cpus": "1", "memory_bytes": "1073741824", "usd_per_month": "1.00", "deprecation_intent": true},
			}}
		case method == "GET" && path == "/v2/registry":
			if registry == "" {
				return 404, map[string]any{"id": "not_found", "message": "no registry"}
			}
			return 200, map[string]any{"registry": map[string]any{"name": registry}}
		case method == "POST" && path == "/v2/registry":
			registry = body["name"].(string)
			if body["subscription_tier_slug"] != "starter" || body["region"] != "ams3" {
				t.Errorf("registry %v", body)
			}
			return 201, map[string]any{"registry": body}
		case method == "GET" && strings.HasPrefix(path, "/v2/apps?"):
			if !appMade {
				return 200, map[string]any{"apps": []any{}}
			}
			return 200, map[string]any{"apps": []any{app}}
		case method == "POST" && path == "/v2/apps", method == "PUT" && path == "/v2/apps/app-1":
			spec, appMade = body["spec"].(map[string]any), true
			deps = append([]string{"dep-" + string(rune('0'+len(deps)))}, deps...)
			app["spec"] = spec
			return 200, map[string]any{"app": app}
		case method == "GET" && strings.HasPrefix(path, "/v2/apps/app-1/deployments?"):
			if len(deps) == 0 {
				return 200, map[string]any{"deployments": []any{}}
			}
			return 200, map[string]any{"deployments": []any{map[string]any{"id": deps[0], "phase": "ACTIVE"}}}
		case method == "GET" && path == "/v2/apps/app-1":
			return 200, map[string]any{"app": app}
		case method == "GET" && strings.HasPrefix(path, "/v2/registry/"+registry+"/repositories/web/tags"):
			return 200, map[string]any{"tags": []any{map[string]any{"tag": "20260101-000003"}, map[string]any{"tag": "20260101-000001"},
				map[string]any{"tag": "20260101-000005"}, map[string]any{"tag": "20260101-000002"}, map[string]any{"tag": "20260101-000004"}}}
		case method == "DELETE":
			deleted = append(deleted, path[strings.LastIndex(path, "/")+1:])
			return 204, nil
		case method == "POST" && strings.HasSuffix(path, "/garbage-collection"):
			gc = true
			return 201, map[string]any{}
		}
		t.Errorf("unexpected %s %s", method, path)
		return 500, nil
	}
	ts := httptest.NewServer(f)
	defer ts.Close()
	old := doAPI
	doAPI = ts.URL + "/v2"
	defer func() { doAPI = old }()
	doToken.value = ""
	t.Setenv("DIGITALOCEAN_TOKEN", "do-token")

	c := &config.Config{Provider: "digitalocean", Hosting: "managed", Environment: "dev", DigitalOcean: &config.DigitalOcean{Region: "ams"},
		App:     config.App{Name: "web", Runtime: "docker", Port: 3000, Env: map[string]string{"MODE": "dev"}},
		Domain:  &config.Domain{Name: "app.example.com"},
		Secrets: config.Secrets{Items: []config.Secret{{Name: "API_KEY"}}}}
	c.Defaults()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	o := NewProvider(c).(*DigitalOcean)
	opts, _ := o.appSizes("amd64")
	if o.size, _ = resolveSizeWith(c, opts, appSizeMins, "App Platform"); o.size.Name != "apps-s-1vcpu-0.5gb" {
		t.Fatalf("size %+v", o.size)
	}
	d := &Deployment{Cfg: c, prov: o}
	d.Store = d.newStore()
	if _, ok := d.Store.(*appStore); !ok {
		t.Fatalf("store %T", d.Store)
	}
	steps := append(o.Steps(d), d.secretStep(c.Secrets.Items[0]))
	if create, _, _ := planAll(t, steps); create != 2 {
		t.Fatalf("plan: %d to create, want 2 (registry, secret)", create)
	}
	q.answers = []string{"0", "s3cret-value"} // type the value in
	if err := engine.Apply(steps); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(registry, "deployablerepo-") {
		t.Fatalf("registry %q", registry)
	}
	if err := o.deployApp(d, "20260101-000005"); err != nil {
		t.Fatal(err)
	}
	if d.URL != site.URL || d.Host != "web-dev-x.ondigitalocean.app" {
		t.Fatalf("url %q host %q", d.URL, d.Host)
	}
	svc := spec["services"].([]any)[0].(map[string]any)
	img := svc["image"].(map[string]any)
	if spec["name"] != "web-dev" || spec["region"] != "ams" || img["registry_type"] != "DOCR" || img["repository"] != "web" || img["tag"] != "20260101-000005" ||
		svc["instance_size_slug"] != "apps-s-1vcpu-0.5gb" || svc["http_port"] != float64(3000) || spec["domains"] == nil {
		t.Fatalf("spec %v", spec)
	}
	envs := map[string]map[string]any{}
	for _, e := range svc["envs"].([]any) {
		envs[e.(map[string]any)["key"].(string)] = e.(map[string]any)
	}
	if envs["API_KEY"]["type"] != "SECRET" || envs["API_KEY"]["value"] != "s3cret-value" || envs["MODE"]["value"] != "dev" || envs["PORT"]["value"] != "3000" {
		t.Fatalf("envs %v", envs)
	}
	if err := checkURL(d.URL, "/", ""); err != nil {
		t.Fatal(err)
	}
	if err := o.pruneImages(); err != nil || strings.Join(deleted, ",") != "20260101-000002,20260101-000001" || !gc {
		t.Fatalf("prune: %v, deleted %v, gc %v", err, deleted, gc)
	}

	// The next deploy finds the value stored (encrypted) and sends it back
	// as it is, without asking.
	envs["API_KEY"]["value"] = "EV[1:abc:def]"
	o2 := NewProvider(c).(*DigitalOcean)
	o2.size = o.size
	d2 := &Deployment{Cfg: c, prov: o2}
	d2.Store = d2.newStore()
	if _, _, keep := planAll(t, append(o2.Steps(d2), d2.secretStep(c.Secrets.Items[0]))); keep != 2 {
		t.Fatalf("second plan keeps %d, want 2", keep)
	}
	if err := o2.deployApp(d2, "20260101-000006"); err != nil {
		t.Fatal(err)
	}
	for _, e := range spec["services"].([]any)[0].(map[string]any)["envs"].([]any) {
		if e := e.(map[string]any); e["key"] == "API_KEY" && e["value"] != "EV[1:abc:def]" {
			t.Fatalf("secret sent back as %v", e["value"])
		}
	}
	if !f.did("PUT /v2/apps/app-1") {
		t.Fatal("the app wasn't updated")
	}
}
