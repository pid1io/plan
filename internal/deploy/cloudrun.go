package deploy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// Cloud Run (hosting: managed on Google Cloud). The image is built by Cloud
// Build from the project's Dockerfile, so Docker isn't needed here, and kept
// in an Artifact Registry repository. The service runs as its own service
// account, which can read only this app's secrets: Cloud Run reads them from
// Secret Manager itself when an instance starts, so no value ever passes
// through pid1 Plan or sits in the service's settings.

// runRepo is the Artifact Registry repository the images go in.
const runRepo = "deployablerepo"

// RunSizes are the CPU and memory each size gets on Cloud Run.
var RunSizes = map[string][2]string{"small": {"1", "512Mi"}, "medium": {"1", "1Gi"}, "large": {"2", "2Gi"}}

// runMaxInstances caps how far the service scales out, and so its cost.
const runMaxInstances = 3

func (g *GCP) runSteps() []engine.Step {
	region := g.c.GCP.Region
	steps := []engine.Step{
		g.apisStep(),
		g.serviceAccountStep(),
		{
			Name: "Artifact Registry repository " + runRepo + " (" + region + ")",
			Cost: ui.Costs("for storage only: the first 0.5 GB is free, then about $0.10 per GB a month"),
			Check: func() (engine.Status, string, error) {
				return g.exists("artifacts", "repositories", "describe", runRepo, "--location", region, "--format=value(name)")
			},
			Apply: func() error {
				_, err := g.gcloud("artifacts", "repositories", "create", runRepo, "--location", region,
					"--repository-format=docker", "--description=Container images deployed by pid1 Plan")
				return err
			},
		},
	}
	for i := 1; i < len(steps); i++ {
		steps[i] = g.afterAPIs(steps[i])
	}
	return steps
}

func (g *GCP) gcloudStream(args ...string) error {
	return run.Stream(run.Opts{}, "gcloud", append(args, "--project", g.c.GCP.Project, "--quiet")...)
}

// ReleaseSteps build the image with Cloud Build and deploy it as a new
// revision of the Cloud Run service.
func (g *GCP) ReleaseSteps(d *Deployment) []engine.Step {
	c := g.c
	svc := c.Server.Name
	var image string
	size := RunSizes[c.Server.Size]
	return []engine.Step{
		{
			Name:  "build the container image with Cloud Build (" + c.App.Dockerfile + ")",
			Cost:  ui.Costs("only past Cloud Build's free monthly build minutes"),
			Check: always("uploads the project (no .git or .env files) and builds it in Google Cloud"),
			Apply: func() error {
				image = c.GCP.Region + "-docker.pkg.dev/" + c.GCP.Project + "/" + runRepo + "/" + c.App.Name + ":" + releaseTag()
				return g.cloudBuild(image)
			},
		},
		{
			Name: "Cloud Run service " + svc + " (" + size[0] + " CPU, " + size[1] + ", up to " + strconv.Itoa(runMaxInstances) + " instances)",
			Cost: ui.Costs("only while it handles requests, after a monthly free allowance; it scales to zero when idle"),
			Check: func() (engine.Status, string, error) {
				st, _, err := g.exists("run", "services", "describe", svc, "--region", c.GCP.Region, "--format=value(metadata.name)")
				if err != nil || st == engine.Missing {
					return engine.Missing, "public HTTPS service, scales to zero when idle", nil
				}
				return engine.Always, "deploy the new image as a new revision", nil
			},
			Apply: func() error { return g.deployRun(d, image) },
		},
		{
			Name:  "health check",
			Cost:  ui.Free,
			Check: always("the service answers on its HTTPS address"),
			Apply: func() error { return checkURL(d.URL, c.App.HealthPath, g.runLogsHint()) },
		},
	}
}

// cloudBuild uploads the build context and builds image from the Dockerfile.
func (g *GCP) cloudBuild(image string) error {
	c := g.c
	src, cleanup, err := contextTarGz(c.AppDir())
	if err != nil {
		return err
	}
	defer cleanup()
	cfg, err := os.CreateTemp("", "deployablerepo-cloudbuild-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(cfg.Name())
	b, _ := json.Marshal(map[string]any{
		"steps":  []any{map[string]any{"name": "gcr.io/cloud-builders/docker", "args": []string{"build", "--pull", "-f", c.App.Dockerfile, "-t", image, "."}}},
		"images": []string{image},
	})
	cfg.Write(b)
	cfg.Close()
	ui.Info("building %s", image)
	if err := g.gcloudStream("builds", "submit", src, "--config", cfg.Name()); err != nil {
		num, _ := g.gcloud("projects", "describe", c.GCP.Project, "--format=value(projectNumber)")
		ui.Info("If Cloud Build reported a permission error: new projects run builds as the Compute Engine default")
		ui.Info("service account, which may need permission to build. As a project owner:")
		ui.Info("  gcloud projects add-iam-policy-binding %s --member serviceAccount:%s-compute@developer.gserviceaccount.com --role roles/cloudbuild.builds.builder", c.GCP.Project, orNum(num))
		return fmt.Errorf("Cloud Build: %w", err)
	}
	return nil
}

func orNum(s string) string {
	if s == "" {
		return "PROJECT_NUMBER"
	}
	return s
}

// RunDeployArgs are the gcloud run deploy arguments, apart from the
// environment file. Secrets are passed by reference (NAME=secret:latest).
func (g *GCP) RunDeployArgs(image string, exists bool) []string {
	c := g.c
	size := RunSizes[c.Server.Size]
	args := []string{"run", "deploy", c.Server.Name, "--image", image, "--region", c.GCP.Region,
		"--service-account", gcpServiceAccountEmail(c), "--port", strconv.Itoa(c.App.Port),
		"--cpu", size[0], "--memory", size[1], "--min-instances", "0", "--max-instances", strconv.Itoa(runMaxInstances),
		"--allow-unauthenticated", "--labels", "managed-by=deployablerepo,environment=" + c.Environment}
	var refs []string
	for _, s := range c.Secrets.Items {
		refs = append(refs, s.Name+"="+secretID(c, s.Name)+":latest")
	}
	switch {
	case len(refs) > 0:
		args = append(args, "--set-secrets", strings.Join(refs, ","))
	case exists:
		args = append(args, "--clear-secrets")
	}
	if len(c.App.Env) == 0 && exists {
		args = append(args, "--clear-env-vars")
	}
	return args
}

// runEnvFile renders app.env as a gcloud --env-vars-file (YAML; each value
// a JSON string, which YAML reads the same way). PORT is left out: Cloud Run
// sets it.
func runEnvFile(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		if k != "PORT" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v, _ := json.Marshal(env[k])
		fmt.Fprintf(&b, "%s: %s\n", k, v)
	}
	return b.String()
}

func (g *GCP) deployRun(d *Deployment, image string) error {
	c := g.c
	if image == "" {
		return fmt.Errorf("no image was built")
	}
	st, _, _ := g.exists("run", "services", "describe", c.Server.Name, "--region", c.GCP.Region, "--format=value(metadata.name)")
	args := g.RunDeployArgs(image, st == engine.Exists)
	if env := runEnvFile(c.App.Env); env != "" {
		f, err := os.CreateTemp("", "deployablerepo-env-*.yaml")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		f.WriteString(env)
		f.Close()
		args = append(args, "--env-vars-file", f.Name())
	}
	if err := g.gcloudStream(args...); err != nil {
		ui.Info("%s", g.runLogsHint())
		return fmt.Errorf("Cloud Run deploy: %w", err)
	}
	u, err := g.gcloud("run", "services", "describe", c.Server.Name, "--region", c.GCP.Region, "--format=value(status.url)")
	if err != nil {
		return err
	}
	d.URL = u
	if p, err := url.Parse(u); err == nil {
		d.Host = p.Host
	}
	return nil
}

func (g *GCP) runLogsHint() string {
	return "Logs: gcloud run services logs read " + g.c.Server.Name + " --region " + g.c.GCP.Region + " --project " + g.c.GCP.Project
}

// checkURL waits for the app to answer on its public address.
func checkURL(base, path, logsHint string) error {
	if base == "" {
		return fmt.Errorf("the service's address isn't known")
	}
	if path == "" {
		path = "/"
	}
	u := strings.TrimSuffix(base, "/") + path
	client := &http.Client{Timeout: 15 * time.Second}
	var last string
	for i := 0; i < 20; i++ {
		resp, err := client.Get(u)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				ui.OK("%s answered HTTP %d", u, resp.StatusCode)
				return nil
			}
			last = resp.Status
		} else {
			last = err.Error()
		}
		time.Sleep(pollEvery)
	}
	ui.Info("%s", logsHint)
	return fmt.Errorf("%s isn't answering (%s)", u, last)
}

func (g *GCP) Summary(d *Deployment) {
	ui.Header("Deployed")
	ui.Info("URL:    %s", ui.Bold(d.URL))
	ui.Info("%s", g.runLogsHint())
	ui.Info("Cloud Run starts instances when requests arrive and stops them when idle (up to %d at once),", runMaxInstances)
	ui.Info("so you pay for the time it handles requests. Redeploy any time with the same command.")
}
