package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// openGate has the replace gate open for one test, as a release has it.
func openGate(t *testing.T) { gate(t, true) }

// shutGate shuts it for one test (the unexported hook; no shipped code sets it).
func shutGate(t *testing.T) { gate(t, false) }

func gate(t *testing.T, open bool) {
	t.Helper()
	was := replaceGateShutForTests
	replaceGateShutForTests = !open
	t.Cleanup(func() { replaceGateShutForTests = was })
}

// verifiedRun stands in for fix.Run from the point the copy is verified: the
// partial beside the copy's final name (the original's own name for a
// replace job, copy.mkv otherwise), then the job's publisher.
func verifiedRun(_ context.Context, j fix.Job) (fix.Result, error) {
	final := filepath.Join(filepath.Dir(j.Original), "copy.mkv")
	if j.Replace {
		final = j.Original
	}
	partial, err := fix.PartialPath(final, j.ID)
	if err != nil {
		return fix.Result{}, err
	}
	if err := os.WriteFile(partial, []byte("the verified copy"), 0o644); err != nil {
		return fix.Result{}, err
	}
	res := fix.Result{Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}
	var verified fsops.Identity
	if j.Replace {
		if verified, err = statIdentity(partial); err != nil {
			return fix.Result{}, err
		}
	}
	if j.BeforePublish != nil {
		if err := j.BeforePublish(fix.Candidate{Sibling: final, Partial: partial, Report: res.Report}); err != nil {
			os.Remove(partial)
			return res, err
		}
	}
	if _, err := j.Publish(j.ID, partial, final, verified); err != nil {
		var kept *fix.KeptError
		if errors.As(err, &kept) {
			res.KeptCopy = kept.Copy
		} else {
			os.Remove(partial)
		}
		return res, err
	}
	res.Sibling, res.Replaced = final, j.Replace
	return res, nil
}

// publishOnDisk publishes as swap.Swapper.PublishSibling does on a root with
// a no-replace rename, journaling the copy's identity.
func publishOnDisk(p swap.Record) (swap.Record, error) {
	id, err := statIdentity(p.Converted)
	if err != nil {
		return p, err
	}
	p.NewFile = id
	if err := os.Rename(p.Converted, p.Path); err != nil {
		return p, err
	}
	p.State = swap.StateDone
	return p, nil
}

// replaceRig is a worker on a library with preset p, a probe that allows the
// exchange, and a journal over a fake swapper that renames.
func replaceRig(t *testing.T, p placement.Preset) (*rig, *memJournal, *fakeSwapper) {
	t.Helper()
	r := newRig(t)
	r.ps.Preset, r.ps.SharedPath = p, new(bool)
	r.caps = fsops.Capabilities{Exchange: true, MoveNoReplace: true, LinkNoReplace: true}
	j := newMemJournal()
	sw := &fakeSwapper{j: j, publish: publishOnDisk, resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	r.journal, r.swapper, r.run = j, sw, verifiedRun
	return r, j, sw
}

// linkSeed gives a film's original the second link a torrent client holds, so
// that a `wait for one link` library copies it side by side first.
func (r *rig) linkSeed(tg Target) (seed string) {
	r.t.Helper()
	seed = filepath.Join(r.scratch, "torrent-"+filepath.Base(tg.ServerPath))
	if err := os.Link(tg.ServerPath, seed); err != nil {
		r.t.Fatal(err)
	}
	return seed
}

// waitsBeside runs the fix of a film that seeds when its turn comes, and ends its
// seeding once the copy is published side by side.
func (r *rig) waitsBeside(name string) (id string, tg Target) {
	r.t.Helper()
	tg = r.film(name, 10)
	seed := r.linkSeed(tg)
	r.enqueue(tg)
	r.until("published", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	if err := os.Remove(seed); err != nil {
		r.t.Fatal(err)
	}
	return r.mustOneID(), tg
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%s: %v", p, err)
	}
	return string(b)
}

// While the gate is shut a replace preset acts on
// nothing, whatever the probe says, and nothing reaches the exchange.
func TestReplaceStaysShutWithoutTheGate(t *testing.T) {
	for _, p := range []placement.Preset{placement.ReplaceKeep, placement.WaitOneLink} {
		t.Run(string(p), func(t *testing.T) {
			shutGate(t)
			r, _, sw := replaceRig(t, p)
			r.start()
			res := r.enqueue(r.film("A", 10))
			if res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefusePreset {
				t.Fatalf("%+v", res)
			}
			if len(sw.replaces()) != 0 || r.jobCount() != 0 {
				t.Fatal("a replace ran behind the shut gate")
			}
		})
	}
}

// A library whose probe refused the exchange is refused with the reason,
// never silently placed side by side.
func TestReplaceRefusedWhereTheProbeRefusesTheExchange(t *testing.T) {
	openGate(t)
	r, _, _ := replaceRig(t, placement.ReplaceKeep)
	r.caps.Exchange = false
	r.start()
	res := r.enqueue(r.film("A", 10))
	if res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseFilesystem ||
		!strings.Contains(res.Refused[0].Reason, "keep both") {
		t.Fatalf("%+v", res)
	}
}

// replace, keep seeding: the copy takes the original's name by the journaled
// exchange, the original is held under its hidden name, and the undo puts it
// back.
func TestReplacePublishesByExchangeAndUndoes(t *testing.T) {
	openGate(t)
	r, j, sw := replaceRig(t, placement.ReplaceKeep)
	r.start()
	target := r.film("A", 10)
	orig := target.ServerPath
	before, _ := statIdentity(orig)
	r.enqueue(target)
	r.until("replaced", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	rec := r.state(r.mustOneID())

	jobs := r.jobsSeen()
	if !jobs[0].Replace {
		t.Fatal("the job was not a replace")
	}
	reps := sw.replaces()
	if len(reps) != 1 || reps[0].JobID != rec.JobID() || reps[0].Path != orig || reps[0].Original.Inode != before.Inode ||
		reps[0].Original.Size != before.Size {
		t.Fatalf("exchange asked as %+v, want the original read before the copy (%+v)", reps, before)
	}
	wantPartial, _ := fix.PartialPath(orig, rec.JobID())
	if reps[0].Converted != wantPartial {
		t.Fatalf("partial %q, want %q", reps[0].Converted, wantPartial)
	}
	// The exchange was asked to find the copy as it was verified (now under
	// the original's name).
	if now, err := statIdentity(orig); err != nil || reps[0].NewFile == (fsops.Identity{}) || !reps[0].NewFile.Same(now) {
		t.Fatalf("exchange expected copy %+v, the copy is %+v %v", reps[0].NewFile, now, err)
	}
	held, _ := swap.Names(orig, rec.JobID())
	if !rec.Result.Replaced || rec.Result.Sibling != orig || rec.Result.HeldOriginal != held || !rec.Canary || rec.LaterReplace != nil {
		t.Fatalf("result %+v record %+v", rec.Result, rec)
	}
	if readFile(t, orig) != "the verified copy" || readFile(t, held) != string(make([]byte, 10)) {
		t.Fatal("the files are not where a replace puts them")
	}
	if got := j.get(rec.JobID()); got.Op != swap.OpReplace || got.State != swap.StateDone {
		t.Fatalf("journal %+v", got)
	}

	r.clk.Advance(time.Minute)
	undone, u, err := r.w.Undo(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if undone.State != StateUndone || u.Op != swap.OpUndoReplace || u.Undoes != rec.JobID() {
		t.Fatalf("%+v %+v", undone, u)
	}
	if readFile(t, orig) != string(make([]byte, 10)) || readFile(t, swap.UndoneName(orig, rec.JobID())) != "the verified copy" {
		t.Fatal("the undo did not put the original back and hide the copy")
	}
	if _, err := os.Lstat(held); !os.IsNotExist(err) {
		t.Fatalf("the held name is still there: %v", err)
	}
}

// A conflict at the exchange fails the fix, says nothing was overwritten and
// where the copy was set aside; it is never attempted again.
func TestReplaceConflictKeepsTheCopyAside(t *testing.T) {
	openGate(t)
	r, _, sw := replaceRig(t, placement.ReplaceKeep)
	sw.replace = func(p swap.Record) (swap.Record, error) {
		if err := os.Rename(p.Converted, p.Quarantine); err != nil {
			return p, err
		}
		p.State, p.Note = swap.StateConflict, "library file differs from the planned original; converted file moved to "+p.Quarantine
		return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
	}
	r.start()
	target := r.film("A", 10)
	r.enqueue(target)
	r.until("failed", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateFailed })
	rec := r.state(r.mustOneID())
	_, quarantine := swap.Names(target.ServerPath, rec.JobID())
	if rec.Result == nil || rec.Result.KeptCopy != quarantine || !strings.Contains(rec.Error, "Nothing in the library was overwritten") ||
		!strings.Contains(rec.Error, "left at "+quarantine) || strings.Count(rec.Error, quarantine) != 1 || !rec.PlacementBegun {
		t.Fatalf("%q %+v", rec.Error, rec.Result)
	}
	if readFile(t, target.ServerPath) != string(make([]byte, 10)) || readFile(t, quarantine) != "the verified copy" {
		t.Fatal("files moved")
	}
	r.clk.Advance(analysisCheck)
	if r.jobCount() != 1 {
		t.Fatalf("attempted again: %d", r.jobCount())
	}
}

// A replace the journal holds unfinished at start is resumed, and the fix
// that crash left running reads done, replaced.
func TestReplayCarriesAReplaceIntoItsFix(t *testing.T) {
	openGate(t)
	r, j, sw := replaceRig(t, placement.ReplaceKeep)
	target := r.film("A", 10)
	orig := target.ServerPath
	partial, _ := fix.PartialPath(orig, "a-1")
	held, quarantine := swap.Names(orig, "a-1")
	rec := Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: orig, LocalPath: orig, Remedy: RemedyP7MELToP81,
		State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Partial: partial,
		AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime,
		Candidate: &fix.Candidate{Sibling: orig, Partial: partial, Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}}
	r.store.SaveFix(rec)
	j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, Path: orig, Converted: partial, Retention: held, Quarantine: quarantine,
		State: swap.StateExchanged})
	sw.resume = func(p swap.Record) (swap.Record, error) { p.State = swap.StateDone; return p, nil }
	r.start()
	r.until("done", func() bool { return r.state("a").State == StateDone })
	got := r.state("a")
	if got.Result == nil || !got.Result.Replaced || got.Result.HeldOriginal != held || got.Result.Sibling != orig ||
		got.Result.LeftoverPartial != "" || got.Result.Report.OK() == false {
		t.Fatalf("%+v", got.Result)
	}
}

// A restart that finds another file under the film's name after a replace ends
// the fix failed, with the original's place in its error, whether the crash
// left the fix running or the fix already read done (only the journal write
// after the exchange had failed). A copy found under the film's name leaves the
// fix done, saying where its original may be. Any other conflict leaves a done
// fix alone.
func TestReplayTellsTheFixWhereTheOriginalIs(t *testing.T) {
	atPartial := func(p swap.Record) string { return p.Converted }
	atHeld := func(p swap.Record) string { return p.Retention }
	nowhere := func(swap.Record) string { return "" }
	for name, c := range map[string]struct {
		state  State
		why    string
		want   State
		at     func(swap.Record) string // the journal's OriginalAt
		unsure bool
	}{
		"running":                    {StateRunning, swap.CopyUnconfirmed, StateFailed, atPartial, false},
		"done":                       {StateDone, swap.CopyUnconfirmed, StateFailed, atPartial, false},
		"done, copy still published": {StateDone, swap.OriginalNotParked, StateDone, nowhere, true},
		"done, copy still published, the held name unreadable": {StateDone, swap.OriginalUnread, StateDone, atHeld, true},
	} {
		t.Run(name, func(t *testing.T) {
			openGate(t)
			r, j, sw := replaceRig(t, placement.ReplaceKeep)
			target := r.film("A", 10)
			orig := target.ServerPath
			partial, _ := fix.PartialPath(orig, "a-1")
			held, quarantine := swap.Names(orig, "a-1")
			if err := os.WriteFile(partial, []byte("the original"), 0o644); err != nil {
				t.Fatal(err)
			}
			rec := Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: orig, LocalPath: orig, Remedy: RemedyP7MELToP81,
				State: c.state, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now}
			if c.state == StateDone {
				rec.Result = &fix.Result{Sibling: orig, Replaced: true, HeldOriginal: held}
			} else {
				rec.Partial = partial
			}
			r.store.SaveFix(rec)
			j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, Path: orig, Converted: partial, Retention: held, Quarantine: quarantine,
				State: swap.StatePlanned})
			sw.resume = func(p swap.Record) (swap.Record, error) {
				p.State, p.Note = swap.StateConflict, c.why+"; nothing was touched, the original is at "+p.Converted
				p.OriginalAt, p.OriginalUnsure = c.at(p), c.unsure
				j.Save(p)
				return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
			}
			r.start()
			r.w.Replay()
			got := r.state("a")
			if got.State != c.want || got.PlacementBegun != (c.want == StateFailed) {
				t.Fatalf("%s %q, placement begun %v", got.State, got.Error, got.PlacementBegun)
			}
			if c.want == StateDone {
				// No held original: nobody recognised it under that name.
				res := got.Result
				if !res.Replaced || res.Sibling != orig || res.HeldOriginal != "" ||
					res.OriginalAt != c.at(j.get("a-1")) || res.OriginalUnsure != c.unsure || got.Error != "" {
					t.Fatalf("%+v %q", res, got.Error)
				}
				return
			}
			if !strings.Contains(got.Error, "the original is at "+partial) {
				t.Fatalf("the fix does not say where the original is: %q", got.Error)
			}
			res := got.Result
			if res == nil || res.OriginalAt != partial || res.OriginalUnsure {
				t.Fatalf("the result does not say where the original is: %+v", res)
			}
			if res.KeptCopy != "" || res.Sibling != "" || res.Replaced || res.HeldOriginal != "" {
				t.Fatalf("the fix still names a copy: %+v", res)
			}
			r.refusesRetry("a", "the original is at "+partial)
			if readFile(t, partial) != "the original" {
				t.Fatal("the original was discarded as a leftover")
			}
		})
	}
}

// The original was parked, the final save failed and the film was replaced or
// moved away since: the fix ends failed, keeps the held name as the original's
// place, says it in its error, and claims neither that the copy was not
// published nor that nothing was overwritten. A conflict that does not know
// where the original is clears the name.
func TestReplayKeepsWhereTheOriginalIsHeld(t *testing.T) {
	for name, c := range map[string]struct {
		state State
		why   string
		held  bool
	}{
		"done, imported over":      {StateDone, swap.CopyOverwritten, true},
		"done, moved away":         {StateDone, swap.CopyUnread + " (no such file)", true},
		"running, imported over":   {StateRunning, swap.CopyOverwritten, true},
		"done, original not found": {StateDone, swap.NeitherMatches, false},
	} {
		t.Run(name, func(t *testing.T) {
			openGate(t)
			r, j, sw := replaceRig(t, placement.ReplaceKeep)
			target := r.film("A", 10)
			orig := target.ServerPath
			partial, _ := fix.PartialPath(orig, "a-1")
			held, quarantine := swap.Names(orig, "a-1")
			if err := os.WriteFile(held, []byte("the original"), 0o644); err != nil {
				t.Fatal(err)
			}
			rec := Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: orig, LocalPath: orig, Remedy: RemedyP7MELToP81,
				State: c.state, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now}
			if c.state == StateDone {
				rec.Result = &fix.Result{Sibling: orig, Replaced: true, HeldOriginal: held}
			} else {
				rec.Partial = partial
			}
			r.store.SaveFix(rec)
			j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, Path: orig, Converted: partial, Retention: held, Quarantine: quarantine,
				State: swap.StateExchanged})
			sw.resume = func(p swap.Record) (swap.Record, error) {
				p.State, p.Note = swap.StateConflict, c.why+"; nothing was touched"
				if c.held {
					p.Note += ", the original is at " + p.Retention
					p.OriginalAt = p.Retention
				} else {
					p.Note += "; the original may be at " + p.Retention + ", which could not be read (input/output error)"
					p.OriginalAt, p.OriginalUnsure = p.Retention, true
				}
				return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
			}
			r.start()
			r.w.Replay()
			got := r.state("a")
			if got.State != StateFailed || got.Result == nil || got.Result.Replaced || got.Result.Sibling != "" || got.Result.KeptCopy != "" {
				t.Fatalf("%s %q %+v", got.State, got.Error, got.Result)
			}
			if !c.held {
				if got.Result.HeldOriginal != "" {
					t.Fatalf("an original nobody found is named: %+v", got.Result)
				}
				if got.Result.OriginalAt != held || !got.Result.OriginalUnsure {
					t.Fatalf("the result does not say where to look: %+v", got.Result)
				}
				r.refusesRetry("a", "the original may be at "+held)
				return
			}
			if got.Result.HeldOriginal != held || !strings.Contains(got.Error, "the original is at "+held) ||
				!strings.HasPrefix(got.Error, "the replace did not end cleanly: "+c.why) {
				t.Fatalf("the fix lost where its original is: %+v %q", got.Result, got.Error)
			}
			for _, claim := range []string{"the copy was not published", "Nothing in the library was overwritten", "tries the publish again"} {
				if strings.Contains(got.Error, claim) {
					t.Fatalf("%q claims %q", got.Error, claim)
				}
			}
			r.refusesRetry("a", held)
		})
	}
}

// Copy now, replace after seeding: on `wait for one link` the copy goes side
// by side while the original has another link; two scans in a row at one
// link, an hour apart, then the answered test, and the copy takes the
// original's place. The undo then undoes that replace.
func TestReplaceAfterSeeding(t *testing.T) {
	openGate(t)
	r, j, sw := replaceRig(t, placement.WaitOneLink)
	r.start()
	target := r.film("A", 10)
	orig := target.ServerPath
	seed := filepath.Join(r.scratch, "torrent-A.mkv") // a torrent client's link
	if err := os.Link(orig, seed); err != nil {
		t.Fatal(err)
	}
	r.enqueue(target)
	r.until("published side by side", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	id := r.mustOneID()
	rec := r.state(id)
	sibling := filepath.Join(filepath.Dir(orig), "copy.mkv")
	if rec.Result.Replaced || rec.Result.Sibling != sibling || rec.LaterReplace == nil || rec.LaterReplace.Links != 2 ||
		len(sw.replaces()) != 0 || r.jobsSeen()[0].Replace {
		t.Fatalf("not side by side first: %+v %+v", rec.Result, rec.LaterReplace)
	}
	if readFile(t, orig) != string(make([]byte, 10)) {
		t.Fatal("the original was touched while seeding")
	}

	ctx := context.Background()
	turn := func() []string { r.clk.Advance(placement.LinkScanEvery); return r.w.laterReplaceTurn(ctx) }
	lr := func() LaterReplace { return *r.state(id).LaterReplace }

	if got := turn(); got != nil || lr().SingleLinkScans != 0 || !strings.Contains(lr().Note, "2 links") {
		t.Fatalf("seeding: %v %+v", got, lr())
	}
	os.Remove(seed) // seeding ended
	if got := turn(); got != nil || lr().SingleLinkScans != 1 {
		t.Fatalf("first scan at one link: %v %+v", got, lr())
	}
	if got := r.w.laterReplaceTurn(ctx); got != nil || lr().SingleLinkScans != 1 {
		t.Fatalf("a scan within the hour counted: %+v", lr())
	}
	if got := turn(); got != nil || lr().SingleLinkScans != 2 || !strings.Contains(lr().Note, "test") {
		t.Fatalf("due, but the test is not answered: %v %+v", got, lr())
	}
	if _, err := r.w.Confirm(id); err != nil {
		t.Fatal(err)
	}
	r.playing.Store(true)
	if got := turn(); got != nil || !strings.Contains(lr().Note, "nothing plays") {
		t.Fatalf("replaced while something plays: %v %+v", got, lr())
	}
	r.playing.Store(false)
	if got := turn(); len(got) != 1 || got[0] != id {
		t.Fatalf("not replaced: %v %+v", got, r.state(id).LaterReplace)
	}

	rec = r.state(id)
	later := swap.LaterReplaceJob(rec.JobID())
	held, _ := swap.Names(orig, later)
	reps := sw.replaces()
	if len(reps) != 1 || reps[0].JobID != later || reps[0].Path != orig || reps[0].Converted != sibling {
		t.Fatalf("exchange %+v", reps)
	}
	// The exchange was asked to find the copy its publication journaled
	// (now under the original's name).
	if now, err := statIdentity(orig); err != nil || reps[0].NewFile == (fsops.Identity{}) || !reps[0].NewFile.Same(now) {
		t.Fatalf("exchange expected copy %+v, the copy is %+v %v", reps[0].NewFile, now, err)
	}
	if !rec.Result.Replaced || rec.Result.Sibling != orig || rec.Result.HeldOriginal != held || rec.LaterReplace != nil {
		t.Fatalf("%+v %+v", rec.Result, rec.LaterReplace)
	}
	if readFile(t, orig) != "the verified copy" || readFile(t, held) != string(make([]byte, 10)) {
		t.Fatal("files not replaced")
	}
	if turn(); len(sw.replaces()) != 1 {
		t.Fatal("a second exchange")
	}

	undone, u, err := r.w.Undo(id)
	if err != nil {
		t.Fatal(err)
	}
	if undone.State != StateUndone || u.Op != swap.OpUndoReplace || u.Undoes != later {
		t.Fatalf("%+v %+v", undone, u)
	}
	if readFile(t, orig) != string(make([]byte, 10)) || readFile(t, swap.UndoneName(orig, later)) != "the verified copy" {
		t.Fatal("the undo did not restore the original")
	}
	if got := j.get(later); got.State != swap.StateDone {
		t.Fatalf("journal %+v", got)
	}
}

// `wait for one link` decides film by film at its turn
// (docs/decisions/2026-12-22-replace-per-film-by-seeding.md): one that is not
// seeding is exchanged at once, with nothing left to wait for; one that seeds, or
// that nothing can tell about, gets its copy side by side and waits, with the
// answer that was read. `replace, keep seeding` exchanges whatever the answer,
// and asks nobody.
func TestReplaceIsDecidedPerFilmBySeeding(t *testing.T) {
	links := func(n uint64) func(string) (fsops.Identity, error) {
		return func(p string) (fsops.Identity, error) {
			id, err := statIdentity(p)
			id.Links = n
			return id, err
		}
	}
	hint := func(seeding.File) seeding.Answer {
		return seeding.Answer{State: seeding.Seeding, Source: seeding.SourceQBittorrentHint, Reason: "may still be seeding: Pack"}
	}
	for name, c := range map[string]struct {
		preset placement.Preset
		links  uint64
		member uint64 // the disks' own count; 0 = no such reading
		says   func(seeding.File) seeding.Answer
		atOnce bool
		note   string
	}{
		"one link":                             {preset: placement.WaitOneLink, links: 1, atOnce: true},
		"another link":                         {preset: placement.WaitOneLink, links: 2, note: "2 links"},
		"another link only the disks show":     {preset: placement.WaitOneLink, links: 1, member: 2, note: "2 links"},
		"link count unknown":                   {preset: placement.WaitOneLink, note: "not known"},
		"qBittorrent: stopped, another link":   {preset: placement.WaitOneLink, links: 2, says: qbitSays(seeding.NotSeeding, "A"), atOnce: true},
		"qBittorrent: seeding, one link":       {preset: placement.WaitOneLink, links: 1, says: qbitSays(seeding.Seeding, "A"), note: "still seeding as A"},
		"qBittorrent: same-named file seeds":   {preset: placement.WaitOneLink, links: 1, says: hint, note: "Pack"},
		"keep seeding: replaced while it does": {preset: placement.ReplaceKeep, links: 2, says: qbitSays(seeding.Seeding, "A"), atOnce: true},
	} {
		t.Run(name, func(t *testing.T) {
			openGate(t)
			r, _, sw := replaceRig(t, c.preset)
			r.identify = links(c.links)
			if c.member > 0 {
				r.memberLinks = func(string) (uint64, error) { return c.member, nil }
			}
			if c.says != nil {
				r.setSeeding(c.says)
			}
			rec, film := runOne(t, r, StateDone)
			if rec.Result.Replaced != c.atOnce || (len(sw.replaces()) == 1) != c.atOnce || (rec.LaterReplace == nil) != c.atOnce {
				t.Fatalf("at once %v: %+v, later %+v, %d exchanges", rec.Result.Replaced, rec.Result, rec.LaterReplace, len(sw.replaces()))
			}
			if c.atOnce {
				if rec.Result.Sibling != film.ServerPath || rec.Result.HeldOriginal == "" {
					t.Fatalf("%+v", rec.Result)
				}
			} else if lr := rec.LaterReplace; !strings.Contains(lr.Note, c.note) || lr.Seeding == nil || lr.SingleLinkScans != 0 ||
				len(readFile(t, film.ServerPath)) != 10 {
				t.Fatalf("%+v", lr)
			}
			r.mu.Lock()
			asked := len(r.seedAsked)
			r.mu.Unlock()
			if c.preset == placement.ReplaceKeep && asked != 0 {
				t.Fatal("asked about seeding for a library that replaces every film at once")
			}
		})
	}
}

// What stops a replace after seeding for good: the copy stays side by side,
// the original as it is, and the reason is kept.
func TestReplaceAfterSeedingStops(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(r *rig, orig string)
		want string
	}{
		"original changed": {func(r *rig, orig string) {
			os.WriteFile(orig, []byte("an upgrade"), 0o644)
			// Same size, same inode: only the time tells. Linux stamps
			// files from a coarse clock, so a rewrite within the same few
			// milliseconds keeps the old mtime; a real upgrade comes later.
			later := time.Now().Add(time.Minute)
			os.Chtimes(orig, later, later)
		}, "changed since the copy was made"},
		"original gone": {func(r *rig, orig string) { os.Remove(orig) }, "no longer there"},
		"library keeps both now": {func(r *rig, _ string) {
			r.mu.Lock()
			r.ps.Preset = placement.SideBySide
			r.mu.Unlock()
		}, "no longer replaces"},
	} {
		t.Run(name, func(t *testing.T) {
			openGate(t)
			r, _, sw := replaceRig(t, placement.WaitOneLink)
			r.start()
			id, target := r.waitsBeside("A")
			c.edit(r, target.ServerPath)
			r.clk.Advance(placement.LinkScanEvery)
			r.w.laterReplaceTurn(context.Background())
			lr := r.state(id).LaterReplace
			if lr == nil || !strings.Contains(lr.Stopped, c.want) || !strings.Contains(lr.Stopped, "stays side by side") {
				t.Fatalf("%+v", lr)
			}
			for i := 0; i < 3; i++ {
				r.clk.Advance(placement.LinkScanEvery)
				r.w.laterReplaceTurn(context.Background())
			}
			if len(sw.replaces()) != 0 {
				t.Fatal("a stopped replace ran")
			}
		})
	}
}

// The journal holds the exchange after seeding finished, but the fix does
// not show it (the service stopped before saving): the next scan carries the
// outcome into the fix as it stands, a done exchange as replaced and a
// conflict as stopped, and never puts the pending replace back over it. A
// library that keeps both since then changes nothing: the exchange was made,
// so the fix must not be stopped as "side by side" with the copy's old name.
func TestReplaceAfterSeedingCarriesTheJournaledOutcome(t *testing.T) {
	for name, tc := range map[string]struct {
		state     swap.State
		keepsBoth bool
	}{"done": {swap.StateDone, false}, "done, the library keeps both now": {swap.StateDone, true}, "conflict": {swap.StateConflict, false}} {
		t.Run(name, func(t *testing.T) {
			state := tc.state
			openGate(t)
			r, j, sw := replaceRig(t, placement.WaitOneLink)
			r.start()
			id, target := r.waitsBeside("A")
			rec := r.state(id)
			if rec.LaterReplace == nil {
				t.Fatalf("no replace after seeding pending: %+v", rec)
			}
			later := swap.LaterReplaceJob(rec.JobID())
			held, _ := swap.Names(target.ServerPath, later)
			j.Save(swap.Record{JobID: later, Op: swap.OpReplace, Path: target.ServerPath, Converted: rec.Result.Sibling,
				Retention: held, State: state, Note: "library file differs"})
			if tc.keepsBoth {
				r.mu.Lock()
				r.ps.Preset = placement.SideBySide
				r.mu.Unlock()
			}
			r.clk.Advance(placement.LinkScanEvery)
			got := r.w.laterReplaceTurn(context.Background())
			after := r.state(id)
			switch state {
			case swap.StateDone:
				if len(got) != 1 || !after.Result.Replaced || after.Result.HeldOriginal != held || after.LaterReplace != nil {
					t.Fatalf("%v %+v %+v", got, after.Result, after.LaterReplace)
				}
			default:
				if got != nil || after.Result.Replaced || after.LaterReplace == nil ||
					!strings.Contains(after.LaterReplace.Stopped, "library file differs") {
					t.Fatalf("%v %+v %+v", got, after.Result, after.LaterReplace)
				}
			}
			r.clk.Advance(placement.LinkScanEvery)
			r.w.laterReplaceTurn(context.Background())
			if again := r.state(id); again.Result.Replaced != after.Result.Replaced ||
				(after.LaterReplace == nil) != (again.LaterReplace == nil) {
				t.Fatalf("a later scan changed it: %+v %+v", again.Result, again.LaterReplace)
			}
			if len(sw.replaces()) != 0 {
				t.Fatal("a second exchange")
			}
		})
	}
}

// A replace after seeding, or a delete of the original, whose journal record
// stayed open and that a restart ends in conflict: the done fix is corrected as
// an immediate replace's is. It never still reads replaced, names the original
// only where it was found, and is told as a failure. A copy that is, or may be,
// still under its own name, and a copy found under the film's name, leave the
// fix done.
func TestReplayCorrectsAFixWhoseLaterExchangeLostTheCopy(t *testing.T) {
	const nothing = "; nothing was touched"
	inPlace := func(swap.Record) (string, bool) { return "", false }
	unknown := func(swap.Record) (string, bool) { return "", true }
	atTemp := func(p swap.Record) (string, bool) { return p.Converted, false }
	maybeTemp := func(p swap.Record) (string, bool) { return p.Converted, true }
	atHeld := func(p swap.Record) (string, bool) { return p.Retention, false }
	maybeHeld := func(p swap.Record) (string, bool) { return p.Retention, true }
	for name, c := range map[string]struct {
		replaced bool // the fix already read replaced
		note     func(p swap.Record) string
		want     State
		held     bool                               // the fix names the held original
		place    func(p swap.Record) (string, bool) // the journal's OriginalAt and OriginalUnsure
	}{
		"imported over, original held": {true, func(p swap.Record) string {
			return swap.CopyOverwritten + nothing + ", the original is at " + p.Retention
		}, StateFailed, true, atHeld},
		"imported over, original under the copy's name": {true, func(p swap.Record) string {
			return swap.CopyOverwritten + nothing + ", the original is at " + p.Converted
		}, StateFailed, false, atTemp},
		"moved away, original under the copy's name": {true, func(p swap.Record) string {
			return swap.CopyUnread + " (no such file)" + nothing + ", the original is at " + p.Converted
		}, StateFailed, false, atTemp},
		"nothing recognised": {true, func(swap.Record) string { return swap.NeitherMatches + nothing }, StateFailed, false, unknown},
		"nothing recognised, the held name unreadable": {true, func(p swap.Record) string {
			return swap.NeitherMatches + nothing + "; the original may be at " + p.Retention + ", which could not be read (input/output error)"
		}, StateFailed, false, maybeHeld},
		"read replaced, the copy's name unreadable": {true, func(p swap.Record) string {
			return swap.NeitherMatches + nothing + "; the copy may still be under its own name " + p.Converted
		}, StateFailed, false, maybeTemp},
		"read replaced, the library file differs": {true, func(swap.Record) string { return "library file differs from the planned original" },
			StateFailed, false, inPlace},
		"copy under the film's name": {true, func(swap.Record) string { return swap.OriginalNotParked }, StateDone, false, unknown},
		"copy under the film's name, the held name unreadable": {true, func(p swap.Record) string {
			return swap.OriginalUnread + p.Retention + " (input/output error)"
		}, StateDone, false, maybeHeld},
		"outcome never saved, copy under the film's name": {false, func(swap.Record) string { return swap.OriginalNotParked }, StateDone, false, unknown},
		"outcome never saved, copy under the film's name, the held name unreadable": {false, func(p swap.Record) string {
			return swap.OriginalUnread + p.Retention + " (input/output error)"
		}, StateDone, false, maybeHeld},
		"outcome never saved, another file at the film's name": {false, func(p swap.Record) string {
			return "library file differs from the planned original" + nothing + ", the copy is still under its own name " + p.Converted
		}, StateDone, false, inPlace},
		"outcome never saved, another file at the film's name, original held": {false, func(p swap.Record) string {
			return "library file differs from the planned original" + nothing + ", the copy is still under its own name " + p.Converted
		}, StateDone, false, atHeld},
		"outcome never saved, another file at the film's name, original not found": {false, func(p swap.Record) string {
			return "library file differs from the planned original" + nothing + ", the copy is still under its own name " + p.Converted
		}, StateDone, false, unknown},
		"outcome never saved, original under the copy's name": {false, func(p swap.Record) string {
			return swap.CopyUnconfirmed + nothing + ", the original is at " + p.Converted
		}, StateFailed, false, atTemp},
		"outcome never saved, another file in the copy's place": {false, func(p swap.Record) string {
			return swap.CopySwapped + nothing + ", the original is at " + p.Path
		}, StateFailed, false, inPlace},
		"outcome never saved, the copy's name unreadable": {false, func(p swap.Record) string {
			return swap.NeitherMatches + nothing + "; the copy may still be under its own name " + p.Converted
		}, StateDone, false, maybeTemp},
	} {
		for _, deletes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, delete %v", name, deletes), func(t *testing.T) {
				openGate(t)
				r, j, sw := replaceRig(t, placement.WaitOneLink)
				orig := r.film("A", 10).ServerPath
				sibling := filepath.Join(filepath.Dir(orig), "copy.mkv")
				later := swap.LaterReplaceJob("a-1")
				held, quarantine := swap.Names(orig, later)
				rec := Record{ID: "a", Batch: "b", SourceID: "src-A", ServerPath: orig, LocalPath: orig, Remedy: RemedyP7MELToP81,
					State: StateDone, Attempts: 1, StartedAt: r.clk.now, Result: &fix.Result{Sibling: sibling}}
				if c.replaced {
					rec.Result = &fix.Result{Sibling: orig, Replaced: true, HeldOriginal: held}
				} else {
					rec.LaterReplace = &LaterReplace{Links: 1}
				}
				if deletes {
					// Asked after a replace that was stopped before any exchange.
					rec.DeleteOriginal = &DeleteOriginal{At: r.clk.now, By: "owner"}
					rec.LaterReplace = &LaterReplace{Links: 1, Stopped: "the library no longer replaces originals (side_by_side)" + staysBeside}
				}
				r.store.SaveFix(rec)
				j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, State: swap.StateDone})
				j.Save(swap.Record{JobID: later, Op: swap.OpReplace, Path: orig, Converted: sibling, Retention: held, Quarantine: quarantine,
					State: swap.StateExchanged})
				sw.resume = func(p swap.Record) (swap.Record, error) {
					p.State, p.Note, p.UpdatedAt = swap.StateConflict, c.note(p), r.clk.now
					p.OriginalAt, p.OriginalUnsure = c.place(p)
					return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
				}
				r.start()
				r.w.Replay()

				got := r.state("a")
				stopped := ""
				if deletes {
					stopped = got.DeleteOriginal.Stopped
					// What the earlier stop said of the files holds only while they are side by side.
					beside := got.State == StateDone && !got.Result.Replaced && got.Result.OriginalAt == "" && !got.Result.OriginalUnsure
					if was := got.LaterReplace.Stopped; !strings.HasPrefix(was, "the library no longer replaces originals (side_by_side); ") ||
						strings.HasSuffix(was, staysBeside) != beside || strings.Contains(was, "took the film's own name") != got.Result.Replaced {
						t.Fatalf("a stale stop: %q, with %s %+v", was, got.State, got.Result)
					}
				} else if got.LaterReplace != nil {
					stopped = got.LaterReplace.Stopped
				}
				if got.State != c.want || stopped == "" || got.PlacementBegun != (c.want == StateFailed) {
					t.Fatalf("%s %q, stopped %q, placement begun %v", got.State, got.Error, stopped, got.PlacementBegun)
				}
				if wantHeld := map[bool]string{true: held}[c.held]; got.Result.HeldOriginal != wantHeld {
					t.Fatalf("held original %q, want %q", got.Result.HeldOriginal, wantHeld)
				}
				if c.want == StateDone {
					if at, unsure := c.place(j.get(later)); got.Result.OriginalAt != at || got.Result.OriginalUnsure != unsure {
						t.Fatalf("a done fix does not say where its original is: at %q, unsure %v; want %q, %v",
							got.Result.OriginalAt, got.Result.OriginalUnsure, at, unsure)
					}
					if swap.CopyPublished(j.get(later)) {
						if got.Result.Sibling != orig || !got.Result.Replaced || got.Error != "" {
							t.Fatalf("the fix does not point at the film's name: %+v %q", got.Result, got.Error)
						}
						return
					}
					if got.Result.Sibling != rec.Result.Sibling || got.Result.Replaced != rec.Result.Replaced || got.Error != "" {
						t.Fatalf("a copy that is still there was corrected: %+v %q", got.Result, got.Error)
					}
					return
				}
				if got.Result.Replaced || got.Result.Sibling != "" || got.Result.KeptCopy != "" || got.Error != stopped ||
					!got.FinishedAt.Equal(r.clk.now) {
					t.Fatalf("%+v %q %v", got.Result, got.Error, got.FinishedAt)
				}
				r.until("told as a failure", func() bool {
					r.mu.Lock()
					defer r.mu.Unlock()
					return len(r.finished) == 1 && r.finished[0].State == StateFailed
				})
				if r.w.anyReleased() {
					t.Fatal("the original of a lost copy is still due for deletion")
				}
				at, unsure := c.place(j.get(later))
				if got.Result.OriginalAt != at || got.Result.OriginalUnsure != unsure {
					t.Fatalf("original at %q, unsure %v; want %q, %v", got.Result.OriginalAt, got.Result.OriginalUnsure, at, unsure)
				}
				if at != "" || unsure {
					r.refusesRetry("a", at)
					// The journal alone is enough, whatever the result says.
					bare := got
					bare.Result = nil
					r.store.SaveFix(bare)
					r.refusesRetry("a", at)
					return
				}
				again, err := r.w.Requeue("a")
				if err != nil || again.DeleteOriginal != nil {
					t.Fatalf("the next copy would carry the old request: %v %+v", err, again.DeleteOriginal)
				}
			})
		}
	}
}

// refusesRetry asserts that a retry of the fix is refused with the original's
// place in the reason, and that nothing the fix says of its last attempt is
// cleared.
func (r *rig) refusesRetry(id, place string) {
	r.t.Helper()
	before := r.state(id)
	if _, err := r.w.Requeue(id); !errors.Is(err, ErrNotRetryable) || !strings.Contains(err.Error(), place) {
		r.t.Fatalf("a retry would forget where the original is (%q): %v", place, err)
	}
	if after := r.state(id); !reflect.DeepEqual(after, before) {
		r.t.Fatalf("a refused retry changed the fix:\n%+v\n%+v", before, after)
	}
}

// failedReversal answers an exchange as swap.Swapper.Replace does when the
// exchange back failed: the original may be under the temp name.
func failedReversal(p swap.Record) (swap.Record, error) {
	p.State, p.Note = swap.StateConflict, swap.ReversalFailed+", look at "+p.Path+" and "+p.Converted+": input/output error; "+swap.CopySwapped
	p.OriginalAt, p.OriginalUnsure = p.Converted, true
	return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
}

// An immediate replace that could not be reversed: the failed fix carries where
// its original may be, and neither a person's retry nor the worker itself, when
// playback stopped the attempt at that very moment, starts over.
func TestAFailedReversalIsNeverAttemptedAgain(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprintf("interrupted %v", interrupted), func(t *testing.T) {
			openGate(t)
			r, _, sw := replaceRig(t, placement.ReplaceKeep)
			sw.replace = failedReversal
			if interrupted {
				r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
					<-ctx.Done() // the exchange fails as the stop arrives
					return verifiedRun(ctx, j)
				}
			}
			r.start()
			target := r.film("A", 10)
			r.enqueue(target)
			if interrupted {
				r.until("running", func() bool { return r.w.Status().Running != nil })
				r.playing.Store(true)
			}
			r.until("settled", func() bool {
				recs, _ := r.store.Fixes()
				return r.w.Status().Running == nil && recs[0].Attempts == 1 && recs[0].State != StateRunning
			})
			rec := r.state(r.mustOneID())
			partial, _ := fix.PartialPath(target.ServerPath, rec.JobID())
			if rec.State != StateFailed || rec.Result == nil || rec.Result.OriginalAt != partial || !rec.Result.OriginalUnsure ||
				rec.Result.KeptCopy != "" || !strings.Contains(rec.Error, partial) {
				t.Fatalf("%s %q %+v", rec.State, rec.Error, rec.Result)
			}
			r.refusesRetry(rec.ID, "the original may be at "+partial)
		})
	}
}

// The service stopped after the journal kept the conflict and before the fix
// was saved: the next start ends the fix with it instead of queueing a new
// attempt. A conflict that left the original in place is queued again as before.
func TestAStartNeverRepeatsAReplaceThatLostTheOriginal(t *testing.T) {
	for _, away := range []bool{true, false} {
		t.Run(fmt.Sprintf("original away %v", away), func(t *testing.T) {
			openGate(t)
			r, j, _ := replaceRig(t, placement.ReplaceKeep)
			target := r.film("A", 10)
			orig := target.ServerPath
			partial, _ := fix.PartialPath(orig, "a-1")
			if err := os.WriteFile(partial, []byte("the original"), 0o644); err != nil {
				t.Fatal(err)
			}
			r.store.SaveFix(Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: orig, LocalPath: orig,
				Remedy: RemedyP7MELToP81, State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Partial: partial,
				AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime})
			p := swap.Record{JobID: "a-1", Op: swap.OpReplace, Path: orig, Converted: partial}
			p.Retention, p.Quarantine = swap.Names(orig, "a-1")
			if away {
				p, _ = failedReversal(p)
			} else {
				p.State, p.Note = swap.StateConflict, swap.CopySwapped+"; both files were put back"
			}
			j.Save(p)
			r.start()
			if !away {
				r.until("a second attempt", func() bool { return r.jobCount() == 1 })
				return
			}
			r.until("failed", func() bool { return r.state("a").State == StateFailed })
			got := r.state("a")
			if got.Attempts != 1 || got.Result == nil || got.Result.OriginalAt != partial || !got.Result.OriginalUnsure ||
				!strings.Contains(got.Error, partial) || r.jobCount() != 0 {
				t.Fatalf("%q %+v, %d jobs", got.Error, got.Result, r.jobCount())
			}
			if readFile(t, partial) != "the original" {
				t.Fatal("the original was discarded as a leftover")
			}
			r.refusesRetry("a", partial)
		})
	}
}

// The last attempt the restart limits allow may have reached the library
// before the service died: the journal says so, and the failure then is not
// told as one that never did.
func TestTheCrashLimitTellsWhetherAPlacementHadBegun(t *testing.T) {
	for _, journaled := range []bool{true, false} {
		openGate(t)
		r, j, _ := replaceRig(t, placement.ReplaceKeep)
		target := r.film("A", 10)
		r.crashedFix(target)
		rec := r.state("old")
		rec.Crashes = MaxCrashes - 1
		r.store.SaveFix(rec)
		if journaled {
			j.Save(swap.Record{JobID: rec.JobID(), Op: swap.OpReplace, Path: target.ServerPath, State: swap.StateConflict,
				Note: swap.CopySwapped + "; both files were put back"})
		}
		if got := r.crashOnce(); got.State != StateFailed || got.Error != CrashLimitReason || got.PlacementBegun != journaled {
			t.Fatalf("journaled %v: %s %q, placement begun %v", journaled, got.State, got.Error, got.PlacementBegun)
		}
	}
}

// A replace that ended in a conflict with the original in its place is an
// ordinary failure: it may be tried again.
func TestAConflictThatMovedNothingStillRetries(t *testing.T) {
	openGate(t)
	r, _, sw := replaceRig(t, placement.ReplaceKeep)
	sw.replace = func(p swap.Record) (swap.Record, error) {
		p.State, p.Note = swap.StateConflict, swap.CopyNotVerified
		return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
	}
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("failed", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateFailed })
	id := r.mustOneID()
	if !r.state(id).PlacementBegun {
		t.Fatal("a journaled conflict reads as a failure that never reached the library")
	}
	if got, err := r.w.Requeue(id); err != nil || got.State != StateQueued || got.PlacementBegun {
		t.Fatalf("%v %+v", err, got)
	}
}

// The exchange itself finds another file in the copy's place: both routes fail
// the fix at once. When only a read failed and the copy is back, or nothing was
// renamed at all, the fix stays done with its copy.
func TestALaterExchangeThatLosesTheCopyFailsTheFix(t *testing.T) {
	for name, c := range map[string]struct {
		note func(p swap.Record) string
		want State
	}{
		"another file in the copy's place": {func(swap.Record) string { return swap.CopySwapped + "; both files were put back" }, StateFailed},
		"the copy is back": {func(p swap.Record) string {
			return swap.CopyUnread + " (input/output error); both files were put back; the copy is back under its own name " + p.Converted
		}, StateDone},
		"nothing renamed": {func(swap.Record) string { return swap.CopyNotVerified }, StateDone},
	} {
		conflict := func(p swap.Record) (swap.Record, error) {
			p.State, p.Note = swap.StateConflict, c.note(p)
			return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
		}
		check := func(t *testing.T, got Record, sibling string) {
			t.Helper()
			wantSibling := map[State]string{StateDone: sibling}[c.want]
			if got.State != c.want || got.Result.Replaced || got.Result.Sibling != wantSibling || got.Result.HeldOriginal != "" ||
				(got.Error != "") != (c.want == StateFailed) || got.PlacementBegun != (c.want == StateFailed) {
				t.Fatalf("%s %q %+v", got.State, got.Error, got.Result)
			}
		}
		t.Run(name+", replace after seeding", func(t *testing.T) {
			openGate(t)
			r, _, sw := replaceRig(t, placement.WaitOneLink)
			r.start()
			id, _ := r.waitsBeside("A")
			sibling := r.state(id).Result.Sibling
			if _, err := r.w.Confirm(id); err != nil {
				t.Fatal(err)
			}
			sw.replace = conflict
			for i := 0; i < placement.SingleLinkScansToReplace+1; i++ {
				r.clk.Advance(placement.LinkScanEvery)
				r.w.laterReplaceTurn(context.Background())
			}
			if len(sw.replaces()) != 1 {
				t.Fatalf("%d exchanges", len(sw.replaces()))
			}
			check(t, r.state(id), sibling)
		})
		t.Run(name+", delete original", func(t *testing.T) {
			openGate(t)
			r, _, sw, rec := keptRig(t)
			sw.replace = conflict
			run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: onlyKept(t, r.w).ConfirmToken}, "owner")
			if err != nil || len(run.Films) != 1 || run.Films[0].Outcome != DeleteConflict || len(sw.purges()) != 0 {
				t.Fatalf("%v %+v", err, run)
			}
			check(t, r.state(rec.ID), rec.Result.Sibling)
		})
	}
}

// The exchange itself ends with the copy moved off its visible name: the fix
// never keeps pointing there. Found under the film's name, the copy is the
// fix's there; set aside under a hidden name, the fix fails and names that
// place. Both routes.
func TestALaterExchangeThatMovedTheCopyIsFollowed(t *testing.T) {
	published := func(p swap.Record) (swap.Record, error) {
		if err := os.Rename(p.Converted, p.Path); err != nil { // another program's act
			return p, err
		}
		p.State, p.Note = swap.StateConflict, swap.OriginalUnread+p.Retention+" (input/output error)"
		p.OriginalAt, p.OriginalUnsure = p.Retention, true
		return p, swap.ErrConflict
	}
	setAside := func(p swap.Record) (swap.Record, error) {
		if err := os.Rename(p.Converted, p.Quarantine); err != nil {
			return p, err
		}
		p.State, p.Note = swap.StateConflict, "library file differs from the planned original; converted file moved to "+p.Quarantine
		return p, swap.ErrConflict
	}
	for name, aside := range map[string]bool{"under the film's name": false, "set aside": true} {
		check := func(t *testing.T, got Record) {
			t.Helper()
			held, quarantine := swap.Names(got.LocalPath, swap.LaterReplaceJob(got.JobID()))
			res := got.Result
			if aside {
				if got.State != StateFailed || res.Sibling != "" || res.Replaced || res.KeptCopy != quarantine || !strings.Contains(got.Error, quarantine) {
					t.Fatalf("%s %q %+v", got.State, got.Error, res)
				}
				return
			}
			if got.State != StateDone || res.Sibling != got.LocalPath || !res.Replaced || res.HeldOriginal != "" || res.OriginalAt != held || !res.OriginalUnsure {
				t.Fatalf("%s %q %+v", got.State, got.Error, res)
			}
		}
		exchange := published
		if aside {
			exchange = setAside
		}
		t.Run(name+", replace after seeding", func(t *testing.T) {
			openGate(t)
			r, _, sw := replaceRig(t, placement.WaitOneLink)
			r.start()
			id, _ := r.waitsBeside("A")
			if _, err := r.w.Confirm(id); err != nil {
				t.Fatal(err)
			}
			sw.replace = exchange
			for i := 0; i < placement.SingleLinkScansToReplace+1; i++ {
				r.clk.Advance(placement.LinkScanEvery)
				r.w.laterReplaceTurn(context.Background())
			}
			got := r.state(id)
			check(t, got)
			if len(sw.replaces()) != 1 || got.LaterReplace == nil || got.LaterReplace.Stopped == "" {
				t.Fatalf("%d exchanges, %+v", len(sw.replaces()), got.LaterReplace)
			}
		})
		t.Run(name+", delete original", func(t *testing.T) {
			openGate(t)
			r, _, sw, rec := keptRig(t)
			sw.replace = exchange
			run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: onlyKept(t, r.w).ConfirmToken}, "owner")
			if err != nil || len(run.Films) != 1 || run.Films[0].Outcome != DeleteConflict || run.Films[0].HeldOriginal != "" || len(sw.purges()) != 0 {
				t.Fatalf("%v %+v", err, run)
			}
			check(t, r.state(rec.ID))
		})
	}
}

// With the gate shut the seeding scan does nothing at all.
func TestReplaceAfterSeedingNeedsTheGate(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	r.journal, r.swapper = j, &fakeSwapper{j: j}
	r.start()
	r.store.SaveFix(Record{ID: "a", State: StateDone, Attempts: 1, Result: &fix.Result{Sibling: "/x"},
		LaterReplace: &LaterReplace{}})
	if got := r.w.laterReplaceTurn(context.Background()); got != nil {
		t.Fatalf("%v", got)
	}
	if lr := r.state("a").LaterReplace; lr.LastScan != (time.Time{}) {
		t.Fatalf("scanned behind the shut gate: %+v", lr)
	}
}

// The note a lossy approval shows follows the library of the file and the
// gate: none while the gate is shut or the library keeps both.
func TestLossyOriginalNoteFollowsTheLibrary(t *testing.T) {
	shutGate(t)
	r, _, _ := replaceRig(t, placement.WaitOneLink)
	r.ps.AutoPurge, r.ps.RetentionDays = true, 3
	r.start()
	f := r.film("A", 10)
	if n, err := r.w.LossyOriginalNote(f.ServerPath); err != nil || n != "" {
		t.Fatalf("gate shut: %q %v", n, err)
	}
	openGate(t)
	n, err := r.w.LossyOriginalNote(f.ServerPath)
	if err != nil || !strings.Contains(n, "3 days") || !strings.Contains(n, "cannot come back") {
		t.Fatalf("replace: %q %v", n, err)
	}
	r.mu.Lock()
	r.ps.Preset = placement.SideBySide
	r.mu.Unlock()
	if n, err := r.w.LossyOriginalNote(f.ServerPath); err != nil || n != "" {
		t.Fatalf("keep both: %q %v", n, err)
	}
	if _, err := r.w.LossyOriginalNote("/elsewhere/film.mkv"); err == nil {
		t.Fatal("a file outside every root has a note")
	}
}

func (r *rig) mustOneID() string {
	r.t.Helper()
	recs, _ := r.store.Fixes()
	if len(recs) != 1 {
		r.t.Fatalf("%d fixes", len(recs))
	}
	return recs[0].ID
}

func (r *rig) jobsSeen() []fix.Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]fix.Job(nil), r.jobs...)
}

// On a mergerfs pool a stat through the pool can return a stale link count;
// the seeding scan also reads the member disks and takes the higher count, so
// a torrent link the pool does not show yet keeps the original seeding.
func TestASeedingScanTakesTheMemberDisksLinkCount(t *testing.T) {
	openGate(t)
	r, _, _ := replaceRig(t, placement.WaitOneLink)
	var memberLinks atomic.Int64
	memberLinks.Store(2)
	r.memberLinks = func(string) (uint64, error) {
		if n := memberLinks.Load(); n > 0 {
			return uint64(n), nil
		}
		return 0, errors.New("no member disk path could be read")
	}
	r.start()
	target := r.film("A", 10)
	seed := filepath.Join(r.scratch, "torrent-A.mkv")
	if err := os.Link(target.ServerPath, seed); err != nil {
		t.Fatal(err)
	}
	r.enqueue(target)
	r.until("published side by side", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	id := r.mustOneID()
	os.Remove(seed) // the pool now says one link; the member disk still says two
	ctx := context.Background()
	turn := func() []string { r.clk.Advance(placement.LinkScanEvery); return r.w.laterReplaceTurn(ctx) }
	lr := func() LaterReplace { return *r.state(id).LaterReplace }
	for i := 0; i < 3; i++ {
		if got := turn(); got != nil || lr().SingleLinkScans != 0 || lr().Links != 2 {
			t.Fatalf("scan %d trusted the pool's count: %v %+v", i, got, lr())
		}
	}
	memberLinks.Store(0) // no member reading: the pool's own count stands
	if got := turn(); got != nil || lr().SingleLinkScans != 1 || lr().Links != 1 {
		t.Fatalf("without a member reading: %v %+v", got, lr())
	}
}
