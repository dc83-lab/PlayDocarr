//go:build linux

package swap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

func gone(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("%s should not exist (err %v)", p, err)
	}
}

// states are the journal's state transitions. A save that only appended
// rebind audit notes (same state and note, more notes) is no transition.
func states(j *memJournal) []State {
	var out []State
	for i, r := range j.recs {
		if i > 0 {
			p := j.recs[i-1]
			if r.State == p.State && r.Note == p.Note && len(r.Rebinds) > len(p.Rebinds) {
				continue
			}
		}
		out = append(out, r.State)
	}
	return out
}

func wantStates(t *testing.T, j *memJournal, want ...State) {
	t.Helper()
	if got := states(j); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("journal states %v, want %v", got, want)
	}
}

// noFlaggedRename stands in for a filesystem (a FUSE pool) that refuses the
// renameat2 flags but supports link(2).
func noFlaggedRename(src, dst string) error {
	return fmt.Errorf("%w: move-no-replace: simulated EINVAL", fsops.ErrUnsupported)
}

// linkLosesIdentity stands in for a union filesystem (mergerfs 2.33) whose
// link(2) succeeds but whose new name reports its own inode: dst gets the same
// device, size, mtime and bytes as src, under a different inode.
func linkLosesIdentity(src, dst string) error {
	return fakeLink(src, dst, nil, 0)
}

// fakeLink creates dst without replacing anything, fills it with src's bytes
// (passed through alter when set) and gives it src's mtime plus shift.
func fakeLink(src, dst string, alter func([]byte) []byte, shift time.Duration) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	if alter != nil {
		b = alter(b)
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s", fsops.ErrExists, dst)
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(dst, fi.ModTime(), fi.ModTime().Add(shift))
}

// importOver is a download manager's own act: write a file beside the name
// and rename it over the name.
func importOver(t *testing.T, name, content string) {
	t.Helper()
	b := filepath.Join(filepath.Dir(name), "incoming")
	put(t, b, content)
	if err := os.Rename(b, name); err != nil {
		t.Fatal(err)
	}
}

// replaced runs a replace to the end and returns its record.
func replaced(t *testing.T) (path string, done Record) {
	t.Helper()
	_, path, conv, orig := lib(t)
	done, err := (&Swapper{Journal: &memJournal{}}).Replace("j1", path, conv, orig, copyNow(conv))
	if err != nil {
		t.Fatal(err)
	}
	return path, done
}

// published runs a journaled keep-both to the end and returns its record.
func published(t *testing.T) (path, sib string, done Record) {
	t.Helper()
	dir, path, conv, _ := lib(t)
	sib = filepath.Join(dir, "Film (2020) - compatible.mkv")
	done, err := (&Swapper{Journal: &memJournal{}}).PublishSibling("j1", conv, sib, "")
	if err != nil {
		t.Fatal(err)
	}
	return path, sib, done
}

func TestPublishSiblingJournalsThePlacement(t *testing.T) {
	dir, path, conv, _ := lib(t)
	sib := filepath.Join(dir, "Film (2020) - compatible.mkv")
	newID, _ := fsops.Identify(conv)
	j := &memJournal{}
	r, err := (&Swapper{Journal: j}).PublishSibling("j1", conv, sib, "")
	if err != nil {
		t.Fatal(err)
	}
	if get(t, sib) != "A' converted" || get(t, path) != "A original" {
		t.Fatal("wrong files after keep-both")
	}
	gone(t, conv)
	wantStates(t, j, StatePlanned, StateDone)
	if r.Op != OpKeepBoth || j.recs[0].Op != OpKeepBoth || !r.NewFile.Same(newID) || r.NewFile.Inode == 0 {
		t.Fatalf("op or identity not journaled: %+v", r)
	}
}

func TestPublishSiblingFallsBackToLink(t *testing.T) {
	dir, _, conv, _ := lib(t)
	sib := filepath.Join(dir, "Film (2020) - compatible.mkv")
	j := &memJournal{}
	r, err := (&Swapper{Journal: j, MoveNoReplace: noFlaggedRename}).PublishSibling("j1", conv, sib, "")
	if err != nil {
		t.Fatal(err)
	}
	if get(t, sib) != "A' converted" || get(t, conv) != "A' converted" {
		t.Fatal("link route must publish and leave the temp name as a second name")
	}
	if r.State != StateDone || r.Note == "" {
		t.Fatalf("the leftover temp name must be reported: %+v", r)
	}
	// A link that keeps the inode needs no re-read and no extra journal write.
	wantStates(t, j, StatePlanned, StateDone)
}

// publishedByLostLink publishes a sibling through a link whose new name reports
// its own inode, and returns the journal it wrote.
func publishedByLostLink(t *testing.T) (path, conv, sib string, j *memJournal, r Record, err error) {
	t.Helper()
	dir, path, conv, _ := lib(t)
	sib = filepath.Join(dir, "Film (2020) - compatible.mkv")
	j = &memJournal{}
	r, err = (&Swapper{Journal: j, MoveNoReplace: noFlaggedRename, linkNoReplace: linkLosesIdentity}).PublishSibling("j1", conv, sib, "")
	return path, conv, sib, j, r, err
}

func TestPublishSiblingJournalsTheIdentityUnderThePublishedName(t *testing.T) {
	_, conv, sib, j, r, err := publishedByLostLink(t)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != StateDone || get(t, sib) != "A' converted" || get(t, conv) != "A' converted" {
		t.Fatalf("link route must publish and leave the temp name: %+v", r)
	}
	atSib, err := fsops.Identify(sib)
	if err != nil {
		t.Fatal(err)
	}
	if !r.NewFile.Same(atSib) {
		t.Fatalf("journaled identity %+v is not the one under the published name %+v", r.NewFile, atSib)
	}
	wantStates(t, j, StatePlanned, StatePlanned, StateDone)
	if !j.recs[1].NewFile.Same(atSib) {
		t.Fatalf("the re-read identity must be journaled before done: %+v", j.recs[1])
	}
}

// A crash after the re-read identity was journaled and before the done write.
func TestPublishSiblingResumesAfterTheIdentityReRead(t *testing.T) {
	_, conv, sib, j, _, err := publishedByLostLink(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.recs) < 3 || j.recs[1].State != StatePlanned {
		t.Fatalf("want a second planned record, journal states %v", states(j))
	}
	out, err := (&Swapper{Journal: &memJournal{}, MoveNoReplace: noFlaggedRename, linkNoReplace: linkLosesIdentity}).Resume(j.recs[1])
	if err != nil {
		t.Fatal(err)
	}
	if out.State != StateDone {
		t.Fatalf("resume did not finish: %+v", out)
	}
	if get(t, sib) != "A' converted" || get(t, conv) != "A' converted" {
		t.Fatal("resume must move nothing and leave both names")
	}
}

func TestUndoKeepBothRefusesAfterALinkThatLostIdentity(t *testing.T) {
	path, _, sib, _, done, err := publishedByLostLink(t)
	if err != nil {
		t.Fatal(err)
	}
	j := &memJournal{}
	_, err = (&Swapper{Journal: j, MoveNoReplace: noFlaggedRename, linkNoReplace: linkLosesIdentity}).UndoKeepBoth("u1", done, path)
	if errors.Is(err, ErrConflict) || !errors.Is(err, ErrNoReplaceUnavailable) {
		t.Fatalf("want ErrNoReplaceUnavailable, not a conflict; got %v", err)
	}
	if j.last().State != StateRefused {
		t.Fatalf("state %s, want %s", j.last().State, StateRefused)
	}
	if get(t, sib) != "A' converted" || get(t, path) != "A original" {
		t.Fatal("files changed")
	}
	gone(t, UndoneName(sib, "j1"))
}

// A link whose new name holds something other than the converted file — other
// bytes (of the same or another size) or another mtime — is a conflict, nothing
// is moved, and the name the link made is left exactly as it was written.
func TestPublishSiblingLinkWithOtherContentIsAConflict(t *testing.T) {
	cases := map[string]struct {
		bytes string // what the fake link writes under the new name; "" keeps the converted bytes
		shift time.Duration
	}{
		"other size":             {bytes: "B not ours"},
		"other bytes, same size": {bytes: "B' converted"},
		"other mtime":            {shift: time.Second},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, path, conv, _ := lib(t)
			sib := filepath.Join(dir, "Film (2020) - compatible.mkv")
			var alter func([]byte) []byte
			want := "A' converted"
			if c.bytes != "" {
				alter, want = func([]byte) []byte { return []byte(c.bytes) }, c.bytes
			}
			link := func(src, dst string) error { return fakeLink(src, dst, alter, c.shift) }
			fi, err := os.Stat(conv)
			if err != nil {
				t.Fatal(err)
			}
			j := &memJournal{}
			r, err := (&Swapper{Journal: j, MoveNoReplace: noFlaggedRename, linkNoReplace: link}).PublishSibling("j1", conv, sib, "")
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("want ErrConflict, got %v", err)
			}
			if r.State != StateConflict || j.last().State != StateConflict {
				t.Fatalf("state %s / %s, want %s", r.State, j.last().State, StateConflict)
			}
			if get(t, conv) != "A' converted" || get(t, path) != "A original" {
				t.Fatal("the temp name must still hold the converted file")
			}
			if get(t, sib) != want {
				t.Fatal("the name the link made must keep what was written there")
			}
			si, err := os.Stat(sib)
			if err != nil {
				t.Fatal(err)
			}
			if !si.ModTime().Equal(fi.ModTime().Add(c.shift)) {
				t.Fatalf("sibling mtime %v, want %v", si.ModTime(), fi.ModTime().Add(c.shift))
			}
		})
	}
}

func TestPublishSiblingNeverOverwrites(t *testing.T) {
	dir, _, conv, _ := lib(t)
	sib := filepath.Join(dir, "Film (2020) - compatible.mkv")
	put(t, sib, "already here")
	j := &memJournal{}
	_, err := (&Swapper{Journal: j}).PublishSibling("j1", conv, sib, "")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, sib) != "already here" || get(t, conv) != "A' converted" {
		t.Fatal("files changed")
	}
	wantStates(t, j, StatePlanned, StateConflict)
}

func TestPublishSiblingResumes(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("moved=%v", moved), func(t *testing.T) {
			dir, _, conv, _ := lib(t)
			sib := filepath.Join(dir, "Film (2020) - compatible.mkv")
			newID, _ := fsops.Identify(conv)
			if moved { // the crash came after the move, before the journal write
				if err := fsops.MoveNoReplace(conv, sib); err != nil {
					t.Fatal(err)
				}
			}
			r := Record{JobID: "j1", Op: OpKeepBoth, Path: sib, Converted: conv, NewFile: newID, State: StatePlanned}
			j := &memJournal{}
			out, err := (&Swapper{Journal: j}).Resume(r)
			if err != nil {
				t.Fatal(err)
			}
			if get(t, sib) != "A' converted" || out.State != StateDone {
				t.Fatalf("resume did not finish: %+v", out)
			}
			gone(t, conv)
		})
	}
}

func TestUndoReplaceEndToEnd(t *testing.T) {
	path, done := replaced(t)
	j := &memJournal{}
	r, err := (&Swapper{Journal: j}).UndoReplace("u1", done)
	if err != nil {
		t.Fatal(err)
	}
	if get(t, path) != "A original" || get(t, UndoneName(path, "j1")) != "A' converted" {
		t.Fatal("the original is not back or the converted file is not hidden")
	}
	gone(t, done.Retention)
	wantStates(t, j, StatePlanned, StateExchanged, StateDone)
	if r.Op != OpUndoReplace || r.Undoes != "j1" || r.JobID != "u1" || r.Quarantine != UndoneName(path, "j1") {
		t.Fatalf("record: %+v", r)
	}
}

func TestUndoReplaceAcceptsRecordsWithoutOp(t *testing.T) {
	path, done := replaced(t)
	done.Op = "" // written before the op field existed
	if _, err := (&Swapper{Journal: &memJournal{}}).UndoReplace("u1", done); err != nil {
		t.Fatal(err)
	}
	if get(t, path) != "A original" {
		t.Fatal("not undone")
	}
}

func TestUndoRefusesWhatItCannotUndo(t *testing.T) {
	path, done := replaced(t)
	s := &Swapper{Journal: &memJournal{}}
	unfinished := done
	unfinished.State = StateExchanged
	keep := done
	keep.Op = OpKeepBoth
	for name, err := range map[string]error{
		"unfinished replace":   func() error { _, e := s.UndoReplace("u1", unfinished); return e }(),
		"keep-both as replace": func() error { _, e := s.UndoReplace("u1", keep); return e }(),
		"replace as keep-both": func() error { _, e := s.UndoKeepBoth("u1", done, path); return e }(),
	} {
		if !errors.Is(err, ErrNotUndoable) {
			t.Errorf("%s: want ErrNotUndoable, got %v", name, err)
		}
	}
	if _, err := s.UndoReplace("j1", done); err == nil {
		t.Error("an undo reusing the replace's job id must be refused")
	}
	if len(s.Journal.(*memJournal).recs) != 0 {
		t.Fatal("a refused request must not be journaled")
	}
	if get(t, path) != "A' converted" || get(t, done.Retention) != "A original" {
		t.Fatal("files changed")
	}
}

// A/A'/B during an undo: after the undo checked the names and before it
// exchanges, a download manager imports B over the library name. B must stay
// under the name byte for byte, the held original must stay held, and the job
// must end in conflict.
func TestUndoReplaceConcurrentImportIsNotLost(t *testing.T) {
	path, done := replaced(t)
	j := &memJournal{}
	s := &Swapper{Journal: j}
	s.Hooks.BeforeExchange = func() { importOver(t, path, "B upgraded release") }
	_, err := s.UndoReplace("u1", done)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, path) != "B upgraded release" {
		t.Fatalf("B was lost: library name now holds %q", get(t, path))
	}
	if get(t, done.Retention) != "A original" {
		t.Fatal("the held original must stay held")
	}
	gone(t, UndoneName(path, "j1"))
	if j.last().State != StateConflict {
		t.Fatalf("state %s", j.last().State)
	}
}

func TestUndoReplaceRefusesAChangedLibraryFile(t *testing.T) {
	path, done := replaced(t)
	importOver(t, path, "B upgraded release")
	j := &memJournal{}
	_, err := (&Swapper{Journal: j}).UndoReplace("u1", done)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, path) != "B upgraded release" || get(t, done.Retention) != "A original" {
		t.Fatal("a file was moved")
	}
	wantStates(t, j, StatePlanned, StateConflict)
}

// Every crash point of an undo replace: what the disk shows and what the
// journal last said. Resume must finish the undo from each of them.
func TestUndoReplaceResumesFromEveryState(t *testing.T) {
	cases := []struct {
		name    string
		journal State
		disk    func(t *testing.T, r Record)
	}{
		{"planned, nothing moved", StatePlanned, func(*testing.T, Record) {}},
		{"planned, exchanged on disk", StatePlanned, exchangeBack},
		{"exchanged", StateExchanged, exchangeBack},
		{"exchanged, already hidden", StateExchanged, func(t *testing.T, r Record) {
			exchangeBack(t, r)
			if err := fsops.MoveNoReplace(r.Retention, r.Quarantine); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, done := replaced(t)
			r := Record{JobID: "u1", Op: OpUndoReplace, Undoes: "j1", Path: path, Retention: done.Retention,
				Quarantine: UndoneName(path, "j1"), Original: done.Original, NewFile: done.NewFile, State: c.journal}
			c.disk(t, r)
			s := &Swapper{Journal: &memJournal{}}
			out, err := s.Resume(r)
			if err != nil {
				t.Fatal(err)
			}
			if out.State != StateDone || get(t, path) != "A original" || get(t, r.Quarantine) != "A' converted" {
				t.Fatalf("resume did not finish: %+v", out)
			}
			gone(t, r.Retention)
			again, err := s.Resume(out) // a finished undo is left alone
			if err != nil || again.State != StateDone || get(t, path) != "A original" {
				t.Fatalf("second resume: %+v %v", again, err)
			}
		})
	}
}

func exchangeBack(t *testing.T, r Record) {
	t.Helper()
	if err := fsops.Exchange(r.Retention, r.Path); err != nil {
		t.Fatal(err)
	}
}

// On a filesystem that exchanges but refuses flagged renames, the replace
// parked the original by link, and the undo hides the converted file by link.
// Nothing is unlinked; leftover names are reported.
func TestUndoReplaceWithoutFlaggedRenameUsesLink(t *testing.T) {
	_, path, conv, orig := lib(t)
	s := &Swapper{Journal: &memJournal{}, MoveNoReplace: noFlaggedRename}
	done, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.UndoReplace("u1", done)
	if err != nil {
		t.Fatal(err)
	}
	hidden := UndoneName(path, "j1")
	if get(t, path) != "A original" || get(t, hidden) != "A' converted" || get(t, done.Retention) != "A' converted" {
		t.Fatal("wrong files after a link-route undo")
	}
	if r.State != StateDone || r.Note == "" {
		t.Fatalf("the leftover held name must be reported: %+v", r)
	}
	r.State = StateExchanged // the final journal write was lost
	if out, err := s.Resume(r); err != nil || out.State != StateDone {
		t.Fatalf("resume of a link-route undo: %+v %v", out, err)
	}
}

func TestUndoKeepBothEndToEnd(t *testing.T) {
	path, sib, done := published(t)
	j := &memJournal{}
	r, err := (&Swapper{Journal: j}).UndoKeepBoth("u1", done, path)
	if err != nil {
		t.Fatal(err)
	}
	gone(t, sib)
	if get(t, UndoneName(sib, "j1")) != "A' converted" || get(t, path) != "A original" {
		t.Fatal("the sibling is not hidden or the original changed")
	}
	wantStates(t, j, StatePlanned, StateDone)
	if r.Op != OpUndoKeepBoth || r.Undoes != "j1" {
		t.Fatalf("record: %+v", r)
	}
}

// A download manager renames B over the sibling's name after the undo
// checked it and before the move. The move then carries B; the identity check
// must notice and put B back under the name.
func TestUndoKeepBothConcurrentImportIsNotLost(t *testing.T) {
	_, sib, done := published(t)
	j := &memJournal{}
	s := &Swapper{Journal: j}
	s.Hooks.BeforeMove = func() { importOver(t, sib, "B new release") }
	_, err := s.UndoKeepBoth("u1", done, "")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, sib) != "B new release" {
		t.Fatalf("B was lost: sibling name now holds %q", get(t, sib))
	}
	gone(t, UndoneName(sib, "j1"))
	if j.last().State != StateConflict {
		t.Fatalf("state %s", j.last().State)
	}
	if j.last().Untouched {
		t.Fatal("a file was moved and moved back, yet the conflict says it touched nothing")
	}
}

// AfterMove fires once, after the sibling went to its hidden name and before
// the identity check: the window where a crash leaves the moved file hidden.
func TestUndoKeepBothAfterMoveHookMarksTheWindow(t *testing.T) {
	path, sib, done := published(t)
	hidden := UndoneName(sib, "j1")
	j := &memJournal{}
	s := &Swapper{Journal: j}
	calls := 0
	s.Hooks.AfterMove = func() {
		calls++
		if get(t, hidden) != "A' converted" {
			t.Errorf("at AfterMove the hidden name holds %q", get(t, hidden))
		}
		if _, err := os.Lstat(sib); !os.IsNotExist(err) {
			t.Errorf("at AfterMove the sibling name still exists (err %v)", err)
		}
	}
	if _, err := s.UndoKeepBoth("u1", done, path); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("AfterMove ran %d times, want 1", calls)
	}
	if get(t, path) != "A original" {
		t.Fatal("the original changed")
	}
	wantStates(t, j, StatePlanned, StateDone)
}

func TestUndoKeepBothRefusesWithoutNoReplace(t *testing.T) {
	path, sib, done := published(t)
	j := &memJournal{}
	_, err := (&Swapper{Journal: j, MoveNoReplace: noFlaggedRename}).UndoKeepBoth("u1", done, path)
	if !errors.Is(err, ErrNoReplaceUnavailable) {
		t.Fatalf("want ErrNoReplaceUnavailable, got %v", err)
	}
	if get(t, sib) != "A' converted" || get(t, path) != "A original" {
		t.Fatal("files changed")
	}
	gone(t, UndoneName(sib, "j1"))
	wantStates(t, j, StatePlanned, StateRefused)
}

func TestUndoKeepBothHiddenNameTakenDoesNotOverwrite(t *testing.T) {
	_, sib, done := published(t)
	hidden := UndoneName(sib, "j1")
	put(t, hidden, "someone else's file")
	j := &memJournal{}
	_, err := (&Swapper{Journal: j}).UndoKeepBoth("u1", done, "")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, sib) != "A' converted" || get(t, hidden) != "someone else's file" {
		t.Fatal("a file was overwritten or moved")
	}
	if !j.last().Untouched {
		t.Fatal("the conflict touched nothing but is not marked so")
	}
}

func TestUndoKeepBothResumes(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("moved=%v", moved), func(t *testing.T) {
			_, sib, done := published(t)
			r := Record{JobID: "u1", Op: OpUndoKeepBoth, Undoes: "j1", Path: sib,
				Quarantine: UndoneName(sib, "j1"), NewFile: done.NewFile, State: StatePlanned}
			if moved {
				if err := fsops.MoveNoReplace(sib, r.Quarantine); err != nil {
					t.Fatal(err)
				}
			}
			out, err := (&Swapper{Journal: &memJournal{}}).Resume(r)
			if err != nil {
				t.Fatal(err)
			}
			if out.State != StateDone || get(t, r.Quarantine) != "A' converted" {
				t.Fatalf("resume did not finish: %+v", out)
			}
			gone(t, sib)
		})
	}
}

// crashedAfterHide builds the disk a crash leaves between hide's move and its
// identity check: B was renamed over the sibling name just before the move,
// so the move carried B, not the journaled copy, to the hidden name.
func crashedAfterHide(t *testing.T) (path, sib string, r Record) {
	t.Helper()
	path, sib, done := published(t)
	r = Record{JobID: "u1", Op: OpUndoKeepBoth, Undoes: "j1", Path: sib,
		Quarantine: UndoneName(sib, "j1"), NewFile: done.NewFile, State: StatePlanned}
	importOver(t, sib, "B new release")
	if err := fsops.MoveNoReplace(sib, r.Quarantine); err != nil {
		t.Fatal(err)
	}
	return path, sib, r
}

// Resume after a crash in hide's window puts the importer's file back under
// the sibling name instead of leaving it hidden.
func TestUndoKeepBothResumeMovesAnImportedFileBack(t *testing.T) {
	path, sib, r := crashedAfterHide(t)
	j := &memJournal{}
	out, err := (&Swapper{Journal: j}).Resume(r)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if out.State != StateConflict || j.last().State != StateConflict {
		t.Fatalf("state %s / %s", out.State, j.last().State)
	}
	if get(t, sib) != "B new release" {
		t.Fatalf("B is not back: sibling name holds %q", get(t, sib))
	}
	gone(t, r.Quarantine)
	if get(t, path) != "A original" {
		t.Fatal("the original changed")
	}
	if !strings.HasPrefix(out.Note, "recovered from disk") || !strings.Contains(out.Note, "moved back") {
		t.Fatalf("note: %q", out.Note)
	}
	if out.Untouched {
		t.Fatal("a file was moved back, yet the conflict says it touched nothing")
	}
}

// If the sibling name is taken again before the move back, nothing is
// overwritten: B stays hidden and the newcomer keeps the name.
func TestUndoKeepBothResumeMoveBackNeverOverwrites(t *testing.T) {
	path, sib, r := crashedAfterHide(t)
	j := &memJournal{}
	s := &Swapper{Journal: j, MoveNoReplace: func(src, dst string) error {
		put(t, sib, "C newer still")
		return fsops.MoveNoReplace(src, dst)
	}}
	out, err := s.Resume(r)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if out.State != StateConflict || j.last().State != StateConflict {
		t.Fatalf("state %s / %s", out.State, j.last().State)
	}
	if get(t, r.Quarantine) != "B new release" || get(t, sib) != "C newer still" {
		t.Fatal("a file was overwritten or moved")
	}
	if get(t, path) != "A original" {
		t.Fatal("the original changed")
	}
	if !strings.Contains(out.Note, r.Quarantine) || !strings.Contains(out.Note, sib) {
		t.Fatalf("note does not name both paths: %q", out.Note)
	}
}

// A hidden journaled copy whose stat metadata changed (a remount can give it
// another device number) is not another program's file: resume moves nothing.
func TestUndoKeepBothResumeLeavesARemountedCopyHidden(t *testing.T) {
	path, sib, done := published(t)
	r := Record{JobID: "u1", Op: OpUndoKeepBoth, Undoes: "j1", Path: sib,
		Quarantine: UndoneName(sib, "j1"), NewFile: done.NewFile, State: StatePlanned}
	if err := fsops.MoveNoReplace(sib, r.Quarantine); err != nil {
		t.Fatal(err)
	}
	r.NewFile.Device++
	moves := 0
	s := &Swapper{Journal: &memJournal{}, MoveNoReplace: func(src, dst string) error {
		moves++
		return fsops.MoveNoReplace(src, dst)
	}}
	out, err := s.Resume(r)
	if !errors.Is(err, ErrConflict) || out.State != StateConflict {
		t.Fatalf("want a conflict, got %v / %s", err, out.State)
	}
	if moves != 0 {
		t.Fatalf("%d moves, want none", moves)
	}
	gone(t, sib)
	if get(t, r.Quarantine) != "A' converted" || get(t, path) != "A original" {
		t.Fatal("files changed")
	}
}

// The cases around the new one keep their behaviour.
func TestUndoKeepBothResumeExistingCases(t *testing.T) {
	t.Run("hidden copy", func(t *testing.T) {
		_, sib, done := published(t)
		r := Record{JobID: "u1", Op: OpUndoKeepBoth, Undoes: "j1", Path: sib,
			Quarantine: UndoneName(sib, "j1"), NewFile: done.NewFile, State: StatePlanned}
		if err := fsops.MoveNoReplace(sib, r.Quarantine); err != nil {
			t.Fatal(err)
		}
		out, err := (&Swapper{Journal: &memJournal{}}).Resume(r)
		if err != nil {
			t.Fatal(err)
		}
		if out.State != StateDone || out.Note != "recovered from disk" {
			t.Fatalf("record: %+v", out)
		}
	})
	t.Run("both missing", func(t *testing.T) {
		path, sib, done := published(t)
		r := Record{JobID: "u1", Op: OpUndoKeepBoth, Undoes: "j1", Path: sib,
			Quarantine: UndoneName(sib, "j1"), NewFile: done.NewFile, State: StatePlanned}
		parked := filepath.Join(filepath.Dir(sib), "parked")
		if err := os.Rename(sib, parked); err != nil {
			t.Fatal(err)
		}
		moves := 0
		s := &Swapper{Journal: &memJournal{}, MoveNoReplace: func(src, dst string) error {
			moves++
			return fsops.MoveNoReplace(src, dst)
		}}
		out, err := s.Resume(r)
		if !errors.Is(err, ErrConflict) || out.State != StateConflict {
			t.Fatalf("want a conflict, got %v / %s", err, out.State)
		}
		if moves != 0 {
			t.Fatalf("%d moves, want none", moves)
		}
		gone(t, sib)
		gone(t, r.Quarantine)
		if get(t, parked) != "A' converted" || get(t, path) != "A original" {
			t.Fatal("files changed")
		}
	})
}

func TestResumeRejectsAnUnknownOp(t *testing.T) {
	_, err := (&Swapper{Journal: &memJournal{}}).Resume(Record{JobID: "x", Op: "teleport", State: StatePlanned})
	if err == nil {
		t.Fatal("an unknown op must not be guessed at")
	}
}

// The undo's A/A'/B with a crash between the exchange and its check: B was
// imported over the library name, the exchange put the original back under
// the name and B behind the held name. Resume must reverse the exchange.
func TestUndoReplaceResumeReversesAnUncheckedExchangeOfAnImportedFile(t *testing.T) {
	path, done := replaced(t)
	importOver(t, path, "B upgraded release")
	r := Record{JobID: "u1", Op: OpUndoReplace, Undoes: "j1", Path: path, Retention: done.Retention,
		Quarantine: UndoneName(path, "j1"), Original: done.Original, NewFile: done.NewFile, State: StatePlanned}
	exchangeBack(t, r) // the step before the crash
	j := &memJournal{}
	_, err := (&Swapper{Journal: j}).Resume(r)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, path) != "B upgraded release" || get(t, done.Retention) != "A original" {
		t.Fatal("B must be back under the name and the original held")
	}
	gone(t, r.Quarantine)
	if j.last().State != StateConflict {
		t.Fatalf("state %s", j.last().State)
	}
}
