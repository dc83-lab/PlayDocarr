//go:build darwin

package fix

import "syscall"

// changeTime is the inode change time of st in nanoseconds.
func changeTime(st *syscall.Stat_t) (int64, bool) {
	return int64(st.Ctimespec.Sec)*1e9 + int64(st.Ctimespec.Nsec), true //nolint:unconvert
}
