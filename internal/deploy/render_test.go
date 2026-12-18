package deploy

import (
	"strings"
	"testing"
)

func TestEnvFileQuoting(t *testing.T) {
	got := EnvFile(map[string]string{"B": `say "hi" \o/`, "A": "line1\nline2", "PORT": "8080"})
	want := []string{`A="line1` + "\n" + `line2"`, `B="say \"hi\" \\o/"`, `PORT="8080"`}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in\n%s", w, got)
		}
	}
	if strings.Index(got, "A=") > strings.Index(got, "B=") {
		t.Error("keys should be sorted")
	}
}

func TestUnit(t *testing.T) {
	u := Unit("myapi", "go", "", false)
	for _, w := range []string{"ExecStart=/opt/myapi/current/myapi", "Restart=always", "WantedBy=multi-user.target", "EnvironmentFile=/etc/myapi/myapi.env", "User=myapi"} {
		if !strings.Contains(u, w) {
			t.Errorf("missing %q", w)
		}
	}
	u = Unit("web", "command", `npm start`, false)
	if !strings.Contains(u, `ExecStart=/bin/sh -c "exec npm start"`) {
		t.Errorf("command unit:\n%s", u)
	}
}

func TestCaddyfile(t *testing.T) {
	c := Caddyfile("api.example.com", 8080, "ops@example.com")
	if !strings.Contains(c, "api.example.com {") || !strings.Contains(c, "reverse_proxy 127.0.0.1:8080") || !strings.Contains(c, "tls ops@example.com") {
		t.Fatal(c)
	}
	if strings.Contains(Caddyfile(":80", 3000, ""), "tls") {
		t.Fatal("no tls line without email")
	}
}

func TestUnitWithLoader(t *testing.T) {
	u := Unit("web", "go", "", true)
	if !strings.Contains(u, "ExecStart=/opt/web/bin/dr-secrets /etc/web/secrets.json -- /opt/web/current/web\n") {
		t.Errorf("unit:\n%s", u)
	}
}
