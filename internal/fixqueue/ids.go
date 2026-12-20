package fixqueue

import "time"

// Ids that survive a rescan. A media server may give a film new item and
// source ids after a full rescan or an upgrade (whether the supported servers
// do is not measured; this is built for it). Undo finds a copy by its path and
// never needs them, but the fix list's after-scan views and the playback
// sightings key on them. The server re-reads them by path from the newest
// library scan when it builds those views and records a change here once, so
// every later reader agrees (the duplicate check at enqueue reads the stored
// ids, so it sees a change only once a view has recorded it); the ids a rescan replaced stay in PastIDs, so
// answers and playback recorded under them still count.

// MaxPastIDs caps how many replaced id sets one fix keeps; the oldest goes.
const MaxPastIDs = 8

// FileIDs are the ids the media server lists a fixed film under: the
// original's item and source, and the published copy's source.
type FileIDs struct {
	ItemID       string `json:"item_id,omitempty"`
	SourceID     string `json:"source_id,omitempty"`
	CopySourceID string `json:"copy_source_id,omitempty"`
}

// PastIDs is a set of ids a rescan replaced, and when the change was seen:
// the last moment they were the film's.
type PastIDs struct {
	FileIDs
	Until time.Time `json:"until"`
}

// IDs are the ids the record holds now.
func (r Record) IDs() FileIDs {
	return FileIDs{ItemID: r.ItemID, SourceID: r.SourceID, CopySourceID: r.CopySourceID}
}

// Renumbered says whether going from was to now replaces an id was held (not
// merely learns the copy's first one).
func Renumbered(was, now FileIDs) bool {
	changed := func(a, b string) bool { return a != "" && a != b }
	return changed(was.ItemID, now.ItemID) || changed(was.SourceID, now.SourceID) ||
		changed(was.CopySourceID, now.CopySourceID)
}

// NewIDs stores the ids a newer library scan lists a fix's files under. It
// changes the record only while it still holds was (a change that got there
// first wins, and the caller reads again); when an id it held is replaced,
// was is kept in PastIDs. It returns the record as stored and whether an id
// was replaced (false for a first copy id, an unchanged set or a stale was).
func (w *Worker) NewIDs(id string, was, now FileIDs) (Record, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	if err != nil {
		return rec, false, err
	}
	if !ok {
		return rec, false, ErrNotFound
	}
	if rec.IDs() != was || now == was || now.SourceID == "" {
		return rec, false, nil
	}
	renumbered := Renumbered(was, now)
	if renumbered {
		rec.PastIDs = append(rec.PastIDs, PastIDs{FileIDs: was, Until: w.clock.Now()})
		if n := len(rec.PastIDs) - MaxPastIDs; n > 0 {
			rec.PastIDs = append([]PastIDs(nil), rec.PastIDs[n:]...)
		}
	}
	rec.ItemID, rec.SourceID, rec.CopySourceID = now.ItemID, now.SourceID, now.CopySourceID
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return rec, false, err
	}
	if renumbered {
		w.cfg.Logf("fixes: fix %s: %s", rec.ID, IDsChangeText(was, now))
	}
	return rec, renumbered, nil
}

// IDsChangeText says in plain words what a rescan changed.
func IDsChangeText(was, now FileIDs) string {
	return "ids changed after a rescan: " + idsText(was) + " → " + idsText(now)
}

func idsText(f FileIDs) string {
	s := "item " + orNone(f.ItemID) + ", source " + orNone(f.SourceID)
	if f.CopySourceID != "" {
		s += ", copy source " + f.CopySourceID
	}
	return s
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
