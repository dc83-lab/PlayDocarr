package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// The schema before plans and decisions were kept.
const schemaBeforePlans = 14

func TestPlansRoundTripPagingAndIdempotency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t0 := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	for i, key := range []string{"", "k1", ""} {
		p := PlanRow{ID: fmt.Sprintf("p%d", i), DeviceID: "dev", State: "proposed", IdempotencyKey: key,
			PlanHash: "h", CreatedAt: t0.Add(time.Duration(i) * time.Minute), Body: json.RawMessage(`{"n":` + fmt.Sprint(i) + `}`)}
		got, created, err := s.CreatePlan(p)
		if err != nil || !created || got.ID != p.ID || got.IdempotencyKey != key || !got.UpdatedAt.Equal(p.CreatedAt) {
			t.Fatalf("%d: %+v %v %v", i, got, created, err)
		}
	}
	// The same key names the same plan; nothing new is kept.
	again, created, err := s.CreatePlan(PlanRow{ID: "p9", DeviceID: "other", State: "proposed", IdempotencyKey: "k1", CreatedAt: t0})
	if err != nil || created || again.ID != "p1" || again.DeviceID != "dev" {
		t.Fatalf("%+v %v %v", again, created, err)
	}
	if _, err := s.Plan("p9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a repeated key kept a plan: %v", err)
	}
	if p, err := s.PlanByKey("k1"); err != nil || p.ID != "p1" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := s.PlanByKey(""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty key found %v", err)
	}
	if _, _, err := s.CreatePlan(PlanRow{State: "proposed"}); !errors.Is(err, ErrPlanID) {
		t.Fatalf("plan without id: %v", err)
	}
	s.Close()

	s = open(t, path)
	defer s.Close()
	all, err := s.Plans("", 0, 0)
	if err != nil || len(all) != 3 || all[0].ID != "p2" || all[2].ID != "p0" || string(all[2].Body) != `{"n":0}` {
		t.Fatalf("%+v %v", all, err)
	}
	page, err := s.Plans("", 1, 1)
	if err != nil || len(page) != 1 || page[0].ID != "p1" {
		t.Fatalf("%+v %v", page, err)
	}

	// UpdatePlan writes state, hash and body; an error leaves the plan as it was.
	later := t0.Add(time.Hour)
	got, err := s.UpdatePlan("p0", func(p PlanRow) (PlanRow, error) {
		p.State, p.PlanHash, p.UpdatedAt, p.Body = "approved", "h2", later, json.RawMessage(`{"n":"x"}`)
		p.DeviceID, p.IdempotencyKey = "changed", "changed"
		return p, nil
	})
	if err != nil || got.State != "approved" || got.PlanHash != "h2" || !got.UpdatedAt.Equal(later) ||
		got.DeviceID != "dev" || got.IdempotencyKey != "" || !got.CreatedAt.Equal(t0) {
		t.Fatalf("%+v %v", got, err)
	}
	boom := errors.New("no")
	if _, err := s.UpdatePlan("p0", func(p PlanRow) (PlanRow, error) { p.State = "running"; return p, boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if p, _ := s.Plan("p0"); p.State != "approved" {
		t.Fatalf("a refused change was written: %+v", p)
	}
	if _, err := s.UpdatePlan("nope", func(p PlanRow) (PlanRow, error) { return p, nil }); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if ap, err := s.Plans("approved", 10, 0); err != nil || len(ap) != 1 || ap[0].ID != "p0" {
		t.Fatalf("%+v %v", ap, err)
	}
}

func TestDecisionsOpenOnceAndResolveOnce(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	t0 := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	d, created, err := s.OpenDecision(DecisionRow{Kind: "plan", PlanID: "p1", CreatedAt: t0, Body: json.RawMessage(`{"a":1}`)})
	if err != nil || !created || d.ID == "" || d.State != DecisionOpen || !d.ResolvedAt.IsZero() {
		t.Fatalf("%+v %v %v", d, created, err)
	}
	// One open decision per kind and plan and fix.
	same, created, err := s.OpenDecision(DecisionRow{Kind: "plan", PlanID: "p1", CreatedAt: t0.Add(time.Minute)})
	if err != nil || created || same.ID != d.ID {
		t.Fatalf("%+v %v %v", same, created, err)
	}
	other, created, err := s.OpenDecision(DecisionRow{Kind: "lossy", PlanID: "p1", CreatedAt: t0.Add(time.Minute)})
	if err != nil || !created || other.ID == d.ID {
		t.Fatalf("%+v %v %v", other, created, err)
	}
	canary, created, err := s.OpenDecision(DecisionRow{ID: "c1", Kind: "canary", PlanID: "p1", FixID: "f1", CreatedAt: t0.Add(2 * time.Minute)})
	if err != nil || !created || canary.ID != "c1" {
		t.Fatalf("%+v %v %v", canary, created, err)
	}
	if _, _, err := s.OpenDecision(DecisionRow{PlanID: "p1"}); !errors.Is(err, ErrDecisionKind) {
		t.Fatal(err)
	}
	// The database itself refuses a second open one.
	if _, err := s.db.Exec(`INSERT INTO decisions(id, kind, plan_id, fix_id, state, created_at, body) VALUES('x','plan','p1','','open',1,'{}')`); err == nil {
		t.Fatal("two open decisions of one kind for one plan")
	}

	opened, err := s.OpenDecisions()
	if err != nil || len(opened) != 3 || opened[0].ID != "c1" {
		t.Fatalf("%+v %v", opened, err)
	}

	// An open decision's body may change while it waits; nil leaves it.
	upd, err := s.UpdateOpenDecision("c1", func(DecisionRow) (json.RawMessage, error) { return json.RawMessage(`{"evidence":["x"]}`), nil })
	if err != nil || upd.State != DecisionOpen || string(upd.Body) != `{"evidence":["x"]}` {
		t.Fatalf("update: %+v %v", upd, err)
	}
	if same, err := s.UpdateOpenDecision("c1", func(DecisionRow) (json.RawMessage, error) { return nil, nil }); err != nil || string(same.Body) != `{"evidence":["x"]}` {
		t.Fatalf("no change: %+v %v", same, err)
	}
	if _, err := s.UpdateOpenDecision("nope", func(DecisionRow) (json.RawMessage, error) { return nil, nil }); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	// A refused resolution leaves it open.
	boom := errors.New("no")
	if _, err := s.ResolveDecision(d.ID, t0, func(DecisionRow) (json.RawMessage, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	at := t0.Add(time.Hour)
	got, err := s.ResolveDecision(d.ID, at, func(cur DecisionRow) (json.RawMessage, error) {
		if string(cur.Body) != `{"a":1}` {
			t.Fatalf("body %s", cur.Body)
		}
		return json.RawMessage(`{"resolution":"approve"}`), nil
	})
	if err != nil || got.State != DecisionResolved || !got.ResolvedAt.Equal(at) || string(got.Body) != `{"resolution":"approve"}` {
		t.Fatalf("%+v %v", got, err)
	}
	called := false
	again, err := s.ResolveDecision(d.ID, at, func(DecisionRow) (json.RawMessage, error) { called = true; return nil, nil })
	if !errors.Is(err, ErrDecisionResolved) || called || again.State != DecisionResolved {
		t.Fatalf("resolved twice: %+v %v %v", again, err, called)
	}
	if _, err := s.UpdateOpenDecision(d.ID, func(DecisionRow) (json.RawMessage, error) { called = true; return nil, nil }); !errors.Is(err, ErrDecisionResolved) || called {
		t.Fatalf("a resolved decision changed: %v %v", err, called)
	}
	if _, err := s.ResolveDecision("nope", at, func(DecisionRow) (json.RawMessage, error) { return nil, nil }); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	// Once resolved, the same kind may open again for the plan.
	reopened, created, err := s.OpenDecision(DecisionRow{Kind: "plan", PlanID: "p1", CreatedAt: at})
	if err != nil || !created || reopened.ID == d.ID {
		t.Fatalf("%+v %v %v", reopened, created, err)
	}

	byPlan, err := s.Decisions(DecisionFilter{PlanID: "p1", Kind: "plan"})
	if err != nil || len(byPlan) != 2 || byPlan[0].ID != reopened.ID {
		t.Fatalf("%+v %v", byPlan, err)
	}
	resolved, err := s.Decisions(DecisionFilter{State: DecisionResolved})
	if err != nil || len(resolved) != 1 || resolved[0].ID != d.ID {
		t.Fatalf("%+v %v", resolved, err)
	}
	byFix, err := s.Decisions(DecisionFilter{FixID: "f1", Limit: 1})
	if err != nil || len(byFix) != 1 || byFix[0].ID != "c1" {
		t.Fatalf("%+v %v", byFix, err)
	}
	if one, err := s.Decision("c1"); err != nil || one.Kind != "canary" || one.FixID != "f1" {
		t.Fatalf("%+v %v", one, err)
	}
	if _, err := s.Decision("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// An existing database gains the tables and keeps its fixes, which read as
// they did: a confirmed canary passed, an unconfirmed one waits.
func TestMigrationAddsPlansAndKeepsFixes(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforePlans], "CREATE TABLE plans") {
		t.Fatalf("migration %d is not the plans one", schemaBeforePlans+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforePlans] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforePlans)); err != nil {
		t.Fatal(err)
	}
	// Records as the previous version wrote them: no canary state, no plan.
	for _, q := range []string{
		`INSERT INTO fixes(id, batch, source_id, state, queued_ns, record) VALUES('a','b','s1','done',1,
			'{"id":"a","batch":"b","source_id":"s1","remedy":"dv_p7_mel_to_p81","state":"done","attempts":1,"canary":true,"confirmed_at":"2026-12-01T00:00:00Z"}')`,
		`INSERT INTO fixes(id, batch, source_id, state, queued_ns, record) VALUES('c','d','s2','done',2,
			'{"id":"c","batch":"d","source_id":"s2","remedy":"dv_p7_mel_to_p81","state":"done","attempts":1,"canary":true}')`,
		`INSERT INTO fixes(id, batch, source_id, state, queued_ns, record) VALUES('e','d','s3','queued',3,
			'{"id":"e","batch":"d","source_id":"s3","remedy":"dv_p7_mel_to_p81","state":"queued","attempts":0}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforePlans || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	recs, err := s.Fixes()
	if err != nil || len(recs) != 3 {
		t.Fatalf("%+v %v", recs, err)
	}
	if recs[0].CanaryStatus() != fixqueue.CanaryPassed || recs[1].CanaryStatus() != fixqueue.CanaryWaiting ||
		!recs[1].AwaitsCanaryAnswer() || recs[2].CanaryStatus() != "" || recs[2].PlanID != "" {
		t.Fatalf("%+v", recs)
	}
	if ps, err := s.Plans("", 0, 0); err != nil || len(ps) != 0 {
		t.Fatalf("%+v %v", ps, err)
	}
	if ds, err := s.OpenDecisions(); err != nil || len(ds) != 0 {
		t.Fatalf("%+v %v", ds, err)
	}
	if _, _, err := s.CreatePlan(PlanRow{ID: "p", DeviceID: "dev", State: "proposed", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}
