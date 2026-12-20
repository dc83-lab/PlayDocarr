//go:build linux

package fixqueue

// The retention purge end to end on a real filesystem, with the real
// swap.Swapper: a verified copy is published, undone, and fourteen days later
// a person's run removes it, on a root with a no-replace rename and on a root
// simulated as link-only (renameat2 flags refused, link(2) works). The run is
// killed at the hook before the unlink, the service restarts, and the next
// run removes the copy once.
//
// The publish is the worker's start-up replay of a planned keep-both (the
// path the fix queue takes after a stop mid-publish); everything after it is
// the worker's own Undo and Purge.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

func TestPurgeEndToEndAfterPublishAndUndo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		linkOnly bool
		kind     swap.PurgeKind
	}{
		{"rename root", false, swap.PurgeUndoneCopy},
		{"link-only root", true, swap.PurgeUndoneCopyLinkOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := bytes.Repeat([]byte("the original film "), 512)
			copyData := []byte("the verified copy, converted")

			root := t.TempDir()
			dir := filepath.Join(root, "A")
			os.MkdirAll(dir, 0o755)
			orig := filepath.Join(dir, "A.mkv")
			sibling := filepath.Join(dir, "A - direct play.mkv")
			partial, err := fix.PartialPath(sibling, "a-1")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(orig, original, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(partial, copyData, 0o644); err != nil {
				t.Fatal(err)
			}

			clk := &fakeClock{now: time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), waiters: map[int]waiter{}}
			store := &memStore{recs: map[string]Record{}}
			j := newMemJournal()
			ids := 0
			swapper := func() *swap.Swapper {
				s := &swap.Swapper{Journal: j, Now: clk.Now}
				if tc.linkOnly {
					s.MoveNoReplace = func(string, string) error {
						return fmt.Errorf("%w: move-no-replace: simulated EINVAL", fsops.ErrUnsupported)
					}
				}
				return s
			}
			worker := func(s *swap.Swapper) *Worker {
				return New(Config{Store: store, Journal: j, Swapper: s, Roots: []string{root}, Clock: clk,
					Locate:    func(p string) (string, error) { return p, nil },
					Placement: func(string) (placement.Settings, error) { return placement.Defaults(), nil },
					Playing:   func(context.Context) ([]diagnose.Observation, error) { return nil, nil },
					NewID:     func() string { ids++; return fmt.Sprintf("x%d", ids) },
					Logf:      func(string, ...any) {}})
			}

			// Publish: a stop left a planned keep-both of a verified copy; the
			// start-up replay places it.
			newID, err := fsops.Identify(partial)
			if err != nil {
				t.Fatal(err)
			}
			j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, Converted: partial, NewFile: newID,
				State: swap.StatePlanned, UpdatedAt: clk.Now()})
			store.SaveFix(Record{ID: "a", Batch: "b", SourceID: "src-A", ServerPath: orig, LocalPath: orig,
				Remedy: RemedyP7MELToP81, State: StateRunning, Attempts: 1, Partial: partial, StartedAt: clk.Now(),
				Candidate: &fix.Candidate{Sibling: sibling, Partial: partial,
					Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}})
			w := worker(swapper())
			w.Replay()
			if rec, _, _ := store.Fix("a"); rec.State != StateDone || rec.Result == nil || rec.Result.Sibling != sibling ||
				(rec.Result.LeftoverPartial != "") != tc.linkOnly {
				t.Fatalf("published fix: %+v %+v", rec, rec.Result)
			}
			assertBytes(t, sibling, copyData)

			// Undo: the copy leaves the visible name for a hidden one.
			clk.Advance(time.Hour)
			if _, u, err := w.Undo("a"); err != nil || u.State != swap.StateDone {
				t.Fatalf("undo: %+v %v", u, err)
			}
			undoneAt := clk.Now()
			hidden := swap.UndoneName(sibling, "a-1")
			if tc.linkOnly {
				hidden = partial
			}
			assertContent(t, sibling, "")
			assertBytes(t, hidden, copyData)

			// Before the retention days nothing is eligible and a run removes
			// nothing.
			items, err := w.PurgePlan()
			if err != nil || len(items) != 1 || items[0].Kind != tc.kind || items[0].Name != hidden ||
				items[0].State != purge.Waiting || !items[0].EligibleAt.Equal(undoneAt.Add(14*day)) {
				t.Fatalf("plan before the retention days: %+v %v", items, err)
			}
			if run, err := purgeShown(w); err != nil || len(run.Acted) != 0 {
				t.Fatalf("a run before the retention days: %+v %v", run, err)
			}
			assertBytes(t, hidden, copyData)

			// Fourteen days later a person's run is killed at the hook before
			// the unlink: the name stays, the journal holds a planned purge.
			clk.Advance(14 * day)
			killed := swapper()
			killed.Hooks.BeforePurgeUnlink = func() { panic("simulated kill") }
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the run must have reached the hook")
					}
				}()
				purgeShown(worker(killed))
			}()
			assertBytes(t, hidden, copyData)
			if open, _ := j.Unfinished(); len(open) != 1 || open[0].Op != swap.OpPurge || open[0].State != swap.StatePlanned {
				t.Fatalf("after the kill the journal must hold one planned purge: %+v", open)
			}

			// Restart: the replay ends the planned purge without an unlink,
			// and the run removes the copy's name once.
			// The started worker replays the journal before anyone sees the
			// list (worker.go Run); a list shown before that replay changes
			// with it, and a run on it is refused (TestPurgeActsOnlyOnTheListShown).
			w = worker(swapper())
			w.Replay()
			run, err := purgeShown(w)
			if err != nil || run.Removed != 1 || run.Conflict || run.Stopped != "" || run.FreedBytes != int64(len(copyData)) ||
				len(run.Acted) != 1 || run.Acted[0].Outcome != PurgeRemoved || run.Acted[0].Item.Name != hidden {
				t.Fatalf("the run after the restart: %+v %v", run, err)
			}
			assertContent(t, hidden, "")
			assertBytes(t, orig, original)
			names, err := os.ReadDir(dir)
			if err != nil || len(names) != 1 || names[0].Name() != "A.mkv" {
				t.Fatalf("only the original may remain: %v %v", names, err)
			}

			// The journal: the killed purge ended refused with nothing
			// removed, the next one done. Nothing is removed twice.
			var refused, done int
			for _, r := range mustJobs(t, j) {
				if r.Op != swap.OpPurge {
					continue
				}
				switch r.State {
				case swap.StateRefused:
					refused++
					if !strings.Contains(r.Note, "nothing removed") {
						t.Fatalf("the killed purge: %+v", r)
					}
				case swap.StateDone:
					done++
				default:
					t.Fatalf("purge record %+v", r)
				}
			}
			if refused != 1 || done != 1 {
				t.Fatalf("purge records: %d refused, %d done", refused, done)
			}

			// A run after another restart finds nothing to remove; the fix
			// stays undone.
			w = worker(swapper())
			again, err := purgeShown(w)
			if err != nil || len(again.Acted) != 0 || again.Removed != 0 {
				t.Fatalf("a run after the purge acted: %+v %v", again, err)
			}
			if len(again.Items) != 1 || again.Items[0].State != purge.Gone {
				t.Fatalf("the list after the purge: %+v", again.Items)
			}
			if rec, _, _ := store.Fix("a"); rec.State != StateUndone {
				t.Fatalf("the purge changed the fix: %+v", rec)
			}
			assertBytes(t, orig, original)
		})
	}
}

func assertBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(b, want) {
		t.Fatalf("%s: %d bytes, %v; want %d bytes as written", filepath.Base(path), len(b), err, len(want))
	}
}

func mustJobs(t *testing.T, j *memJournal) []swap.Record {
	t.Helper()
	recs, err := j.Jobs(1<<20, "")
	if err != nil {
		t.Fatal(err)
	}
	return recs
}
