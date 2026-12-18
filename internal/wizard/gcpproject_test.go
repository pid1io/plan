package wizard

import (
	"errors"
	"strings"
	"testing"

	"github.com/pid1io/plan/internal/run"
)

func TestCLIMessage(t *testing.T) {
	err := &run.Error{Cmd: "gcloud projects", Err: errors.New("exit status 1"), Stderr: "WARNING: something\nERROR: (gcloud.projects.create) Project creation failed. The project ID you specified is already in use by another project. Please try an alternative ID.\n"}
	msg := cliMessage(err)
	if msg != "Project creation failed. The project ID you specified is already in use by another project. Please try an alternative ID." {
		t.Errorf("got %q", msg)
	}
	if !strings.Contains(projectHint(msg), "try another one") {
		t.Error("no hint for an ID that's taken")
	}
}
