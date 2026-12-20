package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// History and Settings → Cleanup read through the API as the page reads
// them, with fixes on as run.sh starts them (the worker never runs here):
// the three stage 3 fixes are done and offered "Undo this fix", each undone
// copy carries the date it goes, and the cleanup list has one eligible and
// one waiting copy that only a person's click removes.
func TestHistoryAndCleanupThroughTheAPI(t *testing.T) {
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
	roots := []string{filepath.Join(localMedia, "movies"), filepath.Join(localMedia, "shows")}
	w := fixqueue.New(fixqueue.Config{Store: db, Journal: db, Roots: roots,
		Placement: func(root string) (placement.Settings, error) {
			v, err := db.Setting(placementKey(root))
			if err != nil || v == "" {
				return placement.Defaults(), err
			}
			var ps placement.Settings
			return ps, json.Unmarshal([]byte(v), &ps)
		},
		Probe: func(string) (fsops.Capabilities, error) { return fsops.Capabilities{LinkNoReplace: true}, nil }})
	h := server.New(server.Config{Library: jellyfin.New(jf.URL, "demo-api-key"), Profiles: []diagnose.Profile{prof},
		Observed: db, Players: db, Captures: db, Devices: db, Prefs: db, Analysis: storedAnalyses{db: db},
		Fixes: w, PurgeRuns: db}).Handler()
	get := func(path string, v any) {
		t.Helper()
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, httptest.NewRequest("GET", "http://127.0.0.1:8787"+path, nil))
		if rw.Code != 200 || json.Unmarshal(rw.Body.Bytes(), v) != nil {
			t.Fatalf("%s: %d %s", path, rw.Code, rw.Body)
		}
	}

	var hist struct {
		Fixes []struct {
			ID       string         `json:"id"`
			Remedy   string         `json:"remedy"`
			State    fixqueue.State `json:"state"`
			Undoable bool           `json:"undoable"`
			PurgeAt  time.Time      `json:"purge_at"`
		} `json:"fixes"`
	}
	get("/api/v1/fixes", &hist)
	stage3 := map[string]bool{fixqueue.RemedyRemuxToMKV: false, fixqueue.RemedyAddEAC3Track: false, fixqueue.RemedySRTSidecar: false}
	undone := 0
	for _, f := range hist.Fixes {
		if _, ok := stage3[f.Remedy]; ok {
			if f.State != fixqueue.StateDone || !f.Undoable {
				t.Errorf("History %s: %s, undoable %v", f.Remedy, f.State, f.Undoable)
			}
			stage3[f.Remedy] = true
		}
		if f.State == fixqueue.StateUndone {
			undone++
			if f.PurgeAt.IsZero() {
				t.Errorf("History %s: an undone copy without its purge date", f.ID)
			}
		}
	}
	for r, seen := range stage3 {
		if !seen {
			t.Errorf("History has no %s fix", r)
		}
	}
	if undone != 2 {
		t.Errorf("History: %d undone copies, want 2", undone)
	}

	var cl struct {
		On    bool              `json:"on"`
		Items []purge.Candidate `json:"items"`
	}
	get("/api/v1/purge", &cl)
	states := map[purge.State]int{}
	for _, c := range cl.Items {
		states[c.State]++
		if c.State == purge.Waiting && !c.EligibleAt.After(time.Now()) {
			t.Errorf("waiting %s without a later date: %v", c.FixID, c.EligibleAt)
		}
	}
	if !cl.On || len(cl.Items) != 2 || states[purge.Eligible] != 1 || states[purge.Waiting] != 1 {
		t.Fatalf("Cleanup: on %v, %+v", cl.On, cl.Items)
	}
}
