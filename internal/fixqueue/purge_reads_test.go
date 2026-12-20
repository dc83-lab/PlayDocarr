package fixqueue

import (
	"testing"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// A held original's purge reads its copy at the library name whole (the
// SHA-256 re-proof), so it runs outside the worker's lock with the playback
// watcher, as an undone copy's renumbered last name does. The other kinds are
// never read whole.
func TestReadsWhole(t *testing.T) {
	for k, want := range map[swap.PurgeKind]bool{
		swap.PurgeUndoneCopy:         true,
		swap.PurgeUndoneCopyLinkOnly: true,
		swap.PurgeHeldOriginal:       true,
		swap.PurgeSecondName:         false,
		swap.PurgeReleasedOriginal:   false,
		swap.PurgeUndoneReplace:      false,
	} {
		if got := readsWhole(k); got != want {
			t.Errorf("%s: readsWhole %v, want %v", k, got, want)
		}
	}
}
