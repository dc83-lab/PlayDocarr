//go:build !linux && !darwin

package fix

import "syscall"

// changeTime: no change time is read on this platform, so a conversion is
// never kept across attempts here.
func changeTime(*syscall.Stat_t) (int64, bool) { return 0, false }
