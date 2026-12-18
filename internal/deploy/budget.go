package deploy

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// Alert thresholds, as percentages of the monthly amount. The last one is
// on the month's forecast, so it warns before the money is spent.
var budgetActual = []int{50, 80, 100}

const budgetForecast = 100

func budgetName(c *config.Config) string {
	return "deployablerepo-" + c.App.Name + "-" + c.Environment
}

// budgetStep returns the spending-alert step for the provider, or nil.
func budgetStep(c *config.Config) *engine.Step {
	if c.Budget == nil {
		return nil
	}
	var s engine.Step
	switch c.Provider {
	case "aws":
		s = awsBudgetStep(c)
	case "gcp":
		s = gcpBudgetStep(c)
	case "azure":
		s = azureBudgetStep(c)
	default:
		return nil
	}
	// A budget that can't be created (some account types don't allow it)
	// shouldn't silently disappear: the user decides whether to go on.
	apply := s.Apply
	s.Apply = func() error {
		err := apply()
		if err == nil {
			return nil
		}
		ui.Warn("couldn't create the budget alert: %v", err)
		ui.Info("You can create one by hand in the billing console instead.")
		if ui.Confirm("Continue the deployment without the budget alert?", false) {
			return nil
		}
		return err
	}
	return &s
}

func budgetLabel(c *config.Config) string {
	return fmt.Sprintf("monthly budget alert %s (%d", budgetName(c), c.Budget.MonthlyAmount)
}

// --- AWS Budgets ---

func awsBudgets(c *config.Config, args ...string) (string, error) {
	// The Budgets API lives in us-east-1 whatever the deployment's region.
	args = append(args, "--region", "us-east-1", "--output", "text")
	args = append(args, awsProf(c.AWS.Profile)...)
	out, err := run.Out("aws", args...)
	if out == "None" {
		out = ""
	}
	return out, err
}

func awsBudgetStep(c *config.Config) engine.Step {
	name, amount := budgetName(c), c.Budget.MonthlyAmount
	var account string
	exists := false
	accountID := func() (string, error) {
		if account == "" {
			out, err := awsBudgets(c, "sts", "get-caller-identity", "--query", "Account")
			if err != nil {
				return "", err
			}
			account = out
		}
		return account, nil
	}
	return engine.Step{
		Name: budgetLabel(c) + " USD, emails " + c.Budget.Email + ")",
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			acct, err := accountID()
			if err != nil {
				return 0, "", err
			}
			out, err := awsBudgets(c, "budgets", "describe-budget", "--account-id", acct, "--budget-name", name, "--query", "Budget.BudgetLimit.Amount")
			if run.NotFound(err) {
				return engine.Missing, "", nil
			}
			if err != nil {
				return 0, "", err
			}
			exists = true
			if have, _ := strconv.ParseFloat(out, 64); int(have) != amount {
				return engine.Missing, fmt.Sprintf("change %s to %d", out, amount), nil
			}
			return engine.Exists, "", nil
		},
		Apply: func() error {
			acct, err := accountID()
			if err != nil {
				return err
			}
			budget, _ := json.Marshal(map[string]any{
				"BudgetName":  name,
				"BudgetLimit": map[string]string{"Amount": strconv.Itoa(amount), "Unit": "USD"},
				"TimeUnit":    "MONTHLY",
				"BudgetType":  "COST",
			})
			if exists {
				_, err := awsBudgets(c, "budgets", "update-budget", "--account-id", acct, "--new-budget", string(budget))
				return err
			}
			var notes []map[string]any
			add := func(kind string, pct int) {
				notes = append(notes, map[string]any{
					"Notification": map[string]any{"NotificationType": kind, "ComparisonOperator": "GREATER_THAN", "Threshold": pct, "ThresholdType": "PERCENTAGE"},
					"Subscribers":  []map[string]string{{"SubscriptionType": "EMAIL", "Address": c.Budget.Email}},
				})
			}
			for _, p := range budgetActual {
				add("ACTUAL", p)
			}
			add("FORECASTED", budgetForecast)
			nb, _ := json.Marshal(notes)
			_, err = awsBudgets(c, "budgets", "create-budget", "--account-id", acct, "--budget", string(budget), "--notifications-with-subscribers", string(nb))
			return err
		},
	}
}

// --- Google Cloud Billing budgets ---

func gcpBudgetStep(c *config.Config) engine.Step {
	name, amount, project := budgetName(c), c.Budget.MonthlyAmount, c.GCP.Project
	var account, id string
	gcloud := func(args ...string) (string, error) {
		// Bill the Budget API calls to the project (it has the API enabled).
		return run.Out("gcloud", append(args, "--billing-project", project, "--quiet")...)
	}
	return engine.Step{
		Name: budgetLabel(c) + " in the billing account's currency, alerts billing admins)",
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			out, err := run.Out("gcloud", "billing", "projects", "describe", project, "--format=value(billingAccountName)")
			if err != nil {
				return 0, "", err
			}
			account = strings.TrimPrefix(out, "billingAccounts/")
			if account == "" {
				return 0, "", fmt.Errorf("project %s has no billing account linked", project)
			}
			out, err = gcloud("billing", "budgets", "list", "--billing-account", account, "--format=value(name,displayName,amount.specifiedAmount.units)")
			if err != nil {
				if strings.Contains(err.Error(), "SERVICE_DISABLED") || strings.Contains(err.Error(), "has not been used") {
					return engine.Missing, "", nil // the APIs step turns the Budget API on first
				}
				return 0, "", err
			}
			for _, line := range strings.Split(out, "\n") {
				f := strings.Split(line, "\t")
				if len(f) >= 2 && f[1] == name {
					id = f[0]
					if len(f) < 3 || f[2] != strconv.Itoa(amount) {
						return engine.Missing, "change the amount to " + strconv.Itoa(amount), nil
					}
					return engine.Exists, "", nil
				}
			}
			return engine.Missing, "", nil
		},
		Apply: func() error {
			if id != "" {
				_, err := gcloud("billing", "budgets", "update", id, "--billing-account", account, "--budget-amount", strconv.Itoa(amount))
				return err
			}
			args := []string{"billing", "budgets", "create", "--billing-account", account, "--display-name", name,
				"--budget-amount", strconv.Itoa(amount), "--filter-projects", "projects/" + project}
			for _, p := range budgetActual {
				args = append(args, fmt.Sprintf("--threshold-rule=percent=%.2f", float64(p)/100))
			}
			args = append(args, fmt.Sprintf("--threshold-rule=percent=%.2f,basis=forecasted-spend", float64(budgetForecast)/100))
			_, err := gcloud(args...)
			return err
		},
	}
}

// --- Azure Cost Management budgets (Microsoft.Consumption, via az rest) ---

func azureBudgetStep(c *config.Config) engine.Step {
	name, amount := budgetName(c), c.Budget.MonthlyAmount
	url := func() (string, error) {
		sub := c.Azure.Subscription
		if sub == "" {
			out, err := run.Out("az", "account", "show", "--query", "id", "-o", "tsv", "--only-show-errors")
			if err != nil {
				return "", err
			}
			sub = out
		}
		return "https://management.azure.com/subscriptions/" + sub + "/providers/Microsoft.Consumption/budgets/" + name + "?api-version=2023-05-01", nil
	}
	return engine.Step{
		Name: budgetLabel(c) + " in the subscription's currency, emails " + c.Budget.Email + ")",
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			u, err := url()
			if err != nil {
				return 0, "", err
			}
			out, err := run.Out("az", "rest", "--method", "get", "--url", u, "--query", "properties.amount", "-o", "tsv", "--only-show-errors")
			if run.NotFound(err) {
				return engine.Missing, "", nil
			}
			if err != nil {
				return 0, "", err
			}
			if have, _ := strconv.ParseFloat(out, 64); int(have) != amount {
				return engine.Missing, fmt.Sprintf("change %s to %d", out, amount), nil
			}
			return engine.Exists, "", nil
		},
		Apply: func() error {
			u, err := url()
			if err != nil {
				return err
			}
			_, err = run.Out("az", "rest", "--method", "put", "--url", u, "--body", azureBudgetBody(amount, c.Budget.Email, time.Now()), "--only-show-errors")
			return err
		},
	}
}

func azureBudgetBody(amount int, email string, now time.Time) string {
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	notes := map[string]any{}
	note := func(pct int, kind string) map[string]any {
		return map[string]any{"enabled": true, "operator": "GreaterThan", "threshold": pct, "thresholdType": kind, "contactEmails": []string{email}}
	}
	for _, p := range budgetActual {
		notes[fmt.Sprintf("actual%d", p)] = note(p, "Actual")
	}
	notes[fmt.Sprintf("forecast%d", budgetForecast)] = note(budgetForecast, "Forecasted")
	b, _ := json.Marshal(map[string]any{"properties": map[string]any{
		"category":      "Cost",
		"amount":        amount,
		"timeGrain":     "Monthly",
		"timePeriod":    map[string]string{"startDate": start.Format(time.RFC3339), "endDate": start.AddDate(10, 0, 0).Format(time.RFC3339)},
		"notifications": notes,
	}})
	return string(b)
}
