package tools

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
)

// On Linux the child must also run under SCHED_IDLE and in the idle I/O class, inherited from the
// dedicated thread it was forked from, while the test process keeps its own.
func TestChildRunsUnderIdleScheduling(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "hang")
	media, _ := fixture(t, "film.mkv")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, s.FFmpegPath, ffmpegExtractHEVCArgs(media)...)
	if err := startLowPriority(cmd); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	policy := func(pid int) uintptr {
		r, _, errno := syscall.RawSyscall(syscall.SYS_SCHED_GETSCHEDULER, uintptr(pid), 0, 0)
		if errno != 0 {
			t.Fatalf("sched_getscheduler(%d): %v", pid, errno)
		}
		return r
	}
	if p := policy(cmd.Process.Pid); p != schedIdle {
		t.Fatalf("child scheduling policy %d, want SCHED_IDLE (%d)", p, schedIdle)
	}
	if p := policy(0); p == schedIdle {
		t.Fatal("the calling thread of the service was left under SCHED_IDLE")
	}
	ioprio := func(pid int) uintptr {
		r, _, errno := syscall.RawSyscall(syscall.SYS_IOPRIO_GET, ioprioWhoProcess, uintptr(pid), 0)
		if errno != 0 {
			t.Fatalf("ioprio_get(%d): %v", pid, errno)
		}
		return r
	}
	if p := ioprio(cmd.Process.Pid); p != ioprioIdle {
		t.Fatalf("child I/O priority %#x, want the idle class (%#x)", p, ioprioIdle)
	}
	if p := ioprio(0); p == ioprioIdle {
		t.Fatal("the calling thread of the service was left in the idle I/O class")
	}
}
