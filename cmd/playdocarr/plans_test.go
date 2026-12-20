package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// planAPI is a stand-in for the plans routes: it records every request
// (method, path, client label, body) and answers with a fixed plan or
// decision, or the error the test set.
type planAPI struct {
	reqs   []string
	failAt string // a path answered with 409 plan_changed
}

const testPlan = `{"id":"pl1","device_id":"d1","created_by":{"token_name":"bot","role":"agent","client":"mcp"},
	"when":"tonight","state":"proposed","plan_hash":"h1","created_at":"2026-01-01T01:00:00Z","updated_at":"2026-01-01T01:00:00Z",
	"items":[{"source_id":"s-mel","title":"First film","remedy":"dv_p7_mel_to_p81","action_class":"lossless","size":2147483648,"state":"approved","approved_by":"server"},
		{"source_id":"s-fel","title":"Second film","remedy":"dv_p7_fel_to_p81","action_class":"lossy","size":1024,"loss":"the full enhancement layer (FEL)","state":"pending"}],
	"refused":[{"source_id":"s-x","code":"not_lossless","reason":"not analysed yet"}],
	"progress":{"total":2,"approved":1,"pending":1},"approval":"needs_owner",
	"waiting":{"reason":"decision","detail":"a lossy file waits for a person"},
	"canary":{"fix_id":"f1","title":"First film","state":"waiting"},
	"decisions":[{"id":"dc1","kind":"lossy","plan_id":"pl1","state":"open","link":"/#/decisions/dc1","created_at":"2026-01-01T01:00:00Z"}]}`

func (p *planAPI) serve(t *testing.T) *httptest.Server {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.reqs = append(p.reqs, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("X-DPD-Client")+" "+string(b)))
		if r.URL.Path == p.failAt {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error":"plan_changed","message":"plans: the plan changed since it was read"}`)
			return
		}
		switch {
		case r.URL.Path == "/api/v1/settings/work": // approve_lossy reads the owner's switch first
			fmt.Fprint(w, `{"saved":true,"settings":{"agent_may_approve_lossy":true}}`)
		case r.URL.Path == "/api/v1/plans" && r.Method == "GET":
			fmt.Fprint(w, `{"plans":[`+testPlan+`]}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/plans"):
			if r.Method == "POST" && r.URL.Path == "/api/v1/plans" {
				w.WriteHeader(201)
			}
			fmt.Fprint(w, testPlan)
		case r.URL.Path == "/api/v1/decisions":
			fmt.Fprint(w, `{"decisions":[{"id":"dc1","kind":"canary","plan_id":"pl1","fix_id":"f1","state":"open","note":"play the first copy","created_at":"2026-01-01T01:00:00Z"}]}`)
		case strings.HasSuffix(r.URL.Path, "/resolve"):
			fmt.Fprint(w, `{"id":"dc1","kind":"canary","plan_id":"pl1","fix_id":"f1","state":"resolved","resolution":"stop","created_at":"2026-01-01T01:00:00Z","resolutions":["continue","stop"]}`)
		case r.URL.Path == "/api/v1/devices":
			fmt.Fprint(w, `{"devices":[{"id":"d1","name":"Living room TV"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	t.Setenv("PLAYDOCARR_API_TOKEN", "")
	return api
}

// The plan and decision commands send what the API takes and print what a
// person needs: the files with class, size and loss, the canary, what the
// plan waits for, and the decisions with the command that answers them.
func TestCLIPlanAndDecisionCommands(t *testing.T) {
	api := &planAPI{}
	api.serve(t)
	var out bytes.Buffer
	run := func(cmd func([]string, io.Writer) error, args ...string) string {
		t.Helper()
		out.Reset()
		if err := cmd(args, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	last := func() string { return api.reqs[len(api.reqs)-1] }

	got := run(planCmd, "propose", "--device", "Living room TV", "--file", "s-mel,s-fel", "--file", "s-x", "--when", "now", "--key", "k1")
	if !strings.HasPrefix(got, "proposed: plan pl1  proposed") {
		t.Fatalf("propose:\n%s", got)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(last()[strings.Index(last(), "{"):]), &body); err != nil {
		t.Fatal(last(), err)
	}
	if !strings.HasPrefix(last(), "POST /api/v1/plans cli ") || body["device"] != "Living room TV" || body["when"] != "now" ||
		body["idempotency_key"] != "k1" || fmt.Sprint(body["source_ids"]) != "[s-mel s-fel s-x]" || body["report_id"] != nil {
		t.Fatalf("propose sent %s", last())
	}
	for _, want := range []string{"device: d1 · when: tonight · by bot (mcp)", "plan_hash: h1", "waits for your decision",
		"waiting: decision — a lossy file waits for a person", "First film  lossless  2.0 GiB  dv_p7_mel_to_p81  approved",
		"Second film  lossy  1.0 KiB  dv_p7_fel_to_p81  pending", "loss: the full enhancement layer (FEL)",
		"not in the plan: s-x — not analysed yet", "canary: First film waiting", "needs you: lossy dc1 (playdocarr decision resolve dc1 …)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}

	run(planCmd, "propose", "--device", "d1", "--report", "r1")
	if !strings.Contains(last(), `"report_id":"r1"`) || strings.Contains(last(), "source_ids") {
		t.Fatalf("propose by report sent %s", last())
	}

	got = run(planCmd, "list", "--state", "proposed")
	if last() != "GET /api/v1/plans?state=proposed cli" || !strings.Contains(got, "pl1  proposed   2 files  by bot") ||
		!strings.Contains(got, "needs you: 1 decision") {
		t.Fatalf("list: %s\n%s", last(), got)
	}
	if got = run(planCmd, "show", "pl1", "--json"); !strings.Contains(got, `"plan_hash":"h1"`) || last() != "GET /api/v1/plans/pl1 cli" {
		t.Fatalf("show --json: %s", got)
	}

	// approve reads the hash first unless given; --lossless-only goes along.
	n := len(api.reqs)
	run(planCmd, "approve", "pl1", "--lossless-only")
	if len(api.reqs) != n+2 || api.reqs[n] != "GET /api/v1/plans/pl1 cli" ||
		last() != `POST /api/v1/plans/pl1/approve cli {"lossless_only":true,"plan_hash":"h1"}` {
		t.Fatalf("approve sent %v", api.reqs[n:])
	}
	n = len(api.reqs)
	run(planCmd, "approve", "--hash", "h0", "pl1")
	if len(api.reqs) != n+1 || last() != `POST /api/v1/plans/pl1/approve cli {"plan_hash":"h0"}` {
		t.Fatalf("approve --hash sent %v", api.reqs[n:])
	}
	if got = run(planCmd, "cancel", "pl1"); last() != "POST /api/v1/plans/pl1/cancel cli" || !strings.Contains(got, "a running fix finishes") {
		t.Fatalf("cancel: %s\n%s", last(), got)
	}
	// The documented form: the flag after the two positional arguments.
	if got = run(planCmd, "swap-test", "pl1", "s-fel", "--json"); last() != `POST /api/v1/plans/pl1/test-item cli {"source_id":"s-fel"}` ||
		!strings.Contains(got, `"plan_hash":"h1"`) {
		t.Fatalf("swap-test --json: %s\n%s", last(), got)
	}

	got = run(decisionCmd, "list")
	if last() != "GET /api/v1/decisions?state=open cli" || !strings.Contains(got, "dc1  canary  open") ||
		!strings.Contains(got, "play the first copy") || !strings.Contains(got, "answer: playdocarr decision resolve dc1 played_right|something_wrong|didnt_watch|release_untested") {
		t.Fatalf("decision list: %s\n%s", last(), got)
	}
	if run(decisionCmd, "list", "--all"); last() != "GET /api/v1/decisions cli" {
		t.Fatalf("decision list --all: %s", last())
	}
	got = run(decisionCmd, "resolve", "dc1", "stop", "--note", "it transcoded")
	if last() != `POST /api/v1/decisions/dc1/resolve cli {"note":"it transcoded","resolution":"stop"}` ||
		!strings.Contains(got, "resolved: dc1  canary  resolved: stop") || strings.Contains(got, "answer:") {
		t.Fatalf("resolve: %s\n%s", last(), got)
	}

	// Usage errors and the server's refusals reach the user.
	api.failAt = "/api/v1/plans/pl1/approve"
	for _, c := range []struct {
		cmd  func([]string, io.Writer) error
		args []string
		want string
	}{
		{planCmd, []string{"approve", "pl1"}, "409: plans: the plan changed"},
		{planCmd, []string{"propose", "--report", "r1"}, "--device is required"},
		{planCmd, []string{"propose", "--device", "d1"}, "either --report ID or --file ID"},
		{planCmd, []string{"propose", "--device", "d1", "--report", "r1", "--file", "s"}, "either --report ID or --file ID"},
		{planCmd, []string{"show"}, "usage:"},
		{planCmd, []string{"frobnicate"}, "usage:"},
		{planCmd, nil, "usage:"},
		{decisionCmd, []string{"resolve", "dc1"}, "usage:"},
		{decisionCmd, []string{"resolve", "dc1", "stop", "extra"}, "usage:"},
		{decisionCmd, nil, "usage:"},
	} {
		out.Reset()
		if err := c.cmd(c.args, &out); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
}
