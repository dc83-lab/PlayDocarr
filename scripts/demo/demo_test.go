package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// The demo talks to the real Jellyfin adapter; if the adapter starts asking
// for something the fake does not serve, this fails before a screenshot does.
func TestFakeServesTheAdapter(t *testing.T) {
	var unknown []string
	srv := httptest.NewServer(fakeHandler(func(f string, a ...any) { unknown = append(unknown, f) }))
	defer srv.Close()
	c := jellyfin.New(srv.URL, "demo-api-key")
	ctx := context.Background()
	if _, err := c.Info(ctx); err != nil {
		t.Fatalf("Info: %v", err)
	}
	files, err := c.Files(ctx)
	if err != nil {
		t.Fatalf("Files: %v", err)
	}
	// One file per version: each library entry, and the two stage 3 copies
	// listed beside their originals.
	if len(files) != len(library)+2 {
		t.Fatalf("Files: got %d, want %d", len(files), len(library)+2)
	}
	snap, err := c.Sessions(ctx)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(snap.Playing) == 0 {
		t.Fatalf("Sessions: no observation of the playing TV")
	}
	if len(unknown) != 0 {
		t.Fatalf("fake logged: %v", unknown)
	}
}

func TestSeedFillsEveryScreen(t *testing.T) {
	dir := t.TempDir()
	if err := seed(dir); err != nil {
		t.Fatal(err)
	}
	if err := seed(dir); err == nil {
		t.Fatal("a second seed into the same directory should be refused")
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	an, err := db.Analyses()
	// Five profile 7 analyses, one queued, and the remux and sidecar
	// analyses the stage 3 fixes rest on.
	if err != nil || len(an) != 8 {
		t.Fatalf("analyses: %d, %v", len(an), err)
	}
	sy, err := db.Symptoms()
	if err != nil || len(sy) != 2 {
		t.Fatalf("symptoms: %d, %v", len(sy), err)
	}

	// The current device: named, the default, bound to the TV's app.
	ds, err := db.Devices()
	if err != nil || len(ds) != 1 || ds[0].Name != deviceName || !ds[0].IsDefault || len(ds[0].PlayerIDs) != 1 {
		t.Fatalf("devices: %+v, %v", ds, err)
	}
	dev := ds[0]
	// One kind the device confirmed.
	ks, err := db.FixKinds(dev.ID)
	if err != nil || len(ks) != 1 || ks[0].State != plans.KindConfirmed || ks[0].Client != tvClient {
		t.Fatalf("device memory: %+v, %v", ks, err)
	}

	// History: two undone copies (the cleanup list's), one failed fix, three
	// finished stage 3 fixes; no copy waits for a check outside a plan (the
	// old seeded fix that waited with no buttons).
	fx, err := db.Fixes()
	if err != nil {
		t.Fatal(err)
	}
	states := map[fixqueue.State]int{}
	byID := map[string]fixqueue.Record{}
	for _, f := range fx {
		states[f.State]++
		byID[f.ID] = f
		if f.PlanID == "" && f.AwaitsCanaryAnswer() {
			t.Errorf("a fix outside a plan waits for a check: %+v", f)
		}
	}
	// Done: the three stage 3 fixes and the plan's test copy.
	if states[fixqueue.StateUndone] != 2 || states[fixqueue.StateFailed] != 1 || states[fixqueue.StateDone] != 4 || len(fx) != 7 {
		t.Fatalf("fixes: %v", states)
	}
	checkStage3History(t, fx)
	// run.sh passes the roots from the resolved temp dir (pwd -P). The page
	// finds a fix's library as the root its local path lies under, so every
	// film fix's library is the movies root, and the movies placement is
	// stored under that root, with its retention days for the undo confirm.
	movies := filepath.Join(localMedia, "movies")
	for _, f := range fx {
		if !strings.HasPrefix(f.LocalPath, movies+"/") {
			t.Errorf("%s: local path %s is not under the resolved movies root %s", f.ID, f.LocalPath, movies)
		}
	}
	var ps0 placement.Settings
	if err := json.Unmarshal([]byte(settingOf(t, db, placementKey(movies))), &ps0); err != nil ||
		!ps0.AddAudioTracks || ps0.AddAudioTracksSince == nil || ps0.RetentionDays <= 0 {
		t.Fatalf("the movies library is not approved for added tracks: %+v, %v", ps0, err)
	}

	// Two open plans for the device: the owner's test-first plan, whose test
	// copy waits for "did it play right?" with one film held for it, and an
	// agent's plan whose lossy film waits for the owner's yes.
	ps, err := db.Plans("", 10, 0)
	if err != nil || len(ps) != 2 {
		t.Fatalf("plans: %d, %v", len(ps), err)
	}
	var tested, lossy bool
	for _, row := range ps {
		var p plans.Plan
		if err := json.Unmarshal(row.Body, &p); err != nil {
			t.Fatal(err)
		}
		if !p.Open() || p.DeviceID != dev.ID || p.Mode != plans.ModeTestFirst {
			t.Errorf("plan %s: open %v, device %s, mode %s", p.ID, p.Open(), p.DeviceID, p.Mode)
		}
		held, test := 0, ""
		for _, it := range p.Items {
			if it.State == plans.ItemHeld {
				held++
			}
			if it.Test && it.FixID != "" {
				test = it.FixID
			}
		}
		switch {
		case p.CreatedBy.Role == plans.RoleOwner:
			rec := byID[test]
			if held != 1 || !rec.AwaitsCanaryAnswer() || rec.Result == nil || rec.Result.Sibling == "" {
				t.Errorf("the owner's plan: %d held, test %+v", held, rec)
			}
			open, err := db.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: plans.KindCanary, FixID: test})
			tested = err == nil && len(open) == 1
		case p.CreatedBy.Role == plans.RoleAgent:
			if len(p.Items) != 1 || p.Items[0].ActionClass != plans.ClassLossy || p.Items[0].State != plans.ItemPending {
				t.Errorf("the agent's plan: %+v", p.Items)
			}
			open, err := db.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: plans.KindLossy, PlanID: p.ID})
			lossy = err == nil && len(open) == 1
		}
	}
	if !tested || !lossy {
		t.Fatalf("open decisions: test question %v, lossy %v", tested, lossy)
	}
}

// run.sh asks for a report with no body: it is made for the current device,
// so the report page offers the choice (or names the open plans).
func TestTheDemoReportIsForTheNamedDevice(t *testing.T) {
	dir := t.TempDir()
	if err := seed(dir); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jf := httptest.NewServer(fakeHandler(t.Logf))
	defer jf.Close()
	raw, err := os.ReadFile(filepath.Join("..", "..", "profiles", profileID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var prof diagnose.Profile
	if err := json.Unmarshal(raw, &prof); err != nil {
		t.Fatal(err)
	}
	svc := plans.New(plans.Config{Store: db, Fixes: &demoFixes{db: db, clock: time.Now}, ScanGated: true})
	h := server.New(server.Config{Library: jellyfin.New(jf.URL, "demo-api-key"), Profiles: []diagnose.Profile{prof},
		Observed: db, Players: db, Captures: db, Devices: db, Analysis: storedAnalyses{db: db}, Plans: svc}).Handler()
	// The plan list and the open decisions read through the API as the page reads them.
	for path, want := range map[string]int{"/api/v1/plans?state=running&limit=200": 1, "/api/v1/plans?state=proposed&limit=200": 1,
		"/api/v1/decisions?state=open": 2} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8787"+path, nil))
		var got struct{ Plans, Decisions []json.RawMessage }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		n := len(got.Plans) + len(got.Decisions)
		if n != want {
			t.Errorf("%s: %d, want %d: %s", path, n, want, w.Body)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "http://127.0.0.1:8787/api/v1/reports", nil))
	var rep struct {
		DeviceID   string `json:"device_id"`
		DeviceName string `json:"device_name"`
	}
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &rep) != nil || rep.DeviceID == "" || rep.DeviceName != deviceName {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func settingOf(t *testing.T, db *store.Store, key string) string {
	t.Helper()
	v, err := db.Setting(key)
	if err != nil || v == "" {
		t.Fatalf("setting %s: %q, %v", key, v, err)
	}
	return v
}

// checkStage3History: History holds one finished fix of each stage 3 remedy,
// each with a passing check report of its recipe's checks, offered "Undo this
// fix", with a sparse stand-in where its copy or sidecar was published; the
// SRT sidecar carries the approval of its loss.
func checkStage3History(t *testing.T, fx []fixqueue.Record) {
	t.Helper()
	want := map[string][]string{
		fixqueue.RemedyRemuxToMKV: {verify.CheckStreamIdentity, verify.CheckTracks, verify.CheckTimeline, verify.CheckFrames},
		fixqueue.RemedyAddEAC3Track: {verify.CheckStreamIdentity, verify.CheckAddedTrack, verify.CheckAddedTimeline,
			verify.CheckAddedSound, verify.CheckFrames},
		fixqueue.RemedySRTSidecar: {verify.CheckSRTCues, verify.CheckSRTTiming, verify.CheckSRTText},
	}
	undoable := 0
	for _, f := range fx {
		checks, ok := want[f.Remedy]
		if !ok {
			continue
		}
		delete(want, f.Remedy)
		if f.State != fixqueue.StateDone || f.Result == nil || !f.Result.Report.OK() {
			t.Errorf("%s: %s, %+v", f.Remedy, f.State, f.Result)
			continue
		}
		names := map[string]bool{}
		for _, c := range f.Result.Report.Checks {
			names[c.Name] = true
		}
		for _, c := range checks {
			if !names[c] {
				t.Errorf("%s: no %s check in %+v", f.Remedy, c, f.Result.Report.Checks)
			}
		}
		if fixqueue.Undoable(f) {
			undoable++
		}
		st, err := os.Stat(f.Result.Sibling)
		if err != nil || st.Size() != f.CopyBytes || !strings.HasPrefix(f.Result.Sibling, localMedia+"/") {
			t.Errorf("%s: stand-in %s: %v, %v", f.Remedy, f.Result.Sibling, st, err)
		}
		lossy := f.Approval != nil && strings.HasPrefix(f.Approval.Loss, fix.SRTLoss)
		if fixqueue.NeedsApproval(f.Remedy) != lossy {
			t.Errorf("%s: approval %+v", f.Remedy, f.Approval)
		}
	}
	if len(want) != 0 || undoable == 0 {
		t.Fatalf("stage 3 fixes missing: %v; undoable: %d", want, undoable)
	}
}
