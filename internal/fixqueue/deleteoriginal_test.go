package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// keptRig is a side-by-side library on a filesystem that exchanges, with one
// film fixed, its test answered: the copy sits next to the original.
func keptRig(t *testing.T) (*rig, *memJournal, *fakeSwapper, Record) {
	t.Helper()
	r, j, sw := replaceRig(t, placement.SideBySide)
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("published side by side", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	id := r.mustOneID()
	if _, err := r.w.Confirm(id); err != nil {
		t.Fatal(err)
	}
	rec := r.state(id)
	if rec.Result.Replaced || rec.Result.Sibling == rec.LocalPath {
		t.Fatalf("not kept as both: %+v", rec.Result)
	}
	return r, j, sw, rec
}

func onlyKept(t *testing.T, w *Worker) KeptOriginal {
	t.Helper()
	list, err := w.KeptOriginals()
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %+v", err, list)
	}
	return list[0]
}

// While the gate is shut (every release so far) nothing is listed and
// nothing is exchanged or deleted.
func TestDeleteOriginalShutWithoutTheGate(t *testing.T) {
	shutGate(t)
	r, _, sw := replaceRig(t, placement.SideBySide)
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("published", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	id := r.mustOneID()
	if _, err := r.w.KeptOriginals(); !errors.Is(err, ErrReplaceGateClosed) {
		t.Fatalf("listed behind the shut gate: %v", err)
	}
	if _, err := r.w.DeleteOriginals(context.Background(), map[string]string{id: "x"}, "owner"); !errors.Is(err, ErrReplaceGateClosed) {
		t.Fatalf("deleted behind the shut gate: %v", err)
	}
	if len(sw.replaces()) != 0 || len(sw.purges()) != 0 {
		t.Fatal("something was exchanged or purged")
	}
}

// The whole path: the film is listed with what it frees and its token; the
// delete exchanges the copy into the original's name and the purge removes
// the held original under its own journaled job, as a person's run.
func TestDeleteOriginalExchangesAndPurges(t *testing.T) {
	openGate(t)
	r, j, sw, rec := keptRig(t)
	orig, copyName := rec.LocalPath, rec.Result.Sibling
	if rec.VerifiedOriginal == nil || *rec.VerifiedOriginal != statOrFail(t, orig) {
		t.Fatalf("recorded original %+v, want %+v", rec.VerifiedOriginal, statOrFail(t, orig))
	}
	ko := onlyKept(t, r.w)
	if !ko.Eligible || ko.FreesBytes != 10 || ko.ConfirmToken == "" || ko.Original != orig || ko.Copy != copyName || ko.Reason != "" {
		t.Fatalf("%+v", ko)
	}
	if OriginalsToken([]KeptOriginal{ko}) == "" {
		t.Fatal("no list token")
	}

	run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: ko.ConfirmToken}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	later := swap.LaterReplaceJob(rec.JobID())
	held, _ := swap.Names(orig, later)
	if len(run.Films) != 1 || run.Films[0].Outcome != DeleteDeleted || run.Films[0].FreedBytes != 10 ||
		run.Removed != 1 || run.FreedBytes != 10 || run.Stopped != "" || run.Purge == nil {
		t.Fatalf("%+v", run)
	}
	reps := sw.replaces()
	if len(reps) != 1 || reps[0].JobID != later || reps[0].Path != orig || reps[0].Converted != copyName {
		t.Fatalf("exchange %+v", reps)
	}
	// The exchange was asked to find the copy its publication journaled
	// (now under the original's name) and the original recorded when the copy
	// was verified.
	if reps[0].NewFile == (fsops.Identity{}) || !reps[0].NewFile.Same(statOrFail(t, orig)) || reps[0].Original != *rec.VerifiedOriginal {
		t.Fatalf("exchange expected copy %+v original %+v", reps[0].NewFile, reps[0].Original)
	}
	if readFile(t, orig) != "the verified copy" {
		t.Fatal("the copy does not hold the original's name")
	}
	for _, gone := range []string{copyName, held} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", gone, err)
		}
	}
	if p := sw.purges(); len(p) != 1 || p[0] != held {
		t.Fatalf("purged %v", p)
	}
	var purged swap.Record
	for _, x := range allJobs(j) {
		if x.Op == swap.OpPurge {
			purged = x
		}
	}
	if purged.Kind != swap.PurgeReleasedOriginal || purged.Purges != later || purged.By != "" || purged.NewFile.Size != 10 {
		t.Fatalf("purge journaled as %+v", purged)
	}
	got := r.state(rec.ID)
	if !got.Result.Replaced || got.Result.Sibling != orig || got.Result.HeldOriginal != held || got.DeleteOriginal == nil ||
		got.DeleteOriginal.By != "owner" || got.DeleteOriginal.Stopped != "" || got.State != StateDone {
		t.Fatalf("%+v %+v", got.Result, got.DeleteOriginal)
	}
	if list, err := r.w.KeptOriginals(); err != nil || len(list) != 0 {
		t.Fatalf("still listed: %v %+v", err, list)
	}
	items, _ := r.w.PurgePlan()
	for _, c := range items {
		if c.State == purge.Eligible {
			t.Errorf("left eligible: %+v", c)
		}
	}
}

// Every refusal says why in plain words and changes nothing.
func TestDeleteOriginalRefusals(t *testing.T) {
	cases := []struct {
		name string
		set  func(t *testing.T, r *rig, rec Record)
		want string
	}{
		{"seeding", func(t *testing.T, r *rig, rec Record) {
			if err := os.Link(rec.LocalPath, filepath.Join(r.scratch, "torrent.mkv")); err != nil {
				t.Fatal(err)
			}
		}, "2 links, probably still seeding"},
		{"probe refuses the exchange", func(t *testing.T, r *rig, rec Record) { r.mu.Lock(); r.caps.Exchange = false; r.mu.Unlock() },
			"refused the trial exchange"},
		{"no no-replace rename", func(t *testing.T, r *rig, rec Record) { r.mu.Lock(); r.caps.MoveNoReplace = false; r.mu.Unlock() },
			"no no-replace rename"},
		{"probe fails", func(t *testing.T, r *rig, rec Record) {
			r.mu.Lock()
			r.probeErr = errors.New("no answer")
			r.mu.Unlock()
		},
			"could not be probed"},
		{"original changed", func(t *testing.T, r *rig, rec Record) {
			if err := os.WriteFile(rec.LocalPath, make([]byte, 12), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "not the file the copy was made from"},
		{"another file of the same size and time", func(t *testing.T, r *rig, rec Record) { twinOver(t, rec.LocalPath) },
			"not the very file this copy was verified against"},
		{"other content under the same inode, size and time", func(t *testing.T, r *rig, rec Record) {
			id := *rec.VerifiedOriginal
			id.SampleHash = "sampled before a rewrite in place"
			rec.VerifiedOriginal = &id
			r.store.SaveFix(rec)
		}, "not the very file this copy was verified against"},
		{"fixed before the identity was kept", func(t *testing.T, r *rig, rec Record) {
			rec.VerifiedOriginal = nil
			r.store.SaveFix(rec)
		}, "verified before this release; analyse it again to delete its original"},
		{"original not read when verified", func(t *testing.T, r *rig, rec Record) {
			rec.VerifiedOriginal = &fsops.Identity{}
			r.store.SaveFix(rec)
		}, "could not be read, or was another file, when this copy was verified"},
		{"original gone", func(t *testing.T, r *rig, rec Record) { os.Rename(rec.LocalPath, rec.LocalPath+".moved") },
			"no longer there"},
		{"copy changed", func(t *testing.T, r *rig, rec Record) {
			if err := os.WriteFile(rec.Result.Sibling, []byte("another file"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "not the file that was published"},
		{"test not answered", func(t *testing.T, r *rig, rec Record) {
			rec.CanaryState = CanaryWaiting
			r.store.SaveFix(rec)
		}, "not answered yet"},
		{"test failed", func(t *testing.T, r *rig, rec Record) {
			rec.CanaryState = CanaryFailed
			r.store.SaveFix(rec)
		}, "did not pass"},
		{"not verified", func(t *testing.T, r *rig, rec Record) {
			rec.Result.Report.Checks[0].OK = false
			r.store.SaveFix(rec)
		}, "did not pass every check"},
		{"torrent client seeds from the library", func(t *testing.T, r *rig, rec Record) {
			r.mu.Lock()
			r.ps.SharedPath = func() *bool { b := true; return &b }()
			r.mu.Unlock()
		}, "a torrent client seeds from this library's files"},
		{"shared path unanswered", func(t *testing.T, r *rig, rec Record) { r.mu.Lock(); r.ps.SharedPath = nil; r.mu.Unlock() },
			"is not answered"},
		{"earlier exchange stopped", func(t *testing.T, r *rig, rec Record) {
			r.journal.(*memJournal).Save(swap.Record{JobID: swap.LaterReplaceJob(rec.JobID()), Op: swap.OpReplace,
				State: swap.StateConflict, Note: "library file differs"})
		}, "did not end cleanly (library file differs)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			openGate(t)
			r, _, sw, rec := keptRig(t)
			token := onlyKept(t, r.w).ConfirmToken
			tc.set(t, r, r.state(rec.ID))
			ko := onlyKept(t, r.w)
			if ko.Eligible || ko.ConfirmToken != "" || !strings.Contains(ko.Reason, tc.want) {
				t.Fatalf("listed as %+v, want the reason %q", ko, tc.want)
			}
			// The seeding reasons carry the hold code the Library filter reads; no other reason does.
			seeding := tc.name == "seeding" || tc.name == "torrent client seeds from the library" || tc.name == "shared path unanswered"
			if (ko.Hold == HoldSeeding) != seeding {
				t.Fatalf("hold %q for %s", ko.Hold, tc.name)
			}
			_, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner")
			var nd *NotDeletableError
			if !errors.As(err, &nd) || !errors.Is(err, ErrNotDeletable) || nd.FixID != rec.ID || !strings.Contains(nd.Reason, tc.want) {
				t.Fatalf("err %v", err)
			}
			if len(sw.replaces()) != 0 || len(sw.purges()) != 0 || r.state(rec.ID).DeleteOriginal != nil {
				t.Fatal("something was changed")
			}
		})
	}
}

// twinOver puts another file of the same size and modification time under p:
// only its inode tells the two apart.
func twinOver(t *testing.T, p string) {
	t.Helper()
	was, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	twin := p + ".twin"
	if err := os.WriteFile(twin, []byte(strings.Repeat("x", int(was.Size()))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(twin, was.ModTime(), was.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(twin, p); err != nil {
		t.Fatal(err)
	}
	if now, err := os.Stat(p); err != nil || now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime()) || os.SameFile(now, was) {
		t.Fatalf("not a twin: %v", err)
	}
}

// The original's identity is stored before the copy gets its name (so a crash
// during the publish keeps it), and only when the original was the same file
// before the copy was made and once it was verified. A fix whose original
// could not be followed still publishes its copy; the original then stays.
func TestTheOriginalIsRecordedWhenTheCopyIsVerified(t *testing.T) {
	for name, tc := range map[string]struct {
		identify func(read int, p string) (fsops.Identity, error) // nil = stat
		during   func(t *testing.T, orig string)                  // while the copy is made
		zero     bool
	}{
		"same file throughout": {},

		"another file of the same size and time during the fix": {during: twinOver, zero: true},
		"unreadable before the copy": {zero: true, identify: func(read int, p string) (fsops.Identity, error) {
			if read == 1 {
				return fsops.Identity{}, fsops.ErrUnsupported
			}
			return statIdentity(p)
		}},
		"unreadable after the copy": {zero: true, identify: func(read int, p string) (fsops.Identity, error) {
			if read == 2 {
				return fsops.Identity{}, fsops.ErrUnsupported
			}
			return statIdentity(p)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			openGate(t)
			r, _, _ := replaceRig(t, placement.SideBySide)
			target := r.film("A", 10)
			reads := 0 // by the attempt, one read after the other
			if tc.identify != nil {
				r.identify = func(p string) (fsops.Identity, error) {
					if p != target.ServerPath {
						return statIdentity(p)
					}
					reads++
					return tc.identify(reads, p)
				}
			}
			var atPublish Record
			r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
				if tc.during != nil {
					tc.during(t, j.Original)
				}
				publish := j.Publish
				j.Publish = func(id, partial, final string, verified fsops.Identity) (bool, error) {
					recs, _ := r.store.Fixes()
					atPublish = recs[0]
					return publish(id, partial, final, verified)
				}
				return verifiedRun(ctx, j)
			}
			r.start()
			r.enqueue(target)
			r.until("published side by side", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
			id := r.mustOneID()
			want := fsops.Identity{}
			if !tc.zero {
				want = statOrFail(t, target.ServerPath)
			}
			for when, rec := range map[string]Record{"before the publish": atPublish, "once done": r.state(id)} {
				if rec.VerifiedOriginal == nil || *rec.VerifiedOriginal != want {
					t.Fatalf("%s: recorded %+v, want %+v", when, rec.VerifiedOriginal, want)
				}
			}
			if _, err := r.w.Confirm(id); err != nil {
				t.Fatal(err)
			}
			if ko := onlyKept(t, r.w); ko.Eligible == tc.zero {
				t.Fatalf("%+v", ko)
			}
		})
	}
}

// A copy that replaces its original at once records none: its exchange has
// the original's identity in the journal.
func TestAReplaceRecordsNoOriginalToDelete(t *testing.T) {
	openGate(t)
	r, _, _ := replaceRig(t, placement.ReplaceKeep)
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("replaced", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	if rec := r.state(r.mustOneID()); !rec.Result.Replaced || rec.VerifiedOriginal != nil {
		t.Fatalf("%+v %+v", rec.Result, rec.VerifiedOriginal)
	}
}

// A token that is not the film's as it is now, an unknown fix, a fix that is
// not kept as both, something playing, a purge running: refused, nothing
// changed.
func TestDeleteOriginalRequestRefusals(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	token := onlyKept(t, r.w).ConfirmToken
	ctx := context.Background()
	if _, err := r.w.DeleteOriginals(ctx, map[string]string{rec.ID: "stale"}, "owner"); !errors.Is(err, ErrOriginalsChanged) {
		t.Fatalf("stale token: %v", err)
	}
	if _, err := r.w.DeleteOriginals(ctx, map[string]string{}, "owner"); !errors.Is(err, ErrOriginalsChanged) {
		t.Fatalf("empty list: %v", err)
	}
	if _, err := r.w.DeleteOriginals(ctx, map[string]string{"nope": token}, "owner"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown fix: %v", err)
	}
	r.playing.Store(true)
	run, err := r.w.DeleteOriginals(ctx, map[string]string{rec.ID: token}, "owner")
	if !errors.Is(err, ErrPurgeWaiting) || run.Waiting == nil {
		t.Fatalf("playing: %v %+v", err, run)
	}
	r.playing.Store(false)
	r.w.purging.Lock()
	if _, err := r.w.DeleteOriginals(ctx, map[string]string{rec.ID: token}, "owner"); !errors.Is(err, ErrPurgeRunning) {
		t.Fatalf("purge running: %v", err)
	}
	r.w.purging.Unlock()
	if len(sw.replaces()) != 0 || r.state(rec.ID).DeleteOriginal != nil {
		t.Fatal("something was changed")
	}

	// Done: a second request finds the copy already in the original's place.
	if _, err := r.w.DeleteOriginals(ctx, map[string]string{rec.ID: token}, "owner"); err != nil {
		t.Fatal(err)
	}
	var nd *NotDeletableError
	if _, err := r.w.DeleteOriginals(ctx, map[string]string{rec.ID: token}, "owner"); !errors.As(err, &nd) ||
		!strings.Contains(nd.Reason, "already holds the original's name") {
		t.Fatalf("second request: %v", err)
	}
}

// A conflict at the exchange: nothing overwritten, the request stops for
// good with the reason, nothing is due for the purge.
func TestDeleteOriginalConflictStops(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	sw.replace = func(p swap.Record) (swap.Record, error) {
		p.State, p.Note = swap.StateConflict, "library file differs from the planned original"
		return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
	}
	token := onlyKept(t, r.w).ConfirmToken
	run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Films) != 1 || run.Films[0].Outcome != DeleteConflict || run.StopCode != PurgeStopConflict ||
		!strings.Contains(run.Stopped, "Nothing in the library was overwritten") || run.Purge != nil {
		t.Fatalf("%+v", run)
	}
	got := r.state(rec.ID)
	if got.Result.Replaced || got.DeleteOriginal == nil || got.DeleteOriginal.Stopped == "" {
		t.Fatalf("%+v %+v", got.Result, got.DeleteOriginal)
	}
	if len(sw.purges()) != 0 {
		t.Fatal("purged after a conflict")
	}
	if ko := onlyKept(t, r.w); ko.Eligible || !strings.Contains(ko.Reason, "a person looks at it first") {
		t.Fatalf("%+v", ko)
	}
}

// The purge could not remove the held original now (a link appeared): the
// film reads held, and the automatic purge removes it at the next quiet
// moment although the library gave no purge consent; its journal says who
// asked.
func TestDeleteOriginalHeldThenRemovedAutomatically(t *testing.T) {
	openGate(t)
	r, j, sw, rec := keptRig(t)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		return swap.Record{}, fmt.Errorf("%w: %s reports 2 links", swap.ErrPurgeDelayed, p.Path)
	}
	token := onlyKept(t, r.w).ConfirmToken
	run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	held := r.state(rec.ID).Result.HeldOriginal
	if len(run.Films) != 1 || run.Films[0].Outcome != DeleteHeld || run.Removed != 0 || !strings.Contains(run.Films[0].Note, "next quiet moment") {
		t.Fatalf("%+v", run)
	}
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("the held original is gone: %v", err)
	}

	sw.mu.Lock()
	sw.purge = nil
	sw.mu.Unlock()
	if r.ps.AutoPurge {
		t.Fatal("the rig's library gave the purge consent")
	}
	runs := r.w.autoPurgeTurn(context.Background())
	if len(runs) != 1 || runs[0].Removed != 1 || runs[0].Consent != nil || runs[0].Root != filepath.Clean(r.root) {
		t.Fatalf("%+v", runs)
	}
	if _, err := os.Lstat(held); !os.IsNotExist(err) {
		t.Fatalf("not removed: %v", err)
	}
	var by string
	for _, x := range allJobs(j) {
		if x.Op == swap.OpPurge && x.State == swap.StateDone {
			by = x.By
		}
	}
	if by != ReleasedBy {
		t.Fatalf("journaled by %q", by)
	}
	if r.w.anyReleased() {
		t.Error("an automatic turn would still read the plan for a removed original")
	}
	// Nothing else on a library without the consent is ever acted on.
	if runs := r.w.autoPurgeTurn(context.Background()); len(runs) != 0 {
		t.Fatalf("%+v", runs)
	}
}

// An undo after the exchange (while the original is held) puts the original
// back, and the held name is then never purged.
func TestDeleteOriginalUndoneBeforeThePurge(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		return swap.Record{}, fmt.Errorf("%w: %s reports 2 links", swap.ErrPurgeDelayed, p.Path)
	}
	token := onlyKept(t, r.w).ConfirmToken
	if _, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner"); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(time.Minute)
	if _, _, err := r.w.Undo(rec.ID); err != nil {
		t.Fatal(err)
	}
	if readFile(t, rec.LocalPath) != string(make([]byte, 10)) {
		t.Fatal("the original is not back under its name")
	}
	items, _ := r.w.PurgePlan()
	for _, c := range items {
		if c.State == purge.Eligible {
			t.Errorf("eligible after the undo: %+v", c)
		}
	}
}

func allJobs(j *memJournal) []swap.Record {
	out, _ := j.Jobs(1<<20, "")
	return out
}

// keptToken changes with either file, the fix and its publication.
func TestKeptTokenNamesTheFilm(t *testing.T) {
	pub := swap.Record{JobID: "f-1", Path: "/l/a.mkv", NewFile: fsops.Identity{Inode: 1, Size: 2}}
	orig := fsops.Identity{Inode: 3, Size: 4}
	base := keptToken("f", pub, orig)
	o2 := orig
	o2.MTimeNanos++
	p2 := pub
	p2.NewFile.Inode++
	for name, got := range map[string]string{"original": keptToken("f", pub, o2), "copy": keptToken("f", p2, orig),
		"fix": keptToken("g", pub, orig)} {
		if got == base {
			t.Errorf("the token does not change with the %s", name)
		}
	}
	if OriginalsToken([]KeptOriginal{{FixID: "f", Eligible: false, ConfirmToken: "x"}}) != "" {
		t.Error("a list of no eligible film has a token")
	}
}

// keptTwo is keptRig with a second film B kept as both, its test answered.
func keptTwo(t *testing.T) (*rig, *fakeSwapper, Record, Record) {
	t.Helper()
	r, _, sw, a := keptRig(t)
	r.enqueue(r.film("B", 10))
	var b Record
	r.until("B published side by side", func() bool {
		recs, _ := r.store.Fixes()
		for _, x := range recs {
			if x.SourceID == "src-B" && x.State == StateDone {
				b = x
				return true
			}
		}
		return false
	})
	if b.CanaryStatus() == CanaryWaiting {
		if _, err := r.w.Confirm(b.ID); err != nil {
			t.Fatal(err)
		}
	}
	return r, sw, a, r.state(b.ID)
}

// Playback that starts while the copy takes the original's name: the purge
// right after is not made (the idle rule is asked again before the first
// unlink), the original stays held and due, and the automatic purge removes
// it once it is quiet for the full quiet period (QuietTurns checks in a row:
// the run saw playback).
func TestDeleteOriginalPlaybackDuringTheExchangePurgesNothing(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	sw.replace = func(p swap.Record) (swap.Record, error) {
		got, err := exchangeOnDisk(p)
		r.playing.Store(true) // playback starts during the exchange
		return got, err
	}
	token := onlyKept(t, r.w).ConfirmToken
	run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	held := r.state(rec.ID).Result.HeldOriginal
	if len(run.Films) != 1 || run.Films[0].Outcome != DeleteHeld || run.Purge != nil || run.Removed != 0 ||
		run.StopCode != PurgeStopPlaying || run.Waiting == nil || !strings.Contains(run.Stopped, "next quiet moment") {
		t.Fatalf("%+v", run)
	}
	if len(sw.purges()) != 0 {
		t.Fatalf("purged while something plays: %v", sw.purges())
	}
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("the held original is gone: %v", err)
	}
	r.playing.Store(false)
	if runs := r.w.autoPurgeTurn(context.Background()); len(runs) != 0 {
		t.Fatalf("purged one quiet check after playback: %+v", runs)
	}
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("the held original is gone after one quiet check: %v", err)
	}
	if runs := r.w.autoPurgeTurn(context.Background()); len(runs) != 1 || runs[0].Removed != 1 {
		t.Fatalf("%+v", runs)
	}
}

// A request whose second film stops at a conflict purges nothing, not even
// the first film's held original: a conflict ends the run without a purge.
// The first film's original stays held and due for the automatic purge.
func TestDeleteOriginalStopAfterAnExchangePurgesNothing(t *testing.T) {
	openGate(t)
	r, sw, a, b := keptTwo(t)
	list, err := r.w.KeptOriginals()
	if err != nil || len(list) != 2 || !list[0].Eligible || !list[1].Eligible {
		t.Fatalf("%v %+v", err, list)
	}
	want := map[string]string{}
	for _, k := range list {
		want[k.FixID] = k.ConfirmToken
	}
	first := a.ID
	if b.ID < a.ID {
		first = b.ID
	}
	sw.replace = func(p swap.Record) (swap.Record, error) {
		if len(sw.replaces()) == 1 {
			return exchangeOnDisk(p)
		}
		p.State, p.Note = swap.StateConflict, "library file differs from the planned original"
		return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
	}
	run, err := r.w.DeleteOriginals(context.Background(), want, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Films) != 2 || run.Films[0].FixID != first || run.Films[0].Outcome != DeleteHeld ||
		run.Films[1].Outcome != DeleteConflict || run.StopCode != PurgeStopConflict || run.Purge != nil || run.Removed != 0 {
		t.Fatalf("%+v", run)
	}
	if len(sw.purges()) != 0 {
		t.Fatalf("purged after a conflict: %v", sw.purges())
	}
	held := r.state(first).Result.HeldOriginal
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("the held original is gone: %v", err)
	}
}

// The service stopped between the exchange and the save of its outcome: the
// journal holds the exchange done, the fix still reads not replaced. The next
// automatic turn carries the outcome into the fix and removes the held
// original, as it would have after a clean save.
func TestDeleteOriginalExchangeTheFixMissedIsHealed(t *testing.T) {
	openGate(t)
	r, j, sw, rec := keptRig(t)
	ko := onlyKept(t, r.w)
	rec.DeleteOriginal = &DeleteOriginal{At: r.clk.Now(), By: "owner"}
	if err := r.store.SaveFix(rec); err != nil {
		t.Fatal(err)
	}
	later := swap.LaterReplaceJob(rec.JobID())
	got, err := sw.Replace(later, rec.LocalPath, ko.Copy, statOrFail(t, rec.LocalPath), statOrFail(t, ko.Copy))
	if err != nil || got.State != swap.StateDone {
		t.Fatalf("%+v %v", got, err)
	}
	if r.state(rec.ID).Result.Replaced {
		t.Fatal("the rig saved the outcome")
	}
	held, _ := swap.Names(rec.LocalPath, later)
	runs := r.w.autoPurgeTurn(context.Background())
	if len(runs) != 1 || runs[0].Removed != 1 || runs[0].Consent != nil {
		t.Fatalf("%+v", runs)
	}
	fixed := r.state(rec.ID)
	if !fixed.Result.Replaced || fixed.Result.HeldOriginal != held || fixed.Result.Sibling != rec.LocalPath ||
		fixed.DeleteOriginal == nil || fixed.DeleteOriginal.Stopped != "" {
		t.Fatalf("%+v %+v", fixed.Result, fixed.DeleteOriginal)
	}
	if _, err := os.Lstat(held); !os.IsNotExist(err) {
		t.Fatalf("not removed: %v", err)
	}
	if x := j.get(later); x.State != swap.StateDone {
		t.Fatalf("journal %+v", x)
	}
}

func statOrFail(t *testing.T, p string) fsops.Identity {
	t.Helper()
	id, err := statIdentity(p)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// On a library with the purge consent, an original a person asked to delete
// that the automatic purge removes later is still journaled as that person's
// request, not as the library's standing consent.
func TestDeleteOriginalOnAConsentLibraryIsJournaledAsAsked(t *testing.T) {
	openGate(t)
	r, j, sw, rec := keptRig(t)
	sw.purge = func(p swap.Record) (swap.Record, error) {
		return swap.Record{}, fmt.Errorf("%w: %s reports 2 links", swap.ErrPurgeDelayed, p.Path)
	}
	token := onlyKept(t, r.w).ConfirmToken
	if _, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner"); err != nil {
		t.Fatal(err)
	}
	sw.mu.Lock()
	sw.purge = nil
	sw.mu.Unlock()
	r.consent(true)
	if runs := r.w.autoPurgeTurn(context.Background()); len(runs) != 1 || runs[0].Removed != 1 || runs[0].Consent == nil {
		t.Fatalf("%+v", runs)
	}
	var by string
	for _, x := range allJobs(j) {
		if x.Op == swap.OpPurge && x.State == swap.StateDone {
			by = x.By
		}
	}
	if by != ReleasedBy {
		t.Fatalf("journaled by %q", by)
	}
}
