package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// agentRoutes are the agent operations (design product-surface-v1 §6), one
// per tool, written out once more apart from agent.go.
var agentRoutes = map[string]bool{
	"GET /api/v1/agent/status":                    true,
	"GET /api/v1/agent/devices":                   true,
	"POST /api/v1/agent/diagnose":                 true,
	"GET /api/v1/agent/files/{id}":                true,
	"POST /api/v1/agent/plans":                    true,
	"GET /api/v1/agent/plans/{id}":                true,
	"POST /api/v1/agent/plans/{id}/approve-lossy": true,
	"POST /api/v1/agent/plans/{id}/cancel":        true,
	"POST /api/v1/agent/fixes/{id}/undo":          true,
	"GET /api/v1/agent/activity":                  true,
	"POST /api/v1/agent/symptoms":                 true,
}

// wantRole is the policy written out once more, apart from server.go: health
// and the agent OpenAPI are open, every other GET is read, the agent operations are agent, the rest
// is owner. The list of originals a person may delete is the owner's too: an
// agent gets no route about deleting originals. The agents settings (which
// web pages may call /mcp) are the owner's alone, read and write.
func wantRole(pattern string) string {
	switch {
	case pattern == "GET /api/v1/health", strings.HasSuffix(pattern, " /api/v1/session"), // health; sign in, out, who
		pattern == "GET /api/v1/openapi-agent.yaml",    // the agent OpenAPI holds nothing private
		pattern == "POST /api/v1/hooks/arr/{instance}": // the *arr webhook checks its own Basic password
		return roleOpen
	case agentRoutes[pattern]:
		return roleAgent
	case strings.HasPrefix(pattern, "GET /api/v1/tokens"), strings.HasPrefix(pattern, "GET /api/v1/audit"),
		pattern == "GET /api/v1/originals", pattern == "GET /api/v1/settings/agents",
		pattern == "GET /api/v1/diagnostics": // the problem-report file is a person's
		return roleOwner
	case strings.HasPrefix(pattern, "GET "):
		return roleRead
	}
	return roleOwner
}

// Every API route on the mux has a policy, and it is the design's.
func TestEveryRouteHasAPolicy(t *testing.T) {
	mux, routes := New(Config{}).routes()
	if len(routes) < 40 {
		t.Fatalf("only %d routes listed", len(routes))
	}
	seen := map[string]bool{}
	for _, rt := range routes {
		if seen[rt.Pattern] {
			t.Errorf("%s registered twice", rt.Pattern)
		}
		seen[rt.Pattern] = true
		if rt.Role != roleOpen && !store.ValidRole(rt.Role) {
			t.Errorf("%s: no valid role (%q)", rt.Pattern, rt.Role)
		}
		if want := wantRole(rt.Pattern); rt.Role != want {
			t.Errorf("%s: role %q, the policy says %q", rt.Pattern, rt.Role, want)
		}
		// The mux itself serves the pattern the policy names.
		method, path, _ := strings.Cut(rt.Pattern, " ")
		req := localRequest(method, strings.NewReplacer("{id}", "x", "{root}", "x").Replace(path), nil)
		if _, got := mux.Handler(req); got != rt.Pattern {
			t.Errorf("%s: the mux answers it with %q", rt.Pattern, got)
		}
	}
	for p := range agentRoutes {
		if !seen[p] {
			t.Errorf("agent route %s is not registered", p)
		}
	}
	// The tool list and the route table are one list of eleven.
	ops := AgentOperations()
	if len(ops) != 11 || len(agentRoutes) != 11 {
		t.Fatalf("%d agent operations, %d agent routes", len(ops), len(agentRoutes))
	}
	tools := map[string]bool{}
	for _, op := range ops {
		if !agentRoutes[op.Method+" "+agentPrefix+op.Path] {
			t.Errorf("tool %s: %s %s is not an agent route", op.Tool, op.Method, op.Path)
		}
		tools[op.Tool] = true
	}
	for _, name := range []string{"status", "list_devices", "diagnose", "get_file", "propose_plan", "get_plan",
		"approve_lossy", "cancel_plan", "undo_fix", "list_activity", "report_symptom"} {
		if !tools[name] {
			t.Errorf("tool %s is missing", name)
		}
	}
	// What an agent token reaches: the agent namespace, three routes about
	// the service itself, and /session (a stray agent session can sign out).
	for _, rt := range routes {
		want := agentRoutes[rt.Pattern] || rt.Pattern == "GET /api/v1/health" || rt.Pattern == "GET /api/v1/whoami" ||
			rt.Pattern == "GET /api/v1/openapi-agent.yaml" || strings.HasSuffix(rt.Pattern, " /api/v1/session")
		if agentReachable(rt.Pattern) != want {
			t.Errorf("%s: reachable by an agent token is %v", rt.Pattern, !want)
		}
	}
}

// No code in the package puts an /api/ route on a mux except through the
// policy helper.
func TestNoAPIRouteBypassesThePolicy(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if p, _ := strconv.Unquote(lit.Value); strings.Contains(p, "/api/") {
				t.Errorf("%s: %s registered without a role", fset.Position(call.Pos()), p)
			}
			return true
		})
	}
}

type accessRig struct {
	url     string
	tokens  *store.Store
	secrets map[string]string // token name → secret
	ids     map[string]string // token name → id
}

// newAccessRig serves the API with an owner token (envToken, may be empty)
// and named tokens: owner "admin", agent "bot", read "viewer", an expired
// agent "old" and a revoked agent "gone".
func newAccessRig(t *testing.T, envToken string, change ...func(*Config)) *accessRig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	rig := &accessRig{tokens: db, secrets: map[string]string{}, ids: map[string]string{}}
	for _, c := range []struct {
		name, role string
		expires    time.Time
	}{{"admin", store.RoleOwner, time.Time{}}, {"bot", store.RoleAgent, time.Time{}}, {"viewer", store.RoleRead, time.Time{}},
		{"old", store.RoleAgent, time.Now().Add(-time.Hour)}, {"gone", store.RoleAgent, time.Time{}}} {
		tok, secret, err := db.CreateToken(c.name, c.role, c.expires)
		if err != nil {
			t.Fatal(err)
		}
		rig.secrets[c.name], rig.ids[c.name] = secret, tok.ID
	}
	if err := db.RevokeToken(rig.ids["gone"], time.Now()); err != nil {
		t.Fatal(err)
	}
	return rig.serve(t, envToken, change...)
}

func (rig *accessRig) serve(t *testing.T, envToken string, change ...func(*Config)) *accessRig {
	lib := fakeLib{[]diagnose.File{{Title: "ok", Container: "mkv", Video: &diagnose.Video{Codec: "hevc"},
		Audio: []diagnose.Audio{{Codec: "ac3"}}}}}
	cfg := Config{Library: lib, Profiles: []diagnose.Profile{prof}, LibraryRoots: []string{"/library"},
		Token: envToken, Tokens: rig.tokens, Version: "test"}
	for _, c := range change {
		c(&cfg)
	}
	s := httptest.NewServer(New(cfg).Handler())
	t.Cleanup(s.Close)
	rig.url = s.URL
	return rig
}

// call sends a request with an optional bearer and X-DPD-Client label.
func call(t *testing.T, method, url, bearer, client, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if client != "" {
		req.Header.Set("X-DPD-Client", client)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	m := map[string]any{}
	json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

// One allowed and one refused call per policy group, for every kind of caller.
func TestRolesAreEnforcedByTheServer(t *testing.T) {
	const env = "env-owner-secret"
	rig := newAccessRig(t, env)
	readCall := [3]string{"GET", "/api/v1/reports", ""}
	agentCall := [3]string{"GET", "/api/v1/agent/status", ""}
	ownerCall := [3]string{"PUT", "/api/v1/settings/work", `{"window_start":"01:00","window_end":"05:00"}`}
	cases := []struct {
		caller string
		bearer string
		read   int
		agent  int
		owner  int
		err    string // the error code of a refusal by identification
	}{
		{"env owner", env, 200, 200, 200, ""},
		{"named owner", rig.secrets["admin"], 200, 200, 200, ""},
		{"agent", rig.secrets["bot"], 403, 200, 403, ""},
		{"read", rig.secrets["viewer"], 200, 403, 403, ""},
		{"expired", rig.secrets["old"], 401, 401, 401, "token_expired"},
		{"revoked", rig.secrets["gone"], 401, 401, 401, "token_revoked"},
		{"wrong token", "dpd_not-a-token", 401, 401, 401, "unauthorized"},
		{"no header", "", 401, 401, 401, "unauthorized"},
	}
	for _, c := range cases {
		for group, x := range map[string]struct {
			req  [3]string
			want int
		}{"read": {readCall, c.read}, "agent": {agentCall, c.agent}, "owner": {ownerCall, c.owner}} {
			status, m := call(t, x.req[0], rig.url+x.req[1], c.bearer, "", x.req[2])
			if status != x.want {
				t.Errorf("%s, %s route: %d %v, want %d", c.caller, group, status, m, x.want)
				continue
			}
			switch {
			case status == 401 && m["error"] != c.err:
				t.Errorf("%s, %s route: error %v, want %s", c.caller, group, m["error"], c.err)
			case status == 403 && c.caller == "agent":
				// An agent token is confined to its namespace, below owner or not.
				if m["error"] != "agent_namespace_only" || !strings.Contains(m["message"].(string), "/api/v1/agent/") {
					t.Errorf("agent, %s route: %v", group, m)
				}
			case status == 403 && group == "agent":
				// The agent namespace answers agents' {code, message}.
				if m["code"] != "role_forbidden" || m["message"] == "" {
					t.Errorf("%s, agent route: %v", c.caller, m)
				}
			case status == 403 && (m["error"] != "role_forbidden" || !strings.Contains(m["message"].(string), "role "+group)):
				t.Errorf("%s, %s route: %v does not name the role it needs", c.caller, group, m)
			}
		}
	}
	// The label is a label: an agent token that calls itself the web page is
	// still an agent.
	if status, m := call(t, ownerCall[0], rig.url+ownerCall[1], rig.secrets["bot"], "web", ownerCall[2]); status != 403 || m["error"] != "agent_namespace_only" {
		t.Fatalf("agent labelled web: %d %v", status, m)
	}
	// An agent token still reaches what describes the service and itself.
	for _, p := range []string{"/api/v1/health", "/api/v1/whoami"} {
		if status, m := call(t, "GET", rig.url+p, rig.secrets["bot"], "", ""); status != 200 {
			t.Fatalf("agent %s: %d %v", p, status, m)
		}
	}
	// Every route that accepted an agent before step 5 refuses it now; the
	// owner keeps them.
	for _, p := range []string{"POST /api/v1/reports", "POST /api/v1/analyses", "POST /api/v1/fixes/x/undo",
		"POST /api/v1/symptoms", "POST /api/v1/plans", "POST /api/v1/plans/x/approve-lossy", "POST /api/v1/plans/x/cancel",
		"GET /api/v1/plans", "GET /api/v1/devices", "GET /api/v1/openapi.yaml"} {
		method, path, _ := strings.Cut(p, " ")
		if status, m := call(t, method, rig.url+path, rig.secrets["bot"], "mcp", `{}`); status != 403 || m["error"] != "agent_namespace_only" {
			t.Errorf("agent %s: %d %v", p, status, m)
		}
	}
	// Health stays open, whatever is sent.
	if status, _ := call(t, "GET", rig.url+"/api/v1/health", "dpd_not-a-token", "", ""); status != 200 {
		t.Fatalf("health with a wrong token: %d", status)
	}
	// A named token's use is recorded; its secret is nowhere in an answer.
	toks, err := rig.tokens.Tokens()
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range toks {
		if used := !tok.LastUsedAt.IsZero(); used != (tok.Name == "admin" || tok.Name == "bot" || tok.Name == "viewer") {
			t.Errorf("%s: last used %v", tok.Name, tok.LastUsedAt)
		}
	}
}

// Without PLAYDOCARR_API_TOKEN (loopback): no header is the owner "local", but a
// bearer that is sent is always checked.
func TestWithoutAnOwnerTokenASentBearerIsStillChecked(t *testing.T) {
	rig := newAccessRig(t, "")
	owner := [3]string{"PUT", "/api/v1/settings/work", `{"window_start":"01:00","window_end":"05:00"}`}
	if status, m := call(t, owner[0], rig.url+owner[1], "", "", owner[2]); status != 200 {
		t.Fatalf("no header, no owner token: %d %v", status, m)
	}
	if status, m := call(t, owner[0], rig.url+owner[1], rig.secrets["bot"], "", owner[2]); status != 403 || m["error"] != "agent_namespace_only" {
		t.Fatalf("agent token without an owner token: %d %v", status, m)
	}
	if status, m := call(t, "GET", rig.url+"/api/v1/reports", rig.secrets["viewer"], "", ""); status != 200 {
		t.Fatalf("read token: %d %v", status, m)
	}
	for name, bearer := range map[string]string{"wrong": "nope", "revoked": rig.secrets["gone"], "expired": rig.secrets["old"]} {
		if status, m := call(t, "GET", rig.url+"/api/v1/reports", bearer, "", ""); status != 401 {
			t.Fatalf("%s bearer without an owner token: %d %v", name, status, m)
		}
	}
	// The cross-site check stays as it was.
	req, _ := http.NewRequest("POST", rig.url+"/api/v1/reports", strings.NewReader(`{"profile_id":"p"}`))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-site write: %d", resp.StatusCode)
	}
}

// failingTokens is a token store that cannot be read.
type failingTokens struct{}

func (failingTokens) TokenByHash(string) (store.Token, bool, error) {
	return store.Token{}, false, errors.New("disk I/O error")
}
func (failingTokens) TouchToken(string, time.Time) error { return nil }
func (failingTokens) Tokens() ([]store.Token, error)     { return nil, errors.New("disk I/O error") }
func (failingTokens) CreateToken(string, string, time.Time) (store.Token, string, error) {
	return store.Token{}, "", errors.New("disk I/O error")
}
func (failingTokens) RevokeToken(string, time.Time) error { return errors.New("disk I/O error") }

// A token store that cannot be read refuses; the env owner token still works.
func TestAnUnreadableTokenStoreRefuses(t *testing.T) {
	lib := fakeLib{}
	s := httptest.NewServer(New(Config{Library: lib, Profiles: []diagnose.Profile{prof}, Token: "e",
		Tokens: failingTokens{}, Version: "t"}).Handler())
	defer s.Close()
	if status, m := call(t, "GET", s.URL+"/api/v1/reports", "dpd_x", "", ""); status != 500 || strings.Contains(m["message"].(string), "dpd_x") {
		t.Fatalf("%d %v", status, m)
	}
	if status, _ := call(t, "GET", s.URL+"/api/v1/reports", "e", "", ""); status != 200 {
		t.Fatalf("env owner: %d", status)
	}
}

// The agent switches hold for an agent token, both ways, whatever its label;
// the owner is not bound by them.
func TestAgentUndoFollowsItsSwitch(t *testing.T) {
	stub := stubFixer{undo: func(string) (fixqueue.Record, swap.Record, error) {
		return fixqueue.Record{}, swap.Record{}, fixqueue.ErrNotFound
	}}
	rig := newAccessRig(t, "", func(cfg *Config) { cfg.Fixes = stub })
	bot := rig.secrets["bot"]
	// On by default: the agent's undo reaches the fix worker.
	if status, m := call(t, "POST", rig.url+"/api/v1/agent/fixes/a/undo", bot, "mcp", ""); status != 404 || m["code"] != "not_found" {
		t.Fatalf("agent undo, switch on: %d %v", status, m)
	}
	if status, m := call(t, "PUT", rig.url+"/api/v1/settings/work", "", "", `{"agent_may_undo":false}`); status != 200 {
		t.Fatalf("switch off: %d %v", status, m)
	}
	for _, label := range []string{"mcp", "web", "cli", ""} {
		if status, m := call(t, "POST", rig.url+"/api/v1/agent/fixes/a/undo", bot, label, ""); status != 403 || m["code"] != "agent_switch_off" {
			t.Fatalf("agent undo labelled %q, switch off: %d %v", label, status, m)
		}
		// The owner's route stays closed to it.
		if status, m := call(t, "POST", rig.url+"/api/v1/fixes/a/undo", bot, label, ""); status != 403 || m["error"] != "agent_namespace_only" {
			t.Fatalf("agent on the owner's undo labelled %q: %d %v", label, status, m)
		}
	}
	for name, bearer := range map[string]string{"local owner": "", "named owner": rig.secrets["admin"]} {
		if status, m := call(t, "POST", rig.url+"/api/v1/fixes/a/undo", bearer, "", ""); status != 404 {
			t.Fatalf("%s undo, switch off: %d %v", name, status, m)
		}
	}
	if status, m := call(t, "POST", rig.url+"/api/v1/fixes/a/undo", rig.secrets["viewer"], "", ""); status != 403 || m["error"] != "role_forbidden" {
		t.Fatalf("read undo: %d %v", status, m)
	}
}

func TestAgentsQueueFixesOnlyThroughPlans(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, bot, err := db.CreateToken("bot", store.RoleAgent, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	ff := &fakeFixer{}
	rig := newRigWithFixes(t, "", ff.run, func(cfg *Config) { cfg.Tokens = db })
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`)
	waitDone(t, rig.url, 2)

	// The direct fix queue is the owner's: an agent goes through plans
	// (POST /plans, then approve-lossy under the switch; planroutes_test.go),
	// whatever its label says and whatever the switch says.
	lossy := `{"source_ids":["s-fel"],"approve_lossy":true}`
	for _, on := range []bool{false, true} {
		if status, m := call(t, "PUT", rig.url+"/api/v1/settings/work", "", "", fmt.Sprintf(`{"agent_may_approve_lossy":%v}`, on)); status != 200 {
			t.Fatalf("switch %v: %d %v", on, status, m)
		}
		for _, label := range []string{"mcp", "web", "cli"} {
			if status, m := call(t, "POST", rig.url+"/api/v1/fixes", bot, label, lossy); status != 403 || m["error"] != "agent_namespace_only" {
				t.Fatalf("agent direct queue labelled %s, switch %v: %d %v", label, on, status, m)
			}
		}
	}
	_, list := do(t, "GET", rig.url+"/api/v1/fixes", "", "")
	if n := len(list["fixes"].([]any)); n != 0 {
		t.Fatalf("an agent queued %d fixes directly", n)
	}
}

// The owner approves loss with the agent switch off.
func TestOwnerApprovesLossWithTheAgentSwitchOff(t *testing.T) {
	ff := &fakeFixer{}
	rig := newRigWithFixes(t, "", ff.run)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`)
	waitDone(t, rig.url, 2)
	if _, m := call(t, "POST", rig.url+"/api/v1/fixes", "", "mcp", `{"source_ids":["s-fel"],"approve_lossy":true}`); m["queued"] != float64(1) {
		t.Fatalf("owner lossy: %v", m)
	}
}

// Only a Bearer credential identifies a caller: in no-token mode a reverse
// proxy's Basic login counts as no token (owner "local"); with an owner token
// it is refused like no token. The scheme's letter case does not matter.
func TestOnlyBearerIdentifies(t *testing.T) {
	send := func(url, header string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest("GET", url+"/api/v1/whoami", nil)
		req.Header.Set("Authorization", header)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		m := map[string]any{}
		json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	open := newAccessRig(t, "")
	if st, m := send(open.url, "Basic dXNlcjpwYXNz"); st != 200 || m["name"] != "local" || m["role"] != "owner" {
		t.Fatalf("basic in no-token mode: %d %v", st, m)
	}
	if st, m := send(open.url, "bearer "+open.secrets["viewer"]); st != 200 || m["role"] != "read" {
		t.Fatalf("lower-case bearer: %d %v", st, m)
	}
	closed := newAccessRig(t, "env-owner-secret")
	if st, _ := send(closed.url, "Basic dXNlcjpwYXNz"); st != 401 {
		t.Fatalf("basic with an owner token configured: %d", st)
	}
	if st, _ := send(closed.url, "env-owner-secret"); st != 401 {
		t.Fatalf("a bare token without the Bearer scheme: %d", st)
	}
}

// Only a read of /health skips identification: any other method on it is
// refused like every other unidentified request.
func TestHealthIsOpenOnlyForReads(t *testing.T) {
	rig := newAccessRig(t, "env-owner-secret")
	if st, _ := call(t, "GET", rig.url+"/api/v1/health", "", "", ""); st != 200 {
		t.Fatalf("GET health: %d", st)
	}
	if st, _ := call(t, "POST", rig.url+"/api/v1/health", "", "", ""); st != 401 {
		t.Fatalf("POST health without a token: %d", st)
	}
}

// A read token sees the settings, so an address never shows its user:password.
func TestSettingsHideAddressCredentials(t *testing.T) {
	if got := withoutUserinfo("http://user:pass@media.example:8096/jf"); got != "http://media.example:8096/jf" {
		t.Fatal(got)
	}
	if got := withoutUserinfo("http://media.example:8096"); got != "http://media.example:8096" {
		t.Fatal(got)
	}
}
