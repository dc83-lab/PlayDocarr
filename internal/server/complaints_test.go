package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// listedFix is one fix as GET /fixes shows it.
func listedFix(t *testing.T, h *heldRig, id string) map[string]any {
	t.Helper()
	st, m := call(t, "GET", h.url+"/api/v1/fixes", h.viewer, "", "")
	fixes, _ := m["fixes"].([]any)
	for _, x := range fixes {
		if f := x.(map[string]any); f["id"] == id {
			return f
		}
	}
	t.Fatalf("fix %s is not listed: %d", id, st)
	return nil
}

func complaintsOf(fix map[string]any) (out []map[string]any) {
	cs, _ := fix["complaints"].([]any)
	for _, c := range cs {
		out = append(out, c.(map[string]any))
	}
	return out
}

// A complaint is closed by the owner in person, once; an agent is refused
// whatever it carries, and the fix shows its complaints and its copy's own
// direct play.
func TestAPersonDismissesAComplaint(t *testing.T) {
	h := newHeldRig(t)
	seen := fixqueue.CopySighting{DeviceID: h.devID, PlayerID: "p1", Client: "TV App", At: time.Now().UTC()}
	rec, _ := h.film(t, func(r *fixqueue.Record) {
		r.SeenDirect = &seen
		r.Complaints = []fixqueue.Complaint{
			{ID: "c1", DeviceID: h.devID, Apps: []string{"TV App"}, Symptom: "stutter", From: fixqueue.ComplaintFromReport, At: seen.At},
			{ID: "c2", DeviceID: h.devID, Symptom: "no_sound", From: fixqueue.ComplaintFromReport, At: seen.At}}
	})
	f := listedFix(t, h, rec.ID)
	if sd, _ := f["seen_direct"].(map[string]any); sd["client"] != "TV App" {
		t.Errorf("seen_direct: %v", f["seen_direct"])
	}
	if cs := complaintsOf(f); len(cs) != 2 || cs[0]["id"] != "c1" || cs[0]["symptom"] != "stutter" || cs[0]["closed"] != nil {
		t.Fatalf("complaints: %v", cs)
	}

	url := h.url + "/api/v1/fixes/" + rec.ID + "/complaints/c1/dismiss"
	for _, c := range []struct{ who, bearer, client, code string }{
		{"an agent token", h.bot, "", "agent_namespace_only"},
		{"a read token", h.viewer, "", "role_forbidden"},
		{"the owner's token through the MCP bridge", "", "mcp", "role_forbidden"},
	} {
		if st, m := call(t, "POST", url, c.bearer, c.client, `{"note":"fine"}`); st != 403 || m["error"] != c.code {
			t.Errorf("%s: %d %v", c.who, st, m)
		}
	}
	for _, body := range []string{`{"reason":"x"}`, `{"note":"` + strings.Repeat("я", 501) + `"}`} {
		if st, m := call(t, "POST", url, "", "web", body); st != 400 || m["error"] != "bad_request" {
			t.Errorf("a bad body: %d %v", st, m)
		}
	}
	for _, p := range []string{"/nope/complaints/c1/dismiss", "/" + rec.ID + "/complaints/nope/dismiss"} {
		if st, m := call(t, "POST", h.url+"/api/v1/fixes"+p, "", "web", ""); st != 404 || m["error"] != "not_found" {
			t.Errorf("%s: %d %v", p, st, m)
		}
	}
	if got := h.fix(t, rec.ID); len(got.OpenComplaints()) != 2 {
		t.Fatalf("a refused dismissal changed the fix: %+v", got.Complaints)
	}

	st, m := call(t, "POST", url, "", "web", `{"note":"the cable was loose"}`)
	cs := complaintsOf(m)
	if st != 200 || m["id"] != rec.ID || len(cs) != 2 || cs[0]["closed"] != "dismissed" || cs[0]["note"] != "the cable was loose" ||
		cs[0]["closed_by"] == nil || cs[0]["closed_at"] == nil || cs[1]["closed"] != nil {
		t.Fatalf("dismiss: %d %v", st, m)
	}
	var row store.AuditRow
	for _, r := range storeAudit(t, h.db) {
		if r.Route == "POST /api/v1/fixes/{id}/complaints/{complaint}/dismiss" && r.Outcome == store.AuditOK {
			row = r
		}
	}
	if row.Target != rec.ID || row.Status != 200 || row.Client != "web" {
		t.Errorf("the audit row: %+v", row)
	}
	if st, m := call(t, "POST", url, "", "web", ""); st != 409 || m["error"] != "complaint_closed" {
		t.Errorf("twice: %d %v", st, m)
	}
	got := h.fix(t, rec.ID)
	if open := got.OpenComplaints(); len(open) != 1 || open[0].ID != "c2" || !got.ConfirmedAt.IsZero() {
		t.Errorf("after the dismissal: %+v", got)
	}
	// No body at all is a dismissal without a note.
	if st, m := call(t, "POST", h.url+"/api/v1/fixes/"+rec.ID+"/complaints/c2/dismiss", "", "", ""); st != 200 {
		t.Errorf("without a body: %d %v", st, m)
	}
}

// A test that failed before complaints were kept shows as an open complaint
// on its plan's device, so that a person can dismiss it.
func TestAStoredFailedTestIsShownAndDismissed(t *testing.T) {
	h := newHeldRig(t)
	rec, _ := h.film(t, func(r *fixqueue.Record) { r.Canary, r.CanaryState = true, fixqueue.CanaryFailed })
	id := "test-" + rec.ID
	cs := complaintsOf(listedFix(t, h, rec.ID))
	if len(cs) != 1 || cs[0]["id"] != id || cs[0]["device_id"] != h.devID || cs[0]["closed"] != nil {
		t.Fatalf("complaints: %v", cs)
	}
	st, m := call(t, "POST", h.url+"/api/v1/fixes/"+rec.ID+"/complaints/"+id+"/dismiss", "", "web", "")
	if cs = complaintsOf(m); st != 200 || len(cs) != 1 || cs[0]["closed"] != "dismissed" || cs[0]["device_id"] != h.devID {
		t.Fatalf("dismiss: %d %v", st, m)
	}
	if cs = complaintsOf(listedFix(t, h, rec.ID)); len(cs) != 1 || cs[0]["closed"] != "dismissed" {
		t.Errorf("listed after: %v", cs)
	}
}

// Dismissing is a person's: no agent operation or MCP tool offers it.
func TestNoAgentWayToDismissAComplaint(t *testing.T) {
	for _, op := range AgentOperations() {
		if strings.Contains(op.Tool+op.Path, "complaint") {
			t.Errorf("an agent operation: %s %s", op.Tool, op.Path)
		}
	}
	for _, tl := range mcpTools() {
		if strings.Contains(tl.Name, "complaint") {
			t.Errorf("an MCP tool: %s", tl.Name)
		}
	}
}
