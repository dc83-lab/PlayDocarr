package server

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// Plan items and the one-file preview carry an estimate from this server's
// finished fixes of the same recipe: none with fewer than three, then the
// median seconds per GB and the largest peak share times the file's size.
func TestPlanItemsAndThePreviewCarryAnEstimateFromHistory(t *testing.T) {
	pr := newPlanRig(t)
	dry := func() map[string]map[string]any {
		t.Helper()
		st, m := call(t, "POST", pr.url+"/api/v1/plans", "", "web",
			fmt.Sprintf(`{"device":%q,"source_ids":["s-mel","s-fel"],"mode":"untested","dry_run":true}`, pr.devID))
		if st != 200 {
			t.Fatalf("dry run: %d %v", st, m)
		}
		return itemsBy(t, m)
	}
	preview := func() map[string]any {
		t.Helper()
		resp, m := do(t, "GET", pr.url+"/api/v1/fixes/preview?source_id=s-mel", "", "")
		if resp.StatusCode != 200 {
			t.Fatalf("preview: %d %v", resp.StatusCode, m)
		}
		e, _ := m["estimate"].(map[string]any)
		return e
	}
	for id, it := range dry() {
		if e, _ := it["estimate"].(map[string]any); e["from"] != "none" || len(e) != 1 {
			t.Fatalf("%s without history: %v", id, it["estimate"])
		}
	}
	if e := preview(); e["from"] != "none" || len(e) != 1 {
		t.Fatalf("preview without history: %v", e)
	}

	// Three finished profile 7 conversions of 10 GB files: 50, 60 and 90
	// seconds per GB (median 60), peaks 1.5, 1.7 and 1.6 × the file.
	t0 := time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)
	for i, x := range []struct{ secs, factor float64 }{{500, 1.5}, {600, 1.7}, {900, 1.6}} {
		peak := int64(x.factor * 10e9)
		rec := fixqueue.Record{ID: "past-" + strconv.Itoa(i), Batch: "past", SourceID: "past-src-" + strconv.Itoa(i),
			Remedy: fixqueue.RemedyP7MELToP81, State: fixqueue.StateDone, Size: 10e9, Seconds: x.secs,
			PeakScratchBytes: peak / 2, PeakLibraryBytes: peak - peak/2, QueuedAt: t0, FinishedAt: t0.Add(time.Duration(i) * time.Hour)}
		if err := pr.db.SaveFix(rec); err != nil {
			t.Fatal(err)
		}
	}
	items := dry()
	for id, it := range items {
		size, _ := it["size"].(float64)
		e, _ := it["estimate"].(map[string]any)
		secs, _ := e["seconds"].(float64)
		peak, _ := e["peak_bytes"].(float64)
		// Both profile 7 remedies run one recipe, so the lossy file reads the
		// same history.
		if e["from"] != "history" || size <= 0 || secs != float64(int64(60*size/1e9+0.5)) || peak < 1.6999*size || peak > 1.7001*size+1 {
			t.Fatalf("%s with history (size %v): %v", id, size, e)
		}
	}
	if e := preview(); e["from"] != "history" || e["seconds"] != items["s-mel"]["estimate"].(map[string]any)["seconds"] {
		t.Fatalf("preview with history: %v (plan item %v)", e, items["s-mel"]["estimate"])
	}

	// A stored plan and the list of plans carry it too.
	st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "web",
		fmt.Sprintf(`{"device":%q,"source_ids":["s-mel"],"mode":"untested"}`, pr.devID))
	if st != 201 {
		t.Fatalf("plan: %d %v", st, plan)
	}
	if e, _ := itemsBy(t, plan)["s-mel"]["estimate"].(map[string]any); e["from"] != "history" {
		t.Fatalf("stored plan: %v", e)
	}
	_, list := do(t, "GET", pr.url+"/api/v1/plans", "", "")
	ps, _ := list["plans"].([]any)
	if len(ps) != 1 {
		t.Fatalf("plans: %v", list)
	}
	if e, _ := itemsBy(t, ps[0].(map[string]any))["s-mel"]["estimate"].(map[string]any); e["from"] != "history" {
		t.Fatalf("listed plan: %v", e)
	}
}
