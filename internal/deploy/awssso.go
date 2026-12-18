package deploy

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// The SSO session pid1 Plan writes to the AWS config.
const ssoSession = "deployablerepo"

var portalURLRe = regexp.MustCompile(`^https://[a-z0-9-]+(\.[a-z0-9-]+)+(/start)?/?(#.*)?$`)

// awsSSOLogin signs the CLI in through IAM Identity Center without `aws
// configure sso`, whose own questions (a start URL it won't take blank,
// scopes, accounts) are confusing in a console. The answers are asked here,
// written to the AWS config, and only `aws sso login` runs; then the
// account and role are picked from what the portal says this user may use.
func awsSSOLogin(profile string) error {
	if profile == "" {
		profile = "default"
	}
	ui.Info("You need the AWS access portal URL. It's on the IAM Identity Center dashboard, under Settings summary:")
	ui.Info("https://console.aws.amazon.com/singlesignon/home#/dashboard")
	ui.Info("It looks like https://d-1234567890.awsapps.com/start (or https://yourname.awsapps.com/start).")
	ui.Info("No portal URL? You haven't turned on IAM Identity Center yet: stop here and sign in with an access key instead.")
	start, err := askPortalURL()
	if err != nil {
		return err
	}
	region := ui.Ask("Region where you turned on IAM Identity Center (its dashboard shows it)", orDefault(ssoRegion, "us-east-1"))
	ssoRegion = region

	cfg := awsConfigPath()
	if err := setINISection(cfg, "sso-session "+ssoSession, [][2]string{
		{"sso_start_url", start},
		{"sso_region", region},
		{"sso_registration_scopes", "sso:account:access"},
	}); err != nil {
		return fmt.Errorf("writing %s: %w", cfg, err)
	}
	ui.OK("saved the sign-in settings in %s (no secrets in it)", cfg)

	ui.Info("Next: a sign-in page with a code. Open the link (on any device) and check the code matches,")
	ui.Info("then sign in as the user you created (not the root user) and choose Allow access.")
	if err := run.Interactive("aws", "sso", "login", "--sso-session", ssoSession, "--use-device-code"); err != nil {
		return err
	}
	token, err := ssoToken(ssoSession)
	if err != nil {
		return err
	}
	p := portal{region: region, token: token}
	account, err := p.pickAccount()
	if err != nil {
		return err
	}
	role, err := p.pickRole(account)
	if err != nil {
		return err
	}
	section := "profile " + profile
	if profile == "default" {
		section = "default"
	}
	if err := setINISection(cfg, section, [][2]string{
		{"sso_session", ssoSession},
		{"sso_account_id", account},
		{"sso_role_name", role},
		{"region", region},
		{"output", "json"},
	}); err != nil {
		return fmt.Errorf("writing %s: %w", cfg, err)
	}
	ui.OK("AWS profile %s: account %s as %s", profile, account, role)
	return nil
}

func askPortalURL() (string, error) {
	for {
		s, err := ui.AskRequired("AWS access portal URL", "")
		if err != nil {
			return "", err
		}
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, "https://") {
			s = "https://" + s
		}
		if portalURLRe.MatchString(strings.ToLower(s)) {
			return strings.TrimSuffix(strings.SplitN(s, "#", 2)[0], "/"), nil
		}
		ui.Warn("%q doesn't look like a portal URL (https://d-1234567890.awsapps.com/start)", s)
		if !ui.Interactive {
			return "", fmt.Errorf("invalid AWS access portal URL %q", s)
		}
	}
}

func awsConfigPath() string {
	if p := os.Getenv("AWS_CONFIG_FILE"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".aws", "config")
}

// ssoToken reads the access token `aws sso login` cached for the session.
func ssoToken(session string) (string, error) {
	home, _ := os.UserHomeDir()
	sum := sha1.Sum([]byte(session))
	path := filepath.Join(home, ".aws", "sso", "cache", hex.EncodeToString(sum[:])+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("the sign-in didn't finish (no token in %s): %w", path, err)
	}
	var t struct{ AccessToken string }
	if err := json.Unmarshal(b, &t); err != nil || t.AccessToken == "" {
		return "", errors.New("the sign-in didn't finish (no access token)")
	}
	return t.AccessToken, nil
}

// portal is the IAM Identity Center portal API: the accounts and roles the
// signed-in user is assigned. The token goes in a header, never in argv.
type portal struct {
	region, token string
	base          string // for tests
}

func (p portal) get(path string, q url.Values, v any) error {
	base := p.base
	if base == "" {
		base = "https://portal.sso." + p.region + ".amazonaws.com"
	}
	req, _ := http.NewRequest("GET", base+path+"?"+q.Encode(), nil)
	req.Header.Set("x-amz-sso_bearer_token", p.token)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != 200 {
		return fmt.Errorf("IAM Identity Center %s: %s %s", path, resp.Status, strings.TrimSpace(string(b)))
	}
	return json.Unmarshal(b, v)
}

type ssoAccount struct {
	AccountID    string `json:"accountId"`
	AccountName  string `json:"accountName"`
	EmailAddress string `json:"emailAddress"`
}

func (p portal) accounts() ([]ssoAccount, error) {
	var all []ssoAccount
	q := url.Values{"max_result": {"100"}}
	for {
		var r struct {
			AccountList []ssoAccount `json:"accountList"`
			NextToken   string       `json:"nextToken"`
		}
		if err := p.get("/assignment/accounts", q, &r); err != nil {
			return nil, err
		}
		all = append(all, r.AccountList...)
		if r.NextToken == "" {
			return all, nil
		}
		q.Set("next_token", r.NextToken)
	}
}

func (p portal) roles(account string) ([]string, error) {
	var all []string
	q := url.Values{"account_id": {account}, "max_result": {"100"}}
	for {
		var r struct {
			RoleList []struct {
				RoleName string `json:"roleName"`
			} `json:"roleList"`
			NextToken string `json:"nextToken"`
		}
		if err := p.get("/assignment/roles", q, &r); err != nil {
			return nil, err
		}
		for _, x := range r.RoleList {
			all = append(all, x.RoleName)
		}
		if r.NextToken == "" {
			return all, nil
		}
		q.Set("next_token", r.NextToken)
	}
}

func (p portal) pickAccount() (string, error) {
	accts, err := p.accounts()
	if err != nil {
		return "", err
	}
	switch len(accts) {
	case 0:
		return "", errors.New("your user isn't assigned to any AWS account yet: in IAM Identity Center open AWS accounts, tick the account, choose Assign users or groups and give your user the deployablerepo permission set")
	case 1:
		ui.OK("AWS account: %s (%s)", accts[0].AccountName, accts[0].AccountID)
		return accts[0].AccountID, nil
	}
	names, details := make([]string, len(accts)), make([]string, len(accts))
	for i, a := range accts {
		names[i] = a.AccountName
		details[i] = a.AccountID + "  " + a.EmailAddress
	}
	return accts[ui.Radio("Which AWS account should pid1 Plan use?", names, details, 0)].AccountID, nil
}

func (p portal) pickRole(account string) (string, error) {
	roles, err := p.roles(account)
	if err != nil {
		return "", err
	}
	if len(roles) == 0 {
		return "", fmt.Errorf("your user has no permission set in account %s: assign it the deployablerepo permission set in IAM Identity Center", account)
	}
	def := 0
	for i, r := range roles {
		if strings.EqualFold(r, "deployablerepo") {
			def = i
			break
		}
		if r == "AdministratorAccess" || r == "PowerUserAccess" {
			def = i
		}
	}
	if len(roles) == 1 {
		ui.OK("permission set: %s", roles[0])
		return roles[0], nil
	}
	details := make([]string, len(roles))
	for i, r := range roles {
		switch {
		case strings.EqualFold(r, "deployablerepo"):
			details[i] = "made for this tool: PowerUserAccess plus creating server roles"
		case r == "PowerUserAccess":
			details[i] = "can't create the servers' own roles (secrets read at runtime)"
		case r == "AdministratorAccess":
			details[i] = "full access"
		}
	}
	return roles[ui.Radio("Which permission set should pid1 Plan use?", roles, details, def)], nil
}

// setINISection replaces (or appends) [name] in an INI file with keys,
// keeping every other section and any keys in it not given here.
func setINISection(path, name string, keys [][2]string) error {
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	header := "[" + name + "]"
	start, end := -1, len(lines)
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if start < 0 && t == header {
			start = i
			continue
		}
		if start >= 0 && strings.HasPrefix(t, "[") {
			end = i
			break
		}
	}
	if start < 0 {
		ui.Creating("the sign-in settings "+header+" in "+path+" on this computer", "free: settings only, no secrets")
	}
	set := map[string]string{}
	var order []string
	for _, kv := range keys {
		set[kv[0]] = kv[1]
		order = append(order, kv[0])
	}
	var body []string
	if start >= 0 {
		for _, l := range lines[start+1 : end] {
			k, _, ok := strings.Cut(l, "=")
			if ok {
				if _, mine := set[strings.TrimSpace(k)]; mine {
					continue
				}
			}
			if strings.TrimSpace(l) != "" {
				body = append(body, l)
			}
		}
	}
	for _, k := range order {
		body = append(body, k+" = "+set[k])
	}
	section := append([]string{header}, body...)
	var out []string
	if start >= 0 {
		out = append(append(append(out, lines[:start]...), section...), "")
		out = append(out, lines[end:]...)
	} else {
		out = lines
		if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
			out = append(out, "")
		}
		out = append(out, section...)
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".deployablerepo.tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(out, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
