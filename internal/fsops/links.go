package fsops

import (
	"fmt"
	"os"
	"syscall"
)

// LinkCount is how many names the regular file at path has: the higher of what
// its own folder and, on a mergerfs pool, the disks under it report. The count
// through a pool can be stale, and the higher one is the safe one.
func LinkCount(path string) (int, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("fsops: the link count of %s cannot be read", path)
	}
	n := int(st.Nlink)
	if m, err := MemberLinks(path); err == nil && int(m) > n {
		n = int(m)
	}
	return n, nil
}
