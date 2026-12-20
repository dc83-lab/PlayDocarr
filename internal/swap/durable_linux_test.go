//go:build linux

package swap

// A terminal journal record is written only after the directory holding the
// moved names is synced; a failed sync leaves the job open.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

type journalFunc func(Record) error

func (f journalFunc) Save(r Record) error { return f(r) }

var errSyncFailed = errors.New("simulated EIO on directory fsync")

// trace records, in order, every rename step, directory sync and journal
// save of a Swapper. fail, when set, is what the directory sync returns.
type trace struct {
	ev   []string
	fail error
}

func (tr *trace) add(e string) { tr.ev = append(tr.ev, e) }

func (tr *trace) want(t *testing.T, want ...string) {
	t.Helper()
	if fmt.Sprint(tr.ev) != fmt.Sprint(want) {
		t.Fatalf("events\n got %q\nwant %q", tr.ev, want)
	}
}

// tracing installs the directory-sync seam for the test and returns a
// Swapper whose moves, exchanges and saves are traced.
func tracing(t *testing.T) (*trace, *Swapper, *memJournal) {
	t.Helper()
	tr := &trace{}
	prev := syncDir
	t.Cleanup(func() { syncDir = prev })
	syncDir = func(dir string) error {
		tr.add("sync " + dir)
		if tr.fail != nil {
			return tr.fail
		}
		return fsops.SyncDir(dir)
	}
	j := &memJournal{}
	s := &Swapper{Journal: journalFunc(func(r Record) error {
		tr.add("save " + string(r.State))
		return j.Save(r)
	})}
	s.MoveNoReplace = func(src, dst string) error {
		err := fsops.MoveNoReplace(src, dst)
		if err == nil {
			tr.add("move")
		}
		return err
	}
	s.Hooks.AfterExchange = func() { tr.add("exchange") }
	return tr, s, j
}

func TestReplaceSyncsTheFolderBeforeDone(t *testing.T) {
	dir, path, conv, orig := lib(t)
	tr, s, _ := tracing(t)
	if _, err := s.Replace("j1", path, conv, orig, copyNow(conv)); err != nil {
		t.Fatal(err)
	}
	tr.want(t, "save planned", "exchange", "save exchanged", "move", "sync "+filepath.Clean(dir), "save done")
}

func TestPublishSiblingSyncsTheFolderBeforeDone(t *testing.T) {
	dir, _, conv, _ := lib(t)
	tr, s, _ := tracing(t)
	if _, err := s.PublishSibling("j1", conv, filepath.Join(dir, "Film (2020) - compatible.mkv"), ""); err != nil {
		t.Fatal(err)
	}
	tr.want(t, "save planned", "move", "sync "+filepath.Clean(dir), "save done")
}

func TestPublishSiblingByLinkSyncsTheFolderBeforeDone(t *testing.T) {
	dir, _, conv, _ := lib(t)
	tr, s, _ := tracing(t)
	s.MoveNoReplace = noFlaggedRename
	s.linkNoReplace = func(src, dst string) error {
		err := fsops.LinkNoReplace(src, dst)
		if err == nil {
			tr.add("link")
		}
		return err
	}
	if _, err := s.PublishSibling("j1", conv, filepath.Join(dir, "Film (2020) - compatible.mkv"), ""); err != nil {
		t.Fatal(err)
	}
	tr.want(t, "save planned", "link", "sync "+filepath.Clean(dir), "save done")
}

func TestUndoReplaceSyncsTheFolderBeforeDone(t *testing.T) {
	path, done := replaced(t)
	tr, s, _ := tracing(t)
	if _, err := s.UndoReplace("u1", done); err != nil {
		t.Fatal(err)
	}
	tr.want(t, "save planned", "exchange", "save exchanged", "move", "sync "+filepath.Dir(path), "save done")
}

func TestUndoKeepBothSyncsTheFolderBeforeDone(t *testing.T) {
	_, sib, done := published(t)
	tr, s, _ := tracing(t)
	if _, err := s.UndoKeepBoth("u1", done, ""); err != nil {
		t.Fatal(err)
	}
	tr.want(t, "save planned", "move", "sync "+filepath.Dir(sib), "save done")
}

// A conflict is terminal too: the reversed exchange and the quarantine move
// are synced before it is journaled.
func TestConflictSyncsTheFolderBeforeTheRecord(t *testing.T) {
	dir, path, conv, orig := lib(t)
	tr, s, _ := tracing(t)
	s.Hooks.BeforeExchange = func() { importOver(t, path, "B upgrade") }
	if _, err := s.Replace("j1", path, conv, orig, copyNow(conv)); !errors.Is(err, ErrConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	tr.want(t, "save planned", "exchange", "move", "sync "+filepath.Clean(dir), "save conflict")
}

// The sync failed after the original was parked: the converted file is in
// place, but the journal must not call the job done. The next run finishes it.
func TestReplaceSyncErrorKeepsTheJobOpen(t *testing.T) {
	_, path, conv, orig := lib(t)
	tr, s, j := tracing(t)
	tr.fail = errSyncFailed
	r, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if !errors.Is(err, errSyncFailed) {
		t.Fatalf("want the sync error, got %v", err)
	}
	if r.State != StateExchanged || j.last().State != StateExchanged || terminal(j.last().State) {
		t.Fatalf("returned %s, journaled %s; want exchanged in both", r.State, j.last().State)
	}
	if !strings.Contains(j.last().Note, "stays open") {
		t.Fatalf("note does not say the job stays open: %q", j.last().Note)
	}
	if get(t, path) != "A' converted" || get(t, r.Retention) != "A original" {
		t.Fatal("files moved by the failed save")
	}

	tr.fail = nil
	if _, err = s.Resume(j.last()); err != nil || j.last().State != StateDone {
		t.Fatalf("resume: %v, state %s", err, j.last().State)
	}
}

func TestPublishSiblingSyncErrorKeepsTheJobOpen(t *testing.T) {
	dir, _, conv, _ := lib(t)
	sib := filepath.Join(dir, "Film (2020) - compatible.mkv")
	tr, s, j := tracing(t)
	tr.fail = errSyncFailed
	r, err := s.PublishSibling("j1", conv, sib, "")
	if !errors.Is(err, errSyncFailed) {
		t.Fatalf("want the sync error, got %v", err)
	}
	if r.State != StatePlanned || j.last().State != StatePlanned {
		t.Fatalf("returned %s, journaled %s; want planned in both", r.State, j.last().State)
	}
	if get(t, sib) != "A' converted" {
		t.Fatal("sibling not in place")
	}

	tr.fail = nil
	if _, err = s.Resume(j.last()); err != nil || j.last().State != StateDone {
		t.Fatalf("resume: %v, state %s", err, j.last().State)
	}
}

func TestUndoKeepBothSyncErrorKeepsTheJobOpen(t *testing.T) {
	_, sib, done := published(t)
	tr, s, j := tracing(t)
	tr.fail = errSyncFailed
	r, err := s.UndoKeepBoth("u1", done, "")
	if !errors.Is(err, errSyncFailed) || r.State != StatePlanned || j.last().State != StatePlanned {
		t.Fatalf("err %v, returned %s, journaled %s; want the sync error and planned", err, r.State, j.last().State)
	}
	gone(t, sib)

	tr.fail = nil
	if _, err = s.Resume(j.last()); err != nil || j.last().State != StateDone {
		t.Fatalf("resume: %v, state %s", err, j.last().State)
	}
}

// A conflict whose save is discarded by the caller still stays open in the
// journal and in the returned record.
func TestConflictSyncErrorKeepsTheJobOpen(t *testing.T) {
	_, path, conv, orig := lib(t)
	tr, s, j := tracing(t)
	tr.fail = errSyncFailed
	s.Hooks.BeforeExchange = func() { importOver(t, path, "B upgrade") }
	r, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	if terminal(r.State) || terminal(j.last().State) {
		t.Fatalf("returned %s, journaled %s; want an open state", r.State, j.last().State)
	}
	if get(t, path) != "B upgrade" {
		t.Fatal("the imported file lost its name")
	}

	tr.fail = nil
	s.Hooks.BeforeExchange = nil
	if r, err = s.Resume(j.last()); !errors.Is(err, ErrConflict) || r.State != StateConflict {
		t.Fatalf("resume: %v, state %s", err, r.State)
	}
	if get(t, path) != "B upgrade" {
		t.Fatal("the imported file lost its name on resume")
	}
}

// When a record's names live in two directories, both are synced, each once.
func TestTerminalSaveSyncsEveryDirectoryOfTheRecord(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	tr, s, _ := tracing(t)
	r := Record{JobID: "j1", Path: filepath.Join(a, "x"), Converted: filepath.Join(b, "y"),
		Retention: filepath.Join(a, ".x.held"), Quarantine: filepath.Join(b, ".y.hidden"), State: StatePlanned}
	if err := s.save(&r, StateDone, ""); err != nil {
		t.Fatal(err)
	}
	tr.want(t, "sync "+a, "sync "+b, "save done")
}

func TestOpenSavesDoNotSync(t *testing.T) {
	d := t.TempDir()
	tr, s, _ := tracing(t)
	r := Record{JobID: "j1", Path: filepath.Join(d, "x")}
	for _, st := range []State{StatePlanned, StateExchanged} {
		if err := s.save(&r, st, ""); err != nil {
			t.Fatal(err)
		}
	}
	tr.want(t, "save planned", "save exchanged")
}

func TestKeepBothSyncsTheSiblingFolder(t *testing.T) {
	dir, _, conv, _ := lib(t)
	tr, _, _ := tracing(t)
	sib := filepath.Join(dir, "Film (2020) - compatible.mkv")
	if _, err := KeepBoth(conv, sib); err != nil {
		t.Fatal(err)
	}
	tr.want(t, "sync "+filepath.Clean(dir))

	dir, _, conv, _ = lib(t)
	tr.ev, tr.fail = nil, errSyncFailed
	sib = filepath.Join(dir, "Film (2020) - compatible.mkv")
	if _, err := KeepBoth(conv, sib); !errors.Is(err, errSyncFailed) {
		t.Fatalf("want the sync error, got %v", err)
	}
	if _, err := os.Stat(sib); err != nil {
		t.Fatalf("sibling should be in place: %v", err)
	}
}
