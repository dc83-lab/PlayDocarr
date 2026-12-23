package fixqueue

import (
	"math"

	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// KeptTotal is how many files of one sort the service keeps on disk, and
// their bytes.
type KeptTotal struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

// KeptTotals is what the service's fixes keep on disk, by sort: the copies
// published in the library now, the undone copies still under hidden names
// (eligible for the retention purge or waiting for it, or held for a
// person), and the originals held under hidden names after a copy took their
// place (kept, or due because a person asked to delete them).
type KeptTotals struct {
	PublishedCopies KeptTotal `json:"published_copies"`
	HiddenUndone    KeptTotal `json:"hidden_undone"`
	HeldOriginals   KeptTotal `json:"held_originals"`
}

func (t *KeptTotal) add(bytes int64) {
	t.Count++
	if bytes > 0 {
		t.Bytes += bytes
	}
}

// KeptTotals sums what the fixes keep on disk now. Like PurgeDates it asks
// no root's probe and changes nothing; without a journal nothing was ever
// published through it, so only the records count.
func (w *Worker) KeptTotals() (KeptTotals, error) {
	if w.cfg.Journal == nil {
		recs, err := w.cfg.Store.Fixes()
		if err != nil {
			return KeptTotals{}, storeErr(err)
		}
		return keptTotals(recs, nil, nil), nil
	}
	s := w.purgeSetup(false)
	w.mu.Lock()
	defer w.mu.Unlock()
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return KeptTotals{}, storeErr(err)
	}
	journal, err := w.cfg.Journal.Jobs(math.MaxInt32, "")
	if err != nil {
		return KeptTotals{}, storeErr(err)
	}
	items, err := purge.Plan(purge.Input{Journal: journal, Fixes: purgeFixes(recs, s), Roots: s.roots,
		RetentionDays: s.days, Now: w.clock.Now(), Exists: lexists})
	if err != nil {
		return KeptTotals{}, err
	}
	return keptTotals(recs, journal, items), nil
}

// keptTotals is KeptTotals over the fix records, the placement journal and
// the purge plan made from both.
//
// A published copy is a done fix with a published copy (its Sibling) that the
// plan does not list as undone (an undo the journal finished before the record
// says so). Its bytes are the measured CopyBytes, or, on a record stored before
// they were kept, the size its publication journaled.
//
// A hidden undone copy is an undone copy's name the plan lists, counted once
// per publication (a second name of the same copy holds the same data) and
// left out once gone. A name the plan cannot derive (no finished publication
// in the journal) is not counted: nothing says a file is there.
//
// A held original is an original a replace or a person's "Delete original"
// holds under its hidden name, until it is gone.
func keptTotals(recs []Record, journal []swap.Record, items []purge.Candidate) KeptTotals {
	var t KeptTotals
	undone := map[string]bool{}
	hidden := map[string]bool{}
	for _, c := range items {
		switch c.Kind {
		case swap.PurgeUndoneCopy, swap.PurgeUndoneCopyLinkOnly, swap.PurgeSecondName:
			undone[c.FixID] = true
			key := c.FixID + "\x00" + c.Job
			if c.Kind == swap.PurgeSecondName || c.State == purge.Gone || c.Name == "" || hidden[key] {
				continue
			}
			hidden[key] = true
			t.HiddenUndone.add(c.Size)
		case swap.PurgeUndoneReplace:
			if c.State != purge.Gone && c.Name != "" {
				t.HiddenUndone.add(c.Size)
			}
		case swap.PurgeHeldOriginal, swap.PurgeReleasedOriginal:
			if c.State != purge.Gone && c.Name != "" {
				t.HeldOriginals.add(c.Size)
			}
		}
	}
	published := map[string]int64{}
	for _, r := range journal {
		if (r.Op == "" || r.Op == swap.OpKeepBoth || r.Op == swap.OpReplace) && r.State == swap.StateDone {
			published[r.JobID] = r.NewFile.Size
		}
	}
	for _, r := range recs {
		if r.State != StateDone || r.Result == nil || r.Result.Sibling == "" || undone[r.ID] {
			continue
		}
		n := r.CopyBytes
		if n <= 0 {
			n = published[r.JobID()]
		}
		t.PublishedCopies.add(n)
	}
	return t
}
