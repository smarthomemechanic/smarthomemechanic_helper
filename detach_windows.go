package main

import (
	"os/exec"
	"syscall"
)

// detach keeps Ctrl+C from reaching the tunnel directly: the helper ends it.
func detach(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
