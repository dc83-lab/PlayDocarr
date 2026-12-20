//go:build darwin

package tools

import (
	"os/exec"
	"syscall"
)

const (
	lowestNice = 19
	// From <sys/resource.h>: put a process in the background band (lowest
	// CPU and I/O priority the system schedules).
	prioDarwinProcess = 4
	prioDarwinBG      = 0x1000
)

// startLowPriority starts cmd and then lowers its priority. On macOS the nice
// value belongs to the whole process, so lowering it right after the start
// covers every thread. If lowering is not permitted, the child still runs.
func startLowPriority(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	_ = syscall.Setpriority(prioDarwinProcess, pid, prioDarwinBG)
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, pid, lowestNice)
	return nil
}
