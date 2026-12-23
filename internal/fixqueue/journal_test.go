package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// memJournal is the placement journal in memory, in save order.
type memJournal struct {
	mu    sync.Mutex
	recs  map[string]swap.Record
	order []string
	// failUnfinished makes that many reads of the unfinished placements fail.
	failUnfinished int
	// failSave makes that many saves fail, writing nothing.
	failSave int
}

func newMemJournal() *memJournal { return &memJournal{recs: map[string]swap.Record{}} }

func (m *memJournal) Save(r swap.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSave > 0 {
		m.failSave--
		return errors.New("disk I/O error")
	}
	if _, ok := m.recs[r.JobID]; !ok {
		m.order = append(m.order, r.JobID)
	}
	m.recs[r.JobID] = r
	return nil
}

func (m *memJournal) Unfinished() ([]swap.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failUnfinished > 0 {
		m.failUnfinished--
		return nil, errors.New("database is locked")
	}
	var out []swap.Record
	for _, id := range m.order {
		if r := m.recs[id]; r.State != swap.StateDone && r.State != swap.StateConflict && r.State != swap.StateRefused {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memJournal) UndoneBy(jobID string) (swap.Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range m.order {
		if r := m.recs[id]; r.State == swap.StateDone && r.Undoes == jobID {
			return r, true, nil
		}
	}
	return swap.Record{}, false, nil
}

func (m *memJournal) Job(id string) (swap.Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[id]
	return r, ok, nil
}

func (m *memJournal) Jobs(limit int, state swap.State) ([]swap.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []swap.Record
	for i := len(m.order) - 1; i >= 0 && len(out) < limit; i-- {
		if r := m.recs[m.order[i]]; state == "" || r.State == state {
			out = append(out, r)
		}
	}
	return out, nil
}

// The in-memory journal keeps a replace's exchange time like the store does
// (internal/store TestJournalKeepsTheExchangeTime), through every read the
// worker and the purge planner use.
func TestMemJournalKeepsTheExchangeTime(t *testing.T) {
	j := newMemJournal()
	ex := time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, State: swap.StateExchanged, ExchangedAt: ex, UpdatedAt: ex})
	if un, _ := j.Unfinished(); len(un) != 1 || !un[0].ExchangedAt.Equal(ex) {
		t.Fatalf("unfinished: %+v", un)
	}
	j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, State: swap.StateDone, ExchangedAt: ex, UpdatedAt: ex.Add(time.Hour)})
	if r, ok, _ := j.Job("a-1"); !ok || !r.ExchangedAt.Equal(ex) {
		t.Fatalf("job: %+v", r)
	}
	if all, _ := j.Jobs(10, swap.StateDone); len(all) != 1 || !all[0].ExchangedAt.Equal(ex) {
		t.Fatalf("jobs: %+v", all)
	}
}

func (m *memJournal) get(id string) swap.Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recs[id]
}

// fakeSwapper answers placements without touching a file: the swap package
// is Linux-only, the worker's handling of its answers is not.
type fakeSwapper struct {
	j       *memJournal
	mu      sync.Mutex
	publish func(r swap.Record) (swap.Record, error) // r is the planned record, already journaled
	resume  func(r swap.Record) (swap.Record, error)
	prove   func(ctx context.Context, q swap.Renumbered) error // answers a whole read; nil passes
	proven  []swap.Renumbered                                  // the whole reads asked for
	closed  int                                                // the proofs let go
	undo    func(r swap.Record) (swap.Record, error)           // r is the planned undo, already journaled
	// purge answers a purge; nil removes the name (removeOnDisk). A returned
	// record with a state is journaled; one without is not.
	purge func(r swap.Record) (swap.Record, error)
	// purgeCtx, when set, answers a purge in place of purge and is handed
	// the candidate's Ctx (nil when the worker set none).
	purgeCtx func(ctx context.Context, r swap.Record) (swap.Record, error)
	// purgeCand, when set, answers a purge in place of purge and purgeCtx
	// and is handed the whole candidate.
	purgeCand func(c swap.PurgeCandidate, r swap.Record) (swap.Record, error)
	// replace answers an exchange (r is the planned record, journaled);
	// nil performs it with renames (exchangeOnDisk).
	replace  func(r swap.Record) (swap.Record, error)
	replaced []swap.Record      // every exchange asked for, as planned
	routes   []swap.MemberRoute // of every exchange asked for on a pool's disk
	beside   []swap.DiskFolder  // of every side-by-side publish asked for on one
	resumed  []string
	purged   []string // the names Purge was asked to remove, in order
	// confirm answers ConfirmVisible; nil leaves the record as it is. asked are
	// the jobs it was asked about.
	confirm func(ctx context.Context, r swap.Record) (swap.Record, error)
	asked   []string
}

func (f *fakeSwapper) ConfirmVisible(ctx context.Context, r swap.Record) (swap.Record, error) {
	f.mu.Lock()
	f.asked = append(f.asked, r.JobID)
	f.mu.Unlock()
	if f.confirm == nil {
		return r, nil
	}
	got, err := f.confirm(ctx, r)
	f.j.Save(got)
	return got, err
}

func (f *fakeSwapper) Purge(jobID string, c swap.PurgeCandidate) (swap.Record, error) {
	f.mu.Lock()
	f.purged = append(f.purged, c.Path)
	hook := f.purge
	if f.purgeCtx != nil {
		withCtx := f.purgeCtx
		hook = func(r swap.Record) (swap.Record, error) { return withCtx(c.Ctx, r) }
	}
	if f.purgeCand != nil {
		withCand := f.purgeCand
		hook = func(r swap.Record) (swap.Record, error) { return withCand(c, r) }
	}
	f.mu.Unlock()
	if hook == nil {
		hook = removeOnDisk
	}
	r := swap.Record{JobID: jobID, Op: swap.OpPurge, Purges: c.Job, Kind: c.Kind, Path: c.Path, Keep: c.Keep,
		NewFile: c.Identity, By: c.By, State: swap.StatePlanned}
	got, err := hook(r)
	if got.State != "" {
		f.j.Save(got)
	}
	return got, err
}

func (f *fakeSwapper) purges() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.purged...)
}

// removeOnDisk is what swap.Swapper.Purge does when the name holds the copy:
// the name goes and the job ends done.
func removeOnDisk(r swap.Record) (swap.Record, error) {
	if _, err := os.Lstat(r.Path); os.IsNotExist(err) {
		return swap.Record{}, fmt.Errorf("%w: %s", fsops.ErrNameGone, r.Path)
	}
	if err := os.Remove(r.Path); err != nil {
		return swap.Record{}, err
	}
	r.State, r.Note = swap.StateDone, "removed "+r.Path
	return r, nil
}

func (f *fakeSwapper) UndoKeepBoth(undoID string, done swap.Record, source string) (swap.Record, error) {
	r := swap.Record{JobID: undoID, Op: swap.OpUndoKeepBoth, Undoes: done.JobID, Path: done.Path,
		Quarantine: swap.UndoneName(done.Path, done.JobID), Converted: done.Converted, Source: source, State: swap.StatePlanned}
	f.j.Save(r)
	got, err := f.undo(r)
	f.j.Save(got)
	return got, err
}

// Replace journals a planned exchange and answers with replace; nil stands in
// for a finished exchange with two renames: the original to its held name,
// the copy to the original's name.
func (f *fakeSwapper) Replace(jobID, path, converted string, original, verified fsops.Identity) (swap.Record, error) {
	r := swap.Record{JobID: jobID, Op: swap.OpReplace, Path: path, Converted: converted, Original: original, NewFile: verified, State: swap.StatePlanned}
	r.Retention, r.Quarantine = swap.Names(path, jobID)
	f.mu.Lock()
	f.replaced = append(f.replaced, r)
	hook := f.replace
	f.mu.Unlock()
	f.j.Save(r)
	if hook == nil {
		hook = exchangeOnDisk
	}
	got, err := hook(r)
	f.j.Save(got)
	return got, err
}

// ReplaceOnMember is Replace that also keeps the route it was given.
func (f *fakeSwapper) ReplaceOnMember(jobID, path, converted string, original, verified fsops.Identity, route swap.MemberRoute) (swap.Record, error) {
	f.mu.Lock()
	f.routes = append(f.routes, route)
	f.mu.Unlock()
	return f.Replace(jobID, path, converted, original, verified)
}

func exchangeOnDisk(r swap.Record) (swap.Record, error) {
	if err := os.Rename(r.Path, r.Retention); err != nil {
		return r, err
	}
	if err := os.Rename(r.Converted, r.Path); err != nil {
		return r, err
	}
	r.State = swap.StateDone
	return r, nil
}

// UndoReplace journals a planned undo of a replace and, with no hook, puts
// the original back with two renames.
func (f *fakeSwapper) UndoReplace(undoID string, done swap.Record) (swap.Record, error) {
	r := swap.Record{JobID: undoID, Op: swap.OpUndoReplace, Undoes: done.JobID, Path: done.Path, Retention: done.Retention,
		Quarantine: swap.UndoneName(done.Path, done.JobID), Original: done.Original, NewFile: done.NewFile, State: swap.StatePlanned}
	f.j.Save(r)
	if f.undo != nil {
		got, err := f.undo(r)
		f.j.Save(got)
		return got, err
	}
	if err := os.Rename(r.Path, r.Quarantine); err != nil {
		return r, err
	}
	if err := os.Rename(r.Retention, r.Path); err != nil {
		return r, err
	}
	r.State = swap.StateDone
	f.j.Save(r)
	return r, nil
}

func (f *fakeSwapper) replaces() []swap.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]swap.Record(nil), f.replaced...)
}

func (f *fakeSwapper) PublishSibling(jobID, converted, sibling, fullHash string) (swap.Record, error) {
	r := swap.Record{JobID: jobID, Op: swap.OpKeepBoth, Path: sibling, Converted: converted, State: swap.StatePlanned}
	r.NewFile.FullHash = fullHash
	f.j.Save(r)
	got, err := f.publish(r)
	f.j.Save(got)
	return got, err
}

// PublishSiblingOnDisk is PublishSibling that also keeps the folder it was given.
func (f *fakeSwapper) PublishSiblingOnDisk(jobID, converted, sibling, fullHash string, on swap.DiskFolder) (swap.Record, error) {
	f.mu.Lock()
	f.beside = append(f.beside, on)
	f.mu.Unlock()
	return f.PublishSibling(jobID, converted, sibling, fullHash)
}

func (f *fakeSwapper) PublishWaiting(p swap.Waiting) (swap.Record, error) {
	from := p.MadeFrom
	was := f.publish
	f.publish = func(r swap.Record) (swap.Record, error) {
		r.MadeFrom = &from
		return was(r)
	}
	defer func() { f.publish = was }()
	if p.On != nil {
		return f.PublishSiblingOnDisk(p.JobID, p.Converted, p.Sibling, p.FullHash, *p.On)
	}
	return f.PublishSibling(p.JobID, p.Converted, p.Sibling, p.FullHash)
}

// ProveRenumbered keeps what it was asked and answers with prove; nil passes.
// The proof's Replace is Replace or ReplaceOnMember on the numbers of now.
func (f *fakeSwapper) ProveRenumbered(ctx context.Context, q swap.Renumbered) (swap.Proven, error) {
	f.mu.Lock()
	f.proven = append(f.proven, q)
	hook := f.prove
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, q); err != nil {
			return nil, err
		}
	}
	return fakeProof{f, q}, nil
}

type fakeProof struct {
	f *fakeSwapper
	q swap.Renumbered
}

func (p fakeProof) Replace() (swap.Record, error) {
	o, c := p.q.Original.OnDisk, p.q.Copy.OnDisk
	o.FullHash, c.FullHash = p.q.Original.Journaled.FullHash, p.q.Copy.Journaled.FullHash
	if p.q.Route != nil {
		return p.f.ReplaceOnMember(p.q.JobID, p.q.Path, p.q.Converted, o, c, *p.q.Route)
	}
	return p.f.Replace(p.q.JobID, p.q.Path, p.q.Converted, o, c)
}

func (p fakeProof) Close() error {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	p.f.closed++
	return nil
}

func (f *fakeSwapper) Resume(r swap.Record) (swap.Record, error) {
	f.mu.Lock()
	f.resumed = append(f.resumed, r.JobID)
	f.mu.Unlock()
	got, err := f.resume(r)
	f.j.Save(got)
	return got, err
}

// ResumeSettled closes the job in the journal only once settle took its end,
// as swap.Swapper.ResumeSettled does.
func (f *fakeSwapper) ResumeSettled(r swap.Record, settle func(swap.Record) error) (swap.Record, error) {
	f.mu.Lock()
	f.resumed = append(f.resumed, r.JobID)
	f.mu.Unlock()
	got, err := f.resume(r)
	switch got.State {
	case swap.StateDone, swap.StateConflict, swap.StateRefused:
		if serr := settle(got); serr != nil {
			return got, errors.Join(err, serr)
		}
	}
	// Like swap: a failed write of a job's end is ignored, any other failed
	// journal write is returned (as ErrStore, the way journalErrs marks it).
	if serr := f.j.Save(got); serr != nil && !terminalState(got.State) {
		return got, errors.Join(err, storeErr(serr))
	}
	return got, err
}

func (f *fakeSwapper) resumes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.resumed...)
}

// verifiedCopyHash stands in for the full SHA-256 fix.Run hands the publisher.
const verifiedCopyHash = "full sha-256 of the verified copy"

// publishingRun stands in for fix.Run from the point the copy is verified:
// a partial copy next to the original, then the job's publisher, keeping the
// copy only when the publisher says the journal holds it.
func publishingRun(_ context.Context, j fix.Job) (fix.Result, error) {
	dir := filepath.Dir(j.Original)
	partial := filepath.Join(dir, ".copy.mkv."+j.ID+".dpd-partial")
	if err := os.WriteFile(partial, []byte("the verified copy"), 0o644); err != nil {
		return fix.Result{}, err
	}
	res := fix.Result{Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}
	leftover, err := j.Publish(j.ID, partial, filepath.Join(dir, "copy.mkv"), fsops.Identity{FullHash: verifiedCopyHash})
	if err != nil {
		var kept *fix.KeptError
		if errors.As(err, &kept) {
			res.KeptCopy = kept.Copy
		} else {
			os.Remove(partial)
		}
		return res, err
	}
	res.Sibling = filepath.Join(dir, "copy.mkv")
	if leftover {
		res.LeftoverPartial = partial
	}
	return res, nil
}

func TestAConflictAtPublishFailsTheFixAndSaysWhereTheCopyIs(t *testing.T) {
	for name, c := range map[string]struct {
		publish func(swap.Record) (swap.Record, error)
		want    []string
	}{
		"conflict": {func(r swap.Record) (swap.Record, error) {
			r.State, r.Note = swap.StateConflict, "another file took the sibling name before the publish; converted file left at "+r.Converted
			return r, fmt.Errorf("%w: %s", swap.ErrConflict, r.Note)
		}, []string{"the copy was not published: another file took the sibling name before the publish.", "Nothing in the library was overwritten", "the verified copy was left at "}},
		"did not finish": {func(r swap.Record) (swap.Record, error) {
			r.Note = "publish failed, converted file left at its temp name: input/output error"
			return r, errors.New("swap: publishing the sibling: input/output error")
		}, []string{"publishing the copy did not finish", "Nothing in the library was overwritten", "the next start of the service tries the publish again"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			j := newMemJournal()
			r.journal, r.swapper = j, &fakeSwapper{j: j, publish: c.publish}
			r.run = publishingRun
			r.start()
			r.enqueue(r.film("A", 10))
			r.until("failed", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateFailed })
			recs, _ := r.store.Fixes()
			rec := recs[0]
			for _, w := range c.want {
				if !strings.Contains(rec.Error, w) {
					t.Fatalf("reason %q lacks %q", rec.Error, w)
				}
			}
			if rec.Result == nil || rec.Result.KeptCopy == "" || !strings.Contains(rec.Error, rec.Result.KeptCopy) || rec.Canary || !rec.PlacementBegun {
				t.Fatalf("%+v %+v", rec, rec.Result)
			}
			if b, err := os.ReadFile(rec.Result.KeptCopy); err != nil || string(b) != "the verified copy" {
				t.Fatalf("the kept copy: %q %v", b, err)
			}
			if got := j.get(rec.JobID()); got.JobID == "" {
				t.Fatal("the publish was not journaled")
			} else if got.NewFile.FullHash != verifiedCopyHash {
				t.Fatalf("journaled full hash %q, want the one the run read", got.NewFile.FullHash)
			}
			r.clk.Advance(analysisCheck)
			if r.jobCount() != 1 {
				t.Fatalf("a kept copy was attempted again: %d attempts", r.jobCount())
			}
		})
	}
}

func TestAPublishTheJournalDoesNotHoldDiscardsTheCopy(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	r.journal, r.swapper = j, failingPlanSwapper{}
	r.run = publishingRun
	r.start()
	target := r.film("A", 10)
	r.enqueue(target)
	r.until("failed", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateFailed })
	recs, _ := r.store.Fixes()
	if recs[0].Result == nil || recs[0].Result.KeptCopy != "" || strings.Contains(recs[0].Error, "left at") || recs[0].PlacementBegun {
		t.Fatalf("%+v", recs[0])
	}
	if names, _ := os.ReadDir(filepath.Dir(target.ServerPath)); len(names) != 1 {
		t.Fatalf("a copy no journal holds was left: %v", names)
	}
}

// failingPlanSwapper: the plan could not be journaled, so nothing moved.
type failingPlanSwapper struct{}

func (failingPlanSwapper) PublishSibling(jobID, converted, sibling, _ string) (swap.Record, error) {
	return swap.Record{JobID: jobID, Op: swap.OpKeepBoth, Path: sibling, Converted: converted, State: swap.StatePlanned},
		errors.New("journal: disk full")
}
func (f failingPlanSwapper) PublishWaiting(p swap.Waiting) (swap.Record, error) {
	return f.PublishSibling(p.JobID, p.Converted, p.Sibling, p.FullHash)
}

func (failingPlanSwapper) ProveRenumbered(context.Context, swap.Renumbered) (swap.Proven, error) {
	return nil, errors.New("not here")
}

func (f failingPlanSwapper) PublishSiblingOnDisk(jobID, converted, sibling, hash string, _ swap.DiskFolder) (swap.Record, error) {
	return f.PublishSibling(jobID, converted, sibling, hash)
}
func (failingPlanSwapper) Resume(r swap.Record) (swap.Record, error) { return r, nil }
func (failingPlanSwapper) ResumeSettled(r swap.Record, _ func(swap.Record) error) (swap.Record, error) {
	return r, nil
}
func (failingPlanSwapper) UndoKeepBoth(string, swap.Record, string) (swap.Record, error) {
	return swap.Record{}, errors.New("journal: disk full")
}
func (failingPlanSwapper) Purge(string, swap.PurgeCandidate) (swap.Record, error) {
	return swap.Record{}, errors.New("journal: disk full")
}
func (failingPlanSwapper) Replace(jobID, path, converted string, _, _ fsops.Identity) (swap.Record, error) {
	return swap.Record{JobID: jobID, Op: swap.OpReplace, Path: path, Converted: converted, State: swap.StatePlanned},
		errors.New("journal: disk full")
}
func (f failingPlanSwapper) ReplaceOnMember(jobID, path, converted string, o, v fsops.Identity, _ swap.MemberRoute) (swap.Record, error) {
	return f.Replace(jobID, path, converted, o, v)
}
func (failingPlanSwapper) ConfirmVisible(_ context.Context, r swap.Record) (swap.Record, error) {
	return r, errors.New("journal: disk full")
}
func (failingPlanSwapper) UndoReplace(string, swap.Record) (swap.Record, error) {
	return swap.Record{}, errors.New("journal: disk full")
}

// interruptedPublish leaves what a crash between the journal's plan and the
// end of the publish leaves: a running fix, its verified copy at the
// partial name, and a planned keep-both under the attempt's job id.
func interruptedPublish(t *testing.T, r *rig, j *memJournal) (Record, swap.Record) {
	t.Helper()
	target := r.film("A", 10)
	dir := filepath.Dir(target.ServerPath)
	partial := filepath.Join(dir, ".A - direct play.mkv.a-1.dpd-partial")
	if err := os.WriteFile(partial, []byte("the verified copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := Record{ID: "a", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath, Remedy: RemedyP7MELToP81,
		State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Partial: partial,
		Candidate:    &fix.Candidate{Sibling: filepath.Join(dir, "A - direct play.mkv"), Partial: partial, Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}},
		AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime}
	r.store.SaveFix(rec)
	plan := swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: rec.Candidate.Sibling, Converted: partial, State: swap.StatePlanned}
	j.Save(plan)
	return rec, plan
}

func TestReplayCarriesTheJournalIntoTheFix(t *testing.T) {
	t.Run("published", func(t *testing.T) {
		r := newRig(t)
		j := newMemJournal()
		_, plan := interruptedPublish(t, r, j)
		r.journal, r.swapper = j, &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) {
			os.Rename(p.Converted, p.Path) // what the resumed publish does on disk
			p.State = swap.StateDone
			return p, nil
		}}
		r.start()
		r.until("done", func() bool { return r.state("a").State == StateDone })
		got := r.state("a")
		if got.Result == nil || got.Result.Sibling != plan.Path || !got.Canary || got.Partial != "" || got.Candidate != nil || len(got.Result.Report.Checks) != 1 {
			t.Fatalf("%+v", got)
		}
		if r.jobCount() != 0 {
			t.Fatal("the attempt ran again")
		}
	})
	t.Run("conflict", func(t *testing.T) {
		r := newRig(t)
		j := newMemJournal()
		_, plan := interruptedPublish(t, r, j)
		r.journal, r.swapper = j, &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) {
			p.State, p.Note = swap.StateConflict, "the sibling name holds a different file; nothing was touched"
			return p, fmt.Errorf("%w: %s", swap.ErrConflict, p.Note)
		}}
		r.start()
		r.until("failed", func() bool { return r.state("a").State == StateFailed })
		got := r.state("a")
		if !strings.Contains(got.Error, "the sibling name holds a different file") || !strings.Contains(got.Error, "left at "+plan.Converted) {
			t.Fatalf("%q", got.Error)
		}
		if _, err := os.Stat(plan.Converted); err != nil {
			t.Fatalf("the kept copy was discarded: %v", err)
		}
		if r.jobCount() != 0 {
			t.Fatal("the attempt ran again")
		}
	})
	t.Run("still unfinished", func(t *testing.T) {
		r := newRig(t)
		j := newMemJournal()
		_, plan := interruptedPublish(t, r, j)
		r.journal, r.swapper = j, &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) {
			return p, errors.New("swap: publishing the sibling: input/output error")
		}}
		r.start()
		r.until("failed", func() bool { return r.state("a").State == StateFailed })
		if got := r.state("a"); !strings.Contains(got.Error, "tries the publish again") || !got.PlacementBegun {
			t.Fatalf("%q, placement begun %v", got.Error, got.PlacementBegun)
		}
		if _, err := os.Stat(plan.Converted); err != nil {
			t.Fatalf("the kept copy was discarded as a leftover: %v", err)
		}
	})
}

func TestReplayRunsOnceAndOnlyWithFixesOnInsideTheRoots(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	interruptedPublish(t, r, j)
	j.Save(swap.Record{JobID: "x-1", Op: swap.OpKeepBoth, Path: filepath.Join(t.TempDir(), "elsewhere.mkv"), State: swap.StatePlanned})
	resume := func(p swap.Record) (swap.Record, error) { p.State = swap.StateDone; return p, nil }

	off := &fakeSwapper{j: j, resume: resume}
	var logs []string
	w := New(Config{Store: r.store, Journal: j, Swapper: off, Roots: []string{r.root}, Disabled: true,
		Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }})
	w.Replay()
	if len(off.resumes()) != 0 || len(logs) != 1 || !strings.Contains(logs[0], "2 unfinished placement(s) wait") {
		t.Fatalf("replayed with fixes off: %v %v", off.resumes(), logs)
	}

	on := &fakeSwapper{j: j, resume: resume}
	logs = nil
	w = New(Config{Store: r.store, Journal: j, Swapper: on, Roots: []string{r.root},
		Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }})
	w.Replay()
	w.Replay()
	if got := on.resumes(); len(got) != 1 || got[0] != "a-1" {
		t.Fatalf("resumed %v", got)
	}
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"journal: a-1 keep_both", "planned -> done", "journal: x-1 keep_both", "not under a configured library root"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("log lacks %q:\n%s", want, joined)
		}
	}
	if st := w.Status(); st.Waiting != nil {
		t.Fatalf("still waiting after the replay: %+v", st.Waiting)
	}
}

// A replace that found another file under the copy's temp name never names
// that file as the verified copy it kept.
func TestCopyPlaceNamesNoUnverifiedFile(t *testing.T) {
	dir := t.TempDir()
	conv := filepath.Join(dir, ".Film.mkv.dpd-partial")
	if err := os.WriteFile(conv, []byte("someone else's"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := swap.Record{Op: swap.OpReplace, State: swap.StateConflict, Converted: conv}
	for _, why := range []string{swap.CopyNotVerified, swap.ReversalFailed, swap.CopySwapped, swap.CopyOverwritten, swap.CopyUnconfirmed,
		swap.CopyUnread, swap.NeitherMatches, swap.OriginalNotParked, swap.OriginalUnread} {
		r.Note = why + " (details)"
		if got := copyPlace(r); got != "" {
			t.Fatalf("%s: copyPlace = %q, want none", why, got)
		}
		if msg := publishFailure(r, swap.ErrConflict); !strings.Contains(msg, why) || strings.Contains(msg, "was left at "+conv) {
			t.Fatalf("message names another file as the copy: %s", msg)
		}
	}
	r.Note = ""
	if got := copyPlace(r); got != conv {
		t.Fatalf("copyPlace without the note = %q, want %q", got, conv)
	}
}

// A replace that did not end cleanly says so, and never that nothing in the
// library was overwritten, whichever of the three routes it took: a fix, a
// replace after seeding, a delete of the original.
func TestAnUncleanReplaceNeverSaysNothingWasOverwritten(t *testing.T) {
	const claim = "Nothing in the library was overwritten"
	for why, unclean := range map[string]bool{
		swap.CopyOverwritten: true, swap.CopyUnconfirmed: true, swap.CopyUnread: true, swap.ReversalFailed: true,
		swap.NeitherMatches: true, swap.OriginalNotParked: true, swap.OriginalUnread: true,
		swap.CopySwapped: false, swap.CopyNotVerified: false, swap.OriginalNotVerified: false,
	} {
		for _, st := range []swap.State{swap.StateConflict, swap.StatePlanned} { // planned: the folder could not be synced
			r := swap.Record{Op: swap.OpReplace, State: st, Path: "/lib/Film.mkv", Converted: "/lib/.Film.partial", Note: why + "; details"}
			msg := publishFailure(r, swap.ErrConflict)
			if strings.HasPrefix(msg, "the replace did not end cleanly: "+why) != unclean || strings.Contains(msg, claim) == unclean {
				t.Errorf("%s: %q", st, msg)
			}
			if strings.Contains(msg, "tries the publish again") != (st == swap.StatePlanned) {
				t.Errorf("%s: %q", st, msg)
			}
		}
		r := swap.Record{Op: swap.OpReplace, State: swap.StateConflict, Note: why + "; details"}
		later := Record{Result: &fix.Result{}, LaterReplace: &LaterReplace{}}
		applyLaterReplace(&later, r, swap.ErrConflict)
		del := Record{Result: &fix.Result{}, DeleteOriginal: &DeleteOriginal{}}
		applyDeleteOriginal(&del, r, swap.ErrConflict)
		laterLead, delLead := "the replace after seeding was not made: ", "the original was not deleted: "
		if unclean {
			laterLead = "the replace after seeding did not end cleanly: "
			delLead = "the original was not deleted, and the exchange did not end cleanly: "
		}
		for msg, lead := range map[string]string{later.LaterReplace.Stopped: laterLead, del.DeleteOriginal.Stopped: delLead} {
			if !strings.HasPrefix(msg, lead+why) || strings.Contains(msg, claim) == unclean {
				t.Errorf("%q, want it to begin %q", msg, lead+why)
			}
		}
	}
	// A copy that holds the film's name is not looked for under its temporary one.
	parked := swap.Record{Op: swap.OpReplace, State: swap.StateConflict, Path: "/lib/Film.mkv", Converted: "/lib/.Film.partial", Note: swap.OriginalNotParked}
	if msg := publishFailure(parked, swap.ErrConflict); !strings.Contains(msg, "the copy holds the film's own name /lib/Film.mkv") || strings.Contains(msg, parked.Converted) {
		t.Errorf("%q", msg)
	}
	// The words belong to a replace: a side-by-side publish overwrites nothing.
	if msg := publishFailure(swap.Record{Op: swap.OpKeepBoth, State: swap.StateConflict, Note: swap.CopyUnread}, nil); !strings.Contains(msg, claim) {
		t.Errorf("%q", msg)
	}
}

// A copy published beside its original and left there by an exchange that
// could not read it stays the fix's copy, and nothing says it was set aside.
func TestACopyLeftUnderItsOwnNameStaysTheFixesCopy(t *testing.T) {
	sibling := filepath.Join(t.TempDir(), "Film - direct play.mkv")
	if err := os.WriteFile(sibling, []byte("the verified copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := swap.Record{Op: swap.OpReplace, State: swap.StateConflict, Converted: sibling,
		Note: swap.CopyUnread + " (input/output error); both files were put back; the copy is back under its own name " + sibling}
	later := Record{Result: &fix.Result{Sibling: sibling}, LaterReplace: &LaterReplace{}}
	applyLaterReplace(&later, r, swap.ErrConflict)
	del := Record{Result: &fix.Result{Sibling: sibling}, DeleteOriginal: &DeleteOriginal{}}
	applyDeleteOriginal(&del, r, swap.ErrConflict)
	for _, c := range []struct {
		res *fix.Result
		msg string
	}{{later.Result, later.LaterReplace.Stopped}, {del.Result, del.DeleteOriginal.Stopped}} {
		if c.res.Sibling != sibling || c.res.Replaced || strings.Contains(c.msg, "set aside") || !strings.Contains(c.msg, "back under its own name "+sibling) {
			t.Errorf("%+v %q", c.res, c.msg)
		}
	}
}
