package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// SetupStep is one step of an account-setup checklist.
type SetupStep struct {
	Title string
	Lines []string // what to do
	Link  string   // the console page where it's done
	Code  string   // text to copy into the console (a policy)
	// Run, when set, does the step (or most of it) for the user; Action is
	// its button label.
	Action string
	Run    func() error
	// Check, when set, verifies the step and explains what's missing. Without
	// it the user confirms the step themselves.
	Check    func() (ok bool, why string)
	Optional bool
}

// SetupState is the file where finished steps that can't be checked
// automatically are remembered, so a checklist resumes where it stopped.
// The wizard points it at <project>/.deployablerepo/setup.json.
var SetupState string

func loadDone() map[string]bool {
	m := map[string]bool{}
	if SetupState != "" {
		if b, err := os.ReadFile(SetupState); err == nil {
			_ = json.Unmarshal(b, &m)
		}
	}
	return m
}

func remember(key string) {
	if SetupState == "" {
		return
	}
	m := loadDone()
	m[key] = true
	dir := filepath.Dir(SetupState)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitignore")); err != nil {
		_ = os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*\n"), 0o644)
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	_ = os.WriteFile(SetupState, b, 0o644)
}

// ErrSetupStopped is returned when the user stops a checklist.
var ErrSetupStopped = fmt.Errorf("setup %w: run pid1plan again to pick up where you left off (finished steps are skipped)", ui.ErrStopped)

// Checklist walks through steps in order. Steps whose Check already passes
// are ticked without asking, so running it again resumes where it stopped.
func Checklist(title string, steps []SetupStep) error {
	titles := make([]string, len(steps))
	done := make([]bool, len(steps))
	for i, s := range steps {
		titles[i] = s.Title
	}
	remembered := loadDone()
	for i, s := range steps {
		key := title + ": " + s.Title
		if s.Check != nil {
			if ok, _ := s.Check(); ok {
				done[i] = true
				ui.OK("%s: already done", s.Title)
				continue
			}
		} else if remembered[key] {
			done[i] = true
			ui.OK("%s: done earlier", s.Title)
			continue
		}
		note := ""
	ask:
		for {
			var labels, acts []string
			add := func(label, act string) { labels, acts = append(labels, label), append(acts, act) }
			if s.Run != nil {
				add(s.Action, "run")
			}
			switch {
			case s.Check != nil && s.Run != nil:
				add("Check again", "check")
			case s.Check != nil:
				add("I've done this: check it", "check")
			default:
				add("Done: next step", "next")
			}
			if s.Link != "" && !ui.Active() { // the page shows the link as a button
				add("Open the page in my browser", "open")
			}
			if s.Optional {
				add("Skip this step", "next")
			}
			add("Stop for now", "stop")

			i := ui.Checklist(ui.Prompt{Question: title, Options: labels, Steps: titles, Done: done, Current: i, Lines: s.Lines, Link: s.Link, Code: s.Code, Note: note})
			switch acts[i] {
			case "stop":
				return ErrSetupStopped
			case "open":
				ui.OpenBrowser(s.Link)
				continue
			case "next":
				break ask
			case "run":
				if err := s.Run(); err != nil {
					note = err.Error()
					continue
				}
				if s.Check == nil {
					break ask
				}
			}
			if ok, why := s.Check(); ok {
				break ask
			} else {
				note = "Not done yet"
				if why != "" {
					note += ": " + why
				}
			}
		}
		done[i] = true
		if s.Check == nil {
			remember(key)
		}
		ui.OK("%s", s.Title)
	}
	return nil
}

// SetupAccount gets the user from wherever they are (no account, an account
// but no sign-in here, or fully set up) to a CLI signed in with an account
// that can deploy, before a plan is applied. For AWS it returns
// the CLI profile to use, which changes when a new SSO profile is set up
// alongside root-user keys.
func SetupAccount(provider, awsProfile string) (string, error) {
	switch provider {
	case "aws":
		return setupAWS(awsProfile)
	case "gcp":
		return awsProfile, setupGCP()
	case "azure":
		return awsProfile, setupAzure()
	case "digitalocean":
		_, err := doToken.get()
		return awsProfile, err
	case "hetzner":
		_, err := hetznerToken.get()
		return awsProfile, err
	}
	return awsProfile, nil
}

// startingPoint asks whether the user is new to this cloud.
func startingPoint(cli CLI) (fresh bool, err error) {
	if err := cli.Get(); err != nil {
		return false, err
	}
	who, err := cli.check()
	if err == nil {
		ui.OK("%s: signed in as %s", cli.Label, who)
		return false, nil
	}
	if errors.Is(err, errExpired) {
		// They have an account: go straight to signing in again.
		ui.Warn("%s: this computer was signed in as %s, but that sign-in has expired", cli.Label, who)
		return false, nil
	}
	return ui.Choose("Where are you starting from with "+cli.Label+"?", []string{
		"I don't have an account yet: walk me through it",
		"I have an account, but this computer isn't signed in to it",
	}, 0) == 0, nil
}

// --- AWS ---

func awsProf(profile string) []string {
	if profile == "" {
		return nil
	}
	return []string{"--profile", profile}
}

func awsCallerARN(profile string) (string, error) {
	return run.Out("aws", append([]string{"sts", "get-caller-identity", "--query", "Arn", "--output", "text"}, awsProf(profile)...)...)
}

func isRootARN(arn string) bool { return strings.HasSuffix(arn, ":root") }

func setupAWS(profile string) (string, error) {
	cli := AWSCLI(profile)
	fresh, err := startingPoint(cli)
	if err != nil {
		return profile, err
	}
	ssoProfile := profile
	if ssoProfile == "" {
		ssoProfile = "default"
	}
	steps := awsSteps(ssoProfile, "")
	if !fresh {
		if _, ok := cli.SignedIn(); !ok {
			if err := cli.SignIn(); err != nil {
				return profile, err
			}
		}
		arn, err := awsCallerARN(profile)
		if err != nil || !isRootARN(arn) {
			return profile, err
		}
		// Signed in as the root user (with its access keys): set up a proper
		// user, in a profile of its own so the root keys don't override it.
		ui.Warn("the CLI is signed in as the account's root user")
		ui.Info("AWS recommends never using the root user for everyday work. The steps below create a user")
		ui.Info("for you in IAM Identity Center and sign this computer in as that user instead.")
		ssoProfile = "deployablerepo"
		if profile != "" {
			ssoProfile = profile + "-sso"
		}
		steps = awsSteps(ssoProfile, profile)[1:]
		steps = append(steps, SetupStep{
			Title:    "Delete the root user's access keys",
			Link:     "https://console.aws.amazon.com/iam/home#/security_credentials",
			Optional: true,
			Lines: []string{
				"This computer is now signed in as your own user (profile " + ssoProfile + "), so the root keys aren't needed.",
				"As the root user, open Security credentials, and under Access keys choose Actions, Delete.",
				"Root access keys can do anything to the account; AWS recommends having none.",
			},
		})
	}
	if err := Checklist("Set up AWS", steps); err != nil {
		return profile, err
	}
	if ssoProfile == "default" {
		return "", nil
	}
	return ssoProfile, nil
}

// awsSteps are the account checklist. adminProfile is a CLI profile signed
// in as the root user, if there is one; otherwise steps that need admin
// rights sign in for a moment with `aws login`.
func awsSteps(profName, adminProfile string) []SetupStep {
	profile := profName
	if profile == "default" {
		profile = ""
	}
	signedInAsUser := func() (bool, string) {
		if !run.Has("aws") {
			return false, "the AWS CLI isn't installed yet"
		}
		arn, err := awsCallerARN(profile)
		if err != nil {
			return false, "this computer isn't signed in yet"
		}
		if isRootARN(arn) {
			return false, "signed in as the root user; sign in as the user you created"
		}
		return true, ""
	}
	return []SetupStep{
		{
			Title: "Create your AWS account",
			Link:  "https://portal.aws.amazon.com/billing/signup",
			Lines: []string{
				"Sign up with your email address. This creates the account's root user: keep its password safe.",
				"Add a payment card. AWS charges only for what you use; the next steps set up a budget alert.",
				"Confirm your phone number, then choose the free Basic support plan.",
				"New accounts can take a few minutes (rarely up to a day) to be fully activated. AWS emails you when it's ready.",
			},
		},
		{
			Title:    "Protect the root user with MFA",
			Link:     "https://console.aws.amazon.com/iam/home#/security_credentials",
			Optional: true,
			Lines: []string{
				"Signed in as the root user, open Security credentials and choose Assign MFA device.",
				"An authenticator app or a passkey both work. Strongly recommended: the root user can do anything, including close the account.",
			},
		},
		{
			Title: "Let users see billing (needed for the budget alert)",
			Link:  "https://console.aws.amazon.com/billing/home#/account",
			Lines: []string{
				"As the root user, open Account and scroll to \"IAM user and role access to Billing information\".",
				"Choose Edit, tick Activate IAM Access, and choose Update.",
			},
		},
		{
			Title: "Turn on IAM Identity Center",
			Link:  "https://console.aws.amazon.com/singlesignon/home",
			Lines: []string{
				"At the top right of the console, pick the region you want to deploy in (for example US East (N. Virginia)).",
				"Choose Enable, and accept enabling it with AWS Organizations.",
				"Remember the region: you'll be asked for it when signing in.",
			},
		},
		{
			Title: "Create a user for yourself",
			Link:  "https://console.aws.amazon.com/singlesignon/home#/users",
			Lines: []string{
				"In IAM Identity Center, open Users and choose Add user.",
				"Enter a username and your email address, then Next, Next, Add user.",
				"Open the invitation email, accept it, choose a password and set up MFA.",
			},
		},
		{
			Title:  "Give your user access to this account",
			Link:   "https://console.aws.amazon.com/singlesignon/home#/permissionSets",
			Action: "Do it for me",
			Run:    func() error { return awsGrantAccess(adminProfile) },
			Lines: []string{
				"Your user needs a permission set: PowerUserAccess (servers, DNS, secrets, budgets) plus a small policy that lets pid1 Plan create each server's own identity (IAM roles named deployablerepo-*).",
				"Do it for me: signs in as the root user for a moment (temporary credentials, no access keys), creates the deployablerepo permission set and assigns it to your user in this account.",
				"Or by hand: in Permission sets choose Create permission set, Custom; attach PowerUserAccess; add the inline policy below; name it deployablerepo. Then in AWS accounts, tick your account, Assign users or groups, pick your user and pid1 Plan, Submit.",
				"Treat this permission set like admin access: a role it creates could be given more rights.",
			},
			Code: AWSDeployerPolicy,
		},
		{
			Title:  "Sign in on this computer",
			Action: "Sign in",
			Lines: []string{
				"You'll need the AWS access portal URL: IAM Identity Center shows it on its Dashboard (Settings summary).",
				"It looks like https://d-1234567890.awsapps.com/start.",
				"Then you get a link and a code: open it on any device, sign in as the user you created (not the root user) and allow access.",
			},
			Link:  "https://console.aws.amazon.com/singlesignon/home#/dashboard",
			Run:   func() error { return awsSSOLogin(profName) },
			Check: signedInAsUser,
		},
	}
}

// --- Google Cloud ---

func setupGCP() error {
	cli := GCPCLI()
	fresh, err := startingPoint(cli)
	if err != nil {
		return err
	}
	if !fresh {
		return cli.SignIn()
	}
	return Checklist("Set up Google Cloud", []SetupStep{
		{
			Title:    "Get a Google account",
			Link:     "https://accounts.google.com/signup",
			Optional: true,
			Lines:    []string{"Any Gmail or Google Workspace account works. Skip this if you have one."},
		},
		{
			Title: "Start Google Cloud (free trial)",
			Link:  "https://console.cloud.google.com/freetrial",
			Lines: []string{
				"Sign in, accept the terms and add a payment card. New customers get free credit for the first months.",
				"The trial doesn't charge you unless you upgrade to a paid account; a budget alert is set up later.",
			},
		},
		{
			Title:  "Sign in on this computer",
			Action: "Sign in",
			Lines:  []string{"A browser page opens: sign in with the same Google account and allow access."},
			Run:    cli.SignIn,
			Check: func() (bool, string) {
				if _, ok := cli.SignedIn(); ok {
					return true, ""
				}
				return false, "this computer isn't signed in yet"
			},
		},
		{
			Title: "Have a billing account",
			Link:  "https://console.cloud.google.com/billing",
			Lines: []string{
				"The free trial creates one (usually called My Billing Account). Servers can't be created without it.",
				"If none is listed, choose Create account on that page and follow it.",
			},
			Check: func() (bool, string) {
				out, err := run.Out("gcloud", "billing", "accounts", "list", "--filter=open=true", "--format=value(name)")
				if err != nil {
					return false, err.Error()
				}
				if strings.TrimSpace(out) == "" {
					return false, "no open billing account found"
				}
				return true, ""
			},
		},
	})
}

// --- Azure ---

func setupAzure() error {
	cli := AzureCLI()
	fresh, err := startingPoint(cli)
	if err != nil {
		return err
	}
	if !fresh {
		return cli.SignIn()
	}
	providers := []string{"Microsoft.Compute", "Microsoft.Network", "Microsoft.KeyVault"}
	return Checklist("Set up Azure", []SetupStep{
		{
			Title: "Create an Azure account",
			Link:  "https://azure.microsoft.com/free/",
			Lines: []string{
				"Choose Try Azure for free (or Pay as you go) and sign in with a Microsoft account, or create one.",
				"Verify your phone number and add a payment card.",
				"Free accounts get credit for 30 days and a spending limit: you're not charged unless you upgrade.",
			},
		},
		{
			Title:  "Sign in on this computer",
			Action: "Sign in",
			Lines:  []string{"A browser page opens: sign in with the same Microsoft account."},
			Run:    cli.SignIn,
			Check: func() (bool, string) {
				if _, ok := cli.SignedIn(); ok {
					return true, ""
				}
				return false, "this computer isn't signed in yet"
			},
		},
		{
			Title: "Have an active subscription",
			Link:  "https://portal.azure.com/#view/Microsoft_Azure_Billing/SubscriptionsBlade",
			Lines: []string{
				"Sign-up creates one (usually Azure subscription 1). Its status must be Active.",
				"If it is disabled or the free credit has ended, choose Upgrade on that page to keep using it.",
			},
			Check: func() (bool, string) {
				out, err := run.Out("az", "account", "list", "--refresh", "--query", "[?state=='Enabled'].id", "-o", "tsv", "--only-show-errors")
				if err != nil {
					return false, err.Error()
				}
				if strings.TrimSpace(out) == "" {
					return false, "no active subscription found"
				}
				return true, ""
			},
		},
		{
			Title:  "Turn on the services the deployment uses",
			Action: "Turn them on",
			Lines: []string{
				"New subscriptions must register each Azure service before first use: " + strings.Join(providers, ", ") + ".",
				"This takes a minute or two.",
			},
			Run: func() error {
				for _, p := range providers {
					ui.Step("registering %s", p)
					if _, err := run.Out("az", "provider", "register", "--namespace", p, "--wait", "--only-show-errors"); err != nil {
						return err
					}
				}
				return nil
			},
			Check: func() (bool, string) {
				var off []string
				for _, p := range providers {
					st, err := run.Out("az", "provider", "show", "--namespace", p, "--query", "registrationState", "-o", "tsv", "--only-show-errors")
					if err != nil || st != "Registered" {
						off = append(off, p)
					}
				}
				if len(off) > 0 {
					return false, "not registered yet: " + strings.Join(off, ", ")
				}
				return true, ""
			},
		},
	})
}

// activationHint explains errors that brand-new cloud accounts give before
// they are fully activated.
func activationHint(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	for _, p := range []string{"PendingVerification", "OptInRequired", "Blocked", "account is currently being verified"} {
		if strings.Contains(s, p) {
			return fmt.Errorf("%w\n\nThe AWS account isn't fully activated yet. New accounts usually activate within minutes, rarely up to 24 hours (AWS emails you). Run the same command again later: everything already created is reused", err)
		}
	}
	for _, p := range []string{"MissingSubscriptionRegistration", "SubscriptionNotRegistered"} {
		if strings.Contains(s, p) {
			return fmt.Errorf("%w\n\nThe Azure subscription hasn't turned on a service this needs yet. Run: az provider register --namespace <the namespace above> --wait, then run this again", err)
		}
	}
	for _, p := range []string{"ReadOnlyDisabledSubscription", "SubscriptionDisabled", "billing account", "BILLING_DISABLED"} {
		if strings.Contains(s, p) {
			return fmt.Errorf("%w\n\nBilling isn't active for this account or subscription (for example, the free trial has ended). Fix it in the provider's billing console, then run this again", err)
		}
	}
	return err
}
