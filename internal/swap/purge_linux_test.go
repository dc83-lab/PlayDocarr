//go:build linux

package swap

// The purge's removals on a real filesystem: each removable kind on a rename
// root and on the link-only test swapper, the order of a copy's two names, a
// stale link count, a crash at the hook, and a file that changed.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// undoneOnRenameRoot publishes and undoes a keep-both on a root with a
// no-replace rename: the copy's only name is its hidden UndoneName.
func undoneOnRenameRoot(t *testing.T) (path, hidden string, done Record) {
	t.Helper()
	path, sib, done := published(t)
	if _, err := (&Swapper{Journal: &memJournal{}}).UndoKeepBoth("u1", done, path); err != nil {
		t.Fatal(err)
	}
	return path, UndoneName(sib, "j1"), done
}

// undoneOnLinkOnlyRoot publishes by link and undoes on a root without a
// no-replace rename: the copy's only name is its hidden temp name.
func undoneOnLinkOnlyRoot(t *testing.T) (path, hidden string, done Record) {
	t.Helper()
	path, conv, _, done := publishedByLink(t, sibName)
	if _, err := linkOnly(&memJournal{}).UndoKeepBoth("u1", done, path); err != nil {
		t.Fatal(err)
	}
	wantHiddenCopy(t, conv, done)
	return path, conv, done
}

func wantOriginal(t *testing.T, path string) {
	t.Helper()
	if get(t, path) != "A original" {
		t.Fatal("the original changed")
	}
}

func wantPurged(t *testing.T, j *memJournal, r Record, c PurgeCandidate) {
	t.Helper()
	wantStates(t, j, StatePlanned, StateDone)
	gone(t, c.Path)
	if r.Op != OpPurge || r.JobID != "p1" || r.Purges != c.Job || r.Kind != c.Kind || r.Path != c.Path ||
		r.Keep != c.Keep || !r.NewFile.Same(c.Identity) || r.Dir == nil {
		t.Fatalf("record: %+v", r)
	}
	dirID, err := fsops.IdentifyDir(filepath.Dir(c.Path))
	if err != nil || *j.recs[0].Dir != dirID {
		t.Fatalf("the plan must journal the folder's identity: %+v %v", j.recs[0].Dir, err)
	}
}

func TestPurgeRemovesAnUndoneCopy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*testing.T) (string, string, Record)
		kind  PurgeKind
		s     func(Journal) *Swapper
	}{
		{"rename root", undoneOnRenameRoot, PurgeUndoneCopy, func(j Journal) *Swapper { return &Swapper{Journal: j} }},
		{"link-only root", undoneOnLinkOnlyRoot, PurgeUndoneCopyLinkOnly, linkOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, hidden, done := tc.build(t)
			c := PurgeCandidate{Kind: tc.kind, Job: "j1", Path: hidden, Identity: done.NewFile}
			j := &memJournal{}
			r, err := tc.s(j).Purge("p1", c)
			if err != nil {
				t.Fatal(err)
			}
			wantPurged(t, j, r, c)
			wantOriginal(t, path)
			entries, _ := os.ReadDir(filepath.Dir(path))
			if len(entries) != 1 {
				t.Fatalf("only the original may remain, found %d names", len(entries))
			}
		})
	}
}

// The list-only kinds are refused before anything is journaled, on both
// kinds of root.
func TestPurgeListOnlyKindsOnBothRoots(t *testing.T) {
	withoutHeldUnlink(t)
	for name, build := range map[string]func(*testing.T) (string, string, Record){
		"rename root": undoneOnRenameRoot, "link-only root": undoneOnLinkOnlyRoot,
	} {
		_, hidden, done := build(t)
		for _, k := range []PurgeKind{PurgeHeldOriginal} {
			j := &memJournal{}
			_, err := linkOnly(j).Purge("p1", PurgeCandidate{Kind: k, Job: "j1", Path: hidden, Identity: done.NewFile})
			if !errors.Is(err, ErrNotPurgeable) || len(j.recs) != 0 {
				t.Fatalf("%s %s: err %v, journal %v", name, k, err, states(j))
			}
			wantHiddenID(t, hidden, done)
		}
	}
}

func wantHiddenID(t *testing.T, p string, done Record) {
	t.Helper()
	id, err := fsops.Identify(p)
	if err != nil || !id.Same(done.NewFile) {
		t.Fatalf("%s no longer holds the copy: %v", p, err)
	}
}

// A copy published by link and undone by a no-replace move has two hidden
// names. Its last name waits while the second name exists; the second name
// goes first, with the last name kept, then the last name.
func TestPurgeRemovesTheSecondNameBeforeTheLastName(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	if _, err := (&Swapper{Journal: &memJournal{}}).UndoKeepBoth("u1", done, path); err != nil {
		t.Fatal(err)
	}
	hidden := UndoneName(sib, "j1")
	if !sameFile(t, conv, hidden) {
		t.Fatal("the setup must leave two hidden names of the copy")
	}
	last := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile}

	j := &memJournal{}
	if _, err := (&Swapper{Journal: j}).Purge("p0", last); !errors.Is(err, ErrPurgeDelayed) || len(j.recs) != 0 {
		t.Fatalf("the last name must wait for the second: %v, journal %v", err, states(j))
	}
	if !sameFile(t, conv, hidden) {
		t.Fatal("a delayed purge touched a name")
	}

	second := PurgeCandidate{Kind: PurgeSecondName, Job: "j1", Path: conv, Keep: hidden, Identity: done.NewFile}
	j = &memJournal{}
	r, err := (&Swapper{Journal: j}).Purge("p1", second)
	if err != nil {
		t.Fatal(err)
	}
	wantPurged(t, j, r, second)
	wantHiddenID(t, hidden, done)

	j = &memJournal{}
	r, err = (&Swapper{Journal: j}).Purge("p1", last)
	if err != nil {
		t.Fatal(err)
	}
	wantPurged(t, j, r, last)
	wantOriginal(t, path)
}

// A second name whose kept name is gone is a conflict: the second name may
// be the copy's last.
func TestPurgeSecondNameWithoutItsKeptNameIsAConflict(t *testing.T) {
	path, conv, sib, done := publishedByLink(t, sibName)
	if _, err := (&Swapper{Journal: &memJournal{}}).UndoKeepBoth("u1", done, path); err != nil {
		t.Fatal(err)
	}
	hidden := UndoneName(sib, "j1")
	if err := os.Remove(hidden); err != nil {
		t.Fatal(err)
	}
	j := &memJournal{}
	_, err := (&Swapper{Journal: j}).Purge("p1", PurgeCandidate{Kind: PurgeSecondName, Job: "j1", Path: conv, Keep: hidden, Identity: done.NewFile})
	wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
	wantHiddenID(t, conv, done)
}

// A pooled filesystem may report 2 links on the copy's last name right after
// another name went. That count never allows anything and only delays.
func TestPurgeStaleLinkCountOnlyDelays(t *testing.T) {
	path, hidden, done := undoneOnLinkOnlyRoot(t)
	c := PurgeCandidate{Kind: PurgeUndoneCopyLinkOnly, Job: "j1", Path: hidden, Identity: done.NewFile}
	j := &memJournal{}
	s := linkOnly(j)
	s.identify = func(p string) (fsops.Identity, error) {
		id, err := fsops.Identify(p)
		id.Links = 2
		return id, err
	}
	if _, err := s.Purge("p1", c); !errors.Is(err, ErrPurgeDelayed) || errors.Is(err, ErrConflict) || len(j.recs) != 0 {
		t.Fatalf("want a delay with nothing journaled: %v, journal %v", err, states(j))
	}
	wantHiddenID(t, hidden, done)

	s.identify = nil
	r, err := s.Purge("p1", c)
	if err != nil {
		t.Fatal(err)
	}
	wantPurged(t, j, r, c)
	wantOriginal(t, path)
}

// A crash at the hook, after the plan and before the unlink: the replay
// removes nothing and ends refused; the next run removes the name once.
func TestPurgeCrashBeforeTheUnlink(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*testing.T) (string, string, Record)
		kind  PurgeKind
	}{
		{"rename root", undoneOnRenameRoot, PurgeUndoneCopy},
		{"link-only root", undoneOnLinkOnlyRoot, PurgeUndoneCopyLinkOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, hidden, done := tc.build(t)
			c := PurgeCandidate{Kind: tc.kind, Job: "j1", Path: hidden, Identity: done.NewFile}
			j := &memJournal{}
			s := &Swapper{Journal: j}
			s.Hooks.BeforePurgeUnlink = func() { panic("simulated crash") }
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the hook must have run")
					}
				}()
				_, _ = s.Purge("p1", c)
			}()
			wantStates(t, j, StatePlanned)
			wantHiddenID(t, hidden, done)

			rj := &memJournal{}
			out, err := (&Swapper{Journal: rj}).Resume(j.last())
			if !errors.Is(err, ErrPurgeRefused) || out.State != StateRefused || !strings.Contains(out.Note, "interrupted before the unlink") {
				t.Fatalf("resume: %s %v %q", out.State, err, out.Note)
			}
			wantHiddenID(t, hidden, done)

			nj := &memJournal{}
			r, err := (&Swapper{Journal: nj}).Purge("p2", c)
			if err != nil || r.State != StateDone {
				t.Fatalf("next run: %s %v", r.State, err)
			}
			gone(t, hidden)
			wantOriginal(t, path)
			if _, err := (&Swapper{Journal: &memJournal{}}).Purge("p3", c); !errors.Is(err, fsops.ErrNameGone) {
				t.Fatalf("a third run must find the name gone, got %v", err)
			}
		})
	}
}

// A crash after the unlink, before done was written: the replay finds the
// name gone and ends done, as often as it runs, without another unlink.
func TestPurgeCrashAfterTheUnlink(t *testing.T) {
	path, hidden, done := undoneOnRenameRoot(t)
	c := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile}
	j := &memJournal{}
	if _, err := (&Swapper{Journal: failOn(j, StateDone, true)}).Purge("p1", c); err == nil {
		t.Fatal("the crash must surface")
	}
	gone(t, hidden)
	wantStates(t, j, StatePlanned)
	for i := 0; i < 2; i++ {
		out, err := (&Swapper{Journal: &memJournal{}}).Resume(j.last())
		if err != nil || out.State != StateDone || !strings.Contains(out.Note, "recovered") {
			t.Fatalf("resume %d: %s %v %q", i, out.State, err, out.Note)
		}
	}
	wantOriginal(t, path)
}

func wantPurgeConflict(t *testing.T, j *memJournal, err error, want ...State) {
	t.Helper()
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want a conflict, got %v", err)
	}
	wantStates(t, j, want...)
	if !strings.Contains(j.last().Note, "nothing removed") {
		t.Fatalf("the conflict must say nothing was removed: %q", j.last().Note)
	}
}

// A file that differs from the journaled copy is never removed, whether it
// differs when the purge first reads it or is swapped in after the plan.
func TestPurgeMismatchIsAConflict(t *testing.T) {
	t.Run("changed before the purge", func(t *testing.T) {
		_, hidden, done := undoneOnRenameRoot(t)
		put(t, hidden, "B different")
		j := &memJournal{}
		_, err := (&Swapper{Journal: j}).Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile})
		wantPurgeConflict(t, j, err, StateConflict)
		if get(t, hidden) != "B different" {
			t.Fatal("the different file was touched")
		}
	})
	t.Run("swapped after the plan", func(t *testing.T) {
		_, hidden, done := undoneOnLinkOnlyRoot(t)
		j := &memJournal{}
		s := linkOnly(j)
		s.Hooks.BeforePurgeUnlink = func() { importOver(t, hidden, "B other file") }
		_, err := s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopyLinkOnly, Job: "j1", Path: hidden, Identity: done.NewFile})
		wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
		if get(t, hidden) != "B other file" {
			t.Fatal("the file swapped in was touched")
		}
	})
	t.Run("folder swapped after the plan", func(t *testing.T) {
		_, hidden, done := undoneOnRenameRoot(t)
		dir := filepath.Dir(hidden)
		moved := dir + ".moved"
		j := &memJournal{}
		s := &Swapper{Journal: j}
		s.Hooks.BeforePurgeUnlink = func() {
			if err := os.Rename(dir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(filepath.Join(moved, filepath.Base(hidden)), hidden); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { os.RemoveAll(moved) })
		_, err := s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile})
		wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
		wantHiddenID(t, hidden, done)
	})
}

// An entry planted under the service's hidden name that is not a regular file
// is never followed or waited on: the first read sees a symlink (even one to
// the journaled copy itself), a FIFO or a folder and journals a conflict that
// keeps everything and asks a person.
func TestPurgeNonRegularHiddenNameIsAConflict(t *testing.T) {
	for _, kind := range []string{"symlink to the copy", "fifo", "directory"} {
		t.Run(kind, func(t *testing.T) {
			_, hidden, done := undoneOnRenameRoot(t)
			kept := filepath.Join(filepath.Dir(hidden), "kept.mkv")
			if err := os.Rename(hidden, kept); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "symlink to the copy":
				err = os.Symlink(kept, hidden)
			case "fifo":
				err = syscall.Mkfifo(hidden, 0o600)
			case "directory":
				err = os.Mkdir(hidden, 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
			j := &memJournal{}
			c := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile}
			type result struct {
				r   Record
				err error
			}
			ch := make(chan result, 1)
			go func() { r, err := (&Swapper{Journal: j}).Purge("p1", c); ch <- result{r, err} }()
			var got result
			select {
			case got = <-ch:
			case <-time.After(time.Second):
				t.Fatal("the purge's first read blocked")
			}
			wantPurgeConflict(t, j, got.err, StateConflict)
			if errors.Is(got.err, fsops.ErrNameGone) || !strings.Contains(got.r.Note, "not the regular file") {
				t.Fatalf("note %q, err %v", got.r.Note, got.err)
			}
			if _, err := os.Lstat(hidden); err != nil {
				t.Fatalf("the planted entry was touched: %v", err)
			}
			wantHiddenID(t, kept, done)
		})
	}
}

func TestPurgeGoneBeforeThePlanJournalsNothing(t *testing.T) {
	_, hidden, done := undoneOnRenameRoot(t)
	if err := os.Remove(hidden); err != nil {
		t.Fatal(err)
	}
	j := &memJournal{}
	if _, err := (&Swapper{Journal: j}).Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile}); !errors.Is(err, fsops.ErrNameGone) || len(j.recs) != 0 {
		t.Fatalf("err %v, journal %v", err, states(j))
	}
}

// A failing unlink refuses with nothing removed; the record does not block a
// later run.
func TestPurgeFailedUnlinkRefuses(t *testing.T) {
	for name, fail := range map[string]error{
		"io error":    fmt.Errorf("unlink: %w", errors.New("simulated EIO")),
		"unsupported": fsops.ErrUnsupported,
	} {
		t.Run(name, func(t *testing.T) {
			_, hidden, done := undoneOnRenameRoot(t)
			c := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile}
			j := &memJournal{}
			s := &Swapper{Journal: j, unlinkOwned: func(string, string, fsops.Identity, fsops.DirIdentity, string, string, fsops.Identity) (fsops.Identity, error) {
				return fsops.Identity{}, fail
			}}
			_, err := s.Purge("p1", c)
			if !errors.Is(err, ErrPurgeRefused) || errors.Is(err, ErrConflict) {
				t.Fatalf("want a refusal, got %v", err)
			}
			wantStates(t, j, StatePlanned, StateRefused)
			wantHiddenID(t, hidden, done)
			s.unlinkOwned = nil
			if r, err := s.Purge("p2", c); err != nil || r.State != StateDone {
				t.Fatalf("next run: %s %v", r.State, err)
			}
		})
	}
}

// The branch guard refusing (a mergerfs pool reports the name on two member
// disks) is a conflict: nothing removed, a person decides.
func TestPurgeBranchGuardIsAConflict(t *testing.T) {
	_, hidden, done := undoneOnRenameRoot(t)
	c := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile}
	j := &memJournal{}
	s := &Swapper{Journal: j, unlinkOwned: func(string, string, fsops.Identity, fsops.DirIdentity, string, string, fsops.Identity) (fsops.Identity, error) {
		return fsops.Identity{}, &fsops.BranchError{Name: hidden, Reason: "mergerfs reports it on 2 member disks"}
	}}
	_, err := s.Purge("p1", c)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want a conflict, got %v", err)
	}
	wantStates(t, j, StatePlanned, StateConflict)
	if !strings.Contains(j.last().Note, "2 member disks") {
		t.Fatalf("the note must say why: %q", j.last().Note)
	}
	wantHiddenID(t, hidden, done)
}

// Done is journaled only after the folder of the names is synced; a failed
// sync keeps the job open, and the replay ends it done without an unlink.
func TestPurgeSyncsBeforeDone(t *testing.T) {
	_, hidden, done := undoneOnRenameRoot(t)
	tr, s, j := tracing(t)
	c := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: done.NewFile}
	tr.fail = errSyncFailed
	if _, err := s.Purge("p1", c); !errors.Is(err, errSyncFailed) {
		t.Fatalf("want the sync error, got %v", err)
	}
	dir := filepath.Dir(hidden)
	tr.want(t, "save planned", "sync "+dir, "save planned")
	gone(t, hidden)
	tr.fail = nil
	tr.ev = nil
	if out, err := s.Resume(j.last()); err != nil || out.State != StateDone {
		t.Fatalf("resume: %s %v", out.State, err)
	}
	tr.want(t, "sync "+dir, "save done")
}

// releasedAfterExchange publishes a copy side by side, then exchanges it into
// the original's name as "Delete original" does: the copy is under the
// visible name, the original under its held name. It returns the released
// original's candidate.
func releasedAfterExchange(t *testing.T) (visible string, c PurgeCandidate) {
	t.Helper()
	path, sib, _ := published(t)
	orig, err := fsops.Identify(path)
	if err != nil {
		t.Fatal(err)
	}
	later := LaterReplaceJob("j1")
	rep, err := (&Swapper{Journal: &memJournal{}}).Replace(later, path, sib, orig, copyNow(sib))
	if err != nil || rep.State != StateDone {
		t.Fatalf("exchange: %v %+v", err, rep)
	}
	if get(t, path) != "A' converted" || get(t, rep.Retention) != "A original" {
		t.Fatal("wrong files after the exchange")
	}
	return path, PurgeCandidate{Kind: PurgeReleasedOriginal, Job: later, Path: rep.Retention, Identity: orig,
		Visible: path, VisibleIdentity: rep.NewFile}
}

// A released original goes only while the film's visible name still holds
// the verified copy, read immediately before the unlink: the exchange that
// released it is history. If the copy vanished or another file took its name
// in the meantime, the original may be the film's only remaining file; it is
// kept and the purge stops at a conflict.
func TestPurgeReleasedOriginalReidentifiesTheVisibleCopy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		strike func(t *testing.T, visible string)
	}{
		{"visible copy removed", func(t *testing.T, visible string) {
			if err := os.Remove(visible); err != nil {
				t.Fatal(err)
			}
		}},
		{"visible name replaced by another file", func(t *testing.T, visible string) {
			if err := os.Remove(visible); err != nil {
				t.Fatal(err)
			}
			put(t, visible, "B another release")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			visible, c := releasedAfterExchange(t)
			j := &memJournal{}
			s := &Swapper{Journal: j}
			s.Hooks.BeforePurgeUnlink = func() { tc.strike(t, visible) }
			r, err := s.Purge("p1", c)
			wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
			if r.State != StateConflict || !strings.Contains(r.Note, VisibleNotCopy) {
				t.Fatalf("the conflict must give the plain reason: %+v", r)
			}
			if get(t, c.Path) != "A original" {
				t.Fatal("the original was touched")
			}
		})
	}
	t.Run("unchanged", func(t *testing.T) {
		visible, c := releasedAfterExchange(t)
		j := &memJournal{}
		r, err := (&Swapper{Journal: j}).Purge("p1", c)
		if err != nil || !PurgeRemoved(r) {
			t.Fatalf("purge: %v %+v", err, r)
		}
		wantStates(t, j, StatePlanned, StateDone)
		gone(t, c.Path)
		if get(t, visible) != "A' converted" {
			t.Fatal("the visible copy changed")
		}
	})
}
