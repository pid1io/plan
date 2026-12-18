package engine

import "testing"

// A later step depends on an earlier one: Plan must report it Missing without
// failing, and Apply must re-check after the dependency is created.
func TestApplyCreatesOnlyMissing(t *testing.T) {
	var groupID string
	created := map[string]int{}
	steps := []Step{
		{
			Name:  "existing",
			Check: func() (Status, string, error) { return Exists, "", nil },
			Apply: func() error { created["existing"]++; return nil },
		},
		{
			Name: "group",
			Check: func() (Status, string, error) {
				if groupID != "" {
					return Exists, groupID, nil
				}
				return Missing, "", nil
			},
			Apply: func() error { groupID = "g-1"; created["group"]++; return nil },
		},
		{
			Name: "rule in group",
			Check: func() (Status, string, error) {
				if groupID == "" {
					return Missing, "after group", nil
				}
				if created["rule"] > 0 {
					return Exists, "", nil
				}
				return Missing, "", nil
			},
			Apply: func() error {
				if groupID == "" {
					t.Fatal("rule applied before group")
				}
				created["rule"]++
				return nil
			},
		},
		{
			Name:  "deploy",
			Check: func() (Status, string, error) { return Always, "", nil },
			Apply: func() error { created["deploy"]++; return nil },
		},
	}
	res, err := Plan(steps)
	if err != nil {
		t.Fatal(err)
	}
	if c, u, k := Summary(res); c != 2 || u != 1 || k != 1 {
		t.Fatalf("summary %d %d %d", c, u, k)
	}
	if err := Apply(steps); err != nil {
		t.Fatal(err)
	}
	if created["existing"] != 0 || created["group"] != 1 || created["rule"] != 1 || created["deploy"] != 1 {
		t.Fatalf("%v", created)
	}
	// Second run: only the always-step runs.
	if err := Apply(steps); err != nil {
		t.Fatal(err)
	}
	if created["group"] != 1 || created["rule"] != 1 || created["deploy"] != 2 {
		t.Fatalf("not idempotent: %v", created)
	}
}
