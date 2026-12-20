package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// A fix queued directly (POST /fixes, the command line's route) keeps the
// device of the report it was asked from, and "Something was wrong" on its
// copy holds the kind there: on the recorded device while it is kept, else on
// the only device; with several devices and none recorded it is refused with
// the reason in words, and nothing opens.
func TestProblemOnADirectCopy(t *testing.T) {
	pr := newPlanRig(t)
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes", "", "cli", `{"report_id":"`+pr.repID+`"}`); st != 200 || m["queued"] != float64(1) {
		t.Fatalf("direct queue: %d %v", st, m)
	}
	recs, err := pr.fixes.Records()
	if err != nil || len(recs) != 1 || recs[0].PlanID != "" || recs[0].DeviceID != pr.devID {
		t.Fatalf("the direct fix does not name its report's device: %+v %v", recs, err)
	}
	if _, m := do(t, "GET", pr.url+"/api/v1/fixes", "", ""); !strings.Contains(string(mustJSON(m)), `"device_id":"`+pr.devID+`"`) {
		t.Fatalf("GET /fixes does not carry device_id: %v", m)
	}

	// Two published copies no plan made: one stored before the device was
	// kept, one that names the device.
	done := func(id, dev string) {
		t.Helper()
		if err := pr.db.SaveFix(fixqueue.Record{ID: id, Batch: id, SourceID: "s-" + id, Title: "Film " + id, Remedy: "dv_p7_mel_to_p81",
			State: fixqueue.StateDone, DeviceID: dev, QueuedAt: time.Now(), FinishedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	done("old", "")
	done("dev", pr.devID)
	report := func(id string) (int, map[string]any) {
		t.Helper()
		return call(t, "POST", pr.url+"/api/v1/fixes/"+id+"/problem", "", "web", `{"symptom":"stutter"}`)
	}
	dismiss := func(w map[string]any) {
		t.Helper()
		if st, m := call(t, "POST", pr.url+"/api/v1/decisions/"+w["id"].(string)+"/resolve", "", "web", `{"resolution":"dismiss"}`); st != 200 {
			t.Fatalf("dismiss: %d %v", st, m)
		}
	}
	// One device: an old copy holds its kind there.
	st, w := report("old")
	if st != 200 || w["kind"] != "wrong" || w["device_id"] != pr.devID || w["fix_id"] != "old" {
		t.Fatalf("an old direct copy with one device: %d %v", st, w)
	}
	dismiss(w)

	if st, d := do(t, "POST", pr.url+"/api/v1/devices", "", `{"name":"Bedroom box","profile_id":"p"}`); st.StatusCode != 201 && st.StatusCode != 200 {
		t.Fatalf("second device: %d %v", st.StatusCode, d)
	}
	// Two devices: the copy that names its device holds there.
	if st, w = report("dev"); st != 200 || w["device_id"] != pr.devID {
		t.Fatalf("a direct copy naming its device: %d %v", st, w)
	}
	dismiss(w)
	// Two devices and none recorded: refused, in words, and nothing opens.
	st, m := report("old")
	if st != 400 || m["error"] != "device_unknown" || !strings.Contains(m["message"].(string), "more than one device") {
		t.Fatalf("an old direct copy with two devices: %d %v", st, m)
	}
	if _, ds := do(t, "GET", pr.url+"/api/v1/decisions?kind=wrong", "", ""); len(openOnly(ds)) != 0 {
		t.Fatalf("a refused report opened a decision: %v", ds)
	}
}

// openOnly is the open decisions of a GET /decisions answer.
func openOnly(m map[string]any) []any {
	var out []any
	ds, _ := m["decisions"].([]any)
	for _, d := range ds {
		if d.(map[string]any)["state"] == "open" {
			out = append(out, d)
		}
	}
	return out
}
