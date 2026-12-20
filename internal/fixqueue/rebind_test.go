package fixqueue

// Start-up recovery of a running fix after a reboot renumbered its published
// copy (docs/decisions/2026-12-16-file-identity-across-reboots.md): the journal
// says the keep-both is done, the sibling's device or inode no longer matches,
// and only the swapper's audited rebind may recognise the copy. Nothing is
// moved on that evidence.

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// recognisingSwapper is a fakeSwapper with the rebind of crash recovery.
type recognisingSwapper struct {
	*fakeSwapper
	ok       bool
	err      error // the journal could not take the note
	asked    []string
	outcomes []string
}

func (r *recognisingSwapper) RecognisePublished(done swap.Record, path string) (func(string) error, bool, string, error) {
	r.asked = append(r.asked, done.JobID+" "+path)
	if r.err != nil {
		return nil, false, "", r.err
	}
	if !r.ok {
		return nil, false, "the file differs from the journaled one in size", nil
	}
	return func(o string) error { r.outcomes = append(r.outcomes, o); return nil }, true, "", nil
}

func renumberedFixWorker(t *testing.T, state swap.State, ok bool) (*Worker, *recognisingSwapper, Record, *memStore) {
	t.Helper()
	root := t.TempDir()
	sibling := filepath.Join(root, "Film (2020)", "Film (2020) - compatible.mkv")
	j := newMemJournal()
	j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, Converted: sibling + ".partial",
		NewFile: fsops.Identity{Device: 2049, Inode: 7, Size: 4 << 20, MTimeNanos: 1, SampleHash: "s"}, State: state})
	s := &recognisingSwapper{fakeSwapper: &fakeSwapper{j: j}, ok: ok}
	store := &memStore{recs: map[string]Record{}}
	w := New(Config{Store: store, Journal: j, Swapper: s, Roots: []string{root}, Logf: t.Logf})
	rec := Record{ID: "a", Attempts: 1, State: StateRunning,
		Candidate: &fix.Candidate{Sibling: sibling, Dev: 2049, Ino: 7}}
	return w, s, rec, store
}

func TestPublishedBeforeCrashRecognisesARenumberedCopy(t *testing.T) {
	w, s, rec, _ := renumberedFixWorker(t, swap.StateDone, true)
	done, ok, finish, err := w.publishedBeforeCrash(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || done.State != StateDone || done.Result == nil {
		t.Fatalf("a renumbered published copy was not recognised: %+v", done)
	}
	if len(s.asked) != 1 || finish == nil {
		t.Fatalf("the rebind was asked %d times, finish %v", len(s.asked), finish != nil)
	}
	if err := finish("recorded"); err != nil {
		t.Fatal(err)
	}
	if len(s.outcomes) != 1 {
		t.Fatal("the outcome note was not written")
	}
}

func TestPublishedBeforeCrashRefusesWhatTheRebindRefuses(t *testing.T) {
	w, s, rec, _ := renumberedFixWorker(t, swap.StateDone, false)
	if _, ok, finish, err := w.publishedBeforeCrash(rec); ok || finish != nil || err != nil {
		t.Fatal("a copy the rebind refused was recognised")
	}
	if len(s.asked) != 1 {
		t.Fatalf("asked %d times", len(s.asked))
	}
}

// A journal that cannot take the rebind's note is a store failure: the start
// returns it, and the fix is neither recorded done nor queued again.
func TestPublishedBeforeCrashReturnsAJournalFailure(t *testing.T) {
	w, s, rec, store := renumberedFixWorker(t, swap.StateDone, true)
	s.err = storeErr(errors.New("database is locked"))
	if _, ok, finish, err := w.publishedBeforeCrash(rec); ok || finish != nil || !errors.Is(err, ErrStore) {
		t.Fatalf("ok %v, err %v; want the store error", ok, err)
	}
	store.SaveFix(rec)
	if err := w.requeueInterrupted(); !errors.Is(err, ErrStore) {
		t.Fatalf("the start went on past a journal failure: %v", err)
	}
	if got := store.recs[rec.ID]; got.State != StateRunning || got.Crashes != 0 {
		t.Fatalf("the fix was changed: %+v", got)
	}
}

func TestPublishedBeforeCrashNeverRebindsAnUnfinishedPublish(t *testing.T) {
	w, s, rec, _ := renumberedFixWorker(t, swap.StatePlanned, true)
	if _, ok, _, _ := w.publishedBeforeCrash(rec); ok {
		t.Fatal("a keep-both the journal does not hold done was recognised")
	}
	if len(s.asked) != 0 {
		t.Fatal("a rebind was asked for a publish the journal does not hold done")
	}
}

// A swapper without the rebind keeps the strict rule.
func TestPublishedBeforeCrashWithoutARebindStaysStrict(t *testing.T) {
	w, _, rec, _ := renumberedFixWorker(t, swap.StateDone, true)
	w.cfg.Swapper = &fakeSwapper{}
	if _, ok, _, _ := w.publishedBeforeCrash(rec); ok {
		t.Fatal("recognised without a rebind")
	}
}

func TestRebindLogWritesBothNotes(t *testing.T) {
	var lines []string
	audit := rebindLog(func(f string, a ...any) { lines = append(lines, f) })
	n := swap.RebindNote{JobID: "u1", Step: "step", Path: "/lib/a.mkv",
		Journaled: fsops.Identity{Device: 1, Inode: 2}, Live: fsops.Identity{Device: 3, Inode: 2}}
	if err := audit(n); err != nil {
		t.Fatal(err)
	}
	n.Outcome = "moved"
	if err := audit(n); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "rebind: ") {
		t.Fatalf("lines: %q", lines)
	}
}

// The worker's own swapper audits every rebind to the service log.
func TestNewWiresTheRebindAudit(t *testing.T) {
	w := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: newMemJournal(), Logf: t.Logf})
	s, ok := w.cfg.Swapper.(*swap.Swapper)
	if !ok || s.Audit == nil {
		t.Fatal("the default swapper has no rebind audit")
	}
}
