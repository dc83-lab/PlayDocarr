//go:build !linux && !darwin

package tools

import "os/exec"

// startLowPriority starts cmd at normal priority: this OS has no supported
// way to lower it here, and the primitive must still work.
func startLowPriority(cmd *exec.Cmd) error { return cmd.Start() }
