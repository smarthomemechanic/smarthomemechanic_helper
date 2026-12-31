//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// detach keeps Ctrl+C from reaching the tunnel directly: the helper ends it.
func detach(command *exec.Cmd) { command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
