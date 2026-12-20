package main

import (
	"fmt"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// containerMemoryFiles hold the container's memory limit: cgroup v2, then v1.
var containerMemoryFiles = []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"}

// memoryShare is the part of the container's limit the Go heap aims to stay
// under; the rest is for the media tools the service runs (ffmpeg, ffprobe,
// mkvmerge), which count against the same limit.
const memoryShare = 0.6

// setMemoryLimit gives the Go runtime a soft memory limit below the
// container's, so the garbage collector works harder near it instead of the
// kernel killing the whole service (a 1 GB container was killed mid-check
// before the identity proof stopped holding packet lists). GOMEMLIMIT, when
// set, wins, as the runtime reads it itself. No readable limit, or none set
// ("max"), changes nothing. It returns a line for the start-up log, or "".
func setMemoryLimit() string {
	if os.Getenv("GOMEMLIMIT") != "" {
		return ""
	}
	for _, f := range containerMemoryFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		limit, ok := parseMemoryLimit(string(b))
		if !ok {
			return ""
		}
		soft := int64(float64(limit) * memoryShare)
		debug.SetMemoryLimit(soft)
		return fmt.Sprintf("memory: container limit %d MiB, Go heap aims under %d MiB", limit>>20, soft>>20)
	}
	return ""
}

// parseMemoryLimit reads a cgroup memory limit file. "max" (v2) and the
// near-2^63 value v1 writes for "no limit" are no limit.
func parseMemoryLimit(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n >= 1<<60 {
		return 0, false
	}
	return n, true
}
