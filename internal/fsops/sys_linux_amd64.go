//go:build linux && amd64

package fsops

const (
	sysRenameat2 = 316
	sysStatx     = 332
	sysFstatat   = 262 // newfstatat
)
