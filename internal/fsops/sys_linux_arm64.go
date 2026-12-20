//go:build linux && arm64

package fsops

const (
	sysRenameat2 = 276
	sysStatx     = 291
	sysFstatat   = 79 // newfstatat
)
