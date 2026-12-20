//go:build linux

package fixqueue

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// A crash mid-publish, simulated: the journal holds a planned keep-both, the
// files are left in each state a crash can leave them in, and the start-up
// replay runs with the real swap.Swapper. The final state must follow the
// disk, nothing may be overwritten, and a second start must change nothing.
func TestReplayFinishesACrashedPublishFromEveryDiskState(t *testing.T) {
	const original, copyData, other = "the original film", "the verified copy", "a file someone else put there"
	for name, c := range map[string]struct {
		crash     func(t *testing.T, partial, sibling string) // what was on disk at the crash
		journal   swap.State
		fix       State
		sibling   string // the sibling's content afterwards; "" = absent
		partial   string // the partial name's content afterwards; "" = absent
		leftover  bool   // the fix records the partial name as a second name of the copy
		reasonHas string
	}{
		"planned, nothing moved": {
			crash:   func(*testing.T, string, string) {},
			journal: swap.StateDone, fix: StateDone, sibling: copyData,
		},
		"published, done not journaled": {
			crash: func(t *testing.T, partial, sibling string) {
				if err := fsops.MoveNoReplace(partial, sibling); err != nil {
					t.Fatal(err)
				}
			},
			journal: swap.StateDone, fix: StateDone, sibling: copyData,
		},
		"linked, partial name left": {
			crash: func(t *testing.T, partial, sibling string) {
				if err := fsops.LinkNoReplace(partial, sibling); err != nil {
					t.Fatal(err)
				}
			},
			journal: swap.StateDone, fix: StateDone, sibling: copyData, partial: copyData, leftover: true,
		},
		"sibling name taken by another file": {
			crash: func(t *testing.T, _, sibling string) {
				if err := os.WriteFile(sibling, []byte(other), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			journal: swap.StateConflict, fix: StateFailed, sibling: other, partial: copyData,
			reasonHas: "the sibling name holds a different file",
		},
		"copy gone from its partial name": {
			crash: func(t *testing.T, partial, _ string) {
				if err := os.Remove(partial); err != nil {
					t.Fatal(err)
				}
			},
			journal: swap.StateConflict, fix: StateFailed,
			reasonHas: "the converted file is not where the plan left it",
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "A")
			os.MkdirAll(dir, 0o755)
			orig := filepath.Join(dir, "A.mkv")
			partial := filepath.Join(dir, ".A - direct play.mkv.a-1.dpd-partial")
			sibling := filepath.Join(dir, "A - direct play.mkv")
			os.WriteFile(orig, []byte(original), 0o644)
			os.WriteFile(partial, []byte(copyData), 0o644)
			newID, err := fsops.Identify(partial)
			if err != nil {
				t.Fatal(err)
			}
			j := newMemJournal()
			j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, Converted: partial, NewFile: newID,
				State: swap.StatePlanned, UpdatedAt: time.Now()})
			store := &memStore{recs: map[string]Record{}}
			store.SaveFix(Record{ID: "a", Batch: "b", SourceID: "src-A", ServerPath: orig, Remedy: RemedyP7MELToP81,
				State: StateRunning, Attempts: 1, Partial: partial, StartedAt: time.Now(),
				Candidate: &fix.Candidate{Sibling: sibling, Partial: partial, Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}})
			c.crash(t, partial, sibling)

			var logs []string
			start := func() {
				w := New(Config{Store: store, Journal: j, Roots: []string{root},
					Logf: func(f string, a ...any) { logs = append(logs, f) }})
				w.Replay()
			}
			start()

			if got := j.get("a-1"); got.State != c.journal {
				t.Fatalf("journal %s (%s), want %s", got.State, got.Note, c.journal)
			}
			rec, _, _ := store.Fix("a")
			if rec.State != c.fix || rec.Partial != "" || rec.Candidate != nil {
				t.Fatalf("fix %+v", rec)
			}
			if c.fix == StateDone && (rec.Result == nil || rec.Result.Sibling != sibling || (rec.Result.LeftoverPartial != "") != c.leftover) {
				t.Fatalf("result %+v", rec.Result)
			}
			if c.fix == StateFailed && (!strings.Contains(rec.Error, c.reasonHas) || !strings.Contains(rec.Error, "Nothing in the library was overwritten")) {
				t.Fatalf("reason %q", rec.Error)
			}
			assertContent(t, orig, original)
			assertContent(t, sibling, c.sibling)
			assertContent(t, partial, c.partial)
			before := listing(t, dir)

			// A second start: nothing unfinished, nothing touched.
			logs = nil
			start()
			if len(logs) != 0 || j.get("a-1").State != c.journal {
				t.Fatalf("the second replay acted: %v", logs)
			}
			if after := listing(t, dir); strings.Join(after, "\n") != strings.Join(before, "\n") {
				t.Fatalf("the second replay changed the folder:\n%v\n%v", before, after)
			}
		})
	}
}

// A done replace whose final save failed after the original was parked, with the
// film replaced or moved away since, through the real swap.Swapper: nothing is
// touched and the fix still knows where its original is.
func TestReplayOfAnUnsavedParkingKeepsTheHeldOriginal(t *testing.T) {
	const original, copyData, other = "the original film", "the verified copy", "a later import"
	for _, imported := range []bool{true, false} {
		root := t.TempDir()
		path := filepath.Join(root, "A.mkv")
		partial := filepath.Join(root, ".A.mkv.a-1.dpd-partial")
		held, quarantine := swap.Names(path, "a-1")
		os.WriteFile(held, []byte(original), 0o644)
		os.WriteFile(path, []byte(copyData), 0o644)
		origID, errO := fsops.Identify(held)
		copyID, errC := fsops.Identify(path)
		if errO != nil || errC != nil {
			t.Fatal(errO, errC)
		}
		want := ""
		if imported {
			want = other
			os.WriteFile(path+".new", []byte(other), 0o644)
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Rename(path, filepath.Join(root, "Renamed.mkv")); err != nil {
			t.Fatal(err)
		}
		j := newMemJournal()
		j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, Path: path, Converted: partial, Retention: held, Quarantine: quarantine,
			Original: origID, NewFile: copyID, State: swap.StateExchanged, UpdatedAt: time.Now()})
		store := &memStore{recs: map[string]Record{}}
		store.SaveFix(Record{ID: "a", Batch: "b", SourceID: "src-A", ServerPath: path, LocalPath: path, Remedy: RemedyP7MELToP81,
			State: StateDone, Attempts: 1, StartedAt: time.Now(), Result: &fix.Result{Sibling: path, Replaced: true, HeldOriginal: held}})
		New(Config{Store: store, Journal: j, Roots: []string{root}, Logf: t.Logf}).Replay()

		rec, _, _ := store.Fix("a")
		if rec.State != StateFailed || !rec.PlacementBegun || rec.Result.Replaced || rec.Result.HeldOriginal != held || !strings.Contains(rec.Error, held) ||
			strings.Contains(rec.Error, "was not published") || strings.Contains(rec.Error, "Nothing in the library was overwritten") {
			t.Fatalf("%s %q %+v", rec.State, rec.Error, rec.Result)
		}
		if got := j.get("a-1"); got.State != swap.StateConflict || !swap.OriginalHeld(got) || got.OriginalAt != held || got.OriginalUnsure ||
			rec.Result.OriginalAt != held || rec.Result.OriginalUnsure {
			t.Fatalf("journal %+v", got)
		}
		assertContent(t, path, want)
		assertContent(t, held, original)
	}
}

// A crash inside a purge run, simulated: the journal holds a planned purge.
// The replay never finishes the unlink: a name still there ends refused and
// stays, a name already gone ends done; the undone fix is left as it is, and
// a second start changes nothing.
func TestReplayEndsAPurgeLeftPlanned(t *testing.T) {
	const copyData = "the verified copy"
	for name, c := range map[string]struct {
		gone    bool
		journal swap.State
		noteHas string
	}{
		"killed before the unlink": {journal: swap.StateRefused, noteHas: "interrupted before the unlink; nothing removed"},
		"killed after the unlink":  {gone: true, journal: swap.StateDone, noteHas: "recovered from disk"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "A")
			os.MkdirAll(dir, 0o755)
			sibling := filepath.Join(dir, "A - direct play.mkv")
			hidden := swap.UndoneName(sibling, "a-1")
			os.WriteFile(hidden, []byte(copyData), 0o644)
			ident, err := fsops.Identify(hidden)
			if err != nil {
				t.Fatal(err)
			}
			dirID, err := fsops.IdentifyDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if c.gone {
				os.Remove(hidden)
			}
			j := newMemJournal()
			j.Save(swap.Record{JobID: "a-1-purge-x", Op: swap.OpPurge, Purges: "a-1", Kind: swap.PurgeUndoneCopy, Path: hidden,
				NewFile: ident, Dir: &dirID, State: swap.StatePlanned, UpdatedAt: time.Now()})
			store := &memStore{recs: map[string]Record{}}
			undone := Record{ID: "a", Batch: "b", SourceID: "src-A", Remedy: RemedyP7MELToP81, State: StateUndone, Attempts: 1,
				UndoneAt: time.Now(), UndoJournalID: "a-1-undo-x", Result: &fix.Result{Sibling: sibling}}
			store.SaveFix(undone)

			var logs []string
			start := func() {
				w := New(Config{Store: store, Journal: j, Roots: []string{root},
					Logf: func(f string, a ...any) { logs = append(logs, f) }})
				w.Replay()
			}
			start()
			if got := j.get("a-1-purge-x"); got.State != c.journal || !strings.Contains(got.Note, c.noteHas) {
				t.Fatalf("journal %s (%s), want %s", got.State, got.Note, c.journal)
			}
			if c.gone {
				assertContent(t, hidden, "")
			} else {
				assertContent(t, hidden, copyData)
			}
			if rec, _, _ := store.Fix("a"); rec.State != StateUndone || rec.UndoJournalID != undone.UndoJournalID {
				t.Fatalf("the replayed purge changed the fix: %+v", rec)
			}
			before := listing(t, dir)
			logs = nil
			start()
			if len(logs) != 0 || j.get("a-1-purge-x").State != c.journal {
				t.Fatalf("the second replay acted: %v", logs)
			}
			if after := listing(t, dir); strings.Join(after, "\n") != strings.Join(before, "\n") {
				t.Fatalf("the second replay changed the folder:\n%v\n%v", before, after)
			}
		})
	}
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	switch {
	case want == "" && !os.IsNotExist(err):
		t.Fatalf("%s should not exist: %q %v", filepath.Base(path), b, err)
	case want != "" && (err != nil || string(b) != want):
		t.Fatalf("%s: %q %v, want %q", filepath.Base(path), b, err, want)
	}
}

func listing(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		fi, _ := e.Info()
		out = append(out, e.Name()+" "+fi.ModTime().String())
	}
	sort.Strings(out)
	return out
}
