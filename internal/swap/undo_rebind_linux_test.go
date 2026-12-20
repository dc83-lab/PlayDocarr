//go:build linux

package swap

// The keep-both undo and crash recovery after a reboot renumbered the copy
// (docs/decisions/2026-12-16-file-identity-across-reboots.md). A reboot
// cannot be staged in a test, so the journal is given the numbers the disk
// had before it: the record's device (and inode) differ from what the file
// reports now, everything else is the file's own.

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// renumber is a journaled identity from before a reboot that renumbered the
// device, and with inode set the inode too (a mergerfs pool's hybrid-hash).
func renumber(id fsops.Identity, inode bool) fsops.Identity {
	id.Device += 16
	if inode {
		id.Inode += 1000
	}
	return id
}

// audited gives s an audit sink and returns it.
func audited(s *Swapper) *auditLog {
	a := &auditLog{}
	s.Audit = a.write
	return a
}

// wantBalancedAudit: every note written before a step has its outcome note.
func wantBalancedAudit(t *testing.T, a *auditLog, minNotes int) {
	t.Helper()
	before, after := 0, 0
	for _, n := range a.notes {
		if n.Outcome == "" {
			before++
		} else {
			after++
		}
	}
	if before < minNotes || before != after {
		t.Fatalf("audit notes: %d before, %d outcomes, want at least %d each: %+v", before, after, minNotes, a.notes)
	}
}

// wantJournaledAudit: the job's last journal record carries every note the
// audit log got, each note written before a step was saved in an earlier
// record on its own (a note save), and every one has its outcome.
func wantJournaledAudit(t *testing.T, j *memJournal, a *auditLog) {
	t.Helper()
	last := j.last()
	if len(last.Rebinds) != len(a.notes) {
		t.Fatalf("the journal holds %d rebind notes, the log %d: %+v", len(last.Rebinds), len(a.notes), last.Rebinds)
	}
	before := 0
	for i, n := range last.Rebinds {
		if n.Outcome != a.notes[i].Outcome || n.Step != a.notes[i].Step || n.Path != a.notes[i].Path {
			t.Fatalf("journal note %d %+v differs from the logged %+v", i, n, a.notes[i])
		}
		if n.Outcome != "" {
			continue
		}
		before++
		saved := false
		for _, rec := range j.recs[:len(j.recs)-1] {
			if k := len(rec.Rebinds); k == i+1 && rec.Rebinds[i].Outcome == "" && rec.Rebinds[i].Path == n.Path {
				saved = true
				break
			}
		}
		if !saved {
			t.Fatalf("note %d was not journaled on its own before the step: %+v", i, n)
		}
	}
	if 2*before != len(last.Rebinds) {
		t.Fatalf("%d notes before a step, %d in all: every note wants its outcome: %+v", before, len(last.Rebinds), last.Rebinds)
	}
}

// pendingNote: the journal's last record ends with a rebind note for step
// that has no outcome yet, in state st: the note is durable before the act.
func pendingNote(t *testing.T, j *memJournal, st State, step string) {
	t.Helper()
	last := j.last()
	k := len(last.Rebinds)
	if last.State != st || k == 0 || last.Rebinds[k-1].Outcome != "" || last.Rebinds[k-1].Step != step {
		t.Fatalf("before the act the journal holds %s with notes %+v, want %s ending in a note for %q", last.State, last.Rebinds, st, step)
	}
}

// countUnlinks wraps the real UnlinkSecondName.
func countUnlinks(s *Swapper, n *int) {
	s.unlinkSecond = func(name, keep string) error {
		*n++
		return fsops.UnlinkSecondName(name, keep)
	}
}

func TestUndoKeepBothLinkOnlyAfterARenumbering(t *testing.T) {
	for name, inode := range map[string]bool{"device": false, "device and inode": true} {
		t.Run(name, func(t *testing.T) {
			path, conv, sib, done := publishedByLink(t, sibName)
			journaled := renumber(done.NewFile, inode)
			done.NewFile = journaled
			j := &memJournal{}
			s := linkOnly(j)
			a := audited(s)
			unlinks := 0
			s.unlinkSecond = func(name, keep string) error {
				unlinks++
				pendingNote(t, j, StateUnlinking, stepUndoUnlink)
				return fsops.UnlinkSecondName(name, keep)
			}
			r, err := s.UndoKeepBoth("u1", done, path)
			if err != nil {
				t.Fatal(err)
			}
			gone(t, sib)
			id, err := fsops.Identify(conv)
			if err != nil || id.Links != 1 || get(t, conv) != "A' converted" {
				t.Fatalf("the hidden name does not hold the copy alone: %+v %v", id, err)
			}
			if get(t, path) != "A original" {
				t.Fatal("the original changed")
			}
			wantStates(t, j, StatePlanned, StateUnlinking, StateDone)
			if unlinks != 1 {
				t.Fatalf("%d unlinks, want 1", unlinks)
			}
			for _, rec := range j.recs {
				if rec.NewFile != journaled {
					t.Fatalf("the journaled identity was overwritten: %+v", rec.NewFile)
				}
			}
			if !strings.Contains(r.Note, "number changed") {
				t.Fatalf("the note does not say the copy was renumbered: %q", r.Note)
			}
			wantBalancedAudit(t, a, 5)
			wantJournaledAudit(t, j, a)
			// The link-only check before the unlinking state ran in planned.
			planned := false
			for _, rec := range j.recs {
				if rec.State == StatePlanned && len(rec.Rebinds) > 0 && rec.Rebinds[len(rec.Rebinds)-1].Step == stepUndoLinkOnly {
					planned = true
				}
			}
			if !planned {
				t.Fatal("no planned record carried the link-only check's rebind notes")
			}
		})
	}
}

// Anything but the device and inode differing refuses at once.
func TestUndoKeepBothAfterARenumberingRefusesOtherContent(t *testing.T) {
	for field, alter := range map[string]func(*fsops.Identity){
		"size":        func(i *fsops.Identity) { i.Size++ },
		"mtime":       func(i *fsops.Identity) { i.MTimeNanos++ },
		"sample hash": func(i *fsops.Identity) { i.SampleHash += "0" },
	} {
		t.Run(field, func(t *testing.T) {
			for _, route := range []string{"link", "move"} {
				var path, sib string
				var done Record
				s := &Swapper{}
				if route == "link" {
					path, _, sib, done = publishedByLink(t, sibName)
					s.MoveNoReplace = noFlaggedRename
				} else {
					path, sib, done = published(t)
				}
				done.NewFile = renumber(done.NewFile, false)
				alter(&done.NewFile)
				j := &memJournal{}
				s.Journal = j
				audited(s)
				unlinks := 0
				countUnlinks(s, &unlinks)
				r, err := s.UndoKeepBoth("u1", done, path)
				if !errors.Is(err, ErrConflict) || r.State != StateConflict {
					t.Fatalf("%s: want a conflict, got %v / %s", route, err, r.State)
				}
				if !strings.Contains(r.Note, field) {
					t.Fatalf("%s: the note does not name the %s: %q", route, field, r.Note)
				}
				if get(t, sib) != "A' converted" || unlinks != 0 {
					t.Fatalf("%s: the sibling changed (unlinks %d)", route, unlinks)
				}
				gone(t, UndoneName(sib, "j1"))
			}
		})
	}
}

// A pair that is not two names of one file is refused, renumbered or not.
func TestUndoKeepBothLinkOnlyAfterARenumberingRefusesABrokenPair(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, s *Swapper, sib, conv string)
		why   string
	}{
		"hidden name gone": {
			setup: func(t *testing.T, _ *Swapper, _, conv string) {
				if err := os.Remove(conv); err != nil {
					t.Fatal(err)
				}
			},
			why: "cannot be read",
		},
		"different inode": {
			setup: func(t *testing.T, _ *Swapper, sib, conv string) {
				if err := os.Remove(conv); err != nil {
					t.Fatal(err)
				}
				if err := fakeLink(sib, conv, nil, 0); err != nil {
					t.Fatal(err)
				}
			},
			why: "not one file",
		},
		"stale link count of one": {
			setup: func(t *testing.T, s *Swapper, _, _ string) {
				s.rebindName = func(j fsops.Identity, p string) (fsops.Identity, bool, string) {
					live, ok, why := fsops.Rebind(j, p)
					live.Links = 1
					return live, ok, why
				}
			},
			why: "at least two",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path, conv, sib, done := publishedByLink(t, sibName)
			done.NewFile = renumber(done.NewFile, true)
			j := &memJournal{}
			s := linkOnly(j)
			a := audited(s)
			unlinks := 0
			countUnlinks(s, &unlinks)
			tc.setup(t, s, sib, conv)
			r, err := s.UndoKeepBoth("u1", done, path)
			if !errors.Is(err, ErrNoReplaceUnavailable) || r.State != StateRefused {
				t.Fatalf("want a refusal, got %v / %s", err, r.State)
			}
			if !strings.Contains(r.Note, tc.why) {
				t.Fatalf("note %q, want %q", r.Note, tc.why)
			}
			if unlinks != 0 || get(t, sib) != "A' converted" {
				t.Fatalf("the visible name changed (unlinks %d)", unlinks)
			}
			wantBalancedAudit(t, a, 1)
		})
	}
}

// Without an audit sink nothing is recognised: the strict rule of before.
func TestUndoKeepBothAfterARenumberingWithoutAuditStaysStrict(t *testing.T) {
	path, _, sib, done := publishedByLink(t, sibName)
	done.NewFile = renumber(done.NewFile, false)
	j := &memJournal{}
	r, err := linkOnly(j).UndoKeepBoth("u1", done, path)
	if !errors.Is(err, ErrConflict) || r.State != StateConflict {
		t.Fatalf("want a conflict, got %v / %s", err, r.State)
	}
	if get(t, sib) != "A' converted" {
		t.Fatal("the sibling changed")
	}
}

// On a root with RENAME_NOREPLACE the renumbered sibling is moved to its
// hidden name; nothing is unlinked.
func TestUndoKeepBothByMoveAfterARenumbering(t *testing.T) {
	path, sib, done := published(t)
	done.NewFile = renumber(done.NewFile, true)
	j := &memJournal{}
	s := &Swapper{Journal: j}
	a := audited(s)
	unlinks := 0
	countUnlinks(s, &unlinks)
	s.Hooks.BeforeMove = func() { pendingNote(t, j, StatePlanned, stepUndoMove) }
	if _, err := s.UndoKeepBoth("u1", done, path); err != nil {
		t.Fatal(err)
	}
	gone(t, sib)
	if get(t, UndoneName(sib, "j1")) != "A' converted" || get(t, path) != "A original" {
		t.Fatal("files are not where the undo puts them")
	}
	wantStates(t, j, StatePlanned, StateDone)
	if unlinks != 0 {
		t.Fatalf("%d unlinks, want none", unlinks)
	}
	wantBalancedAudit(t, a, 1)
	wantJournaledAudit(t, j, a)
}

// Crash recovery after a reboot recognises a published keep-both, and
// unlinks nothing.
func TestPublishSiblingResumeRecognisesARenumberedCopy(t *testing.T) {
	for _, route := range []string{"link", "move"} {
		t.Run(route, func(t *testing.T) {
			var conv, sib string
			var done Record
			s := &Swapper{}
			if route == "link" {
				_, conv, sib, done = publishedByLink(t, sibName)
				s.MoveNoReplace = noFlaggedRename
			} else {
				_, sib, done = published(t)
				conv = done.Converted
			}
			r := done
			r.State = StatePlanned // the final journal write was lost
			r.NewFile = renumber(done.NewFile, route == "link")
			j := &memJournal{}
			s.Journal = j
			a := audited(s)
			out, err := s.Resume(r)
			if err != nil || out.State != StateDone {
				t.Fatalf("not recognised: %v / %s (%s)", err, out.State, out.Note)
			}
			if !strings.HasPrefix(out.Note, "recovered from disk") || out.NewFile != r.NewFile {
				t.Fatalf("record: %+v", out)
			}
			if get(t, sib) != "A' converted" {
				t.Fatal("the sibling changed")
			}
			if route == "link" && get(t, conv) != "A' converted" {
				t.Fatal("the temp name changed")
			}
			wantBalancedAudit(t, a, 1)
			wantJournaledAudit(t, j, a)
		})
	}
}

// A temp name that still holds a separate copy means the publish never
// happened: an identical file under the sibling name is not recognised.
func TestPublishSiblingResumeRefusesASeparateCopyAtTheTempName(t *testing.T) {
	_, sib, done := published(t)
	if err := fakeLink(sib, done.Converted, nil, 0); err != nil {
		t.Fatal(err)
	}
	r := done
	r.State = StatePlanned
	r.NewFile = renumber(done.NewFile, false)
	s := &Swapper{Journal: &memJournal{}}
	a := audited(s)
	out, err := s.Resume(r)
	if !errors.Is(err, ErrConflict) || out.State != StateConflict {
		t.Fatalf("want a conflict, got %v / %s", err, out.State)
	}
	if get(t, sib) != "A' converted" || get(t, done.Converted) != "A' converted" {
		t.Fatal("a file changed")
	}
	wantBalancedAudit(t, a, 1)
}

// Recovery of an undo whose hidden copy was renumbered: recognised, nothing
// moved (with an audit sink; without one, TestUndoKeepBothResumeLeavesARemountedCopyHidden).
func TestUndoKeepBothResumeRecognisesARenumberedHiddenCopy(t *testing.T) {
	path, sib, done := published(t)
	r := Record{JobID: "u1", Op: OpUndoKeepBoth, Undoes: "j1", Path: sib,
		Quarantine: UndoneName(sib, "j1"), NewFile: done.NewFile, State: StatePlanned}
	if err := fsops.MoveNoReplace(sib, r.Quarantine); err != nil {
		t.Fatal(err)
	}
	r.NewFile = renumber(r.NewFile, true)
	moves := 0
	s := &Swapper{Journal: &memJournal{}, MoveNoReplace: func(src, dst string) error {
		moves++
		return fsops.MoveNoReplace(src, dst)
	}}
	a := audited(s)
	out, err := s.Resume(r)
	if err != nil || out.State != StateDone {
		t.Fatalf("not recognised: %v / %s (%s)", err, out.State, out.Note)
	}
	if moves != 0 {
		t.Fatalf("%d moves, want none", moves)
	}
	gone(t, sib)
	if get(t, r.Quarantine) != "A' converted" || get(t, path) != "A original" {
		t.Fatal("files changed")
	}
	wantBalancedAudit(t, a, 1)
}

// A link-only undo journaled unlinking, resumed after a reboot.
func TestUndoKeepBothLinkOnlyResumeAfterARenumbering(t *testing.T) {
	for _, unlinked := range []bool{true, false} {
		name := "visible name present"
		if unlinked {
			name = "visible name already unlinked"
		}
		t.Run(name, func(t *testing.T) {
			path, conv, sib, done := publishedByLink(t, sibName)
			r := Record{JobID: "u1", Op: OpUndoKeepBoth, Undoes: "j1", Path: sib, Quarantine: UndoneName(sib, "j1"),
				Converted: conv, Source: path, NewFile: renumber(done.NewFile, true), State: StateUnlinking}
			if unlinked {
				if err := fsops.UnlinkSecondName(sib, conv); err != nil {
					t.Fatal(err)
				}
			}
			j := &memJournal{}
			s := linkOnly(j)
			a := audited(s)
			unlinks := 0
			countUnlinks(s, &unlinks)
			out, err := s.Resume(r)
			if err != nil || out.State != StateDone {
				t.Fatalf("not finished: %v / %s (%s)", err, out.State, out.Note)
			}
			wantJournaledAudit(t, j, a)
			gone(t, sib)
			if get(t, conv) != "A' converted" {
				t.Fatal("the hidden copy changed")
			}
			want := 1 // the link pair passes the step's own gate
			if unlinked {
				want = 0 // only recognised
			}
			if unlinks != want {
				t.Fatalf("%d unlinks, want %d", unlinks, want)
			}
			wantBalancedAudit(t, a, 1)
		})
	}
}

// noteFailJournal is a memJournal that refuses every save adding a rebind note
// from the failFrom-th on (1 when zero): a store failure at the worst moment,
// after a rebind passed and before the step acts.
type noteFailJournal struct {
	memJournal
	failFrom, notes int
}

var errNoteStore = errors.New("database is locked")

func (j *noteFailJournal) Save(r Record) error {
	if n := len(j.recs); n > 0 && len(r.Rebinds) > len(j.recs[n-1].Rebinds) {
		if j.notes++; j.notes >= max(j.failFrom, 1) {
			return errNoteStore
		}
	}
	return j.memJournal.Save(r)
}

// A journal that cannot take a rebind's note is a store failure, returned as
// such: no conflict is journaled and nothing on disk moves.
func TestARebindNoteTheJournalRefusesIsAStoreError(t *testing.T) {
	t.Run("undo by move", func(t *testing.T) {
		path, sib, done := published(t)
		done.NewFile = renumber(done.NewFile, true)
		j := &noteFailJournal{}
		s := &Swapper{Journal: j}
		audited(s)
		moves := 0
		s.MoveNoReplace = func(src, dst string) error { moves++; return fsops.MoveNoReplace(src, dst) }
		r, err := s.UndoKeepBoth("u1", done, path)
		if !errors.Is(err, errNoteStore) || errors.Is(err, ErrConflict) || errors.Is(err, ErrNoReplaceUnavailable) {
			t.Fatalf("want the store error, got %v", err)
		}
		if moves != 0 || get(t, sib) != "A' converted" || get(t, path) != "A original" {
			t.Fatalf("files moved (%d moves)", moves)
		}
		gone(t, UndoneName(sib, "j1"))
		wantStates(t, &j.memJournal, StatePlanned)
		if r.State != StatePlanned || len(j.last().Rebinds) != 0 {
			t.Fatalf("record %s, notes %+v", r.State, j.last().Rebinds)
		}
	})
	t.Run("undo on a link-only root", func(t *testing.T) {
		path, conv, sib, done := publishedByLink(t, sibName)
		done.NewFile = renumber(done.NewFile, false)
		// The move's note passes; the link-only check's first note fails.
		j := &noteFailJournal{failFrom: 2}
		s := linkOnly(j)
		audited(s)
		unlinks := 0
		countUnlinks(s, &unlinks)
		_, err := s.UndoKeepBoth("u1", done, path)
		if !errors.Is(err, errNoteStore) || errors.Is(err, ErrConflict) || errors.Is(err, ErrNoReplaceUnavailable) {
			t.Fatalf("want the store error, got %v", err)
		}
		if unlinks != 0 || get(t, sib) != "A' converted" || get(t, conv) != "A' converted" {
			t.Fatalf("files changed (%d unlinks)", unlinks)
		}
		wantStates(t, &j.memJournal, StatePlanned)
	})
	t.Run("recovery of a publish", func(t *testing.T) {
		_, sib, done := published(t)
		r := done
		r.State = StatePlanned
		r.NewFile = renumber(done.NewFile, false)
		j := &noteFailJournal{}
		j.memJournal.recs = []Record{r}
		s := &Swapper{Journal: j}
		audited(s)
		out, err := s.Resume(r)
		if !errors.Is(err, errNoteStore) || errors.Is(err, ErrConflict) {
			t.Fatalf("want the store error, got %v", err)
		}
		if out.State != StatePlanned || len(j.recs) != 1 || get(t, sib) != "A' converted" {
			t.Fatalf("state %s, %d saves", out.State, len(j.recs))
		}
	})
}
