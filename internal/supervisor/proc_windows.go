//go:build windows

package supervisor

import "os/exec"

func isolate(cmd *exec.Cmd) {}

// Windows has no interrupt signal a parent can send, so stopping is a kill.
func interrupt(cmd *exec.Cmd) { kill(cmd) }

func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		cmd.Process.Kill()
	}
}
