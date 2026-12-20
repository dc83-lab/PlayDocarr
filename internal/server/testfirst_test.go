package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
)

// Over the API a plan takes mode test_first or untested (whole_plan is the
// server's own fallback, refused here); a test-first plan names its test
// film and holds the rest of the kind; only the owner swaps the test film.
func TestPlanModesOverTheAPI(t *testing.T) {
	pr := newPlanRig(t)
	bad := fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"whole_plan"}`, pr.devID, pr.repID)
	if st, m := call(t, "POST", pr.url+"/api/v1/plans", "", "", bad); st != 400 || m["error"] != "bad_request" {
		t.Fatalf("whole_plan over the API: %d %v", st, m)
	}
	bad = fmt.Sprintf(`{"device":%q,"report_id":%q,"test_when":"soon"}`, pr.devID, pr.repID)
	if st, m := call(t, "POST", pr.url+"/api/v1/plans", "", "", bad); st != 400 || m["error"] != "bad_request" {
		t.Fatalf("unknown test_when: %d %v", st, m)
	}
	body := fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"test_first","test_when":"tonight"}`, pr.devID, pr.repID)
	st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "", body)
	if st != 201 || plan["mode"] != "test_first" || plan["test_when"] != "tonight" {
		t.Fatalf("propose: %d %v", st, plan)
	}
	id := plan["id"].(string)
	items := itemsBy(t, plan)
	mel, fel := items["s-mel"], items["s-fel"]
	if mel["test"] != true || mel["batch"] != id+"/dv_p7_to_p81" || mel["recipe"] != "dv_p7_to_p81" ||
		fel["state"] != "held" || fel["test"] != nil {
		t.Fatalf("items: %v", items)
	}
	if w, _ := plan["waiting"].(map[string]any); w["reason"] != "test" || plan["approval"] != "auto_approved" {
		t.Fatalf("waiting %v, approval %v", plan["waiting"], plan["approval"])
	}
	swap := `{"source_id":"s-fel"}`
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+id+"/test-item", pr.bot, "mcp", swap); st != 403 || m["error"] != "agent_namespace_only" {
		t.Fatalf("an agent swaps: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+id+"/test-item", "", "", `{}`); st != 400 || m["error"] != "bad_request" {
		t.Fatalf("no source_id: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/nope/test-item", "", "", swap); st != 404 || m["error"] != "not_found" {
		t.Fatalf("no plan: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+id+"/test-item", "", "", `{"source_id":"s-mel"}`); st != 400 {
		t.Fatalf("the test itself: %d %v", st, m)
	}
}

// A test's answers over the API: "played right" without the copy seen
// playing directly is 409 not_confirmed with the reason; "something was
// wrong" is the owner's (POST /fixes/{id}/problem answers a waiting test),
// needs a known symptom, and opens a wrong decision with advice.
func TestTestAnswersOverTheAPI(t *testing.T) {
	pr := newPlanRig(t, func(c *plans.Config) { c.DefaultMode = "" })
	st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "", fmt.Sprintf(`{"device":%q,"report_id":%q}`, pr.devID, pr.repID))
	if st != 201 {
		t.Fatalf("propose: %d %v", st, plan)
	}
	id := plan["id"].(string)
	var test fixqueue.Record
	deadline := time.Now().Add(5 * time.Second)
	for test.ID == "" {
		recs, _ := pr.fixes.Records()
		for _, r := range recs {
			if r.PlanID == id && r.AwaitsCanaryAnswer() {
				test = r
			}
		}
		if test.ID == "" && time.Now().After(deadline) {
			t.Fatalf("no published test: %+v", recs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+test.ID+"/confirm", "", "web", ""); st != 409 ||
		m["error"] != "not_confirmed" || m["unconfirmed_reason"] != "not_seen" {
		t.Fatalf("confirm unseen: %d %v", st, m)
	}
	q := pr.question(t, id)
	if q["state"] != "open" || q["unconfirmed_reason"] != "not_seen" || q["answered"] != "played_right" {
		t.Fatalf("question after an unseen played_right: %v", q)
	}
	qid := q["id"].(string)
	if st, m := call(t, "POST", pr.url+"/api/v1/decisions/"+qid+"/resolve", "", "web", `{"resolution":"something_wrong"}`); st != 400 || m["error"] != "bad_request" {
		t.Fatalf("no symptom: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+test.ID+"/problem", pr.bot, "mcp", `{"symptom":"stutter"}`); st != 403 {
		t.Fatalf("an agent reports: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+test.ID+"/problem", "", "web", `{"symptom":"smells"}`); st != 400 {
		t.Fatalf("an unknown symptom: %d %v", st, m)
	}
	st, w := call(t, "POST", pr.url+"/api/v1/fixes/"+test.ID+"/problem", "", "web", `{"symptom":"stutter"}`)
	advice, _ := w["advice"].([]any)
	rs, _ := w["resolutions"].([]any)
	if st != 200 || w["kind"] != "wrong" || w["symptom"] != "stutter" || len(advice) < 3 || len(rs) != 5 || w["held"] != float64(1) {
		t.Fatalf("problem: %d %v", st, w)
	}
	if q := pr.question(t, id); q["state"] != "resolved" || q["resolution"] != "something_wrong" {
		t.Fatalf("the test question: %v", q)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/decisions/"+w["id"].(string)+"/resolve", "", "web", `{"resolution":"dismiss"}`); st != 200 || m["state"] != "resolved" {
		t.Fatalf("dismiss: %d %v", st, m)
	}
}

// "Fix the remaining films anyway, untested" over the API, while the media
// server has not listed the test copy (no question is open): the owner's
// only, once; the held lossy film then waits for its own yes.
func TestReleaseUntestedOverTheAPIBeforeTheListing(t *testing.T) {
	pr := newPlanRig(t, func(c *plans.Config) { c.DefaultMode = ""; c.ScanGated = true })
	st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "", fmt.Sprintf(`{"device":%q,"report_id":%q}`, pr.devID, pr.repID))
	if st != 201 {
		t.Fatalf("propose: %d %v", st, plan)
	}
	id := plan["id"].(string)
	deadline := time.Now().Add(5 * time.Second)
	for published := false; !published; {
		recs, _ := pr.fixes.Records()
		for _, r := range recs {
			published = published || (r.PlanID == id && r.AwaitsCanaryAnswer())
		}
		if !published && time.Now().After(deadline) {
			t.Fatalf("no published test: %+v", recs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st, m := call(t, "GET", pr.url+"/api/v1/decisions?kind=canary&state=open&plan_id="+id, "", "", ""); st != 200 || len(m["decisions"].([]any)) != 0 {
		t.Fatalf("a question before the listing: %d %v", st, m)
	}
	path := pr.url + "/api/v1/plans/" + id + "/release-untested"
	body := `{"recipe":"dv_p7_to_p81"}`
	if st, m := call(t, "POST", path, pr.bot, "mcp", body); st != 403 {
		t.Fatalf("an agent releases: %d %v", st, m)
	}
	if st, m := call(t, "POST", path, "", "web", `{}`); st != 400 || m["error"] != "bad_request" {
		t.Fatalf("no recipe: %d %v", st, m)
	}
	if st, m := call(t, "POST", path, "", "web", `{"recipe":"nope"}`); st != 404 || m["error"] != "not_found" {
		t.Fatalf("an unknown kind: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/nope/release-untested", "", "web", body); st != 404 {
		t.Fatalf("no plan: %d %v", st, m)
	}
	st, got := call(t, "POST", path, "", "web", body)
	if st != 200 {
		t.Fatalf("release: %d %v", st, got)
	}
	if fel := itemsBy(t, got)["s-fel"]; fel["state"] != "pending" {
		t.Fatalf("the lossy film after the release: %v", fel)
	}
	if st, m := call(t, "POST", path, "", "web", body); st != 400 || m["error"] != "bad_request" {
		t.Fatalf("released twice: %d %v", st, m)
	}
}
