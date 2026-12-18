package local

import (
	"path/filepath"

	"github.com/pid1io/plan/internal/ui"
)

// PickGoMain chooses the Go package to build. Every package with func main
// is found: one is used as is, several are offered as a list with each
// one's full path, none falls back to asking.
func PickGoMain(dir string, mains []string, current string) string {
	switch len(mains) {
	case 0:
		ui.Warn("no package with func main was found in %s", dir)
		return ui.Ask("Go package with func main (e.g. ./cmd/server)", ".")
	case 1:
		ui.OK("Go program to build: %s", ui.Bold(mains[0]))
		return mains[0]
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	def := 0
	details := make([]string, len(mains))
	for i, m := range mains {
		details[i] = filepath.Join(abs, filepath.FromSlash(m))
		if m == current {
			def = i
		}
	}
	return mains[ui.Radio("This project has several programs. Which one is the web app?", mains, details, def)]
}
