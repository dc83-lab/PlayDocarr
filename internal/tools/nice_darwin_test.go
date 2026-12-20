package tools

import "syscall"

func niceOf(pid int) (int, error) {
	return syscall.Getpriority(syscall.PRIO_PROCESS, pid)
}
