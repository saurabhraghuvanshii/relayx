//go:build windows

// Package proc starts child processes so that one signal reaches the child and
// every helper it started.
package proc

import "os/exec"

// Isolate does nothing on Windows.
func Isolate(cmd *exec.Cmd) {}

// Interrupt kills: Windows has no interrupt signal a parent can send.
func Interrupt(cmd *exec.Cmd) { Kill(cmd) }

// Kill ends the process.
func Kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		cmd.Process.Kill()
	}
}
