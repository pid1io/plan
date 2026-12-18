//go:build !windows

package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeAWS puts an `aws` on PATH that answers like the real one for the
// commands the access step uses, and logs each call.
func fakeAWS(t *testing.T, script string) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls.log")
	body := "#!/bin/sh\necho \"$*\" >> " + logPath + "\ncase \"$*\" in\n" + script + "\n*) echo \"unexpected: $*\" >&2; exit 2;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "aws"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	return logPath
}

func TestAWSGrantAccessCreatesAndAssigns(t *testing.T) {
	log := fakeAWS(t, `
"sts get-caller-identity --query Arn --output text --profile root-keys") echo "arn:aws:iam::123456789012:root";;
"sso-admin list-instances --output json --profile root-keys --region eu-west-1") echo '{"Instances":[{"InstanceArn":"arn:aws:sso:::instance/ssoins-1","IdentityStoreId":"d-1"}]}';;
"sts get-caller-identity --query Account --output text --profile root-keys --region eu-west-1") echo 123456789012;;
"sso-admin list-permission-sets"*) echo '{"PermissionSets":["arn:ps-other"]}';;
"sso-admin describe-permission-set"*) echo '{"PermissionSet":{"Name":"ReadOnly"}}';;
"sso-admin create-permission-set --instance-arn arn:aws:sso:::instance/ssoins-1 --name deployablerepo"*) echo '{"PermissionSet":{"PermissionSetArn":"arn:ps-dr"}}';;
"sso-admin list-managed-policies-in-permission-set"*) echo '{"AttachedManagedPolicies":[]}';;
"sso-admin attach-managed-policy-to-permission-set --instance-arn arn:aws:sso:::instance/ssoins-1 --permission-set-arn arn:ps-dr --managed-policy-arn arn:aws:iam::aws:policy/PowerUserAccess"*) ;;
"sso-admin put-inline-policy-to-permission-set --instance-arn arn:aws:sso:::instance/ssoins-1 --permission-set-arn arn:ps-dr --inline-policy {"*) ;;
"identitystore list-users --identity-store-id d-1"*) echo '{"Users":[{"UserId":"u-1","UserName":"alex","DisplayName":"Alex","Emails":[{"Value":"a@example.com"}]},{"UserId":"u-2","UserName":"sam"}]}';;
"sso-admin list-account-assignments --instance-arn arn:aws:sso:::instance/ssoins-1 --account-id 123456789012 --permission-set-arn arn:ps-dr"*) echo '{"AccountAssignments":[]}';;
"sso-admin create-account-assignment --instance-arn arn:aws:sso:::instance/ssoins-1 --target-id 123456789012 --target-type AWS_ACCOUNT --permission-set-arn arn:ps-dr --principal-type USER --principal-id u-2"*) echo '{"AccountAssignmentCreationStatus":{"Status":"IN_PROGRESS","RequestId":"r-1"}}';;
"sso-admin describe-account-assignment-creation-status"*"--account-assignment-creation-request-id r-1"*) echo '{"AccountAssignmentCreationStatus":{"Status":"SUCCEEDED","RequestId":"r-1"}}';;`)
	b := &byKind{answers: []string{"eu-west-1", "1"}} // region; the user "sam"
	withBackend(t, b)
	ssoRegion = ""
	if err := awsGrantAccess("root-keys"); err != nil {
		data, _ := os.ReadFile(log)
		t.Fatalf("%v\ncalls:\n%s", err, data)
	}
	data, _ := os.ReadFile(log)
	calls := string(data)
	if strings.Contains(calls, "login") || strings.Contains(calls, "logout") {
		t.Errorf("root keys were available, so no browser sign-in:\n%s", calls)
	}
	if !strings.Contains(calls, `"iam:CreateRole"`) || !strings.Contains(calls, "arn:aws:iam::*:role/deployablerepo-*") {
		t.Errorf("inline policy not sent:\n%s", calls)
	}
	if ssoRegion != "eu-west-1" {
		t.Error("the region should be remembered for the sign-in step")
	}
}

func TestAWSGrantAccessWithoutIdentityCenter(t *testing.T) {
	log := fakeAWS(t, `
"login --profile deployablerepo-setup"*) ;;
"logout --profile deployablerepo-setup") ;;
"sso-admin list-instances"*) echo '{"Instances":[]}';;`)
	withBackend(t, &byKind{answers: []string{"us-east-1"}})
	err := awsGrantAccess("")
	if err == nil || !strings.Contains(err.Error(), "Turn on IAM Identity Center") {
		t.Fatalf("err = %v", err)
	}
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), "logout --profile deployablerepo-setup") {
		t.Errorf("the temporary admin session must be signed out even on failure:\n%s", data)
	}
	cfg, _ := os.ReadFile(os.Getenv("AWS_CONFIG_FILE"))
	if !strings.Contains(string(cfg), "[profile deployablerepo-setup]\nregion = us-east-1") {
		t.Errorf("config:\n%s", cfg)
	}
}
