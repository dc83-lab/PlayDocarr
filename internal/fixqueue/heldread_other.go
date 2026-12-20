//go:build !linux

package fixqueue

import (
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// heldOnDisk cannot read a file's identity off Linux: every held original
// stays, and nothing is recorded.
func heldOnDisk(swap.Record) purge.HeldRead {
	return purge.HeldRead{Why: "this platform cannot read the film's library name"}
}
