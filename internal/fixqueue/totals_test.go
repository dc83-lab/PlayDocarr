package fixqueue

import (
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// The kept totals count each sort once, with its bytes: a measured copy by
// its CopyBytes, an older record by its journaled size; an undone copy by its
// hidden name, not again by its second name, not once gone; held and released
// originals until gone. Nothing else counts.
func TestKeptTotalsSums(t *testing.T) {
	published := func(id string, copyBytes int64) Record {
		return Record{ID: id, State: StateDone, Attempts: 1, CopyBytes: copyBytes,
			Result: &fix.Result{Sibling: "/lib/Film " + id + " - copy.mkv"}}
	}
	recs := []Record{
		published("a", 4_000),
		published("b", 0), // stored before copy sizes were kept
		published("c", 0), // undone in the journal, not yet in the record
		{ID: "d", State: StateUndone, Attempts: 1, Result: &fix.Result{Sibling: "/lib/Film d - copy.mkv"}},
		{ID: "e", State: StateDone, Attempts: 1, Result: &fix.Result{}}, // no published copy
		{ID: "f", State: StateFailed, Attempts: 2, CopyBytes: 9_000, Result: &fix.Result{Sibling: "/lib/x.mkv"}},
		{ID: "g", State: StateQueued},
	}
	journal := []swap.Record{
		{JobID: "b-1", Op: swap.OpKeepBoth, State: swap.StateDone, NewFile: fsops.Identity{Size: 2_500}},
		{JobID: "a-1", Op: swap.OpKeepBoth, State: swap.StateDone, NewFile: fsops.Identity{Size: 1}},
		{JobID: "f-2", Op: swap.OpKeepBoth, State: swap.StateConflict, NewFile: fsops.Identity{Size: 7}},
	}
	items := []purge.Candidate{
		{Kind: swap.PurgeSecondName, FixID: "c", Job: "c-1", Name: "/lib/.c-partial", Size: 3_000, State: purge.Waiting},
		{Kind: swap.PurgeUndoneCopy, FixID: "c", Job: "c-1", Name: "/lib/.c-undone", Size: 3_000, State: purge.Waiting},
		{Kind: swap.PurgeUndoneCopyLinkOnly, FixID: "d", Job: "d-1", Name: "/lib/.d-partial", Size: 1_500, State: purge.Eligible},
		{Kind: swap.PurgeUndoneCopy, FixID: "h", Job: "h-1", Name: "/lib/.h-undone", Size: 800, State: purge.Gone},
		{Kind: swap.PurgeUndoneCopy, FixID: "i", Job: "i-1", State: purge.NeedsPerson}, // no name the plan could derive
		{Kind: swap.PurgeHeldOriginal, FixID: "j", Job: "j-1", Name: "/lib/.j-original", Size: 10_000, State: purge.Kept},
		{Kind: swap.PurgeReleasedOriginal, FixID: "k", Job: "k-1-replace", Name: "/lib/.k-original", Size: 6_000, State: purge.Eligible},
		{Kind: swap.PurgeHeldOriginal, FixID: "l", Job: "l-1", Name: "/lib/.l-original", Size: 5_000, State: purge.Gone},
		{Kind: swap.PurgeUndoneReplace, FixID: "m", Job: "m-2", Name: "/lib/.m-undone", Size: 700, State: purge.Kept},
		{Kind: "kept_copy", FixID: "n", Job: "n-1", Name: "/lib/.n-kept", Size: 600, State: purge.NeedsPerson},
	}
	got := keptTotals(recs, journal, items)
	want := KeptTotals{
		PublishedCopies: KeptTotal{Count: 2, Bytes: 4_000 + 2_500},
		HiddenUndone:    KeptTotal{Count: 3, Bytes: 3_000 + 1_500 + 700},
		HeldOriginals:   KeptTotal{Count: 2, Bytes: 10_000 + 6_000},
	}
	if got != want {
		t.Fatalf("totals %+v, want %+v", got, want)
	}
}

// Nothing kept is all zero, and a record with no measured or journaled size
// still counts as a copy.
func TestKeptTotalsEmptyAndUnknownSize(t *testing.T) {
	if got := keptTotals(nil, nil, nil); got != (KeptTotals{}) {
		t.Fatalf("nothing kept: %+v", got)
	}
	recs := []Record{{ID: "a", State: StateDone, Attempts: 1, Result: &fix.Result{Sibling: "/lib/a.mkv"}}}
	if got := keptTotals(recs, nil, nil); got.PublishedCopies != (KeptTotal{Count: 1}) {
		t.Fatalf("a copy of unknown size: %+v", got)
	}
}
