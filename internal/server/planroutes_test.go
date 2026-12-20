package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// planRig serves the API with a real fix worker, plans and decisions, named
// tokens (agent "bot", read "viewer"; no bearer is the local owner), a device
// with a report whose two profile 7 files are analysed (s-mel lossless,
// s-fel lossy), lossless consent given and the library side by side.
type planRig struct {
	*analysisRig
	db          *store.Store
	bot, viewer string
	devID       string
	repID       string
}

func newPlanRig(t *testing.T, opts ...func(*plans.Config)) *planRig {
	t.Helper()
	return newPlanRigWith(t, planRigSetup{analyse: true}, opts...)
}

// planRigSetup changes a plan rig: its layout, its fix runner (nil = a fake
// that publishes nothing), whether the fix worker journals and publishes
// through a swapper, whether the files are analysed before the test starts,
// a change to the fix worker's configuration and a last change to the
// server's configuration.
type planRigSetup struct {
	layout    rigLayout
	fixRun    fixqueue.Runner
	journal   bool
	analyse   bool
	fixChange func(*fixqueue.Config)
	change    func(*Config, *store.Store)
}

func newPlanRigWith(t *testing.T, setup planRigSetup, opts ...func(*plans.Config)) *planRig {
	t.Helper()
	pr := &planRig{}
	var svc *plans.Service
	run := setup.fixRun
	if run == nil {
		run = (&fakeFixer{}).run
	}
	pr.analysisRig = newRigLayout(t, setup.layout, "", run, func(fc *fixqueue.Config, db *store.Store) {
		pr.db = db
		fc.OnFinish = func(r fixqueue.Record) { svc.FixFinished(r) }
		if setup.journal {
			fc.Journal, fc.Swapper = db, renameSwapper{j: db}
		}
		if setup.fixChange != nil {
			setup.fixChange(fc)
		}
	}, func(cfg *Config) {
		cfg.Devices, cfg.Tokens, cfg.Audit = pr.db, pr.db, pr.db
		if setup.journal {
			cfg.Journal = pr.db
		}
		worker := cfg.Fixes.(*fixqueue.Worker) // setup.change may wrap it for the server
		if setup.change != nil {
			setup.change(cfg, pr.db)
		}
		// These tests follow one canary per plan; the per-kind flow has its own.
		pc := plans.Config{Store: pr.db, Fixes: worker, Logf: t.Logf, Audit: pr.db,
			DefaultMode: plans.ModeWholePlan,
			Build:       pr.planCandidates,
			Work: func() (work.Settings, error) {
				ws, _, err := pr.api.WorkSettings()
				return ws, err
			}}
		for _, o := range opts {
			o(&pc)
		}
		svc = plans.New(pc)
		cfg.Plans = svc
	})
	var err error
	if _, pr.bot, err = pr.db.CreateToken("bot", store.RoleAgent, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, pr.viewer, err = pr.db.CreateToken("viewer", store.RoleRead, time.Time{}); err != nil {
		t.Fatal(err)
	}
	_, dev := do(t, "POST", pr.url+"/api/v1/devices", "", `{"name":"Living room TV","profile_id":"p"}`)
	pr.devID, _ = dev["id"].(string)
	_, rep := do(t, "POST", pr.url+"/api/v1/reports", "", `{"device_id":"`+pr.devID+`"}`)
	pr.repID, _ = rep["id"].(string)
	if pr.devID == "" || pr.repID == "" {
		t.Fatalf("device %v, report %v", dev, rep)
	}
	do(t, "PUT", pr.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", pr.url+"/api/v1/settings/placement/"+LibraryID(pr.root), "", `{"preset":"side_by_side"}`)
	if setup.analyse {
		do(t, "POST", pr.url+"/api/v1/analyses", "", `{"report_id":"`+pr.repID+`"}`)
		waitDone(t, pr.url, 2)
	}
	return pr
}

func (pr *planRig) planCandidates(ctx context.Context, q plans.BuildRequest) (plans.Built, error) {
	return pr.api.PlanCandidates(ctx, q)
}

// itemsBy is a plan answer's items by source id (file_id in an agent's
// answer).
func itemsBy(t *testing.T, plan map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	items, _ := plan["items"].([]any)
	for _, x := range items {
		it := x.(map[string]any)
		id, _ := it["source_id"].(string)
		if id == "" {
			id, _ = it["file_id"].(string)
		}
		out[id] = it
	}
	return out
}

// agentPropose proposes a plan through the agent operation as the rig's agent
// and returns the status and the plan (nil when there is none).
func (pr *planRig) agentPropose(t *testing.T, body string) (int, map[string]any, map[string]any) {
	t.Helper()
	st, ans := call(t, "POST", pr.url+"/api/v1/agent/plans", pr.bot, "mcp", body)
	p, _ := ans["plan"].(map[string]any)
	return st, p, ans
}

// openDecision waits for the one open decision of a kind about a plan.
func openDecision(t *testing.T, url, kind, planID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, m := do(t, "GET", url+"/api/v1/decisions?state=open&kind="+kind+"&plan_id="+planID, "", "")
		if ds, _ := m["decisions"].([]any); len(ds) == 1 {
			return ds[0].(map[string]any)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no open %s decision for plan %s: %v", kind, planID, m)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// auditOf is the audit rows of one route, newest first.
func auditOf(t *testing.T, url, route string) []map[string]any {
	t.Helper()
	_, m := do(t, "GET", url+"/api/v1/audit?limit=200", "", "")
	var out []map[string]any
	for _, x := range m["entries"].([]any) {
		if e := x.(map[string]any); e["route"] == route {
			out = append(out, e)
		}
	}
	return out
}

// An agent proposes and cancels and approves loss only under the owner's
// switch and with the current hash; a read token only reads; the owner
// resolves. Every refusal has its code, and the audit names the plan.
func TestPlanRoutesFollowTheRoles(t *testing.T) {
	pr := newPlanRig(t)
	body := fmt.Sprintf(`{"device":"living room tv","report_id":%q,"idempotency_key":"k1"}`, pr.repID)
	agentPlans := pr.url + "/api/v1/agent/plans"

	if st, m := call(t, "POST", agentPlans, pr.viewer, "", body); st != 403 || m["code"] != "role_forbidden" {
		t.Fatalf("read proposes: %d %v", st, m)
	}
	if st, m := call(t, "POST", agentPlans, pr.bot, "mcp", `{"device":"nope","report_id":"x"}`); st != 404 || m["code"] != "unknown_device" {
		t.Fatalf("unknown device: %d %v", st, m)
	}
	if st, m := call(t, "POST", agentPlans, pr.bot, "mcp", `{"device":"`+pr.devID+`","report_id":"nope"}`); st != 404 || m["code"] != "not_found" {
		t.Fatalf("unknown report: %d %v", st, m)
	}
	for _, bad := range []string{`{"device":"` + pr.devID + `","file_ids":[]}`, `{"device":"` + pr.devID + `","report_id":"x","path":"/etc"}`,
		`{"device":"` + pr.devID + `","report_id":"` + pr.repID + `","when":"later"}`, `{"report_id":"` + pr.repID + `"}`,
		`{"device":"` + pr.devID + `","report_id":"` + pr.repID + `","deadline":"2000-01-01T00:00:00Z"}`,
		`{"device":"` + pr.devID + `","source_ids":["s-mel"]}`, `not json`} {
		if st, m := call(t, "POST", agentPlans, pr.bot, "mcp", bad); st != 400 || m["code"] != "bad_request" {
			t.Fatalf("%s: %d %v", bad, st, m)
		}
	}

	st, plan, ans := pr.agentPropose(t, body)
	if st != 201 || plan == nil || len(ans["analysis_queued"].([]any)) != 0 || ans["code"] != nil {
		t.Fatalf("agent proposes: %d %v", st, ans)
	}
	id, hash := plan["id"].(string), plan["plan_hash"].(string)
	items := itemsBy(t, plan)
	mel, fel := items["s-mel"], items["s-fel"]
	if plan["device_id"] != pr.devID || plan["approval"] != "needs_owner" || mel["action_class"] != "lossless" ||
		mel["approved_by"] != "server" || fel["action_class"] != "lossy" || fel["state"] != "pending" ||
		fel["untrusted_title"] != "fel film.mkv" || plan["created_by"].(map[string]any)["token_name"] != "bot" {
		t.Fatalf("plan: %v", plan)
	}
	// What a lossy item gives up is the approver's to read, in the web page.
	if _, has := fel["loss"]; has {
		t.Fatalf("an agent reads the loss: %v", fel)
	}
	// The test film may already be done when the answer is written: its canary
	// decision then stands beside the lossy one, and nothing else may.
	lossyDecision := ""
	for _, x := range plan["decisions"].([]any) {
		d := x.(map[string]any)
		if !strings.HasPrefix(d["link"].(string), "/#/decisions/") {
			t.Fatalf("decision link: %v", d)
		}
		switch {
		case d["kind"] == "lossy" && lossyDecision == "":
			lossyDecision = d["id"].(string)
		case d["kind"] != "canary":
			t.Fatalf("decisions: %v", plan["decisions"])
		}
	}
	if lossyDecision == "" {
		t.Fatalf("no lossy decision: %v", plan["decisions"])
	}
	if st, again, _ := pr.agentPropose(t, body); st != 200 || again["id"] != id {
		t.Fatalf("same key: %d %v", st, again)
	}
	if st, m := call(t, "GET", agentPlans+"/"+id, pr.bot, "mcp", ""); st != 200 || m["id"] != id || m["progress"] == nil {
		t.Fatalf("agent gets: %d %v", st, m)
	}
	if st, m := call(t, "GET", agentPlans+"/nope", pr.bot, "mcp", ""); st != 404 || m["code"] != "not_found" {
		t.Fatalf("agent gets no plan: %d %v", st, m)
	}
	// The owner's plan routes are not the agent's any more.
	if st, m := call(t, "POST", pr.url+"/api/v1/plans", pr.bot, "mcp", body); st != 403 || m["error"] != "agent_namespace_only" {
		t.Fatalf("agent on POST /plans: %d %v", st, m)
	}

	// Reads.
	if st, m := call(t, "GET", pr.url+"/api/v1/plans", pr.viewer, "", ""); st != 200 || len(m["plans"].([]any)) != 1 {
		t.Fatalf("read lists: %d %v", st, m)
	}
	if st, m := call(t, "GET", pr.url+"/api/v1/plans/"+id, pr.viewer, "", ""); st != 200 || m["id"] != id || m["progress"] == nil {
		t.Fatalf("read gets: %d %v", st, m)
	}
	if st, m := call(t, "GET", pr.url+"/api/v1/plans?state=later", pr.viewer, "", ""); st != 400 {
		t.Fatalf("bad state: %d %v", st, m)
	}
	if st, m := call(t, "GET", pr.url+"/api/v1/plans/nope", pr.viewer, "", ""); st != 404 || m["error"] != "not_found" {
		t.Fatalf("no plan: %d %v", st, m)
	}
	if st, m := call(t, "GET", pr.url+"/api/v1/decisions/"+lossyDecision, pr.viewer, "", ""); st != 200 || m["kind"] != "lossy" ||
		m["plan"].(map[string]any)["id"] != id || len(m["resolutions"].([]any)) != 2 {
		t.Fatalf("read gets a decision: %d %v", st, m)
	}
	if st, m := call(t, "GET", pr.url+"/api/v1/decisions/nope", pr.viewer, "", ""); st != 404 || m["error"] != "not_found" {
		t.Fatalf("no decision: %d %v", st, m)
	}

	// The owner's routes refuse an agent and a read token.
	for _, c := range [][2]string{{"/plans/" + id + "/approve", `{"plan_hash":"` + hash + `"}`},
		{"/plans/" + id + "/reject", ``}, {"/decisions/" + lossyDecision + "/resolve", `{"resolution":"approve"}`},
		{"/fixes/x/reject", ``}} {
		for tok, refusal := range map[string]string{pr.bot: "agent_namespace_only", pr.viewer: "role_forbidden"} {
			if st, m := call(t, "POST", pr.url+"/api/v1"+c[0], tok, "mcp", c[1]); st != 403 || m["error"] != refusal {
				t.Fatalf("%s by a non-owner: %d %v", c[0], st, m)
			}
		}
	}
	if st, m := call(t, "POST", agentPlans+"/"+id+"/approve-lossy", pr.viewer, "", `{"plan_hash":"`+hash+`"}`); st != 403 || m["code"] != "role_forbidden" {
		t.Fatalf("read approves loss: %d %v", st, m)
	}

	// approve-lossy: the switch first, then the hash.
	lossy := `{"plan_hash":"` + hash + `","note":"the device cannot show the layer"}`
	if st, m := call(t, "POST", agentPlans+"/"+id+"/approve-lossy", pr.bot, "mcp", lossy); st != 403 || m["code"] != "agent_switch_off" ||
		!strings.Contains(m["message"].(string), "Agents & access") {
		t.Fatalf("switch off: %d %v", st, m)
	}
	do(t, "PUT", pr.url+"/api/v1/settings/work", "", `{"agent_may_approve_lossy":true}`)
	if st, m := call(t, "POST", agentPlans+"/"+id+"/approve-lossy", pr.bot, "mcp", `{"plan_hash":"stale"}`); st != 409 || m["code"] != "plan_changed" {
		t.Fatalf("wrong hash: %d %v", st, m)
	}
	if st, m := call(t, "POST", agentPlans+"/"+id+"/approve-lossy", pr.bot, "mcp", `{"plan_hash":"`+hash+`","lossless_only":true}`); st != 400 {
		t.Fatalf("lossless_only on approve-lossy: %d %v", st, m)
	}
	st, plan = call(t, "POST", agentPlans+"/"+id+"/approve-lossy", pr.bot, "mcp", lossy)
	if fel = itemsBy(t, plan)["s-fel"]; st != 200 || fel["approved_by"] != "agent" {
		t.Fatalf("agent approves loss: %d %v", st, plan)
	}
	if _, owner := do(t, "GET", pr.url+"/api/v1/plans/"+id, "", ""); itemsBy(t, owner)["s-fel"]["approval"].(map[string]any)["client"] != "mcp" {
		t.Fatalf("the approval's client: %v", owner)
	}

	// The canary: an open canary decision, which only the owner resolves.
	canary := openDecision(t, pr.url, "canary", id)
	cid := canary["id"].(string)
	// The list carries what each decision takes (Home's inbox answers from it).
	if rs, _ := canary["resolutions"].([]any); len(rs) != 4 || rs[0] != "played_right" || rs[1] != "something_wrong" {
		t.Fatalf("a listed canary's resolutions: %v", canary["resolutions"])
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/decisions/"+cid+"/resolve", "", "", `{"resolution":"approve"}`); st != 400 || m["error"] != "bad_resolution" {
		t.Fatalf("bad resolution: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/decisions/"+cid+"/resolve", "", "", `{}`); st != 400 || m["error"] != "bad_resolution" {
		t.Fatalf("no resolution: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/decisions/"+cid+"/resolve", "", "web", `{"resolution":"stop"}`); st != 200 ||
		m["state"] != "resolved" || m["resolution"] != "something_wrong" {
		t.Fatalf("owner stops: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/decisions/"+cid+"/resolve", "", "web", `{"resolution":"continue"}`); st != 409 || m["error"] != "decision_resolved" {
		t.Fatalf("resolved twice: %d %v", st, m)
	}
	regression := openDecision(t, pr.url, "regression", id)
	if regression["fix_id"] != canary["fix_id"] {
		t.Fatalf("regression: %v", regression)
	}
	_, got := do(t, "GET", pr.url+"/api/v1/plans/"+id, "", "")
	if c := got["canary"].(map[string]any); c["state"] != "failed" || c["by"] != "owner" || c["fix_state"] != "done" {
		t.Fatalf("canary after stop: %v", got)
	}
	if fel = itemsBy(t, got)["s-fel"]; fel["state"] != "cancelled" {
		t.Fatalf("the rest of the plan after the stop: %v", got)
	}
	// Ended: the plan cannot be cancelled any more.
	if st, m := call(t, "POST", agentPlans+"/"+id+"/cancel", pr.bot, "mcp", ""); st != 409 || m["code"] != "plan_not_open" {
		t.Fatalf("cancel an ended plan: %d %v", st, m)
	}
	if st, m := call(t, "GET", pr.url+"/api/v1/decisions?state=maybe", pr.viewer, "", ""); st != 400 {
		t.Fatalf("bad decision state: %d %v", st, m)
	}

	// The audit names the plan and its hash on the plan writes.
	rows := auditOf(t, pr.url, "POST /api/v1/agent/plans")
	if len(rows) == 0 || rows[0]["target"] != id || rows[0]["plan_hash"] != hash || rows[0]["token_name"] != "bot" {
		t.Fatalf("propose audit: %v", rows)
	}
	rows = auditOf(t, pr.url, "POST /api/v1/agent/plans/{id}/approve-lossy")
	if len(rows) == 0 || rows[0]["target"] != id || rows[0]["plan_hash"] != hash || rows[0]["outcome"] != "ok" {
		t.Fatalf("approve-lossy audit: %v", rows)
	}
	switchOff := 0
	for _, r := range rows {
		if r["code"] == "agent_switch_off" && r["outcome"] == "refused" && r["plan_hash"] == hash && r["target"] == id {
			switchOff++
		}
	}
	if switchOff != 1 {
		t.Fatalf("refused approve-lossy audit: %v", rows)
	}
	rows = auditOf(t, pr.url, "POST /api/v1/decisions/{id}/resolve")
	if len(rows) == 0 || rows[0]["target"] != id {
		t.Fatalf("resolve audit: %v", rows)
	}
}

// The owner approves a plan with the hash it read; a stale file refuses the
// approval and names the item; cancel by an agent ends a plan; the canary
// stop through POST /fixes/{id}/reject touches its own plan only.
func TestPlanApproveCancelAndCanaryStop(t *testing.T) {
	pr := newPlanRig(t)
	propose := func(src, key string) map[string]any {
		t.Helper()
		st, p, ans := pr.agentPropose(t, fmt.Sprintf(`{"device":%q,"file_ids":[%q],"idempotency_key":%q}`, pr.devID, src, key))
		if st != 201 || p == nil {
			t.Fatalf("propose %s: %d %v", src, st, ans)
		}
		return p
	}

	// A lossy-only plan waits for the owner; agent cancels it.
	a := propose("s-fel", "a")
	if a["approval"] != "needs_owner" || a["state"] != "proposed" {
		t.Fatalf("lossy plan: %v", a)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/agent/plans/"+a["id"].(string)+"/cancel", pr.bot, "mcp", ""); st != 200 || m["state"] != "cancelled" {
		t.Fatalf("agent cancels: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/agent/plans/"+a["id"].(string)+"/cancel", pr.bot, "mcp", ""); st != 409 || m["code"] != "plan_not_open" {
		t.Fatalf("cancel twice: %d %v", st, m)
	}

	// The owner rejects an open plan; it cannot be approved afterwards.
	d := propose("s-fel", "d")
	did := d["id"].(string)
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+did+"/reject", "", "web", ""); st != 200 || m["state"] != "rejected" {
		t.Fatalf("owner rejects: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+did+"/approve", "", "web", `{"plan_hash":"`+d["plan_hash"].(string)+`"}`); st != 409 || m["error"] != "plan_not_open" {
		t.Fatalf("approve a rejected plan: %d %v", st, m)
	}

	// The owner approves with the hash; a wrong hash and a missing one are refused.
	b := propose("s-fel", "b")
	bid := b["id"].(string)
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+bid+"/approve", "", "", `{}`); st != 400 {
		t.Fatalf("no hash: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+bid+"/approve", "", "", `{"plan_hash":"x"}`); st != 409 || m["error"] != "plan_changed" {
		t.Fatalf("wrong hash: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+bid+"/approve", "", "web", `{"plan_hash":"`+b["plan_hash"].(string)+`"}`); st != 200 ||
		itemsBy(t, m)["s-fel"]["approved_by"] != "owner" {
		t.Fatalf("owner approves: %d %v", st, m)
	}
	canary := openDecision(t, pr.url, "canary", bid)
	fixID := canary["fix_id"].(string)
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+fixID+"/reject", pr.bot, "", ""); st != 403 || m["error"] != "agent_namespace_only" {
		t.Fatalf("agent rejects a canary: %d %v", st, m)
	}
	st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+fixID+"/reject", "", "web", "")
	if st != 200 || m["fix"].(map[string]any)["canary_state"] != "failed" || m["regression_decision"] == nil || m["cancelled"] != float64(0) {
		t.Fatalf("owner rejects the canary: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+fixID+"/reject", "", "web", ""); st != 409 || m["error"] != "not_awaiting_confirmation" {
		t.Fatalf("reject twice: %d %v", st, m)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/nope/reject", "", "web", ""); st != 404 {
		t.Fatalf("reject unknown: %d %v", st, m)
	}
	_, ds := do(t, "GET", pr.url+"/api/v1/decisions?state=open&kind=canary", "", "")
	if len(ds["decisions"].([]any)) != 0 {
		t.Fatalf("the canary decision is still open: %v", ds)
	}
	reg := m["regression_decision"].(string)
	if st, m := call(t, "POST", pr.url+"/api/v1/decisions/"+reg+"/resolve", "", "web", `{"resolution":"dismiss"}`); st != 200 || m["resolution"] != "dismiss" {
		t.Fatalf("dismiss: %d %v", st, m)
	}

	// A lossless plan the owner's standing rules allow is approved by the
	// server, needs nobody and runs; the failed canary of plan b held only b.
	c := propose("s-mel", "c")
	if c["approval"] != "auto_approved" || itemsBy(t, c)["s-mel"]["approved_by"] != "server" {
		t.Fatalf("lossless plan: %v", c)
	}
	openDecision(t, pr.url, "canary", c["id"].(string))

	// A film whose copy is made already is not offered again: a plan that
	// names it is refused it, with the reason, and ends at once.
	e := propose("s-fel", "e")
	if r := e["refused"].([]any); e["state"] != "done" || len(e["items"].([]any)) != 0 || len(r) != 1 ||
		r[0].(map[string]any)["code"] != "already_fixed" {
		t.Fatalf("a fixed film proposed again: %v", e)
	}

	// Each plan write's audit row names its plan; an approval carries the hash.
	for route, want := range map[string][2]string{
		"POST /api/v1/plans/{id}/approve":      {bid, b["plan_hash"].(string)},
		"POST /api/v1/agent/plans/{id}/cancel": {a["id"].(string), ""},
		"POST /api/v1/plans/{id}/reject":       {did, ""},
	} {
		found := false
		for _, r := range auditOf(t, pr.url, route) {
			if r["target"] == want[0] && r["outcome"] == "ok" && (want[1] == "" || r["plan_hash"] == want[1]) {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: no audit row for plan %s: %v", route, want[0], auditOf(t, pr.url, route))
		}
	}
}

// switchedFixer is a fix worker whose status says, once off, that fixes are
// switched off (PLAYDOCARR_FIX=off).
type switchedFixer struct {
	Fixer
	off atomic.Bool
}

func (f *switchedFixer) Status() fixqueue.Status {
	if f.off.Load() {
		return fixqueue.Status{Off: []fixqueue.OffReason{{Code: fixqueue.OffDisabled, Reason: "fixes are switched off (PLAYDOCARR_FIX=off)"}}}
	}
	return f.Fixer.Status()
}

// While fixes are switched off every undo is refused, so none is offered:
// neither on the fix nor among a decision's answers.
func TestNoUndoIsOfferedWhileFixesAreOff(t *testing.T) {
	fixer := &switchedFixer{}
	pr := newPlanRigWith(t, planRigSetup{analyse: true, change: func(cfg *Config, _ *store.Store) {
		fixer.Fixer, cfg.Fixes = cfg.Fixes, fixer
	}})
	st, p, ans := pr.agentPropose(t, fmt.Sprintf(`{"device":%q,"file_ids":["s-fel"]}`, pr.devID))
	if st != 201 {
		t.Fatalf("propose: %d %v", st, ans)
	}
	id := p["id"].(string)
	if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+id+"/approve", "", "web", `{"plan_hash":"`+p["plan_hash"].(string)+`"}`); st != 200 {
		t.Fatalf("approve: %d %v", st, m)
	}
	fixID := openDecision(t, pr.url, "canary", id)["fix_id"].(string)
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+fixID+"/reject", "", "web", ""); st != 200 {
		t.Fatalf("reject: %d %v", st, m)
	}
	check := func(undoable bool, answers string) {
		t.Helper()
		_, m := do(t, "GET", pr.url+"/api/v1/fixes", "", "")
		if f := m["fixes"].([]any)[0].(map[string]any); f["id"] != fixID || f["undoable"] != undoable {
			t.Errorf("undoable %v, want %v", f["undoable"], undoable)
		}
		d := openDecision(t, pr.url, "regression", id)
		_, one := do(t, "GET", pr.url+"/api/v1/decisions/"+d["id"].(string), "", "")
		if got := fmt.Sprint(d["resolutions"], one["resolutions"]); got != answers+" "+answers {
			t.Errorf("answers %s, want %s", got, answers)
		}
	}
	check(true, "[undo dismiss]")
	fixer.off.Store(true)
	check(false, "[dismiss]")

	if got := listedDecision(plans.Decision{Kind: plans.KindWrong}, true).Resolutions; fmt.Sprint(got) != "[test_another dont_offer dismiss]" {
		t.Errorf("a wrong decision's answers: %v", got)
	}
	if got := listedDecision(plans.Decision{Kind: plans.KindWrong}, false).Resolutions; !reflect.DeepEqual(got, plans.Resolutions[plans.KindWrong]) {
		t.Errorf("a wrong decision's answers: %v", got)
	}
}

// A stale file refuses the approval with plan_changed and the stale items.
func TestPlanApprovalRefusesAChangedFile(t *testing.T) {
	pr := newPlanRig(t)
	st, p, ans := pr.agentPropose(t, fmt.Sprintf(`{"device":%q,"file_ids":["s-fel"]}`, pr.devID))
	if st != 201 {
		t.Fatalf("propose: %d %v", st, ans)
	}
	if err := os.WriteFile(filepath.Join(pr.root, "fel film.mkv"), []byte("a different, longer file"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, m := call(t, "POST", pr.url+"/api/v1/plans/"+p["id"].(string)+"/approve", "", "", `{"plan_hash":"`+p["plan_hash"].(string)+`"}`)
	if st != 409 || m["error"] != "plan_changed" || len(m["stale"].([]any)) != 1 ||
		m["stale"].([]any)[0].(map[string]any)["source_id"] != "s-fel" || itemsBy(t, m["plan"].(map[string]any))["s-fel"]["state"] != "stale" {
		t.Fatalf("stale: %d %v", st, m)
	}
}

// The agent's undo limit is the server's refusal agent_undo_limit; without
// plans the routes say the server keeps none.
func TestAgentUndoLimitAndNoPlans(t *testing.T) {
	stub := stubFixer{undo: func(string) (fixqueue.Record, swap.Record, error) {
		return fixqueue.Record{}, swap.Record{}, fixqueue.ErrAgentUndoLimit
	}}
	rig := newAccessRig(t, "", func(cfg *Config) { cfg.Fixes = stub })
	if st, m := call(t, "POST", rig.url+"/api/v1/agent/fixes/a/undo", rig.secrets["bot"], "mcp", ""); st != 403 || m["code"] != "agent_undo_limit" {
		t.Fatalf("agent over its limit: %d %v", st, m)
	}
	for _, c := range [][3]string{{"GET", "/plans", ""}, {"GET", "/decisions", ""}, {"POST", "/plans", `{"device":"x","report_id":"r"}`}} {
		if st, m := call(t, c[0], rig.url+"/api/v1"+c[1], "", "", c[2]); st != 503 || m["error"] != "plans_unavailable" {
			t.Fatalf("%v without plans: %d %v", c, st, m)
		}
	}
	for _, c := range [][3]string{{"GET", "/agent/plans/x", ""}, {"POST", "/agent/plans", `{"device":"x"}`},
		{"POST", "/agent/plans/x/cancel", ""}, {"POST", "/agent/plans/x/approve-lossy", `{"plan_hash":"h"}`}} {
		if st, m := call(t, c[0], rig.url+"/api/v1"+c[1], rig.secrets["bot"], "", c[2]); st != 503 || m["code"] != "unavailable" {
			t.Fatalf("agent %v without plans: %d %v", c, st, m)
		}
	}
}

// A dry run answers the plan the same request would make — items, test film
// per kind, held films, refused — and stores nothing: no plan, no decision, no
// fix, no audit row. The role rules are a real proposal's.
func TestPlanDryRunMatchesTheProposalAndStoresNothing(t *testing.T) {
	pr := newPlanRig(t)
	count := func() (plansN, decisionsN, auditN, fixesN int) {
		ps, err := pr.db.Plans("", 1000, 0)
		if err != nil {
			t.Fatal(err)
		}
		ds, err := pr.db.Decisions(store.DecisionFilter{})
		if err != nil {
			t.Fatal(err)
		}
		as, err := pr.db.AuditRows(200, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, fx := do(t, "GET", pr.url+"/api/v1/fixes", "", "")
		f, _ := fx["fixes"].([]any)
		return len(ps), len(ds), len(as), len(f)
	}
	body := func(extra string) string {
		return fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"test_first","when":"now","test_when":"now","idempotency_key":"k1"%s}`, pr.devID, pr.repID, extra)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/agent/plans", pr.viewer, "", body(`,"dry_run":true`)); st != 403 {
		t.Fatalf("a read token's dry run: %d %v", st, m)
	}
	p0, d0, a0, f0 := count()
	st, dry, ans := pr.agentPropose(t, body(`,"dry_run":true`))
	if st != 200 || ans["dry_run"] != true || dry == nil || dry["id"] != "" {
		t.Fatalf("dry run: %d %v", st, ans)
	}
	if p1, d1, a1, f1 := count(); p1 != p0 || d1 != d0 || a1 != a0 || f1 != f0 {
		t.Fatalf("a dry run stored something: plans %d→%d, decisions %d→%d, audit %d→%d, fixes %d→%d", p0, p1, d0, d1, a0, a1, f0, f1)
	}
	st, real, ans := pr.agentPropose(t, body(""))
	if st != 201 {
		t.Fatalf("propose: %d %v", st, ans)
	}
	di, ri := itemsBy(t, dry), itemsBy(t, real)
	if len(di) == 0 || len(di) != len(ri) {
		t.Fatalf("dry run items %d, real %d", len(di), len(ri))
	}
	for src, want := range ri {
		got := di[src]
		for _, k := range []string{"recipe", "test", "action_class", "size", "remedy"} {
			if fmt.Sprint(got[k]) != fmt.Sprint(want[k]) {
				t.Errorf("%s: %s dry %v, real %v", src, k, got[k], want[k])
			}
		}
	}
	if fmt.Sprint(dry["refused"]) != fmt.Sprint(real["refused"]) {
		t.Errorf("refused: dry %v, real %v", dry["refused"], real["refused"])
	}
	// With the key already used, a dry run still builds afresh and does not answer the stored plan.
	if st, again, _ := pr.agentPropose(t, body(`,"dry_run":true`)); st != 200 || again["id"] != "" {
		t.Fatalf("dry run after the key was used: %d %v", st, again)
	}
	// An agent's untested plan waits for the owner: a decision is open on the server. A dry run's
	// answer still carries no decision, neither its own nor another plan's.
	un := fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"untested","when":"tonight"%%s}`, pr.devID, pr.repID)
	if st, _, m := pr.agentPropose(t, fmt.Sprintf(un, "")); st != 201 {
		t.Fatalf("untested: %d %v", st, m)
	}
	if open, err := pr.db.OpenDecisions(); err != nil || len(open) == 0 {
		t.Fatalf("no open decision to leak: %v %v", open, err)
	}
	st, again, _ := pr.agentPropose(t, fmt.Sprintf(un, `,"dry_run":true`))
	if ds, _ := again["decisions"].([]any); st != 200 || len(ds) != 0 {
		t.Fatalf("a dry run answers decisions: %d %v", st, again["decisions"])
	}
}

// GET /decisions lists oldest first by order=oldest (newest first by
// default) and says the true total whatever limit and offset; an unknown
// order is refused.
func TestDecisionsOldestFirstWithTotal(t *testing.T) {
	pr := newPlanRig(t)
	base := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("d%d", i)
		row := store.DecisionRow{ID: id, Kind: plans.KindError, FixID: "fix-" + id, CreatedAt: base.Add(time.Duration(i) * time.Hour)}
		if _, _, err := pr.db.OpenDecision(row); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(m map[string]any) []string {
		out := []string{}
		ds, _ := m["decisions"].([]any)
		for _, d := range ds {
			out = append(out, d.(map[string]any)["id"].(string))
		}
		return out
	}
	list := pr.url + "/api/v1/decisions?state=open&kind=error&limit=2"
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"", []string{"d4", "d3"}},
		{"&order=newest", []string{"d4", "d3"}},
		{"&order=oldest", []string{"d0", "d1"}},
		{"&order=oldest&offset=2", []string{"d2", "d3"}},
	} {
		st, m := call(t, "GET", list+c.query, pr.viewer, "", "")
		if st != 200 || !reflect.DeepEqual(ids(m), c.want) || m["total"] != float64(5) {
			t.Fatalf("%q: %d %v total %v", c.query, st, ids(m), m["total"])
		}
	}
	// The total follows the filters: none is resolved.
	if st, m := call(t, "GET", pr.url+"/api/v1/decisions?state=resolved&kind=error", pr.viewer, "", ""); st != 200 || m["total"] != float64(0) || len(ids(m)) != 0 {
		t.Fatalf("resolved: %d %v", st, m)
	}
	if st, m := call(t, "GET", list+"&order=sideways", pr.viewer, "", ""); st != 400 || m["error"] != "bad_request" {
		t.Fatalf("unknown order: %d %v", st, m)
	}
}
