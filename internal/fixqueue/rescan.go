package fixqueue

// The rescan by Radarr or Sonarr after a placement changed what a library
// path holds or shows: a fix finished done, a copy later took its original's
// place (after seeding, or a person's delete-original), or a copy was undone —
// at once or by the journal replay at a start. The worker hands the file to
// Config.Rescan off its own path (a goroutine, after its lock is released)
// and records the answer on the fix. A failure or timeout is a code on the
// fix; the fix stays as it is. A mismatch is a warning on the fix and is told
// (Config.OnRescan) — never an automatic action.

import (
	"context"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
)

// The events after which an *arr is asked to rescan (RescanAsk.Event).
const (
	RescanAfterFix     = "fix"     // a fix finished done
	RescanAfterReplace = "replace" // a copy took its original's place later
	RescanAfterUndo    = "undo"    // a copy was undone
)

// RescanTimeout bounds one rescan from the ask to the answer: the command's
// own wait (two minutes) and the reads around it.
const RescanTimeout = 5 * time.Minute

// RescanAsk is one rescan the worker asks for.
type RescanAsk struct {
	FixID string
	Title string
	Event string // RescanAfterFix, RescanAfterReplace or RescanAfterUndo
	// Path is the library file the *arr should manage after the event: the
	// original's place in every case (side by side the original is still
	// there; after a replace or an undo the same path holds the file).
	Path string
	// Copy is the service's copy beside the original while it is in view
	// (a side-by-side fix); "" after a replace or an undo.
	Copy string
	// FormerCopy is, for the undo of a side-by-side copy, the path the copy
	// had: an *arr that took the copy as its file knows the item by that
	// path, so the item is looked up by it when Path is not known. "" else.
	FormerCopy string
	// File is what the file at Path is when the event put another one there
	// (a replace, a later replace, the undo of either): the copy as it was
	// verified, or after an undo the original. The *arr's size and media info
	// must describe it. nil for a side-by-side copy and its undo: the managed
	// file is the one the *arr knew.
	File *fix.MediaFacts
	// AskedAt is when the worker made the ask (its clock, before the rescan
	// starts); the stored answer carries it so a late answer to an older ask
	// never hides a newer one.
	AskedAt time.Time
}

// ArrRescan is what the *arr said after the latest rescan of a fix's file.
type ArrRescan struct {
	Event string    `json:"event"` // fix, replace or undo
	At    time.Time `json:"at"`
	// AskedAt is when the rescan was asked (RescanAsk.AskedAt). Of two
	// answers the one asked later is kept, whichever came back last; a
	// record stored before this field existed has none and yields to any
	// new answer. A time, not a counter: stored answers outlive a restart.
	AskedAt    time.Time `json:"asked_at,omitzero"`
	Connection string    `json:"connection"` // the *arr instance's id
	Kind       string    `json:"kind"`       // radarr or sonarr
	Name       string    `json:"name,omitempty"`
	ItemID     int       `json:"item_id,omitempty"`
	// State is ok, mismatch or failed (arr.Rescan*).
	State string `json:"state"`
	// Code says why when failed (unreachable, key_refused, not_this_kind,
	// timeout, command_failed) or how when mismatched (took_copy, lost_file,
	// other_file; not_reread, stale_media_info: the right file, described as
	// the old one).
	Code string `json:"code,omitempty"`
	// Expected is the file the *arr should manage; Managed the one it
	// manages after the rescan ("" = none, or not read).
	Expected string `json:"expected,omitempty"`
	Managed  string `json:"managed,omitempty"`
	// StreamData, after a replace or its undo, is whether the *arr's size and
	// media info describe the file there now: ok, not_told or differs
	// (arr.StreamData*), Differences naming what differs. "" when it was not
	// compared: a side-by-side copy, or the file is not managed.
	StreamData  string          `json:"stream_data,omitempty"`
	Differences []ArrDifference `json:"differences,omitempty"`
	// Note says it for a person.
	Note string `json:"note,omitempty"`
}

// ArrDifference is one thing the *arr says about the file otherwise than the
// file is (arr.Difference).
type ArrDifference struct {
	What string `json:"what"` // size, video_codec, dynamic_range, audio_codec or audio_channels
	Arr  string `json:"arr"`  // in the *arr's own words
	File string `json:"file"` // as this service read the file
}

// Warning: the *arr manages another file than the expected one, or none, or
// still describes the file that was there before.
func (a ArrRescan) Warning() bool { return a.State == "mismatch" }

// placedFile is the file that a replace, or the undo of one (event), put under
// the original's name; nil when the fix never replaced it. A fix stored before
// its streams were kept answers with the size alone.
func placedFile(rec Record, event string) *fix.MediaFacts {
	if rec.Result == nil || !rec.Result.Replaced {
		return nil
	}
	m, size := fix.MediaFacts{}, rec.CopyBytes
	if rec.Result.Media != nil {
		m = rec.Result.Media.Copy
	}
	if event == RescanAfterUndo {
		size = rec.AnalysedSize
		if rec.Result.Media != nil {
			m = rec.Result.Media.Original
		}
	}
	if m.Size == 0 {
		m.Size = size
	}
	return &m
}

// afterPlacement asks for the rescan of rec's file after event, off the
// caller's path: it returns at once. Without Config.Rescan nothing is asked.
func (w *Worker) afterPlacement(rec Record, event string) {
	if w.cfg.Rescan == nil {
		return
	}
	ask := RescanAsk{FixID: rec.ID, Title: rec.Title, Event: event, Path: rec.LocalPath,
		File: placedFile(rec, event), AskedAt: w.clock.Now()}
	if event == RescanAfterFix && rec.Result != nil && !rec.Result.Replaced {
		ask.Copy = rec.Result.Sibling
	}
	if event == RescanAfterUndo && rec.Result != nil && rec.Result.Sibling != rec.LocalPath {
		ask.FormerCopy = rec.Result.Sibling
	}
	w.bg.Add(1)
	go func() {
		defer w.bg.Done()
		if ask.Path == "" && w.cfg.Locate != nil {
			if p, err := w.cfg.Locate(rec.ServerPath); err == nil {
				ask.Path = p
			}
		}
		if ask.Path == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), RescanTimeout)
		defer cancel()
		out := w.cfg.Rescan(ctx, ask)
		if out == nil {
			return // no *arr manages the file, or its rescan switch is off
		}
		w.recordRescan(ask, *out)
	}()
}

// recordRescan stores the answer on the fix and tells a mismatch. An answer
// to an ask older than the stored answer's (a fix's rescan that came back
// after the undo's), or about a copy that replaced its original and was undone
// since, is logged and dropped, and a mismatch in it is not told.
func (w *Worker) recordRescan(ask RescanAsk, out ArrRescan) {
	if out.Event == "" {
		out.Event = ask.Event
	}
	if out.At.IsZero() {
		out.At = w.clock.Now()
	}
	out.AskedAt = ask.AskedAt
	w.mu.Lock()
	rec, ok, err := w.cfg.Store.Fix(ask.FixID)
	if err != nil || !ok {
		w.mu.Unlock()
		if err != nil {
			w.cfg.Logf("rescan: reading fix %s: %v", ask.FixID, err)
		}
		return
	}
	if old := rec.ArrRescan; old != nil && out.AskedAt.Before(old.AskedAt) {
		w.mu.Unlock()
		w.cfg.Logf("rescan: fix %s: dropped the %s rescan's answer (%s): the later %s rescan's answer is stored",
			rec.ID, out.Event, out.State, old.Event)
		return
	}
	if ask.File != nil && ask.Event != RescanAfterUndo && rec.State == StateUndone {
		// The copy it compared the *arr's data with was undone meanwhile: the
		// *arr may rightly describe the original. The undo's own rescan answers.
		w.mu.Unlock()
		w.cfg.Logf("rescan: fix %s: dropped the %s rescan's answer (%s): the copy was undone meanwhile", rec.ID, out.Event, out.State)
		return
	}
	rec.ArrRescan = &out
	err = w.cfg.Store.SaveFix(rec)
	w.mu.Unlock()
	if err != nil {
		w.cfg.Logf("rescan: saving fix %s: %v", rec.ID, err)
		return
	}
	switch {
	case out.Warning():
		w.cfg.Logf("rescan: fix %s: %s", rec.ID, out.Note)
	case out.State != "ok":
		w.cfg.Logf("rescan: fix %s: %s could not rescan: %s", rec.ID, out.Kind, out.Code)
	}
	if out.Warning() && w.cfg.OnRescan != nil {
		w.cfg.OnRescan(rec)
	}
}

// WaitRescans waits for the rescans asked so far to end (tests, and a
// shutdown that wants their answers stored).
func (w *Worker) WaitRescans() { w.bg.Wait() }
