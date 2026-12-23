package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// originalsStub is a fix worker that answers only what the originals routes
// ask; the worker's own checks are fixqueue's tests (its replace gate cannot
// be opened from here).
type originalsStub struct {
	Fixer // nil: any other method is not called by these routes
	mu    sync.Mutex
	kept  []fixqueue.KeptOriginal
	recs  []fixqueue.Record // Records answers them
	err   error             // DeleteOriginals answers it
	asked []map[string]string
	by    []string
}

func (s *originalsStub) Status() fixqueue.Status             { return fixqueue.Status{On: true} }
func (s *originalsStub) Records() ([]fixqueue.Record, error) { return s.recs, nil }
func (s *originalsStub) KeptTotals() (fixqueue.KeptTotals, error) {
	return fixqueue.KeptTotals{}, nil
}
func (s *originalsStub) KeptOriginals() ([]fixqueue.KeptOriginal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]fixqueue.KeptOriginal(nil), s.kept...), nil
}

func (s *originalsStub) DeleteOriginals(_ context.Context, want map[string]string, by string) (fixqueue.DeleteOriginalsRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked, s.by = append(s.asked, want), append(s.by, by)
	if s.err != nil {
		return fixqueue.DeleteOriginalsRun{}, s.err
	}
	run := fixqueue.DeleteOriginalsRun{Films: []fixqueue.DeleteOriginalOutcome{}}
	for id := range want {
		run.Films = append(run.Films, fixqueue.DeleteOriginalOutcome{FixID: id, Outcome: fixqueue.DeleteDeleted, FreedBytes: 7})
		run.Removed++
		run.FreedBytes += 7
	}
	return run, nil
}

func originalsServer(t *testing.T) (string, *originalsStub) {
	t.Helper()
	st := &originalsStub{kept: []fixqueue.KeptOriginal{
		{FixID: "a", Title: "A", Original: "/l/A/A.mkv", Copy: "/l/A/A - fixed.mkv", FreesBytes: 7, Eligible: true, ConfirmToken: "ta"},
		{FixID: "b", Title: "B", Original: "/l/B/B.mkv", Copy: "/l/B/B - fixed.mkv", FreesBytes: 5, Eligible: true, ConfirmToken: "tb"},
		{FixID: "c", Title: "C", Original: "/l/C/C.mkv", Copy: "/l/C/C - fixed.mkv", FreesBytes: 9, Reason: "the original has 2 links, probably still seeding"},
	}}
	s := httptest.NewServer(New(Config{Fixes: st, Version: "test"}).Handler())
	t.Cleanup(s.Close)
	return s.URL + "/api/v1", st
}

// While the replace gate is shut (every release so far) every originals
// route answers 409 replace_gate_closed with the plain reason, and the worker
// is never asked.
func TestOriginalsRoutesWhileTheGateIsShut(t *testing.T) {
	shutGate(t)
	url, st := originalsServer(t)
	for _, c := range [][3]string{
		{"GET", "/originals", ""},
		{"POST", "/originals", `{"list_token":"x"}`},
		{"POST", "/fixes/a/delete-original", `{"confirm_token":"ta"}`},
	} {
		code, m := call(t, c[0], url+c[1], "", "", c[2])
		if code != 409 || m["error"] != "replace_gate_closed" || m["message"] != msgDeleteNotOffered || m["replace_enabled"] != false {
			t.Errorf("%s %s: %d %v", c[0], c[1], code, m)
		}
	}
	if len(st.asked) != 0 {
		t.Fatal("the worker was asked to delete")
	}
}

func TestOriginalsList(t *testing.T) {
	openGate(t)
	url, _ := originalsServer(t)
	code, m := call(t, "GET", url+"/originals", "", "", "")
	items, _ := m["items"].([]any)
	waiting, _ := m["waiting"].([]any)
	if code != 200 || len(items) != 2 || len(waiting) != 1 || m["frees_bytes"] != 12.0 || m["list_token"] == "" ||
		m["max_per_request"] != float64(fixqueue.PurgeMaxNames) {
		t.Fatalf("%d %v", code, m)
	}
	if w := waiting[0].(map[string]any); w["fix_id"] != "c" || w["reason"] == "" || w["confirm_token"] != nil {
		t.Fatalf("waiting %v", w)
	}
	// Agent tools get no way to delete, not even the list.
	if code, m := call(t, "GET", url+"/originals", "", "mcp", ""); code != 403 || m["error"] != "agents_cannot_delete" {
		t.Fatalf("mcp: %d %v", code, m)
	}
}

func TestDeleteOneOriginal(t *testing.T) {
	openGate(t)
	url, st := originalsServer(t)
	code, m := call(t, "POST", url+"/fixes/a/delete-original", "", "web", `{"confirm_token":"ta"}`)
	run := sub(m, "run")
	if code != 200 || run["removed"] != 1.0 || run["freed_bytes"] != 7.0 {
		t.Fatalf("%d %v", code, m)
	}
	if len(st.asked) != 1 || st.asked[0]["a"] != "ta" || len(st.asked[0]) != 1 || st.by[0] == "" {
		t.Fatalf("asked %v by %v", st.asked, st.by)
	}
	// A film that may not go now: refused with its reason, the worker not asked.
	code, m = call(t, "POST", url+"/fixes/c/delete-original", "", "", `{"confirm_token":"tc"}`)
	if code != 409 || m["error"] != "not_deletable" || m["message"] != "the original has 2 links, probably still seeding" {
		t.Fatalf("waiting film: %d %v", code, m)
	}
	for _, body := range []string{``, `{}`, `{"confirm_token":""}`, `{"confirm_token":"ta","x":1}`} {
		if code, m := call(t, "POST", url+"/fixes/a/delete-original", "", "", body); code != 400 {
			t.Errorf("body %q: %d %v", body, code, m)
		}
	}
	if code, m := call(t, "POST", url+"/fixes/a/delete-original", "", "mcp", `{"confirm_token":"ta"}`); code != 403 {
		t.Fatalf("mcp: %d %v", code, m)
	}
	if len(st.asked) != 1 {
		t.Fatalf("asked %d times", len(st.asked))
	}

	// The worker's refusals, each with its code.
	for _, c := range []struct {
		err  error
		code int
		name string
	}{
		{&fixqueue.NotDeletableError{FixID: "a", Reason: "the test of this copy did not pass"}, 409, "not_deletable"},
		{fixqueue.ErrOriginalsChanged, 409, "list_changed"},
		{fmt.Errorf("%w: something is playing", fixqueue.ErrPurgeWaiting), 409, "waiting_idle"},
		{fixqueue.ErrPurgeRunning, 409, "busy"},
		{fixqueue.ErrPurgeOff, 409, "fixes_off"},
		{fmt.Errorf("%w: a", fixqueue.ErrNotFound), 404, "not_found"},
		{fixqueue.ErrReplaceGateClosed, 409, "replace_gate_closed"},
	} {
		st.mu.Lock()
		st.err = c.err
		st.mu.Unlock()
		if code, m := call(t, "POST", url+"/fixes/a/delete-original", "", "", `{"confirm_token":"ta"}`); code != c.code || m["error"] != c.name {
			t.Errorf("%v: %d %v", c.err, code, m)
		}
	}
}

func TestDeleteEveryEligibleOriginal(t *testing.T) {
	openGate(t)
	url, st := originalsServer(t)
	_, list := call(t, "GET", url+"/originals", "", "", "")
	token := list["list_token"].(string)
	code, m := call(t, "POST", url+"/originals", "", "", `{"list_token":"stale"}`)
	if code != 409 || m["error"] != "list_changed" || m["list_token"] != token || len(st.asked) != 0 {
		t.Fatalf("stale: %d %v", code, m)
	}
	code, m = call(t, "POST", url+"/originals", "", "", `{"list_token":"`+token+`"}`)
	if code != 200 || sub(m, "run")["removed"] != 2.0 {
		t.Fatalf("%d %v", code, m)
	}
	if len(st.asked) != 1 || len(st.asked[0]) != 2 || st.asked[0]["a"] != "ta" || st.asked[0]["b"] != "tb" {
		t.Fatalf("asked %v: only the eligible films, each with its token", st.asked)
	}
	if code, _ := call(t, "POST", url+"/originals", "", "", `{}`); code != 400 {
		t.Fatalf("no token: %d", code)
	}
}

// A film whose kind has an open "something was wrong" on its plan's device is
// not offered: GET /originals lists it as waiting with the reason and leaves
// it out of the list token, and neither delete route asks the worker about
// it. A film of the same kind on another device's plan is still offered.
func TestOriginalsHoldAKindReportedWrong(t *testing.T) {
	openGate(t)
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, p := range []store.PlanRow{{ID: "plan-tv", DeviceID: "tv", State: "approved", CreatedAt: now},
		{ID: "plan-box", DeviceID: "box", State: "approved", CreatedAt: now}} {
		if _, _, err := db.CreatePlan(p); err != nil {
			t.Fatal(err)
		}
	}
	body, _ := json.Marshal(map[string]string{"device_id": "tv", "recipe": string(fixqueue.RecipeOf(fixqueue.RemedyP7MELToP81))})
	if _, _, err := db.OpenDecision(store.DecisionRow{Kind: plans.KindWrong, PlanID: "plan-tv", FixID: "x", CreatedAt: now, Body: body}); err != nil {
		t.Fatal(err)
	}
	st := &originalsStub{
		kept: []fixqueue.KeptOriginal{
			{FixID: "a", Title: "A", FreesBytes: 7, Eligible: true, ConfirmToken: "ta"},
			{FixID: "b", Title: "B", FreesBytes: 5, Eligible: true, ConfirmToken: "tb"},
		},
		recs: []fixqueue.Record{
			{ID: "a", PlanID: "plan-tv", Remedy: fixqueue.RemedyP7MELToP81},
			{ID: "b", PlanID: "plan-box", Remedy: fixqueue.RemedyP7MELToP81},
		},
	}
	hs := httptest.NewServer(New(Config{Fixes: st, Plans: plans.New(plans.Config{Store: db, Logf: t.Logf}), Version: "test"}).Handler())
	t.Cleanup(hs.Close)
	url := hs.URL + "/api/v1"

	code, m := call(t, "GET", url+"/originals", "", "", "")
	items, _ := m["items"].([]any)
	waiting, _ := m["waiting"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["fix_id"] != "b" || len(waiting) != 1 || m["frees_bytes"] != 5.0 {
		t.Fatalf("%d %v", code, m)
	}
	if w := waiting[0].(map[string]any); w["fix_id"] != "a" || w["reason"] != msgWrongOpen || w["confirm_token"] != nil {
		t.Fatalf("waiting %v", w)
	}
	if m["list_token"] != fixqueue.OriginalsToken([]fixqueue.KeptOriginal{st.kept[1]}) {
		t.Fatalf("the list token covers the held film: %v", m["list_token"])
	}
	code, m = call(t, "POST", url+"/fixes/a/delete-original", "", "", `{"confirm_token":"ta"}`)
	if code != 409 || m["error"] != "not_deletable" || m["message"] != msgWrongOpen {
		t.Fatalf("%d %v", code, m)
	}
	// The bulk route deletes only what the list offered.
	code, m = call(t, "POST", url+"/originals", "", "", `{"list_token":"`+listTokenNow(t, url)+`"}`)
	if code != 200 || len(st.asked) != 1 || len(st.asked[0]) != 1 || st.asked[0]["b"] != "tb" {
		t.Fatalf("%d %v asked %v", code, m, st.asked)
	}
}

// listTokenNow is the list token GET /originals shows now.
func listTokenNow(t *testing.T, url string) string {
	t.Helper()
	_, m := call(t, "GET", url+"/originals", "", "", "")
	tok, _ := m["list_token"].(string)
	return tok
}
