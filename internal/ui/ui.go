// Package ui holds the small interactive toolkit: prompts, choices, hidden
// secret entry and coloured status lines. It talks to the terminal unless a
// Backend (the browser interface in package gui) has been installed with Use.
package ui

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/term"
)

var (
	in = bufio.NewReader(os.Stdin)

	// Interactive is true when stdin is a terminal. When false every prompt
	// returns its default and secret prompts fail, so scripted runs never hang.
	Interactive = term.IsTerminal(int(os.Stdin.Fd()))

	color = term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("NO_COLOR") == "" && runtime.GOOS != "windows"
)

// ErrStopped is wrapped by errors that mean the user chose to stop (not a failure).
var ErrStopped = errors.New("stopped")

// ErrNotInteractive is returned when input is needed but stdin is not a terminal.
var ErrNotInteractive = errors.New("input needed but stdin is not a terminal (run this interactively)")

func paint(code, s string) string {
	if !color {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func Bold(s string) string { return paint("1", s) }
func Dim(s string) string  { return paint("2", s) }

// Yellow marks something to notice, such as a cost.
func Yellow(s string) string { return paint("33", s) }

// Prompt is one question for a Backend to put to the user.
type Prompt struct {
	ID       int      `json:"id"`
	Kind     string   `json:"kind"` // text, required, int, confirm, choose, radio, secret, pause
	Question string   `json:"question"`
	Default  string   `json:"default,omitempty"` // for confirm "yes"/"no", for choose and radio the index
	Options  []string `json:"options,omitempty"`
	Details  []string `json:"details,omitempty"` // for radio: a second line per option (a full path)

	// For a checklist: every step's title, which are done, the current
	// step's instructions, a page to open and the result of the last check.
	Steps   []string `json:"steps,omitempty"`
	Done    []bool   `json:"done,omitempty"`
	Current int      `json:"current"`
	Lines   []string `json:"lines,omitempty"`
	Link    string   `json:"link,omitempty"`
	Code    string   `json:"code,omitempty"` // text to copy (a policy, a command)
	Note    string   `json:"note,omitempty"`

	// Back offers a way back to the previous question (answered with BackAnswer).
	Back bool `json:"back,omitempty"`
}

// Backend replaces the terminal: it shows status lines and asks questions.
// Answers come back as text: "yes"/"no" for confirm, the index for choose.
type Backend interface {
	Print(kind, text string) // header, info, ok, warn, fail, step, cmd
	Ask(p Prompt) string
	Reveal(name, value string) // show a secret once, without keeping it in any log
	Roadmap(steps []string)    // the sections ahead, as "Label|header prefix"
}

var backend Backend

// Use installs a Backend; every prompt is then answered through it.
// Use(nil) goes back to the terminal (for tests).
func Use(b Backend) {
	backend = b
	if b == nil {
		Interactive = term.IsTerminal(int(os.Stdin.Fd()))
		return
	}
	Interactive = true
	color = false
}

// Active reports whether a Backend (the browser interface) is in use.
func Active() bool { return backend != nil }

func emit(kind, prefix, code, text string) {
	if replaying() {
		return // shown already, the first time these questions were answered
	}
	if backend != nil {
		backend.Print(kind, text)
		return
	}
	fmt.Println(paint(code, prefix) + text)
}

// Header prints a section title.
func Header(format string, a ...any) {
	t := fmt.Sprintf(format, a...)
	if backend != nil {
		backend.Print("header", t)
		return
	}
	fmt.Println()
	fmt.Println(paint("1;36", "== "+t))
}

func Info(format string, a ...any) { emit("info", "   ", "", fmt.Sprintf(format, a...)) }

// Free is the cost note for something that costs nothing to create or keep.
const Free = "free"

// Costs is the cost note for something that can cost money, e.g.
// Costs("about $3.60 a month while it exists").
func Costs(how string) string { return CostsPrefix + how }

// CostsPrefix starts every note made by Costs.
const CostsPrefix = "costs money: "

// Creating announces that something is about to be created, and whether it
// can cost money. Call it right before anything is created outside the plan
// (which shows the same notes for its own steps), and also for things on
// this computer, such as a key or a firewall rule.
func Creating(what, cost string) {
	emit("create", " + ", "33", "You're about to create "+what+" ("+cost+")")
}
func OK(format string, a ...any)   { emit("ok", " ✓ ", "32", fmt.Sprintf(format, a...)) }
func Warn(format string, a ...any) { emit("warn", " ! ", "33", fmt.Sprintf(format, a...)) }
func Fail(format string, a ...any) { emit("fail", " ✗ ", "31", fmt.Sprintf(format, a...)) }
func Step(format string, a ...any) { emit("step", " → ", "34", fmt.Sprintf(format, a...)) }

// Cmd shows a command the user may want to run themselves.
func Cmd(s string) {
	if replaying() {
		return
	}
	if backend != nil {
		backend.Print("cmd", s)
		return
	}
	fmt.Println("     " + paint("35", s))
}

// Reveal shows a secret value once (the user asked to see it).
func Reveal(name, value string) {
	if backend != nil {
		backend.Reveal(name, value)
		return
	}
	fmt.Println(value)
}

// Roadmap tells the browser interface which sections lie ahead. Each step is
// "Label|prefix": the step becomes current when a Header starting with
// prefix is shown. The terminal ignores it.
func Roadmap(steps ...string) {
	if backend != nil {
		backend.Roadmap(steps)
	}
}

func readLine() (string, error) {
	s, err := in.ReadString('\n')
	if err != nil && s == "" {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// BackAnswer is what a Backend returns when the user chooses Back.
const BackAnswer = "\x00back"

// ErrBack is returned by Record when the user went back from its first
// question: the caller goes back to whatever came before.
var ErrBack = errors.New("went back")

// goBack unwinds a Record call from the question where Back was chosen.
type goBack struct{}

type answer struct{ key, value string }

// Answers are the answers given during a Record call, in order. Secret
// values are never kept in them.
type Answers []answer

type recorder struct {
	prev Answers // earlier answers: the first n are given again, the rest suggest defaults
	n    int
	got  Answers
	back bool // there is something before the first question to go back to
}

// rec is the Record call in progress, if any.
var rec *recorder

// replaying reports whether earlier answers are being given again, which
// happens silently.
func replaying() bool { return rec != nil && len(rec.got) < rec.n }

// Record runs fn, which asks questions, so the user can go back through
// them. The first n of prev are given again without being shown (as long
// as fn asks the same questions); the rest of prev become the defaults of
// the same questions. Every question asked live offers Back if there is an
// earlier one, or if back is true. Choosing Back stops fn: Record returns the
// answers given before that question and ErrBack. To step back one
// question, run fn again with Record(got, len(got)-1, ...); with no answers
// the user wants whatever came before fn.
func Record(prev Answers, n int, back bool, fn func() error) (got Answers, err error) {
	r := &recorder{prev: prev, n: min(n, len(prev)), back: back}
	outer := rec
	rec = r
	defer func() {
		rec = outer
		got = r.got
		if x := recover(); x != nil {
			if _, ok := x.(goBack); !ok {
				panic(x)
			}
			err = ErrBack
		}
	}()
	return nil, fn()
}

func promptKey(p Prompt) string {
	return fmt.Sprintf("%s|%s|%s|%d|%s", p.Kind, p.Question, strings.Join(p.Options, "\x1f"), p.Current, strings.Join(p.Steps, "\x1f"))
}

// get asks p through live, unless an earlier answer is being given again.
func get(p Prompt, live func(Prompt) string) string {
	r := rec
	if r == nil {
		return live(p)
	}
	k := promptKey(p)
	i := len(r.got)
	if i < r.n {
		if a := r.prev[i]; a.key == k && p.Kind != "secret" {
			r.got = append(r.got, a)
			return a.value
		}
		r.n = i // a different question now: ask from here on
	}
	if i < len(r.prev) && r.prev[i].key == k {
		switch p.Kind {
		case "secret", "pause", "checklist":
		default:
			p.Default = r.prev[i].value
		}
	}
	p.Back = r.back || i > 0
	v := live(p)
	if v == BackAnswer {
		if !p.Back {
			return p.Default
		}
		panic(goBack{})
	}
	if p.Kind == "secret" {
		r.got = append(r.got, answer{k, ""})
	} else {
		r.got = append(r.got, answer{k, v})
	}
	return v
}

// backHint tells a terminal user how to go back.
func backHint(p Prompt) string {
	if p.Back {
		return Dim(" (< to go back)")
	}
	return ""
}

func isBack(p Prompt, s string) bool { return p.Back && s == "<" }

// Ask prompts for a line of text, returning def on empty input.
func Ask(q, def string) string {
	return ask("text", q, def)
}

func ask(kind, q, def string) string {
	return get(Prompt{Kind: kind, Question: q, Default: def}, func(p Prompt) string {
		if backend != nil {
			s := strings.TrimSpace(backend.Ask(p))
			if s == "" {
				return p.Default
			}
			return s
		}
		if !Interactive {
			return p.Default
		}
		if p.Default != "" {
			fmt.Printf(" ? %s %s%s: ", p.Question, Dim("["+p.Default+"]"), backHint(p))
		} else {
			fmt.Printf(" ? %s%s: ", p.Question, backHint(p))
		}
		s, err := readLine()
		if isBack(p, s) {
			return BackAnswer
		}
		if err != nil || s == "" {
			return p.Default
		}
		return s
	})
}

// AskRequired keeps asking until a non-empty answer is given.
func AskRequired(q, def string) (string, error) {
	for {
		s := ask("required", q, def)
		if s != "" {
			return s, nil
		}
		if !Interactive {
			return "", fmt.Errorf("%s: %w", q, ErrNotInteractive)
		}
		Warn("an answer is required")
	}
}

// AskInt prompts for an integer.
func AskInt(q string, def int) int {
	for {
		s := ask("int", q, strconv.Itoa(def))
		n, err := strconv.Atoi(s)
		if err == nil {
			return n
		}
		Warn("please enter a number")
	}
}

// Confirm asks a yes/no question.
func Confirm(q string, def bool) bool {
	d := "no"
	if def {
		d = "yes"
	}
	return get(Prompt{Kind: "confirm", Question: q, Default: d}, func(p Prompt) string {
		if backend != nil {
			switch v := backend.Ask(p); v {
			case "yes", "no", BackAnswer:
				return v
			}
			return p.Default
		}
		if !Interactive {
			return p.Default
		}
		hint := "y/N"
		if p.Default == "yes" {
			hint = "Y/n"
		}
		for {
			fmt.Printf(" ? %s %s%s: ", p.Question, Dim("["+hint+"]"), backHint(p))
			s, err := readLine()
			if err != nil {
				return p.Default
			}
			if isBack(p, s) {
				return BackAnswer
			}
			switch strings.ToLower(s) {
			case "":
				return p.Default
			case "y", "yes":
				return "yes"
			case "n", "no":
				return "no"
			}
		}
	}) == "yes"
}

// Choose shows a numbered menu and returns the chosen index.
func Choose(q string, opts []string, def int) int {
	return choice(Prompt{Kind: "choose", Question: q, Default: strconv.Itoa(def), Options: opts}, nil)
}

// choice asks for one of p.Options. In a terminal, show (if any) prints
// what comes before the numbered list.
func choice(p Prompt, show func(Prompt)) int {
	v := get(p, func(p Prompt) string {
		if backend != nil {
			for {
				v := backend.Ask(p)
				if v == BackAnswer {
					return v
				}
				if n, err := strconv.Atoi(v); err == nil && n >= 0 && n < len(p.Options) {
					return v
				}
			}
		}
		if !Interactive {
			return p.Default
		}
		def, _ := strconv.Atoi(p.Default)
		if show != nil {
			show(p)
		}
		title := p.Question
		if p.Kind == "checklist" {
			title = "Next"
		}
		fmt.Printf(" ? %s\n", title)
		for i, o := range p.Options {
			marker := "  "
			if i == def {
				marker = paint("36", "> ")
			}
			if i < len(p.Details) && p.Details[i] != "" {
				o += "  " + paint("2", p.Details[i])
			}
			fmt.Printf("   %s%d) %s\n", marker, i+1, o)
		}
		for {
			fmt.Printf(" ? Choice %s%s: ", Dim("["+strconv.Itoa(def+1)+"]"), backHint(p))
			s, err := readLine()
			if isBack(p, s) {
				return BackAnswer
			}
			if err != nil || s == "" {
				return strconv.Itoa(def)
			}
			if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(p.Options) {
				return strconv.Itoa(n - 1)
			}
			Warn("pick a number between 1 and %d", len(p.Options))
		}
	})
	n, _ := strconv.Atoi(v)
	return n
}

// Radio asks for one of opts, shown as a list of radio buttons in the
// browser with details[i] (such as a full path) beside each option. In a
// terminal it is a numbered list.
func Radio(q string, opts, details []string, def int) int {
	return choice(Prompt{Kind: "radio", Question: q, Default: strconv.Itoa(def), Options: opts, Details: details}, nil)
}

// Checklist shows one step of a checklist (p.Steps, p.Current, p.Lines,
// p.Link, p.Note) with p.Options as the actions, and returns the chosen
// action's index. p.Question is the checklist's title.
func Checklist(p Prompt) int {
	p.Kind = "checklist"
	p.Default = "0"
	return choice(p, func(p Prompt) {
		fmt.Println()
		fmt.Println(paint("1;36", fmt.Sprintf("-- %s: step %d of %d", p.Question, p.Current+1, len(p.Steps))))
		for i, t := range p.Steps {
			mark := "  "
			switch {
			case i < len(p.Done) && p.Done[i]:
				mark = paint("32", "✓ ")
			case i == p.Current:
				mark = paint("36", "> ")
			}
			fmt.Printf("   %s%d. %s\n", mark, i+1, t)
		}
		fmt.Println()
		fmt.Println("   " + Bold(p.Steps[p.Current]))
		for _, l := range p.Lines {
			fmt.Println("     • " + l)
		}
		if p.Link != "" {
			fmt.Println("     Page: " + paint("4", p.Link))
		}
		if p.Code != "" {
			fmt.Println()
			for _, l := range strings.Split(p.Code, "\n") {
				fmt.Println("       " + paint("35", l))
			}
			fmt.Println()
		}
		if p.Note != "" {
			Warn("%s", p.Note)
		}
	})
}

// Secret reads a value without echoing it. Asks twice to catch typos.
func Secret(q string) (string, error) {
	if backend == nil && !Interactive {
		return "", ErrNotInteractive
	}
	var failed error
	v := get(Prompt{Kind: "secret", Question: q}, func(p Prompt) string {
		if backend != nil {
			for {
				// The browser asks twice and compares; only the value comes back.
				if v := backend.Ask(p); v != "" {
					return v
				}
			}
		}
		for {
			fmt.Printf(" ? %s: ", p.Question)
			a, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Println()
			if err != nil {
				failed = err
				return ""
			}
			if len(a) == 0 {
				Warn("value cannot be empty")
				continue
			}
			fmt.Printf(" ? Confirm %s: ", p.Question)
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Println()
			if err != nil {
				failed = err
				return ""
			}
			if string(a) != string(b) {
				Warn("values did not match, try again")
				continue
			}
			return string(a)
		}
	})
	return v, failed
}

// Pause waits for Enter.
func Pause(msg string) {
	get(Prompt{Kind: "pause", Question: msg}, func(p Prompt) string {
		if backend != nil {
			if backend.Ask(p) == BackAnswer {
				return BackAnswer
			}
			return ""
		}
		if Interactive {
			fmt.Printf(" … %s %s%s", p.Question, Dim("(press Enter)"), backHint(p))
			if s, _ := readLine(); isBack(p, s) {
				return BackAnswer
			}
		}
		return ""
	})
}

// OpenBrowser tries to open url in the user's browser; failure is silent
// because the URL is always printed too.
func OpenBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
