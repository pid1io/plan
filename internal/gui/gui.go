// Package gui is the browser interface: the same wizard as the terminal,
// shown as a guided web page served on 127.0.0.1 by this binary.
//
// It installs itself as the ui Backend, so every prompt becomes a card in the
// page, and replaces os.Stdout/os.Stderr with a pipe so everything printed
// (including the output of the cloud CLIs) lands in the page's activity log,
// in order. Status lines and questions travel through that same pipe as
// marked records, which keeps them in step with plain output.
//
// Security: it listens on loopback only, the URL carries a random token
// that is swapped for an HttpOnly SameSite=Strict cookie, the Host header
// must be the loopback address (no DNS rebinding), and every POST needs a
// custom header that cross-site pages cannot send without a CORS preflight,
// which is never granted.
package gui

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

//go:embed static
var static embed.FS

const (
	cookieName  = "dr_session"
	maxHistory  = 4000
	idleTimeout = 15 * time.Minute
)

// Event is one message to the page.
type Event struct {
	Type string `json:"type"`
	Data any    `json:"data,omitempty"`
}

// LogLine is a status line (ui.Info, ui.OK ...) or an answered question.
type LogLine struct {
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Value string `json:"value,omitempty"`
}

// Result is how the last run ended.
type Result struct {
	OK      bool   `json:"ok"`
	Stopped bool   `json:"stopped,omitempty"` // the user chose to stop
	Error   string `json:"error,omitempty"`
}

// Project is shown in the page header.
type Project struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Dir  string `json:"dir"`
}

// Options configure Run.
type Options struct {
	Project Project
	Menu    func() error // the wizard to run; again on "Start over"
	Open    bool         // open the browser
}

// Server is the ui.Backend and the HTTP handler.
type Server struct {
	token   string
	project Project

	mu        sync.Mutex
	history   []Event
	roadmap   []string
	pending   *ui.Prompt
	answer    chan string
	seq       int
	console   bool
	consoleW  *os.File
	state     string // running, done
	result    *Result
	clients   map[chan Event]struct{}
	lastSeen  time.Time
	restart   chan struct{}
	quit      chan struct{}
	quitOnce  sync.Once
	echoWant  string    // typed console input the command may echo back
	echoUntil time.Time // ... within this time
	writeMu   sync.Mutex
	out       io.Writer // the pipe that replaced os.Stdout
	terminal  io.Writer // the real stdout, for a copy of everything
	readerEnd chan struct{}
}

// New makes a Server; Run is the normal entry point.
func New(p Project) *Server {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return &Server{
		token:    hex.EncodeToString(b),
		project:  p,
		clients:  map[chan Event]struct{}{},
		lastSeen: time.Now(),
		restart:  make(chan struct{}, 1),
		quit:     make(chan struct{}),
		state:    "running",
		terminal: io.Discard,
		out:      io.Discard,
	}
}

// Run serves the browser interface until the user quits.
func Run(o Options) error {
	s := New(o.Project)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	url := fmt.Sprintf("http://%s/?t=%s", ln.Addr(), s.token)
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)

	if o.Open {
		fmt.Printf("pid1 Plan is opening in your browser.\nIf it doesn't, visit: %s\n", url)
		ui.OpenBrowser(url)
	} else {
		fmt.Printf("Open this link in a browser on this computer:\n  %s\n", url)
		fmt.Printf("(Over SSH, forward the port first: ssh -L %d:127.0.0.1:%d this-host)\n", ln.Addr().(*net.TCPAddr).Port, ln.Addr().(*net.TCPAddr).Port)
	}
	fmt.Printf("Keep this running while you use it; press Ctrl+C here to quit.\n\n")

	restore, err := s.capture()
	if err != nil {
		return err
	}
	defer restore()
	ui.Use(s)
	run.Console = s.newConsole
	go s.idleWatch()

	for {
		s.setState("running", nil)
		err := o.Menu()
		res := &Result{OK: err == nil, Stopped: errors.Is(err, ui.ErrStopped)}
		if err != nil {
			res.Error = err.Error()
		}
		s.setState("done", res)
		select {
		case <-s.restart:
			s.reset()
		case <-s.quit:
			return nil
		}
	}
}

// capture swaps os.Stdout and os.Stderr for a pipe read by s.read.
func (s *Server) capture() (restore func(), err error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	origOut, origErr := os.Stdout, os.Stderr
	s.terminal, s.out = origOut, w
	s.readerEnd = make(chan struct{})
	os.Stdout, os.Stderr = w, w
	go s.read(r)
	return func() {
		os.Stdout, os.Stderr = origOut, origErr
		w.Close()
		select {
		case <-s.readerEnd:
		case <-time.After(time.Second):
		}
		s.terminal = origOut
	}, nil
}

// --- ui.Backend ---

func (s *Server) Print(kind, text string) { s.mark(Event{"log", LogLine{Kind: kind, Text: text}}) }

func (s *Server) Roadmap(steps []string) { s.mark(Event{"roadmap", steps}) }

func (s *Server) Reveal(name, value string) {
	// Straight to the open pages: never into the history or the terminal.
	s.broadcast(Event{"reveal", map[string]string{"name": name, "value": value}}, false)
}

func (s *Server) Ask(p ui.Prompt) string {
	ch := make(chan string, 1)
	s.mu.Lock()
	s.seq++
	p.ID = s.seq
	s.answer = ch
	s.mu.Unlock()
	s.mark(Event{"ask", p})
	select {
	case v := <-ch:
		return v
	case <-s.quit:
		select {} // the process is exiting
	}
}

// mark writes a record into the output pipe so it stays in order with
// everything else printed.
func (s *Server) mark(e Event) {
	b, _ := json.Marshal(e)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.out.Write(append(append([]byte{0x1e}, b...), '\n'))
}

// --- the output pipe ---

func (s *Server) read(r *os.File) {
	defer close(s.readerEnd)
	buf := make([]byte, 32<<10)
	var pend []byte
	for {
		n, err := r.Read(buf)
		pend = s.consume(append(pend, buf[:n]...), err != nil)
		if err != nil {
			return
		}
	}
}

// consume handles complete records and plain text, returning what is left
// over (a partial record or a split UTF-8 character).
func (s *Server) consume(b []byte, final bool) []byte {
	for len(b) > 0 {
		if b[0] == 0x1e {
			i := bytes.IndexByte(b, '\n')
			if i < 0 {
				if final {
					return nil
				}
				return b
			}
			var e struct {
				Type string          `json:"type"`
				Data json.RawMessage `json:"data"`
			}
			if json.Unmarshal(b[1:i], &e) == nil {
				s.record(e.Type, e.Data)
			}
			b = b[i+1:]
			continue
		}
		j := bytes.IndexByte(b, 0x1e)
		if j < 0 {
			j = len(b)
			if !final {
				for j > 0 && j > len(b)-utf8.UTFMax && !utf8.Valid(b[:j]) {
					j--
				}
				if j == 0 {
					return b
				}
			}
		}
		s.raw(string(b[:j]))
		b = b[j:]
	}
	return nil
}

func (s *Server) raw(text string) {
	s.mu.Lock()
	if s.echoWant != "" && time.Now().Before(s.echoUntil) {
		rest := strings.TrimLeft(text, " \r")
		if after, ok := strings.CutPrefix(rest, s.echoWant); ok {
			// The command echoed it too: keep only our copy.
			after = strings.TrimPrefix(strings.TrimPrefix(after, "\r"), "\n")
			text = text[:len(text)-len(rest)] + after
			s.echoWant = ""
		}
	}
	s.mu.Unlock()
	s.emitRaw(text)
}

func (s *Server) emitRaw(text string) {
	if text == "" {
		return
	}
	io.WriteString(s.terminal, text)
	s.broadcast(Event{"raw", text}, true)
}

func (s *Server) record(typ string, data json.RawMessage) {
	switch typ {
	case "echo":
		var text string
		json.Unmarshal(data, &text)
		s.emitRaw(text)
	case "log":
		var l LogLine
		json.Unmarshal(data, &l)
		io.WriteString(s.terminal, termLine(l))
		s.broadcast(Event{"log", l}, true)
	case "ask":
		var p ui.Prompt
		json.Unmarshal(data, &p)
		s.mu.Lock()
		s.pending = &p
		s.mu.Unlock()
		if p.Kind != "pause" {
			io.WriteString(s.terminal, " ? "+p.Question+" (answer in the browser)\n")
		}
		s.broadcast(Event{"ask", p}, false)
	case "roadmap":
		var steps []string
		json.Unmarshal(data, &steps)
		s.mu.Lock()
		s.roadmap = steps
		s.mu.Unlock()
		s.broadcast(Event{"roadmap", steps}, false)
	case "console":
		var on bool
		json.Unmarshal(data, &on)
		s.mu.Lock()
		s.console = on
		s.mu.Unlock()
		s.broadcast(Event{"console", on}, false)
	case "state":
		var st struct {
			State  string  `json:"state"`
			Result *Result `json:"result"`
		}
		json.Unmarshal(data, &st)
		s.mu.Lock()
		s.state, s.result = st.State, st.Result
		s.mu.Unlock()
		if st.Result != nil && !st.Result.OK && !st.Result.Stopped {
			io.WriteString(s.terminal, " ✗ "+st.Result.Error+"\n")
		}
		s.broadcast(Event{"state", st}, false)
	}
}

func termLine(l LogLine) string {
	switch l.Kind {
	case "header":
		return "\n== " + l.Text + "\n"
	case "ok":
		return " ✓ " + l.Text + "\n"
	case "warn":
		return " ! " + l.Text + "\n"
	case "fail":
		return " ✗ " + l.Text + "\n"
	case "step":
		return " → " + l.Text + "\n"
	case "cmd":
		return "     " + l.Text + "\n"
	case "answer":
		return " ? " + l.Text + ": " + l.Value + "\n"
	}
	return "   " + l.Text + "\n"
}

// broadcast sends an event to every page; keep adds it to the history that
// a newly opened page is shown.
func (s *Server) broadcast(e Event, keep bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if keep {
		if n := len(s.history); n > 0 && e.Type == "raw" && s.history[n-1].Type == "raw" {
			s.history[n-1].Data = s.history[n-1].Data.(string) + e.Data.(string)
		} else {
			s.history = append(s.history, e)
		}
		if len(s.history) > maxHistory {
			s.history = append([]Event(nil), s.history[len(s.history)-maxHistory:]...)
		}
	}
	for c := range s.clients {
		select {
		case c <- e:
		default: // a stuck page: drop it; it reconnects and gets a snapshot
			delete(s.clients, c)
			close(c)
		}
	}
}

func (s *Server) setState(state string, r *Result) {
	s.mark(Event{"state", map[string]any{"state": state, "result": r}})
}

func (s *Server) reset() {
	s.mu.Lock()
	s.history, s.roadmap = nil, nil
	s.mu.Unlock()
	s.broadcast(Event{"reset", nil}, false)
}

// --- the console for interactive commands (sign-ins, sudo) ---

func (s *Server) newConsole() (*os.File, func()) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, func() {}
	}
	s.mu.Lock()
	s.consoleW = w
	s.mu.Unlock()
	s.mark(Event{"console", true})
	return r, func() {
		s.mu.Lock()
		s.consoleW = nil
		s.mu.Unlock()
		w.Close()
		r.Close()
		s.mark(Event{"console", false})
	}
}

// --- shutdown ---

func (s *Server) stop() {
	s.quitOnce.Do(func() { close(s.quit) })
}

func (s *Server) idleWatch() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-t.C:
		}
		s.mu.Lock()
		waiting := s.pending != nil || s.state == "done"
		idle := len(s.clients) == 0 && time.Since(s.lastSeen) > idleTimeout
		s.mu.Unlock()
		// Nothing is running and no page has been open for a while.
		if waiting && idle {
			s.terminalf("No browser page has been open for %s; quitting.\n", idleTimeout)
			s.stop()
			time.Sleep(200 * time.Millisecond)
			os.Exit(0)
		}
	}
}

func (s *Server) terminalf(format string, a ...any) { fmt.Fprintf(s.terminal, format, a...) }

// --- HTTP ---

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")

	if !loopbackHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/" && r.URL.Query().Has("t") {
		if !s.validToken(r.URL.Query().Get("t")) {
			http.Error(w, "this link is out of date: use the one printed in the terminal", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if c, err := r.Cookie(cookieName); err != nil || !s.validToken(c.Value) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "Open the link printed in the terminal where pid1 Plan is running.\n")
		return
	}
	if r.Method == http.MethodPost {
		if r.Header.Get("X-Deployablerepo") != "1" || !sameOrigin(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}

	switch r.URL.Path {
	case "/api/events":
		s.events(w, r)
	case "/api/answer":
		s.postAnswer(w, r)
	case "/api/input":
		s.postInput(w, r)
	case "/api/restart":
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		select {
		case s.restart <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	case "/api/quit":
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		s.terminalf("Closed from the browser.\n")
		go func() {
			s.stop()
			time.Sleep(300 * time.Millisecond)
			os.Exit(0)
		}()
	default:
		sub, _ := fs.Sub(static, "static")
		http.FileServer(http.FS(sub)).ServeHTTP(w, r)
	}
}

func (s *Server) validToken(t string) bool {
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

func loopbackHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	return h == "127.0.0.1" || h == "localhost" || h == "[::1]" || h == "::1"
}

func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	return o == "" || o == "http://"+r.Host
}

type snapshot struct {
	Project Project    `json:"project"`
	History []Event    `json:"history"`
	Roadmap []string   `json:"roadmap"`
	Pending *ui.Prompt `json:"pending"`
	Console bool       `json:"console"`
	State   string     `json:"state"`
	Result  *Result    `json:"result"`
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	c := make(chan Event, 1024)
	s.mu.Lock()
	snap := snapshot{s.project, append([]Event(nil), s.history...), s.roadmap, s.pending, s.console, s.state, s.result}
	s.clients[c] = struct{}{}
	s.lastSeen = time.Now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if _, ok := s.clients[c]; ok {
			delete(s.clients, c)
		}
		s.lastSeen = time.Now()
		s.mu.Unlock()
	}()

	send := func(e Event) bool {
		b, _ := json.Marshal(e)
		_, err := fmt.Fprintf(w, "data: %s\n\n", b)
		fl.Flush()
		return err == nil
	}
	if !send(Event{"snapshot", snap}) {
		return
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case e, ok := <-c:
			if !ok || !send(e) {
				return
			}
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		case <-r.Context().Done():
			return
		case <-s.quit:
			return
		}
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return false
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) postAnswer(w http.ResponseWriter, r *http.Request) {
	var a struct {
		ID    int    `json:"id"`
		Value string `json:"value"`
		Back  bool   `json:"back"`
	}
	if !readJSON(w, r, &a) {
		return
	}
	s.mu.Lock()
	p := s.pending
	if p == nil || p.ID != a.ID {
		s.mu.Unlock()
		http.Error(w, "that question was already answered", http.StatusConflict)
		return
	}
	shown, err := check(p, a.Value)
	if a.Back {
		if !p.Back {
			err = fmt.Errorf("there's nothing to go back to")
		} else {
			a.Value, shown, err = ui.BackAnswer, "", nil
		}
	}
	if err != nil {
		s.mu.Unlock()
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.pending = nil
	ch := s.answer
	s.answer = nil
	s.mu.Unlock()

	if a.Back {
		s.mark(Event{"log", LogLine{Kind: "info", Text: "← went back"}})
	} else if p.Kind != "pause" {
		s.mark(Event{"log", LogLine{Kind: "answer", Text: p.Question, Value: shown}})
	}
	s.broadcast(Event{"answered", p.ID}, false)
	ch <- a.Value
	w.WriteHeader(http.StatusNoContent)
}

// check validates an answer and returns how to show it in the log.
func check(p *ui.Prompt, v string) (string, error) {
	switch p.Kind {
	case "choose", "radio", "checklist":
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n >= len(p.Options) {
			return "", fmt.Errorf("choose one of the options")
		}
		return p.Options[n], nil
	case "confirm":
		if v != "yes" && v != "no" {
			return "", fmt.Errorf("answer yes or no")
		}
		return map[string]string{"yes": "Yes", "no": "No"}[v], nil
	case "int":
		if _, err := strconv.Atoi(strings.TrimSpace(v)); err != nil && strings.TrimSpace(v) != "" {
			return "", fmt.Errorf("enter a whole number")
		}
	case "required":
		if strings.TrimSpace(v) == "" && p.Default == "" {
			return "", fmt.Errorf("an answer is required")
		}
	case "secret":
		if v == "" {
			return "", fmt.Errorf("the value cannot be empty")
		}
		return "(hidden)", nil
	}
	if strings.TrimSpace(v) == "" {
		if p.Default == "" {
			return "(blank)", nil
		}
		return p.Default, nil
	}
	return strings.TrimSpace(v), nil
}

func (s *Server) postInput(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text   string `json:"text"`
		Hidden bool   `json:"hidden"`
		EOF    bool   `json:"eof"` // close its input: most prompts then give up
	}
	if !readJSON(w, r, &in) {
		return
	}
	s.mu.Lock()
	cw := s.consoleW
	s.mu.Unlock()
	if cw == nil {
		http.Error(w, "no command is waiting for input", http.StatusConflict)
		return
	}
	if in.EOF {
		cw.Close()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Echo it as a terminal would (hidden input only gets the line break),
	// before the command sees it, so its reply always comes after the echo.
	// Some commands echo it themselves (the AWS CLI's prompts); raw drops
	// that second copy.
	echo := in.Text
	if in.Hidden {
		echo = ""
	}
	s.mu.Lock()
	s.echoWant, s.echoUntil = echo, time.Now().Add(2*time.Second)
	s.mu.Unlock()
	s.mark(Event{"echo", echo + "\n"}) // a record, so raw doesn't drop it
	if _, err := io.WriteString(cw, in.Text+"\n"); err != nil {
		http.Error(w, "the command has finished", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
