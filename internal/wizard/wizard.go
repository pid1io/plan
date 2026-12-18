// Package wizard is the program's front door. Plans are built in the
// pid1 Plan web app; here the program offers to run the project on
// this computer, to open the web app with the project's details filled in,
// and to apply a plan: it fetches it (or reads the file), does the setup
// that needs your own accounts (signing in, creating a Google Cloud project,
// choosing a billing account or subscription), then shows and applies it.
package wizard

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/deploy"
	"github.com/pid1io/plan/internal/local"
	"github.com/pid1io/plan/internal/project"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/tools"
	"github.com/pid1io/plan/internal/ui"
)

// WebURL is the web app where plans are built (set by main from
// --web, $PID1PLAN_WEB or the build).
var WebURL = "https://plan.pid1.io"

// Tagline and Welcome introduce pid1 Plan at the start menu (the browser
// page shows the same words). Keep them in the voice CLAUDE.md describes.
const Tagline = "a friendly guide from your project to a running app"

var Welcome = []string{
	"Built something with an AI assistant and want it online? You don't need to be an",
	"infrastructure engineer. Plan it in the pid1 Plan web app, where each choice is",
	"explained, then apply the plan here. Nothing that costs money is created until you've",
	"seen the plan and said yes, and whenever anything is about to be created, you're told",
	"first, with whether it can cost money.",
}

// StartQuestion is the start menu's question (the browser page matches it).
const StartQuestion = "What would you like to do?"

// Menu is what runs with no flags.
func Menu(dir string) error {
	if !ui.Interactive {
		return fmt.Errorf("no mode given and stdin is not a terminal: use apply CODE|FILE or --local (see --help)")
	}
	if !ui.Active() {
		fmt.Println(ui.Bold("pid1 Plan") + " · " + Tagline)
		fmt.Println()
		for _, l := range Welcome {
			fmt.Println(ui.Dim(l))
		}
		fmt.Println()
	}
	info := project.Detect(dir)
	ui.Info("Project: %s (%s), port %d", ui.Bold(info.Name), info.Kind, info.Port)

	// Back from the first question of a choice returns here.
	var last ui.Answers
	for {
		var pick int
		last, _ = ui.Record(last, 0, false, func() error {
			pick = chooseMode(dir)
			return nil
		})
		if err := runMode(dir, pick); !errors.Is(err, ui.ErrBack) {
			return err
		}
	}
}

func chooseMode(dir string) int {
	opts := []string{
		"Try it on this computer: runs in the background, so you can open it here or from your phone on the same Wi-Fi",
		"Build or change my plan: opens the pid1 Plan web app with this project's details filled in",
		"Apply my plan: from the web app with its apply code, or from the deployablerepo.yaml in this project",
	}
	if local.Running(dir) != nil {
		opts = append(opts, "Show the app running on this computer", "Stop the app running on this computer")
	}
	return ui.Choose(StartQuestion, opts, 0)
}

// runMode does what was picked from the menu. It returns ui.ErrBack if the
// user went back to the menu before anything was done.
func runMode(dir string, pick int) error {
	switch pick {
	case 0:
		var spec *config.Config
		if _, err := ui.Record(nil, 0, true, func() error {
			spec = SpecIfAny(dir)
			return nil
		}); err != nil {
			return err
		}
		ui.Roadmap(localRoadmap...)
		return local.Run(local.Options{Dir: dir, Config: spec})
	case 1:
		return BuildPlan(dir)
	case 2:
		var arg string
		if _, err := ui.Record(nil, 0, true, func() (err error) {
			arg, err = choosePlan(dir)
			return err
		}); err != nil {
			return err
		}
		return Apply(dir, arg, deploy.Options{})
	case 3:
		local.Status(dir)
	case 4:
		return local.Stop(dir)
	}
	return nil
}

// Sections shown as progress steps in the browser interface: "Label|start of
// the ui.Header that begins the step".
var (
	localRoadmap = []string{"Your app|Local mode", "Secrets|Secrets for the local run", "Firewall|Firewall", "Open it|Open it"}
	applyRoadmap = []string{"Get the plan|Your plan", "Get ready|Getting ready", "Check and sign in|Deploying", "Review the plan|Plan", "Deploy|Apply", "Done|Deployed"}
)

// planFiles are where a plan can be in the project, newest name first.
var planFiles = []string{config.PlanFile, config.DefaultProdFile, config.DefaultDevFile}

// FindPlan is the plan file in the project, or "".
func FindPlan(dir string) string {
	for _, f := range planFiles {
		p := filepath.Join(dir, f)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// choosePlan asks which plan to apply: the project's file, or a code.
func choosePlan(dir string) (string, error) {
	if f := FindPlan(dir); f != "" {
		if ui.Choose("Which plan?", []string{
			"The plan in this project: " + filepath.Base(f),
			"A plan from the web app: I have an apply code",
		}, 0) == 0 {
			return f, nil
		}
	}
	ui.Info("Your plan's review page in the web app (%s) has its apply code.", WebURL)
	return ui.AskRequired("Apply code (like K7QX-2MPD-9HTR)", "")
}

// SpecIfAny loads the project's plan for local runs (to reuse the app name,
// port, env and secret names).
func SpecIfAny(dir string) *config.Config {
	for _, f := range planFiles {
		p := filepath.Join(dir, f)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		c, err := config.Load(p)
		if err != nil {
			ui.Warn("ignoring %s: %v", f, err)
			continue
		}
		if ui.Confirm("Use app settings and secret names from "+f+"?", true) {
			return c
		}
	}
	return nil
}

// BuildPlan opens the web app on a new plan, with what can be found out
// about the project filled in. The details travel in the part of the link
// after #, which browsers don't send to the web app's server.
func BuildPlan(dir string) error {
	link := PlanLink(project.Detect(dir))
	ui.Header("Build your plan")
	ui.Info("Your plan is built in the pid1 Plan web app: it asks one question at a time, explains")
	ui.Info("each choice, and suggests one when you're not sure. This project's details are filled in.")
	ui.Info("When it's ready, its review page gives you an apply code. Then run: pid1plan apply CODE")
	ui.Info("")
	ui.Info("Open: %s", link)
	ui.OpenBrowser(link)
	return nil
}

// PlanLink is the web app's new-plan page, with the project's details.
func PlanLink(info project.Info) string {
	q := url.Values{}
	q.Set("name", info.Name)
	q.Set("kind", info.Kind)
	q.Set("port", strconv.Itoa(info.Port))
	if info.Kind == "go" && info.Main != "" {
		q.Set("main", info.Main)
	}
	if info.Kind != "go" {
		q.Set("build", info.Build)
		q.Set("start", info.Start)
		q.Set("packages", strings.Join(info.Packages, " "))
	}
	if info.Dockerfile != "" {
		q.Set("dockerfile", info.Dockerfile)
		if info.DockerPort > 0 {
			q.Set("dockerport", strconv.Itoa(info.DockerPort))
		}
	}
	return strings.TrimRight(WebURL, "/") + "/#/new?" + q.Encode()
}

// Apply gets the plan (a file, or a code to fetch it with from the web
// app), gets the accounts it uses ready, then shows and applies it.
func Apply(dir, arg string, o deploy.Options) error {
	ui.Roadmap(applyRoadmap...)
	ui.Header("Your plan")
	path, err := planPath(dir, arg)
	if err != nil {
		return err
	}
	c, err := config.Load(path)
	if err != nil {
		return err
	}
	ui.OK("plan: %s (%s, on %s)", filepath.Base(path), c.App.Name, c.Provider)
	if tools.EnvDir() == "" {
		tools.SetProjectDir(c.AppDir())
	}
	deploy.SetupState = filepath.Join(c.AppDir(), local.StateDir, "setup.json")
	if err := prepare(c); err != nil {
		return err
	}
	return deploy.Run(c, o)
}

// planPath turns apply's argument into a plan file: the project's own when
// there's none, the file named, or the plan an apply code fetches (saved in
// the project as deployablerepo.yaml).
func planPath(dir, arg string) (string, error) {
	if arg == "" {
		if f := FindPlan(dir); f != "" {
			return f, nil
		}
		return "", fmt.Errorf("there's no plan in this project yet. Build one in the web app (%s), then run: pid1plan apply CODE", WebURL)
	}
	if strings.HasSuffix(arg, ".yaml") || strings.HasSuffix(arg, ".yml") || strings.ContainsAny(arg, `/\`) {
		return arg, nil
	}
	b, name, err := FetchPlan(WebURL, arg)
	if err != nil {
		return "", err
	}
	ui.OK("fetched the plan %q from the web app", name)
	return savePlan(dir, b)
}

// savePlan keeps a fetched plan in the project, so later deploys and local
// runs use it without the web app.
func savePlan(dir string, b []byte) (string, error) {
	path := filepath.Join(dir, config.PlanFile)
	old, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		ui.Creating("the file "+config.PlanFile+" in your project, with the plan (safe to commit: it holds secret names only)", ui.Free)
	case err != nil:
		return "", err
	case string(old) == string(b):
		return path, nil
	default:
		ui.Info("%s in your project is different from the plan in the web app.", config.PlanFile)
		if !ui.Confirm("Replace it with the web app's version?", true) {
			return "", errors.New("kept your " + config.PlanFile + ": run pid1plan apply (no code) to apply it as it is")
		}
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// prepare gets each account the plan uses ready, before the plan is shown:
// signed in (with a walk through creating the account if it's new), and
// what the web app can't know chosen here: the Google Cloud project created
// and linked to billing, and the Azure subscription.
func prepare(c *config.Config) error {
	ui.Header("Getting ready")
	seen := map[string]bool{}
	for _, cl := range []string{c.Provider, c.DNSProvider(), c.SecretsProvider()} {
		if cl == "" || cl == "ssh" || seen[cl] {
			continue
		}
		seen[cl] = true
		switch cl {
		case "aws":
			prof, err := deploy.SetupAccount("aws", c.AWS.Profile)
			if err != nil {
				return err
			}
			c.AWS.Profile = prof
		case "gcp":
			if _, err := deploy.SetupAccount("gcp", ""); err != nil {
				return err
			}
			if err := ensureGCPProject(c); err != nil {
				return err
			}
		case "azure":
			if _, err := deploy.SetupAccount("azure", ""); err != nil {
				return err
			}
			if c.Azure.Subscription == "" {
				sub, err := pickSubscription()
				if err != nil {
					return err
				}
				c.Azure.Subscription = sub
			}
		default:
			if _, err := deploy.SetupAccount(cl, ""); err != nil {
				return err
			}
		}
	}
	if len(seen) == 0 {
		ui.OK("no cloud accounts to sign in to: the server is reached with your SSH key")
	}
	return nil
}

func ensureBilling(project string) error {
	out, err := run.Out("gcloud", "billing", "projects", "describe", project, "--format=value(billingEnabled)")
	if err == nil && strings.EqualFold(out, "true") {
		ui.OK("billing is enabled on %s", project)
		return nil
	}
	ui.Warn("project %s has no billing account linked; it needs one before anything can run in it", project)
	out, _ = run.Out("gcloud", "billing", "accounts", "list", "--filter=open=true", "--format=value(name,displayName)")
	var ids, labels []string
	for _, line := range strings.Split(out, "\n") {
		if f := strings.SplitN(strings.TrimSpace(line), "\t", 2); f[0] != "" {
			ids = append(ids, strings.TrimPrefix(f[0], "billingAccounts/"))
			labels = append(labels, strings.Join(f, "  "))
		}
	}
	if len(ids) == 0 {
		url := "https://console.cloud.google.com/billing/linkedaccount?project=" + project
		ui.Info("Create or link a billing account here: %s", url)
		ui.OpenBrowser(url)
		ui.Pause("Link billing, then come back")
		return nil
	}
	i := ui.Choose("Link which billing account?", labels, 0)
	ui.Creating("a link from project "+project+" to billing account "+ids[i]+" now, before the plan",
		"free in itself: it lets the project's resources be billed, and nothing in it costs money until you approve the plan")
	return run.Interactive("gcloud", "billing", "projects", "link", project, "--billing-account="+ids[i])
}

func pickSubscription() (string, error) {
	out, _ := run.Out("az", "account", "list", "--query", "[?state=='Enabled'].[id,name]", "-o", "tsv")
	var ids, labels []string
	for _, line := range strings.Split(out, "\n") {
		if f := strings.SplitN(strings.TrimSpace(line), "\t", 2); len(f) == 2 {
			ids = append(ids, f[0])
			labels = append(labels, f[1]+"  "+ui.Dim(f[0]))
		}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("no enabled Azure subscription found: create one at https://portal.azure.com/#view/Microsoft_Azure_Billing/SubscriptionsBlade")
	case 1:
		ui.OK("Azure subscription: %s", labels[0])
		return ids[0], nil
	}
	return ids[ui.Choose("Which Azure subscription should it use?", labels, 0)], nil
}
