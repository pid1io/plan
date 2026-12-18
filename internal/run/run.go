// Package run wraps os/exec for the external CLIs pid1 Plan drives
// (aws, gcloud, az, ssh, go, sudo ...). Arguments are never secret: secret
// values always travel over stdin.
package run

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Verbose prints every command before it runs.
var Verbose bool

// Resolve, when set, maps a command name to a privately installed copy
// (see package tools): the executable, arguments to put first, and extra
// environment variables.
var Resolve func(name string) (exe string, prefix, env []string, ok bool)

// Opts customises a command.
type Opts struct {
	Dir   string
	Env   []string // appended to the current environment
	Stdin io.Reader
}

func build(o Opts, name string, args []string) *exec.Cmd {
	var extra []string
	if Resolve != nil {
		if exe, prefix, env, ok := Resolve(name); ok {
			name, args, extra = exe, append(prefix, args...), env
		}
	}
	c := exec.Command(name, args...)
	c.Dir = o.Dir
	if len(o.Env) > 0 || len(extra) > 0 {
		c.Env = append(append(os.Environ(), extra...), o.Env...)
	}
	c.Stdin = o.Stdin
	if Verbose {
		fmt.Fprintf(os.Stderr, "   $ %s %s\n", name, strings.Join(args, " "))
	}
	return c
}

// Error is a failed command with its stderr.
type Error struct {
	Cmd    string
	Err    error
	Stderr string
}

func (e *Error) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if len(msg) > 2000 {
		msg = msg[len(msg)-2000:]
	}
	if msg == "" {
		return fmt.Sprintf("%s: %v", e.Cmd, e.Err)
	}
	return fmt.Sprintf("%s: %v: %s", e.Cmd, e.Err, msg)
}

// Out runs a command and returns its trimmed stdout.
func Out(name string, args ...string) (string, error) {
	return OutOpts(Opts{}, name, args...)
}

// OutOpts is Out with options.
func OutOpts(o Opts, name string, args ...string) (string, error) {
	c := build(o, name, args)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		label := name
		if len(args) > 0 {
			label += " " + args[0]
			if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
				label += " " + args[1]
			}
		}
		return strings.TrimSpace(stdout.String()), &Error{Cmd: label, Err: err, Stderr: stderr.String()}
	}
	return strings.TrimSpace(stdout.String()), nil
}

// Stream runs a command with output shown to the user (builds, installs).
func Stream(o Opts, name string, args ...string) error {
	c := build(o, name, args)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	return c.Run()
}

// Console, when set, replaces the terminal for Interactive commands (the
// browser interface): it returns the command's stdin and a func to call when
// the command ends.
var Console func() (stdin *os.File, done func())

// Interactive runs a command attached to the terminal (logins, sudo prompts).
func Interactive(name string, args ...string) error {
	if Console != nil {
		if name == "sudo" {
			// No terminal to ask on: read the password from stdin instead.
			args = append([]string{"-S", "-p", "[sudo] password for %u: "}, args...)
		}
		c := build(Opts{}, name, args)
		in, done := Console()
		defer done()
		c.Stdin, c.Stdout, c.Stderr = in, os.Stdout, os.Stderr
		// A plain terminal type: the AWS CLI otherwise redraws its prompts
		// with cursor movement that only makes sense on a real terminal.
		if c.Env == nil {
			c.Env = os.Environ()
		}
		c.Env = append(c.Env, "TERM=dumb", "NO_COLOR=1")
		// Its own session, with no controlling terminal, so password prompts
		// (ssh-keygen, sudo, aws configure) read stdin instead of /dev/tty.
		noTTY(c)
		return c.Run()
	}
	c := build(Opts{}, name, args)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// Shell runs a command line through the platform shell, attached to the terminal.
func Shell(line string) error {
	if isWindows() {
		return Interactive("cmd", "/C", line)
	}
	return Interactive("sh", "-c", line)
}

// Has reports whether an executable is on PATH.
func Has(name string) bool {
	if Resolve != nil {
		if _, _, _, ok := Resolve(name); ok {
			return true
		}
	}
	_, err := exec.LookPath(name)
	return err == nil
}

// NotFound reports whether a failed command looks like "the thing you asked
// about does not exist" rather than a real failure. The cloud CLIs all spell
// this differently.
func NotFound(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	s := e.Stderr
	for _, p := range []string{"NotFound", "not found", "Not Found", "NOT_FOUND", "does not exist", "could not be found", "was not found", "ResourceNotFoundException"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// Q quotes s for a POSIX shell.
func Q(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}
