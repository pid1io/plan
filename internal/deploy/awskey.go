package deploy

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/pid1io/plan/internal/ui"
)

// savedAccessKey is an AWS access key this run saved with `aws configure`.
// The AWS CLI keeps it in plain text, so OfferForgetAccessKey offers to
// delete it when the run is over.
type savedAccessKey struct {
	profile string // the credentials file section: "default" or the profile name
	id      string
}

var savedKey *savedAccessKey

func awsCredentialsPath() string {
	if p := os.Getenv("AWS_SHARED_CREDENTIALS_FILE"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".aws", "credentials")
}

// OfferForgetAccessKey runs when the wizard or a deploy is over, whether it
// worked or not. If this run saved an AWS access key, it warns that the key
// stays on this computer in plain text and offers to delete it.
func OfferForgetAccessKey() {
	k := savedKey
	if k == nil {
		return
	}
	savedKey = nil
	path := awsCredentialsPath()
	ui.Header("Your AWS access key")
	ui.Warn("The access key you entered is saved in plain text in %s.", path)
	ui.Info("If it stays there, anyone who can use this computer, or get a copy of its files, could use")
	ui.Info("your AWS account with it: create servers on your bill, or read your secrets. On your own")
	ui.Info("computer that may be fine. If you don't fully trust this one (shared, borrowed, or a work")
	ui.Info("machine others look after), delete it. You'll be asked for the key again next time.")
	if !ui.Interactive {
		ui.Info("To delete it, remove aws_access_key_id and aws_secret_access_key from [%s] in that file.", k.profile)
		return
	}
	if !ui.Confirm("Delete the saved access key from this computer now?", true) {
		ui.Info("Kept. You can delete it later: remove [%s] from %s.", k.profile, path)
		return
	}
	switch removed, err := forgetAccessKey(path, k.profile, k.id); {
	case err != nil:
		ui.Fail("couldn't change %s: %v", path, err)
		ui.Info("Remove aws_access_key_id and aws_secret_access_key from [%s] in that file yourself.", k.profile)
		return
	case !removed:
		ui.Info("A different key is saved there now, so it was left alone.")
		return
	}
	ui.OK("deleted the access key from this computer")
	ui.Info("The key itself still works until you deactivate it. If it could have been copied, deactivate")
	ui.Info("or delete it in the IAM console: https://console.aws.amazon.com/iam/home#/security_credentials")
}

// forgetAccessKey removes the key lines from [profile] in the credentials
// file, only if that section still holds the key with this ID. It reports
// whether it removed anything. The section goes too if nothing else is in it.
func forgetAccessKey(path, profile, id string) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	start, end := -1, len(lines)
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if start < 0 && t == "["+profile+"]" {
			start = i
			continue
		}
		if start >= 0 && strings.HasPrefix(t, "[") {
			end = i
			break
		}
	}
	if start < 0 {
		return false, nil
	}
	drop := map[string]bool{"aws_access_key_id": true, "aws_secret_access_key": true, "aws_session_token": true}
	var keep []string
	matches := false
	for _, l := range lines[start+1 : end] {
		k, v, ok := strings.Cut(l, "=")
		if ok && drop[strings.TrimSpace(k)] {
			if strings.TrimSpace(k) == "aws_access_key_id" && strings.TrimSpace(v) == id {
				matches = true
			}
			continue
		}
		keep = append(keep, l)
	}
	if !matches {
		return false, nil
	}
	var out []string
	out = append(out, lines[:start]...)
	if strings.TrimSpace(strings.Join(keep, "")) != "" {
		out = append(append(out, lines[start]), keep...)
	}
	out = append(out, lines[end:]...)
	text := strings.TrimLeft(strings.Join(out, "\n"), "\n")
	tmp := path + ".deployablerepo.tmp"
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, path)
}
