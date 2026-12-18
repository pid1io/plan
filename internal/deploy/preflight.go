package deploy

import (
	"errors"
	"fmt"
	"runtime"

	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/tools"
	"github.com/pid1io/plan/internal/ui"
)

// CLI describes a provider's command-line tool and how to get an account.
type CLI struct {
	Bin     string
	Label   string
	Docs    string            // install docs
	Install map[string]string // GOOS -> one-line install command
	// Identity returns who is signed in, or an error if nobody is.
	Identity func() (string, error)
	// Verify, when set, proves the sign-in still works by getting a fresh
	// token (Identity may only read local settings, which outlive an
	// expired sign-in). It changes nothing in the account.
	Verify func() error
	// Logins are the ways to sign in, offered as a menu.
	Logins []Login
}

// Login is one way to sign in to a CLI: run it with Args, or call Do.
type Login struct {
	Label string
	Args  []string
	Do    func() error
}

// Ensure makes sure the CLI is installed and signed in.
func (c CLI) Ensure() error {
	if err := c.Get(); err != nil {
		return err
	}
	return c.SignIn()
}

// Get makes sure the CLI is available: a private copy, or a system install.
func (c CLI) Get() error {
	if !run.Has(c.Bin) {
		ui.Warn("the %s CLI (%s) is not installed", c.Label, c.Bin)
		if _, ok := tools.Lookup(c.Bin); ok {
			tools.Offer(c.Bin)
		}
	}
	for !run.Has(c.Bin) {
		ui.Info("To install it system-wide instead:")
		cmd := c.Install[runtime.GOOS]
		if cmd != "" {
			ui.Cmd(cmd)
		}
		ui.Info("Docs: %s", c.Docs)
		if !ui.Interactive {
			return fmt.Errorf("%s CLI not installed", c.Label)
		}
		if cmd != "" && ui.Confirm("Run that install command now?", true) {
			if err := run.Shell(cmd); err != nil {
				ui.Warn("install command failed: %v", err)
			}
		} else {
			ui.Pause("Install it in another terminal")
		}
		if !run.Has(c.Bin) {
			ui.Warn("still can't find %s on PATH (you may need to open a new terminal and rerun)", c.Bin)
			if !ui.Confirm("Try again?", true) {
				return fmt.Errorf("%s CLI not installed", c.Label)
			}
		}
	}
	return nil
}

// SignedIn reports who the CLI is signed in as, if anyone.
func (c CLI) SignedIn() (string, bool) {
	who, err := c.check()
	return who, err == nil
}

// errExpired means an account is configured but its sign-in no longer works.
var errExpired = errors.New("sign-in expired")

// check returns who is signed in, errExpired if the sign-in no longer works,
// or another error if nobody is signed in.
func (c CLI) check() (string, error) {
	if !run.Has(c.Bin) {
		return "", fmt.Errorf("%s not installed", c.Bin)
	}
	who, err := c.Identity()
	if err != nil {
		return "", err
	}
	if who == "" {
		return "", errors.New("not signed in")
	}
	if c.Verify != nil {
		if err := c.Verify(); err != nil {
			return who, fmt.Errorf("%w: %v", errExpired, err)
		}
	}
	return who, nil
}

// SignIn offers the ways to sign in until one works.
func (c CLI) SignIn() error {
	for {
		who, err := c.check()
		if err == nil {
			ui.OK("%s: signed in as %s", c.Label, who)
			return nil
		}
		if errors.Is(err, errExpired) {
			ui.Warn("%s: the sign-in for %s has expired (or needs you to sign in again)", c.Label, who)
		} else {
			ui.Warn("%s CLI is not signed in", c.Label)
		}
		if !ui.Interactive {
			return fmt.Errorf("%s CLI not signed in: %v", c.Label, err)
		}
		labels := make([]string, 0, len(c.Logins)+1)
		for _, l := range c.Logins {
			labels = append(labels, l.Label)
		}
		labels = append(labels, "Cancel")
		i := ui.Choose("How do you want to sign in?", labels, 0)
		if i == len(c.Logins) {
			return fmt.Errorf("%s sign-in cancelled", c.Label)
		}
		l := c.Logins[i]
		err = nil
		if l.Do != nil {
			err = l.Do()
		} else {
			err = run.Interactive(c.Bin, l.Args...)
		}
		if err != nil {
			ui.Warn("sign-in failed: %v", err)
		}
	}
}
