//go:build !windows

// Package proc starts child processes so that one signal reaches the child and
// every helper it started.
package proc

import (
	"os/exec"
	"syscall"
)

// Isolate puts the command in its own process group. Agents start helpers of
// their own (shells, MCP servers); a signal to the group reaches all of them.
func Isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// Interrupt asks the process group to stop.
func Interrupt(cmd *exec.Cmd) {
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
	}
}

// Kill ends the process group at once.
func Kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
