package plans

import (
	"sync"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// opened records what Config.OnOpen was told.
type opened struct {
	mu  sync.Mutex
	got []struct {
		d     Decision
		title string
	}
}

func (o *opened) record(d Decision, title string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.got = append(o.got, struct {
		d     Decision
		title string
	}{d, title})
}

func (o *opened) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.got)
}

// OnOpen hears of each decision once, as it opens: a decision open already
// is not announced again, and reading decisions announces nothing. A fix's
// decision carries its file's title, a plan's own none.
func TestOnOpenIsToldOncePerNewDecision(t *testing.T) {
	r := newRig(t)
	o := &opened{}
	r.svc.cfg.OnOpen = o.record

	// A lossy item opens the plan's lossy decision.
	r.file("lossy", 10, true)
	p := r.propose("lossy")
	if o.count() != 1 || o.got[0].d.Kind != KindLossy || o.got[0].d.PlanID != p.ID || o.got[0].title != "" ||
		o.got[0].d.State != "open" || o.got[0].d.ID == "" {
		t.Fatalf("lossy: %+v", o.got)
	}

	// A published canary opens a canary decision; told again, it stays one.
	_, fid := r.waitingCanary("a")
	if o.count() != 2 || o.got[1].d.Kind != KindCanary || o.got[1].d.FixID != fid || o.got[1].title != "Film a" {
		t.Fatalf("canary: %+v", o.got)
	}
	recs, _ := r.fixes.Records()
	for _, rec := range recs {
		if rec.ID == fid {
			r.svc.FixFinished(rec)
		}
	}
	if o.count() != 2 {
		t.Fatalf("the open canary decision was announced again: %+v", o.got)
	}

	// Reading decisions, one by one or as a list, announces nothing.
	if _, err := r.svc.Decision(o.got[1].d.ID); err != nil {
		t.Fatal(err)
	}
	r.all("", "", "")
	r.open("", "", "")
	if o.count() != 2 {
		t.Fatalf("a read announced a decision: %+v", o.got)
	}

	// A failed fix opens an error decision; a person's own Stop does not.
	_, fb := r.waitingCanary("b")
	r.svc.FixFinished(r.fixes.set(fb, func(x *fixqueue.Record) {
		x.State, x.Canary, x.Error = fixqueue.StateFailed, false, "tool exited 1"
	}))
	if o.count() != 4 || o.got[3].d.Kind != KindError || o.got[3].title != "Film b" {
		t.Fatalf("error: %+v", o.got)
	}
	_, fc := r.waitingCanary("c")
	r.svc.FixFinished(r.fixes.set(fc, func(x *fixqueue.Record) {
		x.State, x.Canary, x.Error = fixqueue.StateFailed, false, fixqueue.StoppedByPerson
	}))
	if o.count() != 5 {
		t.Fatalf("a person's stop was announced: %+v", o.got)
	}
}

// OnResolve hears of each decision once it is resolved, whoever resolved it:
// a person's answer and the server closing a question that went away alike.
func TestOnResolveIsToldOfEveryResolution(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	var got []Decision
	r.svc.cfg.OnResolve = func(d Decision) {
		mu.Lock()
		got = append(got, d)
		mu.Unlock()
	}
	told := func() []Decision {
		mu.Lock()
		defer mu.Unlock()
		return append([]Decision(nil), got...)
	}
	r.file("lossy", 10, true)
	p := r.propose("lossy")
	ds := r.open(KindLossy, p.ID, "")
	if len(ds) != 1 {
		t.Fatalf("lossy decisions %+v", ds)
	}
	// The person answers: told once, resolved, with the answer and who.
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionReject, "", owner, ""); err != nil {
		t.Fatal(err)
	}
	if g := told(); len(g) != 1 || g[0].ID != ds[0].ID || g[0].State != "resolved" || g[0].Resolution != ResolutionReject ||
		g[0].ResolvedBy == nil || g[0].ResolvedBy.Client != "web" {
		t.Fatalf("after the answer: %+v", g)
	}
	// Answered again: refused, and nobody is told twice.
	if _, err := r.svc.Resolve(ds[0].ID, ResolutionReject, "", owner, ""); err == nil {
		t.Fatal("a resolved decision was answered again")
	}
	if g := told(); len(g) != 1 {
		t.Fatalf("told again: %+v", g)
	}
	// The server closes a question that went away: told too.
	_, fb := r.waitingCanary("b")
	r.svc.FixFinished(r.fixes.set(fb, func(x *fixqueue.Record) {
		x.State, x.Canary, x.Error = fixqueue.StateFailed, false, "tool exited 1"
	}))
	errs := r.open(KindError, "", fb)
	if len(errs) != 1 {
		t.Fatalf("error decisions %+v", errs)
	}
	if _, err := r.svc.Resolve(errs[0].ID, ResolutionDismiss, "", owner, ""); err != nil {
		t.Fatal(err)
	}
	g := told()
	if last := g[len(g)-1]; last.ID != errs[0].ID || last.Resolution != ResolutionDismiss {
		t.Fatalf("after the dismiss: %+v", g)
	}
	seen := map[string]int{}
	for _, d := range g {
		seen[d.ID]++
		if d.State != "resolved" {
			t.Fatalf("told of an open decision: %+v", d)
		}
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("decision %s told %d times", id, n)
		}
	}
}
