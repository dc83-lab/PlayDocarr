package fixqueue

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// problems is a ProblemOpen source a test changes while a run goes on: the
// fixes with an unanswered "something was wrong", or an error.
type problems struct {
	mu    sync.Mutex
	open  map[string]bool
	err   error
	calls int
	// after, when set, is called before each answer with the call's number.
	after func(n int)
}

func (p *problems) read(recs []Record) (map[string]bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.after != nil {
		p.after(p.calls)
	}
	out := map[string]bool{}
	for id := range p.open {
		out[id] = true
	}
	return out, p.err
}

func (p *problems) set(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open == nil {
		p.open = map[string]bool{}
	}
	p.open[id] = true
}

func (p *problems) clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = nil
}

func withProblems(r *rig) *problems {
	p := &problems{}
	r.w.cfg.ProblemOpen = p.read
	return p
}

// A "something was wrong" reported after the film was listed: the request is
// refused with the reason, nothing is exchanged or purged.
func TestDeleteOriginalProblemReportedAfterListing(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	p := withProblems(r)
	token := onlyKept(t, r.w).ConfirmToken
	p.set(rec.ID)
	_, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner")
	var nd *NotDeletableError
	if !errors.As(err, &nd) || nd.FixID != rec.ID || nd.Reason != ProblemOpenReason {
		t.Fatalf("not refused for the problem: %v", err)
	}
	if len(sw.replaces()) != 0 || len(sw.purges()) != 0 {
		t.Fatalf("exchanged %v purged %v", sw.replaces(), sw.purges())
	}
	if got := r.state(rec.ID); got.DeleteOriginal != nil || got.Result.Replaced {
		t.Fatalf("the fix records a delete: %+v %+v", got.DeleteOriginal, got.Result)
	}
}

// Reported after the request's own checks but before the exchange: the
// exchange reads it again and is refused; nothing is renamed.
func TestDeleteOriginalProblemReportedBeforeTheExchange(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	p := withProblems(r)
	token := onlyKept(t, r.w).ConfirmToken
	p.after = func(n int) {
		if n == 2 { // the request's checks read it once; this is the exchange's read
			if p.open == nil {
				p.open = map[string]bool{}
			}
			p.open[rec.ID] = true
		}
	}
	run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Films) != 1 || run.Films[0].Outcome != DeleteRefused || run.StopCode != PurgeStopRefused ||
		run.Purge != nil || run.Removed != 0 || run.Films[0].Note == "" {
		t.Fatalf("%+v", run)
	}
	if len(sw.replaces()) != 0 || len(sw.purges()) != 0 {
		t.Fatalf("exchanged %v purged %v", sw.replaces(), sw.purges())
	}
	if got := r.state(rec.ID); got.DeleteOriginal != nil || got.Result.Replaced {
		t.Fatalf("the fix records a delete: %+v %+v", got.DeleteOriginal, got.Result)
	}
	if _, err := os.Lstat(rec.LocalPath); err != nil {
		t.Fatalf("the original is gone: %v", err)
	}
}

// Whether a problem was reported cannot be read: refused, nothing changed.
func TestDeleteOriginalProblemUnreadableRefuses(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	p := withProblems(r)
	token := onlyKept(t, r.w).ConfirmToken
	p.err = errors.New("decisions table locked")
	_, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner")
	var nd *NotDeletableError
	if !errors.As(err, &nd) {
		t.Fatalf("not refused: %v", err)
	}
	if len(sw.replaces()) != 0 || len(sw.purges()) != 0 {
		t.Fatalf("exchanged %v purged %v", sw.replaces(), sw.purges())
	}
}

// Reported while the copy takes the original's name: the purge right after
// removes nothing and says why; the held original is listed as waiting with
// the reason and no automatic run removes it until the report is answered.
func TestDeleteOriginalProblemReportedDuringTheExchangeKeepsTheOriginal(t *testing.T) {
	openGate(t)
	r, _, sw, rec := keptRig(t)
	p := withProblems(r)
	token := onlyKept(t, r.w).ConfirmToken
	sw.replace = func(x swap.Record) (swap.Record, error) {
		got, err := exchangeOnDisk(x)
		p.set(rec.ID)
		return got, err
	}
	run, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: token}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	held := r.state(rec.ID).Result.HeldOriginal
	if len(run.Films) != 1 || run.Films[0].Outcome != DeleteHeld || run.Purge == nil || run.Removed != 0 ||
		run.StopCode != PurgeStopProblemReported || run.Purge.StopCode != PurgeStopProblemReported {
		t.Fatalf("%+v", run)
	}
	if len(sw.purges()) != 0 {
		t.Fatalf("purged with a problem open: %v", sw.purges())
	}
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("the held original is gone: %v", err)
	}
	items, err := r.w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	var listed purge.Candidate
	for _, c := range items {
		if c.Name == held {
			listed = c
		}
	}
	if listed.State != purge.Waiting || listed.Reason != ProblemOpenReason {
		t.Fatalf("listed as %+v", listed)
	}
	if runs := r.w.autoPurgeTurn(context.Background()); len(runs) != 0 || len(sw.purges()) != 0 {
		t.Fatalf("an automatic run acted with a problem open: %+v %v", runs, sw.purges())
	}
	p.clear() // answered
	if runs := r.w.autoPurgeTurn(context.Background()); len(runs) != 1 || runs[0].Removed != 1 {
		t.Fatalf("%+v", runs)
	}
}

// Reported for the second film while the run removes the first original: the
// run stops before the second one, which stays.
func TestPurgeStopsWhenAProblemIsReportedMidRun(t *testing.T) {
	openGate(t)
	r, sw, a, b := keptTwo(t)
	p := withProblems(r)
	list, err := r.w.KeptOriginals()
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %+v", err, list)
	}
	want := map[string]string{}
	for _, k := range list {
		want[k.FixID] = k.ConfirmToken
	}
	var other string
	sw.purge = func(x swap.Record) (swap.Record, error) {
		other = a.ID
		if r.state(a.ID).Result.HeldOriginal == x.Path {
			other = b.ID
		}
		p.set(other) // the second film's report arrives while the first is removed
		return removeOnDisk(x)
	}
	run, err := r.w.DeleteOriginals(context.Background(), want, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if run.Purge == nil || run.Removed != 1 || run.Purge.StopCode != PurgeStopProblemReported ||
		run.StopCode != PurgeStopProblemReported || len(sw.purges()) != 1 {
		t.Fatalf("%+v %v", run, sw.purges())
	}
	kept := r.state(other).Result.HeldOriginal
	if _, err := os.Lstat(kept); err != nil {
		t.Fatalf("the second original is gone: %v", err)
	}
}
