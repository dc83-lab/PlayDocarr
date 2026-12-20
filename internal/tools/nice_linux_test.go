package tools

import "syscall"

// The raw getpriority syscall on Linux returns 20 - nice.
func niceOf(pid int) (int, error) {
	raw, err := syscall.Getpriority(syscall.PRIO_PROCESS, pid)
	return 20 - raw, err
}
