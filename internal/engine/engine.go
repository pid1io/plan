// Package engine is the small plan/apply loop behind dev and prod deployments,
// in the spirit of terraform: every step can look at the destination to see
// whether its piece already exists, and only missing pieces are created.
package engine

import (
	"fmt"

	"github.com/pid1io/plan/internal/ui"
)

// Status is what a step found at the destination.
type Status int

const (
	Exists  Status = iota // already there, nothing to do
	Missing               // will be created
	Always                // runs on every deploy (upload, restart, config)
)

func (s Status) symbol() string {
	switch s {
	case Exists:
		return "="
	case Missing:
		return "+"
	default:
		return "~"
	}
}

// Step is one piece of the deployment.
type Step struct {
	Name string
	// Cost says whether creating the piece can cost money: ui.Free or
	// ui.Costs("how"). The plan shows it for every piece it will create,
	// and for updates that cost money (such as a cloud build).
	Cost string
	// Check inspects the destination. It must not change anything, and must
	// cope with earlier steps not having run yet (return Missing).
	Check func() (Status, string, error)
	// Apply creates or updates the piece.
	Apply func() error
}

// Result is a checked step.
type Result struct {
	Step   Step
	Status Status
	Detail string
}

// Plan checks every step and prints what would happen.
func Plan(steps []Step) ([]Result, error) {
	ui.Header("Plan (= exists, + create, ~ update on every deploy)")
	var res []Result
	for _, s := range steps {
		st, detail, err := s.Check()
		if err != nil {
			return nil, fmt.Errorf("checking %s: %w", s.Name, err)
		}
		line := fmt.Sprintf("  %s %s", st.symbol(), s.Name)
		if detail != "" {
			line += ui.Dim("  (" + detail + ")")
		}
		if c := shownCost(s, st); c != "" {
			line += "  " + costTag(c)
		}
		fmt.Println(line)
		res = append(res, Result{s, st, detail})
	}
	return res, nil
}

// shownCost is the cost note the plan shows for a step: always for a piece
// it creates, and for an update only when it costs money.
func shownCost(s Step, st Status) string {
	switch {
	case st == Missing && s.Cost == "":
		return "cost unknown: check the provider's pricing"
	case st == Missing, st == Always && Paid(s.Cost):
		return s.Cost
	}
	return ""
}

func costTag(c string) string {
	if Paid(c) {
		return ui.Yellow("[" + c + "]")
	}
	return ui.Dim("[" + c + "]")
}

// Paid reports whether a cost note says it can cost money.
func Paid(cost string) bool { return cost != ui.Free }

// PaidSteps are the checked steps that will create or update something that
// can cost money.
func PaidSteps(res []Result) []Result {
	var out []Result
	for _, r := range res {
		if shownCost(r.Step, r.Status) != "" && Paid(shownCost(r.Step, r.Status)) {
			out = append(out, r)
		}
	}
	return out
}

// Summary counts the plan.
func Summary(res []Result) (create, update, keep int) {
	for _, r := range res {
		switch r.Status {
		case Missing:
			create++
		case Always:
			update++
		default:
			keep++
		}
	}
	return
}

// Apply runs the steps in order, re-checking each one first because earlier
// steps may have changed what it sees.
func Apply(steps []Step) error {
	ui.Header("Apply")
	for i, s := range steps {
		st, detail, err := s.Check()
		if err != nil {
			return fmt.Errorf("checking %s: %w", s.Name, err)
		}
		if st == Exists {
			ui.OK("%s %s", s.Name, ui.Dim(detail))
			continue
		}
		if st == Missing {
			ui.Step("[%d/%d] creating %s %s", i+1, len(steps), s.Name, ui.Dim("("+orUnknown(s.Cost)+")"))
		} else {
			ui.Step("[%d/%d] %s", i+1, len(steps), s.Name)
		}
		if err := s.Apply(); err != nil {
			ui.Fail("%s", s.Name)
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		ui.OK("%s", s.Name)
	}
	return nil
}

func orUnknown(cost string) string {
	if cost == "" {
		return "cost unknown: check the provider's pricing"
	}
	return cost
}
