//go:build !windows

package local

import (
	"syscall"
)

// detachAttrs starts the supervisor in its own session so it outlives the terminal.
func detachAttrs() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func alive(pid int) bool      { return syscall.Kill(pid, 0) == nil }
func terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
func kill(pid int) error      { return syscall.Kill(pid, syscall.SIGKILL) }
