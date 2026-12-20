package server

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// fakeFixer records each job and reports a verified copy; ending, when set, is
// what its file's name has after the film's ("" = " - <label>.mkv").
type fakeFixer struct {
	mu     sync.Mutex
	jobs   []fix.Job
	ending string
}

func (f *fakeFixer) run(_ context.Context, j fix.Job) (fix.Result, error) {
	f.mu.Lock()
	f.jobs = append(f.jobs, j)
	f.mu.Unlock()
	ending := f.ending
	if ending == "" {
		ending = " - " + j.Label + ".mkv"
	}
	return fix.Result{Sibling: strings.TrimSuffix(j.Original, ".mkv") + ending,
		Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}, nil
}

func (f *fakeFixer) Jobs() []fix.Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fix.Job(nil), f.jobs...)
}

func refusalCodes(m map[string]any) string {
	var codes []string
	for _, r := range m["refused"].([]any) {
		codes = append(codes, r.(map[string]any)["code"].(string))
	}
	return strings.Join(codes, ",")
}

func waitFixes(t *testing.T, url string, cond func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, m := do(t, "GET", url+"/api/v1/fixes", "", "")
		if cond(m) {
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixes never got there: %v", m)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFixRoundTripKeepsTheRulesAndWaitsOnTheCanary(t *testing.T) {
	ff := &fakeFixer{}
	rig := newRigWithFixes(t, "", ff.run)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)

	if resp, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`); resp.StatusCode != 409 || m["error"] != "consent_required" {
		t.Fatalf("a fix without the consent: %d %v", resp.StatusCode, m)
	}
	if resp, _ := do(t, "PUT", rig.url+"/api/v1/settings/work", "",
		openWork()); resp.StatusCode != 200 {
		t.Fatalf("work settings: %d", resp.StatusCode)
	}
	if resp, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"],"path":"/etc/passwd"}`); resp.StatusCode != 400 {
		t.Fatalf("a path was accepted: %d %v", resp.StatusCode, m)
	}
	// Not analysed yet: nothing is queued.
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel","s-plain","nope"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != RefuseNotLossless+","+RefuseNotLossless+","+RefuseNotInReport {
		t.Fatalf("before analysis: %v", m)
	}

	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`)
	waitDone(t, rig.url, 2)

	// The library is still report only.
	_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel","s-fel"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != RefuseLossyNeedsApproval+",report_only" {
		t.Fatalf("report only library: %v", m)
	}
	if resp, _ := do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`); resp.StatusCode != 200 {
		t.Fatalf("placement: %d", resp.StatusCode)
	}
	_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+repID+`"}`)
	if m["queued"] != float64(1) || m["batch"] == "" || refusalCodes(m) != "" {
		t.Fatalf("queue the report: %v", m)
	}

	list := waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	fixes := list["fixes"].([]any)
	first := fixes[0].(map[string]any)
	if first["state"] != "done" || first["canary"] != true || first["source_id"] != "s-mel" {
		t.Fatalf("fix: %v", first)
	}
	// The forecast shown before the fix is kept; the report made before the
	// copy existed does not list it.
	if fc, _ := first["grouping_forecast"].(map[string]any); fc == nil || fc["tile"] == "" || fc["tile_reason"] == "" ||
		first["tile"] != "not_scanned" || first["default_version"] != nil {
		t.Fatalf("tile: %v", first)
	}
	jobs := ff.Jobs()
	realRoot, _ := filepath.EvalSymlinks(rig.root)
	if len(jobs) != 1 || filepath.Dir(jobs[0].Original) != realRoot || jobs[0].Label != "direct play" {
		t.Fatalf("jobs: %+v", jobs)
	}

	_, h := do(t, "GET", rig.url+"/api/v1/health", "", "")
	if h["writes_enabled"] != true || h["mode"] != "keep-both" || h["fixes"].(map[string]any)["on"] != true {
		t.Fatalf("health: %v", h)
	}

	id := first["id"].(string)
	if resp, m := do(t, "POST", rig.url+"/api/v1/fixes/"+id+"/confirm", "", ""); resp.StatusCode != 200 || m["confirmed_at"] == nil {
		t.Fatalf("confirm: %d %v", resp.StatusCode, m)
	}
	if resp, _ := do(t, "POST", rig.url+"/api/v1/fixes/"+id+"/confirm", "", ""); resp.StatusCode != 409 {
		t.Fatalf("second confirm: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", rig.url+"/api/v1/fixes/nope/confirm", "", ""); resp.StatusCode != 404 {
		t.Fatalf("unknown confirm: %d", resp.StatusCode)
	}
	_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	if m["already_fixed"] != float64(1) || m["queued"] != float64(0) {
		t.Fatalf("a fixed file again: %v", m)
	}
	if resp, m := do(t, "DELETE", rig.url+"/api/v1/fixes/queue", "", ""); resp.StatusCode != 200 || m["dropped"] != float64(0) {
		t.Fatalf("delete: %d %v", resp.StatusCode, m)
	}
}

func TestFixRoutesNeedTheTokenAndAServerWithoutFixesSaysSo(t *testing.T) {
	rig := newRigWithFixes(t, "tok", (&fakeFixer{}).run)
	for _, c := range [][2]string{{"POST", "/fixes"}, {"GET", "/fixes"}, {"POST", "/fixes/x/confirm"}, {"POST", "/fixes/x/undo"}, {"DELETE", "/fixes/queue"}} {
		if resp, _ := do(t, c[0], rig.url+"/api/v1"+c[1], "", `{}`); resp.StatusCode != 401 {
			t.Fatalf("%v without a token: %d", c, resp.StatusCode)
		}
	}
	plain := newAnalysisRig(t, "")
	if resp, m := do(t, "POST", plain.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`); resp.StatusCode != 503 {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	_, h := do(t, "GET", plain.url+"/api/v1/health", "", "")
	if h["writes_enabled"] != false || h["mode"] != "report-only" {
		t.Fatalf("health: %v", h)
	}
	_, l := do(t, "GET", plain.url+"/api/v1/fixes", "", "")
	if l["worker"].(map[string]any)["on"] != false {
		t.Fatalf("list: %v", l)
	}
}

func TestLossyFixNeedsANamedApprovalAndRecordsIt(t *testing.T) {
	ff := &fakeFixer{}
	rig := newRigWithFixes(t, "", ff.run)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`)
	waitDone(t, rig.url, 2)

	// A whole report is never approved for loss, and a note needs an approval.
	if resp, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+repID+`","approve_lossy":true}`); resp.StatusCode != 400 {
		t.Fatalf("report-wide approval: %d %v", resp.StatusCode, m)
	}
	if resp, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-fel"],"approval_note":"x"}`); resp.StatusCode != 400 {
		t.Fatalf("note without approval: %d %v", resp.StatusCode, m)
	}
	// Named without the approval: refused with the reason the analysis gave.
	_, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-fel"]}`)
	if m["queued"] != float64(0) || refusalCodes(m) != RefuseLossyNeedsApproval {
		t.Fatalf("lossy without approval: %v", m)
	}
	if r := m["refused"].([]any)[0].(map[string]any); !strings.Contains(r["reason"].(string), "FEL") {
		t.Fatalf("the refusal does not say what is lost: %v", r)
	}
	// A report-wide request leaves the lossy file out silently.
	_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"report_id":"`+repID+`"}`)
	if m["queued"] != float64(1) || refusalCodes(m) != "" {
		t.Fatalf("report-wide: %v", m)
	}
	do(t, "DELETE", rig.url+"/api/v1/fixes/queue", "", "")
	waitFixes(t, rig.url, func(m map[string]any) bool { return m["worker"].(map[string]any)["running"] == nil })

	_, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-fel"],"approve_lossy":true,"approval_note":"one film, to compare"}`)
	if m["queued"] != float64(1) || refusalCodes(m) != "" {
		t.Fatalf("approved lossy: %v", m)
	}
	list := waitFixes(t, rig.url, func(m map[string]any) bool {
		for _, x := range m["fixes"].([]any) {
			if r := x.(map[string]any); r["source_id"] == "s-fel" && r["state"] == "done" {
				return true
			}
		}
		return false
	})
	for _, x := range list["fixes"].([]any) {
		r := x.(map[string]any)
		if r["source_id"] != "s-fel" {
			continue
		}
		a, _ := r["approval"].(map[string]any)
		if r["remedy"] != "dv_p7_fel_to_p81" || a == nil || a["note"] != "one film, to compare" || a["client"] != "api" ||
			!strings.Contains(a["loss"].(string), "FEL") || a["at"] == nil {
			t.Fatalf("lossy record: %v", r)
		}
	}
}

func TestClientNameOnlyKnownLabels(t *testing.T) {
	for in, want := range map[string]string{"web": "web", "cli": "cli", "mcp": "mcp", "": "api", "person": "api"} {
		r := localRequest("POST", "/", nil)
		r.Header.Set("X-DPD-Client", in)
		if got := clientName(r); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
