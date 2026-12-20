//go:build linux

package tools

import (
	"os/exec"
	"runtime"
	"syscall"
	"unsafe"
)

// lowestNice is the weakest nice value an unprivileged process may take.
const lowestNice = 19

// schedIdle is SCHED_IDLE: the thread runs only when nothing else wants the CPU.
const schedIdle = 5

// ioprioIdle is IOPRIO_PRIO_VALUE(IOPRIO_CLASS_IDLE, 0): the disk serves the
// thread only when no other process wants it. Schedulers that honour classes
// (BFQ, and mq-deadline since Linux 5.14) apply it; "none" ignores it.
const (
	ioprioWhoProcess = 1
	ioprioClassIdle  = 3
	ioprioIdle       = ioprioClassIdle << 13
)

// startLowPriority starts cmd so that it runs at the lowest CPU and disk
// priority.
//
// On Linux the nice value and the scheduling policy belong to a thread, and a
// child inherits them from the thread that forks it. So the child is started
// from a dedicated OS thread that first lowers its own priority: the child
// runs low from its first instruction, with no window at normal priority, and
// every thread it creates inherits the same. The I/O priority is per thread
// too (Go threads do not share an I/O context) and a fork copies it. The dedicated thread is never
// unlocked, so the Go runtime destroys it when the goroutine ends and the
// lowered priority never leaks into the rest of the service. If lowering is
// not permitted, the child still starts.
func startLowPriority(cmd *exec.Cmd) error {
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		// No UnlockOSThread: the thread exits with this goroutine.
		tid := syscall.Gettid()
		_ = syscall.Setpriority(syscall.PRIO_PROCESS, tid, lowestNice)
		var param struct{ priority int32 }
		_, _, _ = syscall.Syscall(syscall.SYS_SCHED_SETSCHEDULER, uintptr(tid), schedIdle, uintptr(unsafe.Pointer(&param)))
		_, _, _ = syscall.Syscall(syscall.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(tid), ioprioIdle)
		errc <- cmd.Start()
	}()
	return <-errc
}
