package wizard

import "github.com/pid1io/plan/internal/ui"

// answers is a ui backend that answers prompts from a queue and keeps what
// was printed.
type answers struct {
	queue   []string
	printed []string
}

func (a *answers) Print(level, msg string) { a.printed = append(a.printed, level+": "+msg) }
func (a *answers) Reveal(string, string)   {}
func (a *answers) Roadmap([]string)        {}
func (a *answers) Ask(p ui.Prompt) string {
	if len(a.queue) == 0 {
		panic("unexpected prompt: " + p.Question)
	}
	v := a.queue[0]
	a.queue = a.queue[1:]
	return v
}
