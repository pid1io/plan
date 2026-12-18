package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// The temporary admin sign-in used only to set up IAM Identity Center.
const setupProfile = "deployablerepo-setup"

// ssoRegion remembers the Identity Center region between the setup steps,
// so the sign-in step suggests the same one.
var ssoRegion string

// awsGrantAccess does the "give your user access" step with the CLI:
// creates the deployablerepo permission set (PowerUserAccess plus the
// server-role policy) and assigns it to the user in this account. It needs
// an admin sign-in: adminProfile if it already is one (root access keys),
// otherwise a short `aws login` as the root user (temporary credentials, no
// access keys), signed out again at the end.
func awsGrantAccess(adminProfile string) error {
	region := ui.Ask("Region where you turned on IAM Identity Center (its dashboard shows it)", orDefault(ssoRegion, "us-east-1"))
	ssoRegion = region

	prof, temporary, err := awsAdminSignIn(adminProfile, region)
	if err != nil {
		return err
	}
	if temporary {
		defer func() {
			if _, err := run.Out("aws", "logout", "--profile", prof); err == nil {
				ui.OK("signed the temporary admin session out again")
			}
		}()
	}
	a := awsAdmin{profile: prof, region: region}

	inst, err := a.instance()
	if err != nil {
		return err
	}
	account, err := a.out("sts", "get-caller-identity", "--query", "Account", "--output", "text")
	if err != nil {
		return err
	}
	psARN, err := a.permissionSet(inst.InstanceArn)
	if err != nil {
		return err
	}
	user, err := a.pickUser(inst.IdentityStoreId)
	if err != nil {
		return err
	}
	if err := a.assign(inst.InstanceArn, account, psARN, user); err != nil {
		return err
	}
	ui.OK("your user can now use the deployablerepo permission set in account %s", account)
	return nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// awsAdminSignIn returns a profile with admin rights in the account.
func awsAdminSignIn(adminProfile, region string) (prof string, temporary bool, err error) {
	if adminProfile != "" {
		if arn, err := awsCallerARN(adminProfile); err == nil && isRootARN(arn) {
			return adminProfile, false, nil
		}
	}
	ui.Info("This needs the account's root user once. You sign in to the AWS console in the browser, and the CLI")
	ui.Info("gets temporary credentials (no access keys are created). They're signed out again when this step is done.")
	if err := setINISection(awsConfigPath(), "profile "+setupProfile, [][2]string{{"region", region}, {"output", "json"}}); err != nil {
		return "", false, err
	}
	args := []string{"login", "--profile", setupProfile}
	if !localBrowser() {
		args = append(args, "--remote")
		ui.Info("Open the link on any device, sign in as the root user, then paste the code it shows into the console below.")
	} else {
		ui.Info("A browser opens: sign in as the root user (the email address you signed up with).")
	}
	if err := run.Interactive("aws", args...); err != nil {
		return "", false, err
	}
	return setupProfile, true, nil
}

// localBrowser reports whether a browser on this computer can receive the
// sign-in redirect (not over SSH, and a desktop on Linux).
func localBrowser() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	if runtime.GOOS == "linux" {
		return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
	}
	return true
}

type awsAdmin struct{ profile, region string }

func (a awsAdmin) out(args ...string) (string, error) {
	return run.Out("aws", append(args, "--profile", a.profile, "--region", a.region)...)
}

func (a awsAdmin) json(v any, args ...string) error {
	out, err := a.out(append(args, "--output", "json")...)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(out), v)
}

type ssoInstance struct{ InstanceArn, IdentityStoreId string }

func (a awsAdmin) instance() (ssoInstance, error) {
	var r struct{ Instances []ssoInstance }
	if err := a.json(&r, "sso-admin", "list-instances"); err != nil {
		return ssoInstance{}, err
	}
	if len(r.Instances) == 0 {
		return ssoInstance{}, fmt.Errorf("IAM Identity Center isn't turned on in %s: do the \"Turn on IAM Identity Center\" step first, or pick the region it's in", a.region)
	}
	return r.Instances[0], nil
}

// permissionSet finds or creates the deployablerepo permission set and makes
// sure it has PowerUserAccess and the server-role policy.
func (a awsAdmin) permissionSet(inst string) (string, error) {
	var list struct{ PermissionSets []string }
	if err := a.json(&list, "sso-admin", "list-permission-sets", "--instance-arn", inst); err != nil {
		return "", err
	}
	arn := ""
	for _, ps := range list.PermissionSets {
		var d struct{ PermissionSet struct{ Name string } }
		if err := a.json(&d, "sso-admin", "describe-permission-set", "--instance-arn", inst, "--permission-set-arn", ps); err == nil && d.PermissionSet.Name == "deployablerepo" {
			arn = ps
			break
		}
	}
	existed := arn != ""
	if !existed {
		ui.Creating("an IAM Identity Center permission set named deployablerepo in your AWS account",
			"free: AWS doesn't charge for IAM Identity Center")
		var c struct {
			PermissionSet struct{ PermissionSetArn string }
		}
		if err := a.json(&c, "sso-admin", "create-permission-set", "--instance-arn", inst, "--name", "deployablerepo",
			"--description", "deployablerepo: PowerUserAccess plus creating each server's own role",
			"--session-duration", "PT8H"); err != nil {
			return "", err
		}
		arn = c.PermissionSet.PermissionSetArn
		ui.OK("created the deployablerepo permission set")
	}
	var mp struct{ AttachedManagedPolicies []struct{ Name string } }
	if err := a.json(&mp, "sso-admin", "list-managed-policies-in-permission-set", "--instance-arn", inst, "--permission-set-arn", arn); err != nil {
		return "", err
	}
	has := false
	for _, p := range mp.AttachedManagedPolicies {
		has = has || p.Name == "PowerUserAccess"
	}
	if !has {
		if _, err := a.out("sso-admin", "attach-managed-policy-to-permission-set", "--instance-arn", inst, "--permission-set-arn", arn,
			"--managed-policy-arn", "arn:aws:iam::aws:policy/PowerUserAccess"); err != nil {
			return "", err
		}
	}
	if _, err := a.out("sso-admin", "put-inline-policy-to-permission-set", "--instance-arn", inst, "--permission-set-arn", arn,
		"--inline-policy", compactJSON(AWSDeployerPolicy)); err != nil {
		return "", err
	}
	ui.OK("permission set has PowerUserAccess and the server-role policy")
	if existed {
		// Already handed out somewhere: push the updated policies there too.
		_, _ = a.out("sso-admin", "provision-permission-set", "--instance-arn", inst, "--permission-set-arn", arn, "--target-type", "ALL_PROVISIONED")
	}
	return arn, nil
}

func compactJSON(s string) string {
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

type ssoUser struct {
	UserId      string
	UserName    string
	DisplayName string
	Emails      []struct{ Value string }
}

func (a awsAdmin) pickUser(store string) (string, error) {
	var r struct{ Users []ssoUser }
	if err := a.json(&r, "identitystore", "list-users", "--identity-store-id", store); err != nil {
		return "", err
	}
	switch len(r.Users) {
	case 0:
		return "", errors.New("there's no user in IAM Identity Center yet: do the \"Create a user for yourself\" step first")
	case 1:
		ui.OK("user: %s", r.Users[0].UserName)
		return r.Users[0].UserId, nil
	}
	names, details := make([]string, len(r.Users)), make([]string, len(r.Users))
	for i, u := range r.Users {
		names[i] = u.UserName
		var d []string
		if u.DisplayName != "" {
			d = append(d, u.DisplayName)
		}
		if len(u.Emails) > 0 {
			d = append(d, u.Emails[0].Value)
		}
		details[i] = strings.Join(d, "  ")
	}
	return r.Users[ui.Radio("Which user is you?", names, details, 0)].UserId, nil
}

func (a awsAdmin) assign(inst, account, ps, user string) error {
	var have struct {
		AccountAssignments []struct{ PrincipalId string }
	}
	if err := a.json(&have, "sso-admin", "list-account-assignments", "--instance-arn", inst, "--account-id", account, "--permission-set-arn", ps); err != nil {
		return err
	}
	for _, x := range have.AccountAssignments {
		if x.PrincipalId == user {
			return nil
		}
	}
	type status struct {
		Status        string
		RequestId     string
		FailureReason string
	}
	ui.Creating("an assignment that lets your user use that permission set in account "+account, ui.Free)
	var c struct{ AccountAssignmentCreationStatus status }
	if err := a.json(&c, "sso-admin", "create-account-assignment", "--instance-arn", inst, "--target-id", account, "--target-type", "AWS_ACCOUNT",
		"--permission-set-arn", ps, "--principal-type", "USER", "--principal-id", user); err != nil {
		return err
	}
	st := c.AccountAssignmentCreationStatus
	ui.Info("assigning the permission set (AWS sets it up in the account; this takes a few seconds)…")
	for deadline := time.Now().Add(2 * time.Minute); st.Status == "IN_PROGRESS" && time.Now().Before(deadline); {
		time.Sleep(3 * time.Second)
		var d struct{ AccountAssignmentCreationStatus status }
		if err := a.json(&d, "sso-admin", "describe-account-assignment-creation-status", "--instance-arn", inst,
			"--account-assignment-creation-request-id", st.RequestId); err != nil {
			return err
		}
		st = d.AccountAssignmentCreationStatus
	}
	switch st.Status {
	case "SUCCEEDED":
		return nil
	case "FAILED":
		return fmt.Errorf("assigning the permission set failed: %s", st.FailureReason)
	}
	return fmt.Errorf("assigning the permission set is still %s; check AWS accounts in IAM Identity Center", strings.ToLower(st.Status))
}
