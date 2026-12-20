package fixqueue

// A replaced copy's own sighting
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 6): which
// copies hold an original back (HeldCopies), and the media server's one
// recorded direct play of such a copy (RecordCopySeen). A sighting is evidence
// that the copy was seen playing directly, never that it played right: it
// confirms nothing, answers nothing and changes nothing else on the fix.

import (
	"fmt"
	"math"
	"time"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// CopySighting is the media server's direct play of a fix's own copy, seen
// after the copy took the film's name (Record.SeenDirect).
type CopySighting struct {
	DeviceID string `json:"device_id"`
	PlayerID string `json:"player_id"`
	// Client is the app's client name as devices bind it; Player the app as
	// the media server names it.
	Client string `json:"client,omitempty"`
	Player string `json:"player,omitempty"`
	// SessionFrom is the watcher pass, after the exchange, on which the app
	// was last seen not playing the film before this playback. That pass was
	// at most 90 s before the playback's first sighting, whose position was
	// no further into the file than the time since the pass plus 15 s. A playback of the original that the
	// service never saw before the exchange, or saw further in and that was
	// taken back to its start after it, can still pass (known limits,
	// docs/decisions/2026-12-18-held-original-purge-evidence.md, amendments). At is its last
	// direct check-in.
	SessionFrom time.Time `json:"session_from"`
	At          time.Time `json:"at"`
	// ListedAt is when the media server's listing that described the copy was
	// made.
	ListedAt time.Time `json:"listed_at"`
}

// HeldCopy is a copy that took its original's place while the original is
// held under its hidden name.
type HeldCopy struct {
	Fix Record
	// ExchangedAt is when the journal first said the copy has the film's name;
	// on a pool's member disk, when the pool was seen to serve it, as a play
	// before that may have been of the old file (swap.ServedSince). Never zero.
	ExchangedAt time.Time
	// CopySize and OriginalSize are the two files' journaled sizes; 0 = not
	// journaled.
	CopySize     int64
	OriginalSize int64
	held         string // where the original is kept
}

// HeldCopies lists, in queue order, every done and not undone fix whose copy
// replaced its original while that original is held, with the exchange the
// purge plan reads for it (a replace after seeding included). A copy whose
// exchange time was never journaled is not listed, as no sighting could count
// for it; nor is one whose original a person asked to delete, which waits for
// no evidence. Copies already seen, and ones found superseded unseen, are
// listed: the record says so. It does not wait for the worker's lock;
// RecordCopySeen judges the fix again under it.
func (w *Worker) HeldCopies() ([]HeldCopy, error) {
	if w.cfg.Journal == nil {
		return nil, nil
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return nil, storeErr(err)
	}
	var journal []swap.Record
	var out []HeldCopy
	for _, rec := range recs {
		if replacedCopy(rec) != "" {
			continue
		}
		if journal == nil { // read once, and only when a copy needs it
			if journal, err = w.cfg.Journal.Jobs(math.MaxInt32, ""); err != nil {
				return nil, storeErr(err)
			}
		}
		if h, why := heldCopy(rec, journal); why == "" {
			out = append(out, h)
		}
	}
	return out, nil
}

// RecordCopySeen keeps sg on fix id as its copy's own direct play, once, and
// reports whether it did. It does so only while HeldCopies still lists the fix,
// the copy has no sighting yet and was not found superseded unseen, and both
// the pass the playback was seen to begin after (SessionFrom) and the listing
// that described the copy are after the exchange, which is read from the journal again here. Otherwise
// nothing changes and the reason is logged. The error is a database failure.
func (w *Worker) RecordCopySeen(id string, sg CopySighting) (bool, error) {
	if w.cfg.Journal == nil {
		return false, errNoJournal
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	if err != nil {
		return false, storeErr(err)
	}
	why := "there is no such fix"
	if ok {
		journal, err := w.cfg.Journal.Jobs(math.MaxInt32, "")
		if err != nil {
			return false, storeErr(err)
		}
		why = sightingRefused(rec, journal, sg)
	}
	if why != "" {
		w.cfg.Logf("fixes: a direct play of the copy of fix %s was not recorded: %s", id, why)
		return false, nil
	}
	rec.SeenDirect = &sg
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return false, storeErr(err)
	}
	w.cfg.Logf("fixes: the copy of fix %s was seen playing directly on device %s", id, sg.DeviceID)
	return true, nil
}

// sightingRefused is why sg does not count as the own direct play of rec's
// copy, or "".
func sightingRefused(rec Record, journal []swap.Record, sg CopySighting) string {
	h, why := heldCopy(rec, journal)
	switch {
	case why != "":
		return why
	case rec.SeenDirect != nil:
		return "one is on record already"
	case !rec.SupersededUnseenAt.IsZero():
		return "the copy was superseded before it was seen playing"
	case !sg.SessionFrom.After(h.ExchangedAt):
		return "the session may have started before the copy took the film's name"
	case !sg.ListedAt.After(h.ExchangedAt):
		return "the listing is from before the copy took the film's name"
	case sg.At.Before(sg.SessionFrom):
		return "its last check-in is before its start"
	}
	return ""
}

// replacedCopy is why rec, by itself, is no done replace whose original is
// kept for evidence, or "".
func replacedCopy(rec Record) string {
	switch {
	case rec.State != StateDone:
		return fmt.Sprintf("the fix is %s", rec.State)
	case rec.Result == nil || !rec.Result.Replaced:
		return "the copy did not replace its original"
	case rec.DeleteOriginal != nil && rec.DeleteOriginal.Stopped == "":
		return "a person asked to delete the original"
	}
	return ""
}

// ReplacedCopy is the copy of fix rec that has its original's name, with its
// exchange, whether or not the original is still held: what a test of the
// copy waits for does not depend on the original. False when it is not one.
func (w *Worker) ReplacedCopy(rec Record) (HeldCopy, bool, error) {
	if w.cfg.Journal == nil || replacedCopy(rec) != "" {
		return HeldCopy{}, false, nil
	}
	journal, err := w.cfg.Journal.Jobs(math.MaxInt32, "")
	if err != nil {
		return HeldCopy{}, false, storeErr(err)
	}
	h, why := exchangedCopy(rec, journal)
	return h, why == "", nil
}

// heldCopy is rec as HeldCopies lists it, or why it does not: its replaced
// copy while the original is held. A held name that cannot be read now is not
// taken for gone.
func heldCopy(rec Record, journal []swap.Record) (HeldCopy, string) {
	h, why := exchangedCopy(rec, journal)
	if why != "" {
		return h, why
	}
	if held, err := lexists(h.held); err == nil && !held {
		return HeldCopy{}, "its original is not held any more"
	}
	return h, ""
}

// exchangedCopy is rec's copy under the film's name, as the journal has it, or
// why there is none. An undo of the replace in any state ends it, as the purge
// plan then never deletes the original.
func exchangedCopy(rec Record, journal []swap.Record) (HeldCopy, string) {
	if why := replacedCopy(rec); why != "" {
		return HeldCopy{}, why
	}
	var pub swap.Record
	for _, r := range journal {
		// The fix's own replace, or the one that followed its side-by-side publish.
		if swap.PublicationJob(r.JobID) == rec.JobID() && opName(r) == swap.OpReplace && r.State == swap.StateDone {
			pub = r
			break
		}
	}
	if pub.JobID == "" {
		return HeldCopy{}, "the journal holds no finished replace of this fix"
	}
	for _, r := range journal {
		if r.Op == swap.OpUndoReplace && r.Undoes == pub.JobID {
			return HeldCopy{}, "the journal holds an undo of the replace"
		}
	}
	if pub.ExchangedAt.IsZero() {
		return HeldCopy{}, "the journal has no time at which the copy took the film's name"
	}
	since := swap.ServedSince(pub)
	if since.IsZero() {
		return HeldCopy{}, "the pool was not seen to serve the copy under the film's name yet"
	}
	return HeldCopy{Fix: rec, ExchangedAt: since, CopySize: pub.NewFile.Size, OriginalSize: pub.Original.Size, held: pub.Retention}, ""
}
