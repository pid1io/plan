package wizard

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// cliMessage turns a failed command's output into what the user needs to
// read: gcloud's "ERROR: (gcloud.x.y) " prefix and blank lines removed.
func cliMessage(err error) string {
	var re *run.Error
	if !errors.As(err, &re) || strings.TrimSpace(re.Stderr) == "" {
		return err.Error()
	}
	var lines []string
	for _, l := range strings.Split(re.Stderr, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "WARNING:") {
			continue
		}
		l = regexp.MustCompile(`^ERROR: \([a-z0-9._-]+\) `).ReplaceAllString(l, "")
		lines = append(lines, l)
	}
	if len(lines) == 0 {
		return err.Error()
	}
	return strings.Join(lines, "\n")
}

// projectHint adds advice for the errors people actually hit.
func projectHint(msg string) string {
	m := strings.ToLower(msg)
	switch {
	case strings.Contains(m, "already in use") || strings.Contains(m, "already exists"):
		return "Project IDs are unique across all of Google Cloud: try another one."
	case strings.Contains(m, "quota") || strings.Contains(m, "exceeded"):
		return "Your account has reached its project limit. Use an existing project in your plan, delete one you don't use, or ask Google for more."
	case strings.Contains(m, "terms of service"):
		return "Accept the Google Cloud terms first: open https://console.cloud.google.com once while signed in, then try again."
	case strings.Contains(m, "permission") || strings.Contains(m, "denied"):
		return "Your account can't create projects here (in an organization, an admin may need to allow it). Use an existing project in your plan instead."
	}
	return ""
}

// ensureGCPProject makes sure the plan's Google Cloud project exists and
// has billing: it creates the project when the plan says to (in the web
// app, "Create a new project"), announcing it first.
func ensureGCPProject(c *config.Config) error {
	id := c.GCP.Project
	state, err := run.Out("gcloud", "projects", "describe", id, "--format=value(lifecycleState)")
	switch {
	case err == nil && state == "ACTIVE":
		ui.OK("Google Cloud project %s", id)
		return ensureBilling(id)
	case err == nil:
		return fmt.Errorf("Google Cloud project %s is %s (being deleted?): restore it in the console, or choose another project in your plan in the web app", id, strings.ToLower(state))
	case !c.GCP.CreateProject:
		return fmt.Errorf("Google Cloud project %s wasn't found, or the account you're signed in with can't open it. Check the project ID (not its name) in your plan in the web app, or choose \"Create a new project\" there", id)
	}
	ui.Creating(fmt.Sprintf("a Google Cloud project %q now, before the plan", id),
		"free: an empty project costs nothing, and you can delete it in the console")
	if _, err := run.Out("gcloud", "projects", "create", id, "--name", c.App.Name, "--quiet"); err != nil {
		msg := cliMessage(err)
		if hint := projectHint(msg); hint != "" {
			msg += "\n" + hint
		}
		return fmt.Errorf("Google Cloud couldn't create project %s:\n%s\nChange the project ID in your plan in the web app, then apply it again", id, msg)
	}
	ui.OK("created project %s", id)
	return ensureBilling(id)
}
