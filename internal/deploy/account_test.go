package deploy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/ui"
)

// scripted answers checklist prompts by action label, recording what it saw.
type scripted struct {
	answers []string // option labels to pick, in order
	seen    []ui.Prompt
}

func (s *scripted) Print(string, string)  {}
func (s *scripted) Reveal(string, string) {}
func (s *scripted) Roadmap([]string)      {}
func (s *scripted) Ask(p ui.Prompt) string {
	s.seen = append(s.seen, p)
	want := s.answers[0]
	s.answers = s.answers[1:]
	for i, o := range p.Options {
		if strings.HasPrefix(o, want) {
			return itoa(i)
		}
	}
	panic("no option " + want + " in " + strings.Join(p.Options, " | "))
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func withBackend(t *testing.T, b ui.Backend) {
	ui.Use(b)
	t.Cleanup(func() { ui.Use(nil) })
}

func TestChecklistFlow(t *testing.T) {
	ran, checks := 0, 0
	steps := []SetupStep{
		{Title: "already done", Check: func() (bool, string) { return true, "" }},
		{Title: "manual"},
		{Title: "optional", Optional: true},
		{Title: "automated", Action: "Do it", Run: func() error { ran++; return nil },
			Check: func() (bool, string) { checks++; return checks > 2, "not yet" }},
	}
	s := &scripted{answers: []string{"Done", "Skip", "Do it", "Check again"}}
	withBackend(t, s)
	if err := Checklist("Test", steps); err != nil {
		t.Fatal(err)
	}
	if len(s.seen) != 4 {
		t.Fatalf("asked %d times, want 4 (the done step is skipped)", len(s.seen))
	}
	if s.seen[0].Current != 1 || !s.seen[0].Done[0] {
		t.Errorf("first prompt should be step 2 with step 1 ticked: %+v", s.seen[0])
	}
	if ran != 1 {
		t.Errorf("ran %d times", ran)
	}
	// After the failed check the step is asked again, with the reason.
	if !strings.Contains(s.seen[3].Note, "not yet") {
		t.Errorf("note = %q", s.seen[3].Note)
	}
}

func TestChecklistStopAndRunError(t *testing.T) {
	steps := []SetupStep{{Title: "fails", Action: "Run", Run: func() error { return errors.New("boom") }}}
	s := &scripted{answers: []string{"Run", "Stop"}}
	withBackend(t, s)
	if err := Checklist("Test", steps); !errors.Is(err, ErrSetupStopped) {
		t.Fatalf("err = %v", err)
	}
	if s.seen[1].Note != "boom" {
		t.Errorf("note = %q", s.seen[1].Note)
	}
}

func TestAWSStepsLinksAndOrder(t *testing.T) {
	steps := awsSteps("default", "")
	if steps[0].Title != "Create your AWS account" || steps[len(steps)-1].Run == nil || steps[len(steps)-1].Check == nil {
		t.Errorf("unexpected AWS steps: first %q", steps[0].Title)
	}
	for _, s := range steps {
		if s.Link != "" && !strings.HasPrefix(s.Link, "https://") {
			t.Errorf("%s: link %q", s.Title, s.Link)
		}
	}
	if !isRootARN("arn:aws:iam::123456789012:root") || isRootARN("arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_PowerUserAccess_x/me") {
		t.Error("isRootARN")
	}
}

func TestActivationHint(t *testing.T) {
	err := activationHint(errors.New("An error occurred (PendingVerification) when calling the RunInstances operation"))
	if !strings.Contains(err.Error(), "isn't fully activated") {
		t.Errorf("hint missing: %v", err)
	}
	if e := errors.New("other"); activationHint(e) != e {
		t.Error("unrelated errors must pass through unchanged")
	}
}

func TestAzureBudgetBody(t *testing.T) {
	var b struct {
		Properties struct {
			Amount        int
			TimeGrain     string
			TimePeriod    struct{ StartDate, EndDate string }
			Notifications map[string]struct {
				Threshold     int
				ThresholdType string
				ContactEmails []string
			}
		}
	}
	body := azureBudgetBody(25, "me@example.com", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		t.Fatal(err)
	}
	p := b.Properties
	if p.Amount != 25 || p.TimeGrain != "Monthly" || p.TimePeriod.StartDate != "2026-12-01T00:00:00Z" || p.TimePeriod.EndDate != "2036-12-01T00:00:00Z" {
		t.Errorf("budget = %+v", p)
	}
	if len(p.Notifications) != 4 || p.Notifications["forecast100"].ThresholdType != "Forecasted" || p.Notifications["actual80"].ContactEmails[0] != "me@example.com" {
		t.Errorf("notifications = %+v", p.Notifications)
	}
}

func TestBudgetStepOnlyForClouds(t *testing.T) {
	c := &config.Config{Provider: "ssh", Budget: &config.Budget{MonthlyAmount: 10}}
	if budgetStep(c) != nil {
		t.Error("no budget step for ssh")
	}
	c = &config.Config{Provider: "aws", AWS: &config.AWS{Region: "us-east-1"}, App: config.App{Name: "web"}, Environment: "dev",
		Budget: &config.Budget{MonthlyAmount: 25, Email: "me@example.com"}}
	s := budgetStep(c)
	if s == nil || !strings.Contains(s.Name, "deployablerepo-web-dev") || !strings.Contains(s.Name, "25 USD") {
		t.Errorf("aws budget step = %+v", s)
	}
}

// Manual steps are remembered once done, so running the checklist again
// skips them.
func TestChecklistRemembersManualSteps(t *testing.T) {
	SetupState = t.TempDir() + "/.deployablerepo/setup.json"
	t.Cleanup(func() { SetupState = "" })
	steps := []SetupStep{{Title: "manual one"}, {Title: "manual two"}}
	s := &scripted{answers: []string{"Done", "Stop"}}
	withBackend(t, s)
	if err := Checklist("T", steps); !errors.Is(err, ErrSetupStopped) {
		t.Fatal(err)
	}
	s2 := &scripted{answers: []string{"Done"}}
	withBackend(t, s2)
	if err := Checklist("T", steps); err != nil {
		t.Fatal(err)
	}
	if len(s2.seen) != 1 || s2.seen[0].Current != 1 {
		t.Errorf("second run should start at step 2: %+v", s2.seen)
	}
	if !errors.Is(ErrSetupStopped, ui.ErrStopped) {
		t.Error("ErrSetupStopped should be a stop, not a failure")
	}
}
