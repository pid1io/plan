package run

import "os/exec"

func noTTY(*exec.Cmd) {}
