//go:build linux

package swap

// The link-only exception of the keep-both undo
// (docs/decisions/2026-11-22-undo-copy-on-link-only-roots.md), on a root
// simulated as the acceptance suite's link-only pools: renameat2 flags are
// refused (noFlaggedRename), link(2) works and keeps the inode.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// linkOnly returns a swapper for a root without a no-replace rename.
func linkOnly(j Journal) *Swapper { return &Swapper{Journal: j, MoveNoReplace: noFlaggedRename} }

// publishedByLink publishes a sibling on a link-only root: the sibling and the
// temp name are two names of the copy.
func publishedByLink(t *testing.T, sibName string) (path, conv, sib string, done Record) {
	t.Helper()
	dir, path, conv, _ := lib(t)
	sib = filepath.Join(dir, sibName)
	done, err := linkOnly(&memJournal{}).PublishSibling("j1", conv, sib, "")
	if err != nil {
		t.Fatal(err)
	}
	if !sameFile(t, sib, conv) {
		t.Fatal("the link route must leave the temp name as a second name of the sibling")
	}
	return path, conv, sib, done
}

const sibName = "Film (2020) - compatible.mkv"

func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	fa, errA := os.Lstat(a)
	fb, errB := os.Lstat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

// wantHiddenCopy: the temp name still holds the journaled copy, as its only
// name, where the retention purge finds it.
func wantHiddenCopy(t *testing.T, conv string, done Record) {
	t.Helper()
	id, err := fsops.Identify(conv)
	if err != nil {
		t.Fatalf("the hidden copy is gone: %v", err)
	}
	if !id.Same(done.NewFile) || id.Links != 1 || get(t, conv) != "A' converted" {
		t.Fatalf("the hidden name does not hold the copy alone: %+v", id)
	}
}

func TestUndoKeepBothLinkOnlyUnlinksTheVisibleName(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	j := &memJournal{}
	r, err := linkOnly(j).UndoKeepBoth("u1", done, path)
	if err != nil {
		t.Fatal(err)
	}
	gone(t, sib)
	gone(t, UndoneName(sib, "j1"))
	wantHiddenCopy(t, conv, done)
	if get(t, path) != "A original" {
		t.Fatal("the original changed")
	}
	wantStates(t, j, StatePlanned, StateUnlinking, StateDone)
	if r.Converted != conv || r.Source != path || r.Undoes != "j1" || r.Op != OpUndoKeepBoth {
		t.Fatalf("record: %+v", r)
	}
	if !strings.Contains(r.Note, conv) || !strings.Contains(r.Note, "retention purge") {
		t.Fatalf("the note must name the hidden name that keeps the data: %q", r.Note)
	}
	if j.recs[0].Converted != conv || j.recs[0].Source != path {
		t.Fatalf("the plan must journal both names and the original: %+v", j.recs[0])
	}
}

// On a mergerfs pool whose member disks hold the visible name more than once
// the branch guard refuses: a conflict, nothing removed, and no advice to
// remove the name by hand (through the pool that would take every copy).
func TestUndoKeepBothLinkOnlyBranchGuardIsAConflict(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	j := &memJournal{}
	s := linkOnly(j)
	s.unlinkSecond = func(name, keep string) error {
		return &fsops.BranchError{Name: name, Reason: "mergerfs reports it on 2 member disks"}
	}
	_, err := s.UndoKeepBoth("u1", done, path)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want a conflict, got %v", err)
	}
	wantStates(t, j, StatePlanned, StateUnlinking, StateConflict)
	if n := j.last().Note; !strings.Contains(n, "2 member disks") || strings.Contains(n, "by hand") {
		t.Fatalf("note: %q", n)
	}
	if !sameFile(t, sib, conv) {
		t.Fatal("a name was removed")
	}
	if !j.last().Untouched {
		t.Fatal("the branch guard removed nothing but the conflict is not marked so")
	}
}

// A refusal whose visible name still holds the copy says how a person may
// remove it: through the folder on an ordinary filesystem, never through a
// mergerfs pool, where it names the one member path mergerfs reports or says
// to check the member disks first.
func TestUndoKeepBothLinkOnlyRefusalAdviceOnAPool(t *testing.T) {
	for name, c := range map[string]struct {
		kind    fsops.UnionKind
		members func(string) ([]string, error)
		want    []string
		not     []string
	}{
		"plain filesystem": {fsops.UnionNone, nil, []string{"a person may remove "}, []string{"through the pool"}},
		"mergerfs, one member path": {fsops.UnionMergerfs,
			func(p string) ([]string, error) { return []string{"/srv/member-a/lib/" + filepath.Base(p)}, nil },
			[]string{"do not remove ", "through the pool", "on the member disk that holds it, /srv/member-a/lib/" + sibName},
			[]string{"a person may remove /"}},
		"mergerfs, members unreadable": {fsops.UnionMergerfs,
			func(string) ([]string, error) { return nil, syscall.ENODATA },
			[]string{"do not remove ", "could not be read", "only after checking each member disk"},
			[]string{"a person may remove /", "member disk that holds it"}},
	} {
		t.Run(name, func(t *testing.T) {
			path, conv, sib, done := publishedByLink(t, sibName)
			j := &memJournal{}
			s := linkOnly(j)
			s.unlinkSecond = func(name, keep string) error {
				return fmt.Errorf("%w: %s has 3 names, want exactly 2", fsops.ErrNotSecondName, name)
			}
			s.mountKind = func(string) (fsops.UnionKind, string, error) { return c.kind, "fstype", nil }
			asked := 0
			s.memberPaths = func(p string) ([]string, error) {
				asked++
				if p != sib {
					t.Errorf("asked the members of %s, want %s", p, sib)
				}
				return c.members(p)
			}
			_, err := s.UndoKeepBoth("u1", done, path)
			if !errors.Is(err, ErrNoReplaceUnavailable) || j.last().State != StateRefused {
				t.Fatalf("want a refusal, got %v", err)
			}
			n := j.last().Note
			for _, w := range c.want {
				if !strings.Contains(n, w) {
					t.Fatalf("note %q lacks %q", n, w)
				}
			}
			for _, w := range c.not {
				if strings.Contains(n, w) {
					t.Fatalf("note %q has %q", n, w)
				}
			}
			if (c.kind == fsops.UnionMergerfs) != (asked == 1) {
				t.Fatalf("members asked %d times on a %v filesystem", asked, c.kind)
			}
			if !sameFile(t, sib, conv) {
				t.Fatal("a name was removed")
			}
		})
	}
}

// refused checks a link-only undo that must change nothing.
func refused(t *testing.T, j *memJournal, err error, sib string, sibHoldsCopy bool) {
	t.Helper()
	if !errors.Is(err, ErrNoReplaceUnavailable) || errors.Is(err, ErrConflict) {
		t.Fatalf("want a refusal, got %v", err)
	}
	last := j.last()
	if last.State != StateRefused {
		t.Fatalf("state %s, want refused (journal %v)", last.State, states(j))
	}
	if !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("the refusal must say nothing changed: %v", err)
	}
	if sibHoldsCopy && !strings.Contains(err.Error(), "may remove "+sib+" by hand") {
		t.Fatalf("the refusal must name the file to remove by hand: %v", err)
	}
	if !sibHoldsCopy && strings.Contains(err.Error(), "by hand") {
		t.Fatalf("the refusal must not suggest removing a file that is not the copy: %v", err)
	}
	if _, serr := os.Lstat(sib); serr != nil {
		t.Fatalf("the visible name was removed: %v", serr)
	}
}

// One negative test per condition of the decision.
func TestUndoKeepBothLinkOnlyRefuses(t *testing.T) {
	cases := []struct {
		name string
		sib  string // the sibling name; empty for sibName
		// arrange changes the disk or the publish record before the undo, and
		// returns the source handed to the undo.
		arrange      func(t *testing.T, path, conv, sib string, done *Record) string
		sibHoldsCopy bool
	}{
		// Condition 3: the hidden name still exists.
		{name: "hidden name removed", sibHoldsCopy: true,
			arrange: func(t *testing.T, path, conv, sib string, done *Record) string {
				if err := os.Remove(conv); err != nil {
					t.Fatal(err)
				}
				return path
			}},
		// Condition 2: the hidden name is the same file as the visible one.
		{name: "hidden name replaced by another file", sibHoldsCopy: true,
			arrange: func(t *testing.T, path, conv, sib string, done *Record) string {
				if err := os.Remove(conv); err != nil {
					t.Fatal(err)
				}
				put(t, conv, "A' converted")
				return path
			}},
		// Condition 1: the publish journaled a second name of the copy.
		{name: "record names no second name", sibHoldsCopy: true,
			arrange: func(t *testing.T, path, conv, sib string, done *Record) string {
				done.Converted = ""
				return path
			}},
		{name: "second name not hidden beside the sibling", sibHoldsCopy: true,
			arrange: func(t *testing.T, path, conv, sib string, done *Record) string {
				visible := filepath.Join(filepath.Dir(conv), "Film (2020) - other.mkv")
				if err := os.Link(conv, visible); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(conv); err != nil {
					t.Fatal(err)
				}
				done.Converted = visible
				return path
			}},
		// Condition 4: never an original, a held original, or a file with a
		// name the journal does not own.
		{name: "original unknown", sibHoldsCopy: true,
			arrange: func(t *testing.T, path, conv, sib string, done *Record) string { return "" }},
		{name: "visible name is the original's name", sibHoldsCopy: true,
			arrange: func(t *testing.T, path, conv, sib string, done *Record) string { return sib }},
		{name: "visible name is a held original's name", sib: ".Film (2020).mkv.dpd-original-j0", sibHoldsCopy: true,
			arrange: func(t *testing.T, path, conv, sib string, done *Record) string { return path }},
		{name: "a third name of the copy", sibHoldsCopy: true,
			arrange: func(t *testing.T, path, conv, sib string, done *Record) string {
				if err := os.Link(sib, filepath.Join(filepath.Dir(sib), "elsewhere.mkv")); err != nil {
					t.Fatal(err)
				}
				return path
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name := c.sib
			if name == "" {
				name = sibName
			}
			path, conv, sib, done := publishedByLink(t, name)
			source := c.arrange(t, path, conv, sib, &done)
			j := &memJournal{}
			_, err := linkOnly(j).UndoKeepBoth("u1", done, source)
			refused(t, j, err, sib, c.sibHoldsCopy)
			wantStates(t, j, StatePlanned, StateRefused)
			if get(t, sib) != "A' converted" || get(t, path) != "A original" {
				t.Fatal("files changed")
			}
		})
	}
}

// Condition 2 at the last moment: between the journaled check and the unlink
// another file of the same size is renamed over the visible name. The check
// right before the unlink sees it, and nothing is unlinked.
func TestUndoKeepBothLinkOnlyRefusesAVisibleNameReplacedBeforeTheUnlink(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	j := &memJournal{}
	s := linkOnly(j)
	s.Hooks.BeforeUnlink = func() { importOver(t, sib, "B' converted") }
	_, err := s.UndoKeepBoth("u1", done, path)
	refused(t, j, err, sib, false)
	wantStates(t, j, StatePlanned, StateUnlinking, StateRefused)
	if get(t, sib) != "B' converted" {
		t.Fatalf("the imported file was touched: %q", get(t, sib))
	}
	wantHiddenCopy(t, conv, done)
}

// A visible name replaced before the undo starts is the ordinary conflict:
// the sibling name does not hold the published file, nothing is touched.
func TestUndoKeepBothLinkOnlyLeavesAReplacedSiblingAlone(t *testing.T) {
	path, _, sib, done := publishedByLink(t, sibName)
	importOver(t, sib, "B' converted")
	j := &memJournal{}
	_, err := linkOnly(j).UndoKeepBoth("u1", done, path)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want a conflict, got %v", err)
	}
	if get(t, sib) != "B' converted" {
		t.Fatal("the imported file was touched")
	}
	wantStates(t, j, StatePlanned, StateConflict)
	if !j.last().Untouched {
		t.Fatal("the conflict touched nothing but is not marked so")
	}
}

// Condition 1: only a finished keep-both is undone; nothing is journaled.
func TestUndoKeepBothLinkOnlyRefusesAnUnfinishedPublish(t *testing.T) {
	path, _, sib, done := publishedByLink(t, sibName)
	for _, st := range []State{StatePlanned, StateConflict, StateRefused, StateUnlinking} {
		rec := done
		rec.State = st
		j := &memJournal{}
		if _, err := linkOnly(j).UndoKeepBoth("u1", rec, path); !errors.Is(err, ErrNotUndoable) {
			t.Fatalf("%s: want ErrNotUndoable, got %v", st, err)
		}
		if len(j.recs) != 0 {
			t.Fatalf("%s: a refused request must not be journaled", st)
		}
	}
	rec := done
	rec.Op = OpReplace
	if _, err := linkOnly(&memJournal{}).UndoKeepBoth("u1", rec, path); !errors.Is(err, ErrNotUndoable) {
		t.Fatalf("replace: want ErrNotUndoable, got %v", err)
	}
	if get(t, sib) != "A' converted" {
		t.Fatal("files changed")
	}
}

// A record in the unlinking state that does not undo a keep-both (a journal
// written by something else) is refused on resume, nothing unlinked.
func TestUndoKeepBothLinkOnlyResumeRefusesAForeignRecord(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	r := Record{JobID: "u1", Op: OpUndoKeepBoth, Path: sib, Converted: conv, Source: path,
		Quarantine: UndoneName(sib, "j1"), NewFile: done.NewFile, State: StateUnlinking}
	j := &memJournal{}
	_, err := linkOnly(j).Resume(r)
	refused(t, j, err, sib, true)
	if !sameFile(t, sib, conv) {
		t.Fatal("a name was removed")
	}
}

// failOn is a journal that keeps every record but reports a failure for the
// one in state st, as a crash right after that durable write would; with
// lost, the record of that state never lands, as a crash before it would.
func failOn(j *memJournal, st State, lost bool) Journal {
	return journalFunc(func(r Record) error {
		if r.State == st {
			if !lost {
				j.recs = append(j.recs, r)
			}
			return errors.New("simulated crash")
		}
		j.recs = append(j.recs, r)
		return nil
	})
}

// Crash between the journaled check and the unlink: resume unlinks once and
// ends done.
func TestUndoKeepBothLinkOnlyResumesBeforeTheUnlink(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	j := &memJournal{}
	if _, err := linkOnly(failOn(j, StateUnlinking, false)).UndoKeepBoth("u1", done, path); err == nil {
		t.Fatal("the crash must surface")
	}
	if j.last().State != StateUnlinking || !sameFile(t, sib, conv) {
		t.Fatalf("the crash must leave both names and the unlinking record: %v", states(j))
	}
	out, err := linkOnly(&memJournal{}).Resume(j.last())
	if err != nil || out.State != StateDone {
		t.Fatalf("resume: %s %v", out.State, err)
	}
	gone(t, sib)
	wantHiddenCopy(t, conv, done)
}

// Crash after the unlink and before the final write: resume finds the visible
// name gone and the hidden name holding the copy, and ends done without a
// second unlink, as often as it runs.
func TestUndoKeepBothLinkOnlyResumesAfterTheUnlink(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	j := &memJournal{}
	if _, err := linkOnly(failOn(j, StateDone, true)).UndoKeepBoth("u1", done, path); err == nil {
		t.Fatal("the crash must surface")
	}
	gone(t, sib)
	if j.last().State != StateUnlinking {
		t.Fatalf("journal %v, want the unlinking record last", states(j))
	}
	for i := 0; i < 2; i++ {
		out, err := linkOnly(&memJournal{}).Resume(j.last())
		if err != nil || out.State != StateDone || !strings.Contains(out.Note, "recovered from disk") {
			t.Fatalf("resume %d: %s %v %q", i, out.State, err, out.Note)
		}
		gone(t, sib)
		wantHiddenCopy(t, conv, done)
	}
}

// After the unlink and before the final write, a download manager puts a new
// file under the visible name. Resume must not unlink it.
func TestUndoKeepBothLinkOnlyResumeLeavesANewFileUnderTheVisibleName(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	j := &memJournal{}
	if _, err := linkOnly(failOn(j, StateDone, true)).UndoKeepBoth("u1", done, path); err == nil {
		t.Fatal("the crash must surface")
	}
	put(t, sib, "B' converted")
	rj := &memJournal{}
	_, err := linkOnly(rj).Resume(j.last())
	refused(t, rj, err, sib, false)
	if get(t, sib) != "B' converted" {
		t.Fatal("the new file was touched")
	}
	wantHiddenCopy(t, conv, done)
}

// Both names gone on resume: nothing to undo and nothing touched.
func TestUndoKeepBothLinkOnlyResumeWithBothNamesGoneIsAConflict(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	j := &memJournal{}
	if _, err := linkOnly(failOn(j, StateUnlinking, false)).UndoKeepBoth("u1", done, path); err == nil {
		t.Fatal("the crash must surface")
	}
	for _, p := range []string{sib, conv} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := linkOnly(&memJournal{}).Resume(j.last()); !errors.Is(err, ErrConflict) {
		t.Fatalf("want a conflict, got %v", err)
	}
}

// A failed directory sync after the unlink keeps the job open in unlinking;
// the next run finishes it without a second unlink.
func TestUndoKeepBothLinkOnlySyncErrorKeepsTheJobOpen(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	tr, s, j := tracing(t)
	s.MoveNoReplace = noFlaggedRename
	tr.fail = errSyncFailed
	if _, err := s.UndoKeepBoth("u1", done, path); !errors.Is(err, errSyncFailed) {
		t.Fatalf("want the sync error, got %v", err)
	}
	if j.last().State != StateUnlinking {
		t.Fatalf("journaled %s, want unlinking", j.last().State)
	}
	gone(t, sib)
	tr.fail = nil
	if out, err := s.Resume(j.last()); err != nil || out.State != StateDone {
		t.Fatalf("resume: %s %v", out.State, err)
	}
	wantHiddenCopy(t, conv, done)
}
