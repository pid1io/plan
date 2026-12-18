package gui

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// testServer is a Server whose output pipe is read as in Run, without
// touching the real os.Stdout.
func testServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s := New(Project{Name: "demo", Kind: "go", Dir: "/tmp/demo"})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s.out = w
	s.readerEnd = make(chan struct{})
	go s.read(r)
	ts := httptest.NewServer(s)
	t.Cleanup(func() { ts.Close(); w.Close() })
	return s, ts
}

func req(t *testing.T, ts *httptest.Server, method, path, body string, cookie bool, hdr bool) *http.Response {
	t.Helper()
	r, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if cookie {
		r.AddCookie(&http.Cookie{Name: cookieName, Value: tokenOf(ts)})
	}
	if hdr {
		r.Header.Set("X-Deployablerepo", "1")
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

var tokens = map[string]string{}

func tokenOf(ts *httptest.Server) string { return tokens[ts.URL] }

func TestAccessControl(t *testing.T) {
	s, ts := testServer(t)
	tokens[ts.URL] = s.token

	if r := req(t, ts, "GET", "/", "", false, false); r.StatusCode != 403 {
		t.Errorf("no cookie: got %d, want 403", r.StatusCode)
	}
	if r := req(t, ts, "GET", "/?t=wrong", "", false, false); r.StatusCode != 403 {
		t.Errorf("bad token: got %d, want 403", r.StatusCode)
	}
	r := req(t, ts, "GET", "/?t="+s.token, "", false, false)
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("good token: got %d, want 303", r.StatusCode)
	}
	var got *http.Cookie
	for _, c := range r.Cookies() {
		if c.Name == cookieName {
			got = c
		}
	}
	if got == nil || !got.HttpOnly || got.SameSite != http.SameSiteStrictMode || got.Value != s.token {
		t.Errorf("cookie = %+v", got)
	}
	if r := req(t, ts, "GET", "/", "", true, false); r.StatusCode != 200 || !strings.Contains(r.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Errorf("index with cookie: %d %q", r.StatusCode, r.Header.Get("Content-Security-Policy"))
	}
	// POST without the custom header (a cross-site form) is refused.
	if r := req(t, ts, "POST", "/api/restart", "{}", true, false); r.StatusCode != 403 {
		t.Errorf("POST without header: got %d, want 403", r.StatusCode)
	}
	// Another origin is refused.
	rq, _ := http.NewRequest("POST", ts.URL+"/api/restart", strings.NewReader("{}"))
	rq.AddCookie(&http.Cookie{Name: cookieName, Value: s.token})
	rq.Header.Set("X-Deployablerepo", "1")
	rq.Header.Set("Origin", "http://evil.example")
	if r, _ := http.DefaultClient.Do(rq); r.StatusCode != 403 {
		t.Errorf("cross-origin POST: got %d, want 403", r.StatusCode)
	}
	// DNS rebinding: a non-loopback Host is refused even with the cookie.
	rq, _ = http.NewRequest("GET", ts.URL+"/", nil)
	rq.Host = "attacker.example"
	rq.AddCookie(&http.Cookie{Name: cookieName, Value: s.token})
	if r, _ := http.DefaultClient.Do(rq); r.StatusCode != 403 {
		t.Errorf("foreign Host: got %d, want 403", r.StatusCode)
	}
}

func TestAskAnswerAndLog(t *testing.T) {
	s, ts := testServer(t)
	tokens[ts.URL] = s.token

	// Listen to events.
	rq, _ := http.NewRequest("GET", ts.URL+"/api/events", nil)
	rq.AddCookie(&http.Cookie{Name: cookieName, Value: s.token})
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := make(chan Event, 100)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var e Event
				json.Unmarshal([]byte(d), &e)
				events <- e
			}
		}
	}()
	wait := func(typ string) Event {
		t.Helper()
		for {
			select {
			case e := <-events:
				if e.Type == typ {
					return e
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("no %s event", typ)
			}
		}
	}
	wait("snapshot")

	s.Print("ok", "built it")
	s.out.Write([]byte("plain output\n"))
	if e := wait("log"); e.Data.(map[string]any)["text"] != "built it" {
		t.Errorf("log event = %+v", e)
	}
	if e := wait("raw"); e.Data != "plain output\n" {
		t.Errorf("raw event = %+v", e)
	}

	got := make(chan string, 1)
	go func() {
		got <- s.Ask(ui.Prompt{Kind: "choose", Question: "Pick", Options: []string{"a", "b"}, Default: "0"})
	}()
	ask := wait("ask").Data.(map[string]any)
	id := int(ask["id"].(float64))

	answer := func(body string) int {
		return req(t, ts, "POST", "/api/answer", body, true, true).StatusCode
	}
	if c := answer(`{"id":` + itoa(id) + `,"value":"7"}`); c != 400 {
		t.Errorf("out-of-range choice: got %d, want 400", c)
	}
	if c := answer(`{"id":` + itoa(id+1) + `,"value":"1"}`); c != 409 {
		t.Errorf("wrong id: got %d, want 409", c)
	}
	if c := answer(`{"id":` + itoa(id) + `,"value":"1"}`); c != 204 {
		t.Fatalf("answer: got %d, want 204", c)
	}
	if v := <-got; v != "1" {
		t.Errorf("Ask returned %q", v)
	}
	if e := wait("log"); e.Data.(map[string]any)["value"] != "b" {
		t.Errorf("answer log = %+v", e)
	}

	// Back is accepted only where the question offers it.
	go func() {
		got <- s.Ask(ui.Prompt{Kind: "choose", Question: "Pick", Options: []string{"a", "b"}, Default: "0"})
	}()
	id = int(wait("ask").Data.(map[string]any)["id"].(float64))
	if c := answer(`{"id":` + itoa(id) + `,"back":true}`); c != 400 {
		t.Errorf("back without Back offered: got %d, want 400", c)
	}
	answer(`{"id":` + itoa(id) + `,"value":"0"}`)
	<-got
	go func() {
		got <- s.Ask(ui.Prompt{Kind: "choose", Question: "Pick", Options: []string{"a", "b"}, Default: "0", Back: true})
	}()
	id = int(wait("ask").Data.(map[string]any)["id"].(float64))
	if c := answer(`{"id":` + itoa(id) + `,"back":true}`); c != 204 {
		t.Fatalf("back: got %d, want 204", c)
	}
	if v := <-got; v != ui.BackAnswer {
		t.Errorf("Ask returned %q after Back", v)
	}

	// A secret answer is never echoed into the log.
	go func() { got <- s.Ask(ui.Prompt{Kind: "secret", Question: "DB_PASSWORD"}) }()
	id = int(wait("ask").Data.(map[string]any)["id"].(float64))
	if c := answer(`{"id":` + itoa(id) + `,"value":"hunter2"}`); c != 204 {
		t.Fatalf("secret answer: %d", c)
	}
	<-got
	if e := wait("log"); e.Data.(map[string]any)["value"] != "(hidden)" {
		t.Errorf("secret log = %+v", e)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.history {
		if b, _ := json.Marshal(h); strings.Contains(string(b), "hunter2") {
			t.Errorf("secret value in history: %s", b)
		}
	}
}

func TestConsume(t *testing.T) {
	s := New(Project{})
	// A record split across reads, and a UTF-8 character split across reads.
	rest := s.consume([]byte("caf\xc3"), false)
	if string(rest) != "caf\xc3" && string(rest) != "\xc3" {
		t.Errorf("split rune: rest %q", rest)
	}
	rest = s.consume(append(rest, []byte("\xa9 ok\n\x1e{\"type\":\"log\",\"data\":{\"kind\":\"ok\",\"te")...), false)
	if !strings.HasPrefix(string(rest), "\x1e") {
		t.Errorf("partial record not kept: %q", rest)
	}
	s.consume(append(rest, []byte("xt\":\"done\"}}\nafter")...), true)
	var raw string
	var logs []string
	for _, e := range s.history {
		switch e.Type {
		case "raw":
			raw += e.Data.(string)
		case "log":
			logs = append(logs, e.Data.(LogLine).Text)
		}
	}
	if raw != "café ok\nafter" {
		t.Errorf("raw = %q", raw)
	}
	if len(logs) != 1 || logs[0] != "done" {
		t.Errorf("logs = %v", logs)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// An interactive command (a sign-in, sudo) reads what is typed in the page.
func TestConsoleInput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	s, ts := testServer(t)
	tokens[ts.URL] = s.token
	stdout := os.Stdout
	os.Stdout = s.out.(*os.File)
	defer func() { os.Stdout = stdout }()
	run.Console = s.newConsole
	defer func() { run.Console = nil }()

	done := make(chan error, 1)
	go func() { done <- run.Interactive("sh", "-c", `printf 'Password: '; read x; echo "got $x"`) }()
	// Type only once the prompt is showing, as a person would.
	for i := 0; ; i++ {
		s.mu.Lock()
		on := s.consoleW != nil
		var shown string
		for _, e := range s.history {
			if e.Type == "raw" {
				shown += e.Data.(string)
			}
		}
		s.mu.Unlock()
		if on && strings.Contains(shown, "Password: ") {
			break
		}
		if i > 250 {
			t.Fatalf("prompt never shown (console open: %v, output %q)", on, shown)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c := req(t, ts, "POST", "/api/input", `{"text":"s3cret","hidden":true}`, true, true).StatusCode; c != 204 {
		t.Fatalf("input: %d", c)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	var raw string
	for _, e := range s.history {
		if e.Type == "raw" {
			raw += e.Data.(string)
		}
	}
	if !strings.Contains(raw, "got s3cret") {
		t.Errorf("command output = %q", raw)
	}
	if !strings.Contains(raw, "Password: \n") {
		t.Errorf("hidden input should be echoed as a bare line break: %q", raw)
	}
	if strings.Contains(strings.Replace(raw, "got s3cret", "", 1), "s3cret") {
		t.Errorf("hidden input was echoed: %q", raw)
	}
	if s.console {
		t.Error("console still marked active")
	}
}

// A command that echoes typed input itself shows it once, not twice.
func TestEchoNotDoubled(t *testing.T) {
	s := New(Project{})
	s.echoWant, s.echoUntil = "mysess", time.Now().Add(time.Second)
	s.raw("mysess\r\nSSO start URL [None]: ")
	s.raw("mysess again later\n") // only the first copy is dropped
	if got := s.history[0].Data.(string); got != "SSO start URL [None]: mysess again later\n" {
		t.Errorf("raw = %q", got)
	}
}

func TestCheckRadio(t *testing.T) {
	p := &ui.Prompt{Kind: "radio", Options: []string{"./cmd/api", "./cmd/migrate"}, Details: []string{"/a/cmd/api", "/a/cmd/migrate"}}
	if shown, err := check(p, "1"); err != nil || shown != "./cmd/migrate" {
		t.Errorf("got %q %v", shown, err)
	}
	for _, bad := range []string{"2", "-1", "x", ""} {
		if _, err := check(p, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
