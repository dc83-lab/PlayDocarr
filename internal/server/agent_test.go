package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/agentview"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// agentCall calls an agent operation as the rig's agent and returns the
// status, the decoded answer and the raw body.
func agentCall(t *testing.T, pr *planRig, method, path, body string) (int, map[string]any, string) {
	t.Helper()
	req, err := http.NewRequest(method, pr.url+"/api/v1/agent/"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+pr.bot)
	req.Header.Set("X-DPD-Client", "mcp")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	m := map[string]any{}
	json.Unmarshal(raw, &m)
	return resp.StatusCode, m, string(raw)
}

// Markers the path-sentinel fixtures carry: in every directory and media
// server path, in every title (with control, format and bidi characters
// around it), in the player's name and in a symptom's note.
const (
	pathMark   = "PATHMARK7q"
	titleMark  = "TITLEMARK3z"
	playerMark = "PLAYERMARK5k"
	noteMark   = "NOTEMARK9w"
)

func rawTitle(name string) string { return titleMark + "‮\x07 " + name + "​⁦" }

// newSentinelRig is a plan rig whose paths and titles carry the markers, with
// a journaled fix worker that publishes real copies, playback records and a
// player bound to the device whose media-server name is hostile too.
func newSentinelRig(t *testing.T) *planRig {
	t.Helper()
	release := make(chan struct{})
	close(release)
	pf := &publishingFixer{release: release}
	var db *store.Store
	pr := newPlanRigWith(t, planRigSetup{
		layout: rigLayout{dir: pathMark + "-dir", prefix: "/srv/" + pathMark + "-media", title: rawTitle},
		fixRun: pf.run, journal: true, analyse: true,
		change: func(cfg *Config, s *store.Store) { db, cfg.Players, cfg.Observed = s, s, s },
	})
	obs := diagnose.Observation{DeviceID: "dev-1", Device: "Lounge‮ " + playerMark + "\x1b[31m", Client: "App",
		ItemID: "i-none", SourceID: "s-none", Method: "DirectPlay", LastSeen: time.Now().UTC()}
	if err := db.SaveObservation(obs); err != nil {
		t.Fatal(err)
	}
	pid := players.ID(obs.DeviceID, obs.Client)
	if st, m := call(t, "PUT", pr.url+"/api/v1/devices/"+pr.devID, "", "", `{"player_ids":["`+pid+`"]}`); st != 200 {
		t.Fatalf("bind the player: %d %v", st, m)
	}
	return pr
}

// checkNoLeak walks one agent answer: no path marker anywhere (key or value),
// a title only in untrusted_title and sanitised, a player's name only in
// untrusted_player and sanitised, no note, no media-server path, no loss
// sentence.
func checkNoLeak(t *testing.T, what, raw string) {
	t.Helper()
	for _, bad := range []string{pathMark, noteMark, "/srv/", "dpd-partial", "dpd-undone", "enhancement layer"} {
		if strings.Contains(raw, bad) {
			t.Errorf("%s: the answer holds %q: %s", what, bad, raw)
		}
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Errorf("%s: not JSON: %s", what, raw)
		return
	}
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, y := range x {
				walk(k, y)
			}
		case []any:
			for _, y := range x {
				walk(key, y)
			}
		case string:
			switch {
			case strings.Contains(x, titleMark) && key != "untrusted_title":
				t.Errorf("%s: a title under %q: %q", what, key, x)
			case strings.Contains(x, playerMark) && key != "untrusted_player":
				t.Errorf("%s: a player's name under %q: %q", what, key, x)
			case strings.Contains(x, titleMark) || strings.Contains(x, playerMark):
				if x != agentview.Untrusted(x) || strings.ContainsAny(x, "‮\x07​⁦\x1b") {
					t.Errorf("%s: %s is not sanitised: %q", what, key, x)
				}
			}
		}
	}
	walk("", v)
}

// Every agent operation, called by an agent token over fixtures whose paths
// and titles carry markers: each answers, and no answer carries a path, a raw
// title, a raw player name or a person's note.
func TestAgentAnswersCarryNoPathOrRawTitle(t *testing.T) {
	pr := newSentinelRig(t)
	do(t, "PUT", pr.url+"/api/v1/settings/work", "", `{"agent_may_approve_lossy":true}`)
	// The fixtures do carry the markers: the owner's report holds them.
	resp, err := http.Get(pr.url + "/api/v1/reports/" + pr.repID)
	if err != nil {
		t.Fatal(err)
	}
	ownerView, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(ownerView), pathMark) || !strings.Contains(string(ownerView), "‮") {
		t.Fatalf("the fixtures carry no marker: %s", ownerView)
	}
	called := map[string]bool{}
	answer := func(tool, method, path, body string, want int) map[string]any {
		t.Helper()
		st, m, raw := agentCall(t, pr, method, path, body)
		if st != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, st, want, raw)
		}
		checkNoLeak(t, method+" "+path, raw)
		called[tool] = true
		return m
	}

	st := answer("status", "GET", "status", "", 200)
	if st["token"].(map[string]any)["name"] != "bot" || st["token"].(map[string]any)["role"] != "agent" ||
		st["mode"] != "keep-both" || st["window"].(map[string]any)["open"] != true {
		t.Fatalf("status: %v", st)
	}
	libs := st["token"].(map[string]any)["libraries"].([]any)
	if len(libs) != 1 || libs[0] != LibraryID(pr.root) {
		t.Fatalf("libraries: %v", libs)
	}
	devs := answer("list_devices", "GET", "devices", "", 200)["devices"].([]any)
	dev := devs[0].(map[string]any)
	if len(devs) != 1 || dev["name"] != "Living room TV" || dev["profile_id"] != "p" || len(dev["players"].([]any)) != 1 ||
		!strings.Contains(dev["players"].([]any)[0].(map[string]any)["untrusted_player"].(string), playerMark) {
		t.Fatalf("devices: %v", devs)
	}

	d := answer("diagnose", "POST", "diagnose", `{}`, 200)
	if d["report_id"] != pr.repID || d["total"] != float64(4) || len(d["files"].([]any)) != 4 {
		t.Fatalf("diagnose: %v", d)
	}
	answer("diagnose", "POST", "diagnose", `{"refresh":true,"search":"mel film"}`, 200)
	answer("diagnose", "POST", "diagnose", `{"device":"living room tv","finding":"dv_profile_7","page_size":1,"page":2}`, 200)
	for _, id := range []string{"s-mel", "s-fel", "s-out", "s-plain"} {
		f := answer("get_file", "GET", "files/"+id, "", 200)["file"].(map[string]any)
		if f["file_id"] != id || !strings.Contains(f["untrusted_title"].(string), titleMark) {
			t.Fatalf("get_file %s: %v", id, f)
		}
	}
	answer("get_file", "GET", "files/nope", "", 404)

	prop := answer("propose_plan", "POST", "plans", `{"device":"`+pr.devID+`","idempotency_key":"k"}`, 201)
	plan := prop["plan"].(map[string]any)
	id, hash := plan["id"].(string), plan["plan_hash"].(string)
	answer("propose_plan", "POST", "plans", `{"device":"`+pr.devID+`","path":"/etc/passwd"}`, 400)
	answer("get_plan", "GET", "plans/"+id, "", 200)
	if p := answer("approve_lossy", "POST", "plans/"+id+"/approve-lossy", `{"plan_hash":"`+hash+`"}`, 200); itemsBy(t, p)["s-fel"]["approved_by"] != "agent" {
		t.Fatalf("approve_lossy: %v", p)
	}
	// The plan's first copy is published; the agent undoes it.
	list := waitFixes(t, pr.url, func(m map[string]any) bool {
		for _, x := range m["fixes"].([]any) {
			if x.(map[string]any)["state"] == "done" {
				return true
			}
		}
		return false
	})
	var fixID string
	for _, x := range list["fixes"].([]any) {
		if r := x.(map[string]any); r["state"] == "done" {
			fixID = r["id"].(string)
		}
	}
	// The rest of the plan stops; the published copy stays until undone.
	answer("cancel_plan", "POST", "plans/"+id+"/cancel", "", 200)
	answer("cancel_plan", "POST", "plans/"+id+"/cancel", "", 409)
	u := answer("undo_fix", "POST", "fixes/"+fixID+"/undo", "", 202)
	if u["fix"].(map[string]any)["state"] != "undone" || u["undo"].(map[string]any)["code"] != "undo_keep_both" {
		t.Fatalf("undo_fix: %v", u)
	}
	act := answer("list_activity", "GET", "activity", "", 200)
	if len(act["plans"].([]any)) != 1 || len(act["fixes"].([]any)) == 0 || len(act["journal"].([]any)) < 2 {
		t.Fatalf("list_activity: %v", act)
	}
	sym := answer("report_symptom", "POST", "symptoms", `{"file_id":"s-mel","kind":"stutter","note":"`+noteMark+` at /srv/x"}`, 201)
	if sym["file_id"] != "s-mel" || sym["kind"] != "stutter" {
		t.Fatalf("report_symptom: %v", sym)
	}
	answer("report_symptom", "POST", "symptoms", `{"file_id":"s-mel","kind":"melted"}`, 400)
	answer("report_symptom", "POST", "symptoms", `{"file_id":"s-mel","kind":"stutter","player_id":"nope"}`, 400)
	answer("report_symptom", "POST", "symptoms", `{"file_id":"nope","kind":"stutter"}`, 404)
	// A second undo of the same fix is refused by the service's own rule.
	answer("undo_fix", "POST", "fixes/"+fixID+"/undo", "", 409)

	for _, op := range AgentOperations() {
		if !called[op.Tool] {
			t.Errorf("%s was not called", op.Tool)
		}
	}
	// The note reached the people's screens; the title the symptom keeps is
	// the report's, cut to the symptom's limit.
	_, syms := do(t, "GET", pr.url+"/api/v1/symptoms", "", "")
	if s := syms["symptoms"].([]any)[0].(map[string]any); !strings.Contains(s["note"].(string), noteMark) || s["item_id"] != "is-mel" {
		t.Fatalf("the symptom as stored: %v", s)
	}
}

// diagnose filters, searches and pages on the server; its counts are over
// the files that match.
func TestAgentDiagnoseFiltersAndPages(t *testing.T) {
	pr := newPlanRig(t)
	st, d, _ := agentCall(t, pr, "POST", "diagnose", `{"finding":"dv_profile_7"}`)
	if st != 200 || d["total"] != float64(3) || d["counts"].(map[string]any)["finding"].(map[string]any)["dv_profile_7"] != float64(3) {
		t.Fatalf("finding filter: %d %v", st, d)
	}
	_, d, _ = agentCall(t, pr, "POST", "diagnose", `{"search":"FEL"}`)
	if files := d["files"].([]any); d["total"] != float64(1) || files[0].(map[string]any)["file_id"] != "s-fel" ||
		files[0].(map[string]any)["analysis"] != "done" {
		t.Fatalf("title search: %v", d)
	}
	_, d, _ = agentCall(t, pr, "POST", "diagnose", `{"fix_kind":"dv_p7_to_p81","page_size":2,"page":2}`)
	if d["total"] != float64(3) || len(d["files"].([]any)) != 1 || d["page"] != float64(2) {
		t.Fatalf("a second page: %v", d)
	}
	_, d, _ = agentCall(t, pr, "POST", "diagnose", `{"remedy":"lossy_needs_approval"}`)
	if d["total"] != float64(0) || len(d["files"].([]any)) != 0 {
		// The report was made before analysis: no row reads lossy yet.
		t.Fatalf("remedy filter: %v", d)
	}
	_, d, _ = agentCall(t, pr, "POST", "diagnose", `{"refresh":true,"remedy":"lossy_needs_approval"}`)
	if d["refreshed"] != true || d["report_id"] == pr.repID || d["total"] != float64(1) {
		t.Fatalf("refresh: %v", d)
	}
	_, d, _ = agentCall(t, pr, "POST", "diagnose", `{"verdict":"direct_play_expected"}`)
	if d["total"] != float64(1) || d["files"].([]any)[0].(map[string]any)["analysis"] != "not_needed" {
		t.Fatalf("verdict filter: %v", d)
	}
	for _, bad := range []string{`{"verdict":"not a code!"}`, `{"page_size":101}`, `{"page":-1}`, `{"search":"` + strings.Repeat("x", 201) + `"}`,
		`{"device":"x","extra":1}`, `[1]`} {
		if st, m, _ := agentCall(t, pr, "POST", "diagnose", bad); st != 400 || m["code"] != "bad_request" {
			t.Fatalf("%s: %d %v", bad, st, m)
		}
	}
	if st, m, _ := agentCall(t, pr, "POST", "diagnose", `{"device":"nope"}`); st != 404 || m["code"] != "unknown_device" {
		t.Fatalf("unknown device: %d %v", st, m)
	}
	// A device with no report yet: no_report, until refresh builds one.
	_, dev := do(t, "POST", pr.url+"/api/v1/devices", "", `{"name":"Bedroom","profile_id":"p"}`)
	if st, m, _ := agentCall(t, pr, "POST", "diagnose", `{"device":"bedroom"}`); st != 404 || m["code"] != "no_report" {
		t.Fatalf("no report: %d %v", st, m)
	}
	if st, m, _ := agentCall(t, pr, "POST", "diagnose", `{"device":"bedroom","refresh":true}`); st != 200 || m["device_id"] != dev["id"] {
		t.Fatalf("refresh a new device: %d %v", st, m)
	}
	if st, m, _ := agentCall(t, pr, "GET", "files/s-mel?device=bedroom", ""); st != 200 || m["device_id"] != dev["id"] {
		t.Fatalf("get_file by device: %d %v", st, m)
	}
}

// propose_plan queues the analysis a file's remedy waits for, and the agent
// proposes again once it is done; nothing is approved before.
func TestAgentProposeQueuesAnalysis(t *testing.T) {
	pr := newPlanRigWith(t, planRigSetup{})
	if st, m, _ := agentCall(t, pr, "GET", "files/s-mel", ""); st != 200 || m["file"].(map[string]any)["analysis"] != "needed" {
		t.Fatalf("before: %d %v", st, m)
	}
	// A dry run names what it would queue and queues nothing.
	st, m, _ := agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-mel"],"dry_run":true}`)
	if st != 200 || fmt.Sprint(m["analysis_needed"]) != "[s-mel]" || len(m["analysis_queued"].([]any)) != 0 ||
		m["code"] != "propose_again_after_analysis" {
		t.Fatalf("dry run: %d %v", st, m)
	}
	if _, a := do(t, "GET", pr.url+"/api/v1/analyses", "", ""); len(a["analyses"].([]any)) != 0 {
		t.Fatalf("a dry run queued analysis: %v", a)
	}
	st, m, _ = agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-mel"],"idempotency_key":"one"}`)
	if st != 202 || m["plan"] != nil || fmt.Sprint(m["analysis_queued"]) != "[s-mel]" || m["code"] != "propose_again_after_analysis" {
		t.Fatalf("propose before analysis: %d %v", st, m)
	}
	waitDone(t, pr.url, 1)
	if st, m, _ := agentCall(t, pr, "GET", "files/s-mel", ""); st != 200 || m["file"].(map[string]any)["analysis"] != "done" {
		t.Fatalf("after: %d %v", st, m)
	}
	st, m, _ = agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-mel"],"idempotency_key":"two"}`)
	if p, _ := m["plan"].(map[string]any); st != 201 || p == nil || len(m["analysis_queued"].([]any)) != 0 || m["code"] != nil ||
		itemsBy(t, p)["s-mel"]["action_class"] != "lossless" {
		t.Fatalf("propose after analysis: %d %v", st, m)
	}
	// A whole-report proposal queues the rest and proposes what is ready.
	st, m, _ = agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","idempotency_key":"three"}`)
	if st != 201 || fmt.Sprint(m["analysis_queued"]) != "[s-fel]" || m["code"] != "propose_again_after_analysis" {
		t.Fatalf("whole report: %d %v", st, m)
	}
}

// The refusals the plans and undo services make stay theirs, through the
// agent routes: when now outside the work window is a decision, an untested
// plan's loss is the owner's, the switches hold.
func TestAgentRefusalsStayTheServices(t *testing.T) {
	pr := newPlanRig(t)
	// A window that is closed now.
	now := time.Now()
	win := fmt.Sprintf(`{"window_start":%q,"window_end":%q}`, now.Add(2*time.Hour).Format("15:04"), now.Add(3*time.Hour).Format("15:04"))
	if st, m := call(t, "PUT", pr.url+"/api/v1/settings/work", "", "", win); st != 200 {
		t.Fatalf("window: %d %v", st, m)
	}
	if _, s, _ := agentCall(t, pr, "GET", "status", ""); s["window"].(map[string]any)["open"] != false || s["window"].(map[string]any)["next_open"] == nil {
		t.Fatalf("status window: %v", s["window"])
	}
	st, m, _ := agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-mel"],"when":"now"}`)
	p, _ := m["plan"].(map[string]any)
	if st != 201 || p == nil {
		t.Fatalf("when now: %d %v", st, m)
	}
	kinds := map[string]bool{}
	for _, d := range p["decisions"].([]any) {
		kinds[d.(map[string]any)["kind"].(string)] = true
	}
	if !kinds["when_now"] || p["approval"] != "needs_owner" {
		t.Fatalf("when now outside the window is not the owner's decision: %v", p)
	}
	if _, s, _ := agentCall(t, pr, "GET", "status", ""); s["decisions"].(map[string]any)["kinds"].(map[string]any)["when_now"] != float64(1) {
		t.Fatalf("status decisions: %v", s["decisions"])
	}

	// An untested plan's loss waits for the owner, switch or not.
	do(t, "PUT", pr.url+"/api/v1/settings/work", "", `{"agent_may_approve_lossy":true}`)
	_, m, _ = agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-fel"],"mode":"untested"}`)
	un := m["plan"].(map[string]any)
	if st, m, _ := agentCall(t, pr, "POST", "plans/"+un["id"].(string)+"/approve-lossy", `{"plan_hash":"`+un["plan_hash"].(string)+`"}`); st != 403 ||
		m["code"] != "role_forbidden" {
		t.Fatalf("an agent approves an untested plan's loss: %d %v", st, m)
	}
	for _, bad := range []string{`{}`, `{"plan_hash":"h","note":"` + strings.Repeat("n", 501) + `"}`} {
		if st, m, _ := agentCall(t, pr, "POST", "plans/"+un["id"].(string)+"/approve-lossy", bad); st != 400 || m["code"] != "bad_request" {
			t.Fatalf("%s: %d %v", bad, st, m)
		}
	}
	if st, m, _ := agentCall(t, pr, "POST", "fixes/nope/undo", ""); st != 404 || m["code"] != "not_found" {
		t.Fatalf("undo unknown: %d %v", st, m)
	}
	if st, m, _ := agentCall(t, pr, "GET", "activity?page_size=0", ""); st != 400 || m["code"] != "bad_request" {
		t.Fatalf("bad page: %d %v", st, m)
	}
}

// errLib is a media server that fails with an error naming a path.
type errLib struct{}

func (errLib) Files(context.Context) ([]diagnose.File, error) {
	return nil, errors.New("open /srv/" + pathMark + "/library: connection refused")
}

// An agent never reads a Go error's own text: a failure is its static code.
func TestAgentErrorsAreStatic(t *testing.T) {
	rig := newAccessRig(t, "", func(cfg *Config) {
		cfg.Library = errLib{}
		cfg.Media = nil
		cfg.Devices = cfg.Tokens.(*store.Store)
	})
	if st, m := call(t, "POST", rig.url+"/api/v1/devices", "", "", `{"name":"TV","profile_id":"p"}`); st != 201 {
		t.Fatalf("device: %d %v", st, m)
	}
	st, m := call(t, "POST", rig.url+"/api/v1/agent/diagnose", rig.secrets["bot"], "", `{"refresh":true}`)
	if st != 502 || m["code"] != "media_server_error" || m["message"] != agentview.NewError("media_server_error").Message ||
		strings.Contains(fmt.Sprint(m), pathMark) {
		t.Fatalf("a media server failure: %d %v", st, m)
	}
	// Every operation without the service it needs says unavailable.
	for _, c := range [][3]string{{"POST", "symptoms", `{"file_id":"x","kind":"stutter"}`}, {"POST", "fixes/x/undo", ""}} {
		if st, m := call(t, c[0], rig.url+"/api/v1/agent/"+c[1], rig.secrets["bot"], "", c[2]); st != 503 || m["code"] != "unavailable" {
			t.Fatalf("%v: %d %v", c, st, m)
		}
	}
	// A body over the cap.
	big := `{"device":"` + strings.Repeat("x", agentBodyMax) + `"}`
	if st, m := call(t, "POST", rig.url+"/api/v1/agent/diagnose", rig.secrets["bot"], "", big); st != 413 || m["code"] != "request_too_large" {
		t.Fatalf("a large body: %d %v", st, m)
	}
	// The read routes still answer with nothing kept.
	srv := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}}).Handler())
	defer srv.Close()
	if st, m := call(t, "GET", srv.URL+"/api/v1/agent/activity", "", "", ""); st != 200 || len(m["plans"].([]any)) != 0 {
		t.Fatalf("activity with nothing kept: %d %v", st, m)
	}
	if st, m := call(t, "GET", srv.URL+"/api/v1/agent/devices", "", "", ""); st != 200 || len(m["devices"].([]any)) != 0 {
		t.Fatalf("devices with nothing kept: %d %v", st, m)
	}
}
