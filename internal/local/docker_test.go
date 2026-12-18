package local

import (
	"strings"
	"testing"

	"github.com/pid1io/plan/config"
)

func TestDockerRunPassesValuesByName(t *testing.T) {
	cmd := strings.Join(dockerRun(config.App{Name: "web", Port: 3000}, []string{"PORT=3000", "API_KEY=s3cret=x"}), " ")
	want := "docker run --rm --init --name deployablerepo-web -p 3000:3000 -e PORT -e API_KEY deployablerepo-web:local"
	if cmd != want {
		t.Fatalf("got  %s\nwant %s", cmd, want)
	}
}
