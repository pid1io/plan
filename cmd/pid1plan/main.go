// Command pid1 Plan is a friendly guide from a project to a running app,
// for people building with AI assistants who aren't infrastructure engineers:
// it runs the app locally in the background, walks through a guided
// deployment to a cloud provider, or applies a production YAML spec.
package main

import (
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/pid1io/plan/internal/deploy"
	"github.com/pid1io/plan/internal/gui"
	"github.com/pid1io/plan/internal/local"
	"github.com/pid1io/plan/internal/project"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/tools"
	"github.com/pid1io/plan/internal/ui"
	"github.com/pid1io/plan/internal/wizard"
)

var version = "dev" // set with -ldflags "-X main.version=..."

// testWarning is shown on every run (on stderr, so piped output such as
// --example stays clean) and at the top of the browser page.
const testWarning = "⚠  Early test version: not ready for production yet. Read each plan before you say yes; nothing that costs money is created until you do."

//go:embed examples/deployablerepo.prod.yaml
var exampleSpec string

// webURL is the web app where plans are built: set at build time with
// -ldflags "-X main.webURL=https://...", or with --web or $PID1PLAN_WEB.
var webURL = "https://plan.pid1.io"

const usage = `pid1plan (pid1 Plan): a friendly guide from your project to a running app.

New here? Build a plan in the pid1 Plan web app: it asks one question at a
time and explains each choice. Then apply it here, in your project's folder.
Nothing that costs money is created until you've seen the plan and said yes, and
anything about to be created is announced first, with whether it can cost money.

Usage:
  pid1plan                     start here: in your browser on a desktop,
                               in the terminal otherwise (or over SSH)
  pid1plan plan                open the web app to build or change your plan,
                               with this project's details filled in
  pid1plan apply CODE          fetch the plan with the apply code from the web
                               app, save it as deployablerepo.yaml, and apply it
  pid1plan apply [FILE]        apply a plan file (default: the project's
                               deployablerepo.yaml)
  pid1plan --local             build and run in the background on this machine
  pid1plan --status            show the local app
  pid1plan --stop              stop the local app
  pid1plan --gui               the start page in the browser (prints the link)
  pid1plan --cli               the start menu in the terminal
  pid1plan --example           print an annotated plan file
  pid1plan --tools             list the private tool copies in .deployablerepo/tools
  pid1plan --install-tools aws,gcloud,az,go|all
                               download tools privately ahead of time (no admin needed)

Options:
  --plan      with apply: show what would change, change nothing
  --yes       with apply: apply without asking (secrets and sign-in may still prompt)
  --dir DIR   project directory (default: current directory)
  --web URL   the web app's address (or PID1PLAN_WEB=URL)
  -v          print every external command
  PID1PLAN_TOOLS=DIR   keep private tools in DIR (e.g. shared by several projects)
  --version
`

func main() {
	if len(os.Args) == 3 && os.Args[1] == "__supervise" {
		if err := local.Supervise(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	fmt.Fprintln(os.Stderr, testWarning)
	fmt.Fprintln(os.Stderr)

	args := os.Args[1:]
	command := ""
	if len(args) > 0 && (args[0] == "apply" || args[0] == "plan") {
		command, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("pid1plan", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	var (
		localMode = fs.Bool("local", false, "")
		devMode   = fs.Bool("dev", false, "")
		prodFile  = fs.String("prod", "", "")
		stop      = fs.Bool("stop", false, "")
		status    = fs.Bool("status", false, "")
		example   = fs.Bool("example", false, "")
		plan      = fs.Bool("plan", false, "")
		yes       = fs.Bool("yes", false, "")
		dir       = fs.String("dir", ".", "")
		verbose   = fs.Bool("v", false, "")
		showVer   = fs.Bool("version", false, "")
		listTools = fs.Bool("tools", false, "")
		install   = fs.String("install-tools", "", "")
		guiMode   = fs.Bool("gui", false, "")
		cliMode   = fs.Bool("cli", false, "")
		web       = fs.String("web", "", "")
	)
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	applyArg := ""
	if command == "apply" && fs.NArg() > 0 {
		// Options can come after the code or file too: apply K7QX-… --plan
		applyArg = fs.Arg(0)
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			os.Exit(2)
		}
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n\n%s", fs.Arg(0), usage)
		os.Exit(2)
	}
	wizard.WebURL = webURL
	if v := firstEnv("PID1PLAN_WEB", "DEPLOYABLEREPO_WEB"); v != "" {
		wizard.WebURL = v
	}
	if *web != "" {
		wizard.WebURL = *web
	}
	wizard.UserAgent = "pid1plan/" + version
	run.Verbose = *verbose
	tools.SetProjectDir(*dir)
	run.Resolve = tools.Resolve

	modes := 0
	for _, b := range []bool{command != "", *localMode, *devMode, *prodFile != "", *stop, *status, *example, *listTools, *install != "", *guiMode, *cliMode} {
		if b {
			modes++
		}
	}
	if modes > 1 {
		fmt.Fprint(os.Stderr, "choose one mode\n\n"+usage)
		os.Exit(2)
	}

	opts := deploy.Options{PlanOnly: *plan, Yes: *yes}
	var err error
	switch {
	case *showVer:
		fmt.Println("pid1plan", version)
	case *example:
		fmt.Print(exampleSpec)
	case *listTools:
		err = tools.List()
	case *install != "":
		err = tools.InstallList(*install, *dir)
	case *localMode:
		err = local.Run(local.Options{Dir: *dir, Config: wizard.SpecIfAny(*dir)})
	case *stop:
		err = local.Stop(*dir)
	case *status:
		local.Status(*dir)
	case command == "plan":
		err = wizard.BuildPlan(*dir)
	case command == "apply":
		err = wizard.Apply(*dir, applyArg, opts)
	case *prodFile != "":
		err = wizard.Apply(*dir, *prodFile, opts)
	case *devMode:
		err = fmt.Errorf("the guided setup has moved to the pid1 Plan web app (%s). Run: pid1plan plan", wizard.WebURL)
	case *guiMode || (!*cliMode && hasDesktop()):
		err = startGUI(*dir, !*guiMode || hasDesktop())
	default:
		err = wizard.Menu(*dir)
	}
	deploy.OfferForgetAccessKey() // no-op unless this run saved an AWS access key
	if errors.Is(err, ui.ErrStopped) {
		ui.Info("%v", err)
		return
	}
	if err != nil {
		ui.Fail("%v", err)
		ui.Info("")
		ui.Info("Stuck? That's normal. Paste this message and the output above into your AI assistant")
		ui.Info("and ask what it means and what to do next. Then run the same command again: whatever")
		ui.Info("is already set up is found and reused.")
		os.Exit(1)
	}
}

// hasDesktop reports whether a browser can be opened here: not over SSH,
// and on Linux only with a graphical session.
func hasDesktop() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	switch runtime.GOOS {
	case "windows", "darwin":
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func startGUI(dir string, open bool) error {
	info := project.Detect(dir)
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	return gui.Run(gui.Options{
		Project: gui.Project{Name: info.Name, Kind: info.Kind, Dir: abs},
		Menu: func() error {
			err := wizard.Menu(dir)
			deploy.OfferForgetAccessKey()
			return err
		},
		Open: open,
	})
}

// firstEnv returns the first of the environment variables that's set: the
// current name, then the one from before the rename to pid1 Plan.
func firstEnv(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}
