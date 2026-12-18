package wizard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pid1io/plan/config"
)

// UserAgent names the program to the web app (set by main with its version).
var UserAgent = "pid1plan"

// FetchPlan gets the plan an apply code points at from the web app, and
// checks it's a plan this program can apply. It returns the plan file and
// the plan's name.
func FetchPlan(web, code string) ([]byte, string, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, "", errors.New("no apply code given")
	}
	u := strings.TrimRight(web, "/") + "/api/apply/" + url.PathEscape(code)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", UserAgent)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("couldn't reach the web app at %s: %w (check your internet connection, or set the address with --web)", web, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, "", errors.New(e.Error)
		}
		return nil, "", fmt.Errorf("the web app answered %s", resp.Status)
	}
	if _, err := config.Parse(b, "the plan from the web app"); err != nil {
		return nil, "", fmt.Errorf("the web app sent a plan this version of pid1 Plan can't apply (update it with: go install github.com/pid1io/plan/cmd/pid1plan@latest): %w", err)
	}
	name, _ := url.PathUnescape(resp.Header.Get("X-DR-Plan-Name"))
	if name == "" {
		name = code
	}
	return b, name, nil
}
