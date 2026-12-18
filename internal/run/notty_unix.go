//go:build !windows

package run

import (
	"os/exec"
	"syscall"
)

func noTTY(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
