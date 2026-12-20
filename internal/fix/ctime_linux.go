//go:build linux

package fix

import "syscall"

// changeTime is the inode change time of st in nanoseconds.
func changeTime(st *syscall.Stat_t) (int64, bool) {
	return int64(st.Ctim.Sec)*1e9 + int64(st.Ctim.Nsec), true //nolint:unconvert // field types differ per arch
}
