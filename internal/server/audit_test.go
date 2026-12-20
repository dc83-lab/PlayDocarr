package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// newAuditRig is the access rig with the audit journal kept in its database.
func newAuditRig(t *testing.T, envToken string) *accessRig {
	t.Helper()
	return newAccessRig(t, envToken, func(c *Config) {
		c.Audit = c.Tokens.(*store.Store)
		c.Devices = c.Tokens.(*store.Store)
		c.ProbeFS = func(string) (fsops.Capabilities, error) { return fullCaps, nil }
	})
}

// probeLibrary has the rig's server probe its library, which then may replace.
func probeLibrary(t *testing.T, rig *accessRig) {
	t.Helper()
	if status, m := call(t, "POST", rig.url+"/api/v1/filesystem-probes", rig.secrets["admin"], "web", `{"dir":"/library"}`); status != 200 {
		t.Fatalf("probe: %d %v", status, m)
	}
}

func auditRows(t *testing.T, rig *accessRig) []store.AuditRow {
	t.Helper()
	rows, err := rig.tokens.AuditRows(200, 0)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAuditRecordsWritesAndRefusals(t *testing.T) {
	rig := newAuditRig(t, "env-owner-secret")

	// A successful read is not recorded.
	if status, _ := call(t, "GET", rig.url+"/api/v1/reports", rig.secrets["viewer"], "web", ""); status != 200 {
		t.Fatal(status)
	}
	if rows := auditRows(t, rig); len(rows) != 0 {
		t.Fatalf("a read was recorded: %+v", rows)
	}

	// A write: the owner's, then an agent's through its own namespace.
	if status, m := call(t, "POST", rig.url+"/api/v1/devices", "env-owner-secret", "web", `{"name":"TV","profile_id":"p"}`); status != 201 {
		t.Fatalf("%d %v", status, m)
	}
	if status, m := call(t, "POST", rig.url+"/api/v1/agent/diagnose", rig.secrets["bot"], "mcp", `{"refresh":true}`); status != 200 {
		t.Fatalf("%d %v", status, m)
	}
	rows := auditRows(t, rig)
	if len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	w := rows[0]
	if w.TokenID != rig.ids["bot"] || w.TokenName != "bot" || w.Role != store.RoleAgent || w.Client != "mcp" ||
		w.Method != "POST" || w.Route != "POST /api/v1/agent/diagnose" || w.Outcome != store.AuditOK || w.Status != 200 || w.Code != "" {
		t.Fatalf("write: %+v", w)
	}

	// An agent refused by an agent operation: the agent's {code} is the row's code.
	if status, m := call(t, "GET", rig.url+"/api/v1/agent/files/nope", rig.secrets["viewer"], "", ""); status != 403 || m["code"] != "role_forbidden" {
		t.Fatalf("%d %v", status, m)
	}
	if r := auditRows(t, rig)[0]; r.Route != "GET /api/v1/agent/files/{id}" || r.Target != "nope" || r.Outcome != store.AuditRefused ||
		r.Code != "role_forbidden" {
		t.Fatalf("refused agent read: %+v", r)
	}

	// A refused write: a read token may not undo. The route is the pattern,
	// the target the path id; the query is nowhere.
	status, m := call(t, "POST", rig.url+"/api/v1/fixes/f-12/undo?key=query-secret", rig.secrets["viewer"], "cli", "")
	if status != 403 {
		t.Fatalf("%d %v", status, m)
	}
	r := auditRows(t, rig)[0]
	if r.TokenName != "viewer" || r.Role != store.RoleRead || r.Route != "POST /api/v1/fixes/{id}/undo" ||
		r.Target != "f-12" || r.Outcome != store.AuditRefused || r.Status != 403 || r.Code != "role_forbidden" {
		t.Fatalf("refused write: %+v", r)
	}

	// A refused read: by role, and by identification.
	if status, _ := call(t, "GET", rig.url+"/api/v1/audit", rig.secrets["bot"], "", ""); status != 403 {
		t.Fatal(status)
	}
	r = auditRows(t, rig)[0]
	if r.Method != "GET" || r.Route != "GET /api/v1/audit" || r.TokenName != "bot" || r.Outcome != store.AuditRefused || r.Code != "agent_namespace_only" {
		t.Fatalf("refused read: %+v", r)
	}
	if status, _ := call(t, "GET", rig.url+"/api/v1/reports/r1", "dpd_not-a-token", "web", ""); status != 401 {
		t.Fatal(status)
	}
	r = auditRows(t, rig)[0]
	if r.TokenName != "" || r.Role != "" || r.TokenID != "" || r.Route != "GET /api/v1/reports/{id}" || r.Target != "r1" ||
		r.Outcome != store.AuditRefused || r.Status != 401 || r.Code != "unauthorized" || r.Client != "web" {
		t.Fatalf("unidentified read: %+v", r)
	}
	if status, _ := call(t, "GET", rig.url+"/api/v1/reports", rig.secrets["gone"], "", ""); status != 401 {
		t.Fatal(status)
	}
	if r = auditRows(t, rig)[0]; r.Code != "token_revoked" || r.TokenName != "gone" || r.Role != "agent" {
		t.Fatalf("revoked: %+v", r)
	}

	// A write the service says no to (a 4xx answer) is refused, not failed:
	// nothing broke and nothing changed. The env owner is named "env".
	if status, _ := call(t, "POST", rig.url+"/api/v1/reports", "env-owner-secret", "", `{"profile_id":"nope"}`); status != 404 {
		t.Fatal(status)
	}
	if r = auditRows(t, rig)[0]; r.TokenName != "env" || r.Role != store.RoleOwner || r.Outcome != store.AuditRefused ||
		r.Code != "unknown_profile" || r.Status != 404 {
		t.Fatalf("refusal: %+v", r)
	}
	// A write no route serves is recorded without a route; the URL is not kept.
	if status, _ := call(t, "POST", rig.url+"/api/v1/no/such/thing", "env-owner-secret", "", ""); status < 400 {
		t.Fatal(status)
	}
	if r = auditRows(t, rig)[0]; r.Route != "" || r.Target != "" || r.Outcome == store.AuditOK {
		t.Fatalf("unknown route: %+v", r)
	}

	// The client label is capped and cleaned.
	req, _ := http.NewRequest("POST", rig.url+"/api/v1/reports", strings.NewReader(`{"profile_id":"p"}`))
	req.Header.Set("Authorization", "Bearer "+rig.secrets["bot"])
	req.Header.Set("X-DPD-Client", "web\t"+strings.Repeat("x", 60))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if r = auditRows(t, rig)[0]; len(r.Client) != store.AuditClientMax || strings.Contains(r.Client, "\t") {
		t.Fatalf("client %q", r.Client)
	}

	// No secret and no query is in any row.
	b, _ := json.Marshal(auditRows(t, rig))
	for _, s := range []string{"env-owner-secret", rig.secrets["bot"], rig.secrets["viewer"], "dpd_not-a-token", "query-secret", "?"} {
		if strings.Contains(string(b), s) {
			t.Errorf("the audit holds %q", s)
		}
	}
}

// A settings change records which fields it named, never what they held.
func TestAuditSettingsRecordsFieldNamesOnly(t *testing.T) {
	rig := newAuditRig(t, "")
	const secret = "media-api-key-7f3a9c"
	if status, m := call(t, "PUT", rig.url+"/api/v1/settings/media-server", "", "web",
		`{"url":"http://media.example:8096","api_key":"`+secret+`","kind":"jellyfin"}`); status >= 500 {
		t.Fatalf("%d %v", status, m)
	}
	if status, m := call(t, "PUT", rig.url+"/api/v1/settings/work", "", "web",
		`{"window_start":"01:00","window_end":"05:00"}`); status != 200 {
		t.Fatalf("%d %v", status, m)
	}
	if status, m := call(t, "PUT", rig.url+"/api/v1/settings/placement/%2Flibrary", "", "web",
		`{"preset":"`+secret+`"}`); status == 0 {
		t.Fatalf("%d %v", status, m)
	}
	rows := auditRows(t, rig)
	if len(rows) != 3 {
		t.Fatalf("%+v", rows)
	}
	placement, work, media := rows[0], rows[1], rows[2]
	if media.Route != "PUT /api/v1/settings/media-server" || media.Fields != "api_key,kind,url" ||
		media.TokenName != "local" || media.Role != store.RoleOwner {
		t.Fatalf("media: %+v", media)
	}
	if work.Fields != "window_end,window_start" || work.Outcome != store.AuditOK {
		t.Fatalf("work: %+v", work)
	}
	if placement.Route != "PUT /api/v1/settings/placement/{root}" || placement.Target != "/library" || placement.Fields != "preset" {
		t.Fatalf("placement: %+v", placement)
	}
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), secret) || strings.Contains(string(b), "media.example") || strings.Contains(string(b), "01:00") {
		t.Fatalf("a value reached the audit: %s", b)
	}
	// A write that is not a settings change records no field names.
	if status, _ := call(t, "POST", rig.url+"/api/v1/reports", "", "", `{"profile_id":"p"}`); status != 201 {
		t.Fatal(status)
	}
	if r := auditRows(t, rig)[0]; r.Fields != "" {
		t.Fatalf("fields of a report: %q", r.Fields)
	}
}

// A body's plan_hash is recorded; the handler still reads the whole body.
func TestAuditRecordsPlanHash(t *testing.T) {
	rig := newAuditRig(t, "")
	if status, m := call(t, "POST", rig.url+"/api/v1/reports", "", "", `{"profile_id":"p","plan_hash":"sha256:abc"}`); status != 201 {
		t.Fatalf("%d %v", status, m)
	}
	if r := auditRows(t, rig)[0]; r.PlanHash != "sha256:abc" {
		t.Fatalf("%+v", r)
	}
}

// The no-token loopback mode's cross-site refusal is recorded too.
func TestAuditRecordsCrossSiteRefusal(t *testing.T) {
	rig := newAuditRig(t, "")
	req, _ := http.NewRequest("POST", rig.url+"/api/v1/reports", strings.NewReader(`{"profile_id":"p"}`))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal(resp.StatusCode)
	}
	if r := auditRows(t, rig)[0]; r.Code != "cross_site" || r.Outcome != store.AuditRefused || r.TokenName != "" ||
		r.Route != "POST /api/v1/reports" {
		t.Fatalf("%+v", r)
	}
}

// peekBody hands the handler the very bytes it would have read, also when
// the body is larger than what the audit looks at.
func TestPeekBodyPutsTheBodyBack(t *testing.T) {
	for _, body := range []string{`{"a":1,"plan_hash":"h"}`, `not json`,
		`{"big":"` + strings.Repeat("x", auditBodyPeek+10) + `","plan_hash":"h"}`} {
		r := localRequest("PUT", "/api/v1/settings/work", strings.NewReader(body))
		note := peekBody(r, true)
		got, err := io.ReadAll(r.Body)
		if err != nil || string(got) != body {
			t.Fatalf("body changed (%d → %d bytes, %v)", len(body), len(got), err)
		}
		if len(body) > auditBodyPeek && (note.fields != "" || note.planHash != "") {
			t.Fatalf("a body larger than the peek was read: %+v", note)
		}
		if body[0] == '{' && len(body) < auditBodyPeek && (note.fields != "a,plan_hash" || note.planHash != "h") {
			t.Fatalf("%+v", note)
		}
	}
}

func TestAuditTarget(t *testing.T) {
	for _, c := range []struct{ pattern, path, want string }{
		{"POST /api/v1/fixes/{id}/undo", "/api/v1/fixes/f1/undo", "f1"},
		{"PUT /api/v1/settings/placement/{root}", "/api/v1/settings/placement/%2Fmedia%2Fmovies", "/media/movies"},
		{"POST /api/v1/reports", "/api/v1/reports", ""},
		{"", "/api/v1/x", ""},
		{"POST /api/v1/fixes/{id}/undo", "/api/v1/fixes/f1/undo/extra", ""},
	} {
		if got := auditTarget(c.pattern, c.path); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.pattern, c.path, got, c.want)
		}
	}
}

func TestAuditListPages(t *testing.T) {
	rig := newAuditRig(t, "")
	for i := 0; i < 5; i++ {
		if status, _ := call(t, "POST", rig.url+"/api/v1/reports", "", "", fmt.Sprintf(`{"profile_id":"x%d"}`, i)); status != 404 {
			t.Fatal(status)
		}
	}
	status, m := call(t, "GET", rig.url+"/api/v1/audit?limit=2", "", "", "")
	entries, _ := m["entries"].([]any)
	if status != 200 || len(entries) != 2 || m["next_before"] == nil {
		t.Fatalf("%d %v", status, m)
	}
	next := int64(m["next_before"].(float64))
	status, m = call(t, "GET", rig.url+fmt.Sprintf("/api/v1/audit?limit=200&before=%d", next), "", "", "")
	entries, _ = m["entries"].([]any)
	if status != 200 || len(entries) != 3 || m["next_before"] != nil {
		t.Fatalf("%d %v", status, m)
	}
	if first := entries[0].(map[string]any); int64(first["id"].(float64)) >= next || first["route"] != "POST /api/v1/reports" {
		t.Fatalf("%v", first)
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "before=0", "before=x"} {
		if status, _ := call(t, "GET", rig.url+"/api/v1/audit?"+q, "", "", ""); status != 400 {
			t.Errorf("%s: %d", q, status)
		}
	}
	// Owner only.
	rig2 := newAuditRig(t, "env")
	if status, _ := call(t, "GET", rig2.url+"/api/v1/audit", rig2.secrets["viewer"], "", ""); status != 403 {
		t.Fatal(status)
	}
	if status, _ := call(t, "GET", rig2.url+"/api/v1/audit", rig2.secrets["admin"], "", ""); status != 200 {
		t.Fatal(status)
	}
	// Without a journal the route answers 503.
	plain := newAccessRig(t, "")
	if status, m := call(t, "GET", plain.url+"/api/v1/audit", "", "", ""); status != 503 || m["error"] != "audit_unavailable" {
		t.Fatalf("%d %v", status, m)
	}
}

type failingAudit struct{}

func (failingAudit) AppendAudit(store.AuditRow) (store.AuditRow, error) {
	return store.AuditRow{}, errors.New("disk full")
}
func (failingAudit) AuditRows(int, int64) ([]store.AuditRow, error) { return nil, nil }

// A row that cannot be written is logged; the answer is the handler's.
func TestAuditFailureDoesNotChangeTheAnswer(t *testing.T) {
	var mu sync.Mutex
	var logged []string
	rig := newAccessRig(t, "", func(c *Config) {
		c.Audit = failingAudit{}
		c.Logf = func(f string, a ...any) {
			mu.Lock()
			defer mu.Unlock()
			logged = append(logged, fmt.Sprintf(f, a...))
		}
	})
	if status, m := call(t, "POST", rig.url+"/api/v1/reports", "", "", `{"profile_id":"p"}`); status != 201 || m["id"] == nil {
		t.Fatalf("%d %v", status, m)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logged) != 1 || !strings.Contains(logged[0], "POST /api/v1/reports") || !strings.Contains(logged[0], "disk full") {
		t.Fatalf("%q", logged)
	}
}

// A refusal inside a 2xx answer (an agent's lossy approval with the owner's
// switch off) is recorded as refused with its code; a long error answer keeps
// its code; a token secret used as a path id is never kept.
func TestAuditInAnswerRefusalLongErrorsAndSecretTargets(t *testing.T) {
	rig := newAuditRig(t, "")
	s := New(Config{Audit: rig.tokens})
	serve := func(pattern string, h http.HandlerFunc, method, path string) store.AuditRow {
		t.Helper()
		rec := httptest.NewRecorder()
		s.guard(h, func(*http.Request) string { return pattern }).ServeHTTP(rec, localRequest(method, path, nil))
		return auditRows(t, rig)[0]
	}
	r := serve("POST /api/v1/fixes", func(w http.ResponseWriter, r *http.Request) {
		auditRefusal(w, RefuseLossyNeedsApproval, true)
		writeJSON(w, 200, map[string]any{"queued": 0})
	}, "POST", "/api/v1/fixes")
	if r.Outcome != store.AuditRefused || r.Code != RefuseLossyNeedsApproval || r.Status != 200 {
		t.Fatalf("in-answer refusal: %+v", r)
	}
	// Part refused, part queued: the row says the request did something, and
	// still names the refusal.
	r = serve("POST /api/v1/fixes", func(w http.ResponseWriter, r *http.Request) {
		auditRefusal(w, RefuseLossyNeedsApproval, false)
		writeJSON(w, 200, map[string]any{"queued": 1})
	}, "POST", "/api/v1/fixes")
	if r.Outcome != store.AuditOK || r.Code != RefuseLossyNeedsApproval {
		t.Fatalf("partly refused: %+v", r)
	}
	// A redirect is not a write that happened.
	r = serve("POST /api/v1/fixes", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/v1/fixes/", http.StatusTemporaryRedirect)
	}, "POST", "/api/v1/fixes")
	if r.Outcome != store.AuditError {
		t.Fatalf("redirect: %+v", r)
	}
	items := make([]string, 400)
	for i := range items {
		items[i] = "an item name long enough to push the code past the kept head"
	}
	r = serve("POST /api/v1/purge/runs", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 409, map[string]any{"items": items, "error": "plan_changed", "message": "m"})
	}, "POST", "/api/v1/purge/runs")
	if r.Code != "plan_changed" || r.Outcome != store.AuditRefused {
		t.Fatalf("long error answer: %+v", r)
	}
	// Each named refusal of the settings, the replace gate and the tokens is
	// "refused"; only a server-side failure (5xx) is "error".
	for _, c := range []struct {
		status int
		code   string
		want   string
	}{
		{400, "invalid_settings", store.AuditRefused},
		{403, "replace_gate_closed", store.AuditRefused},
		{400, "bad_token_name", store.AuditRefused},
		{409, "busy", store.AuditRefused},
		{500, "store_error", store.AuditError},
	} {
		r = serve("PUT /api/v1/settings/work", func(w http.ResponseWriter, r *http.Request) {
			writeErr(w, c.status, c.code, "m")
		}, "PUT", "/api/v1/settings/work")
		if r.Outcome != c.want || r.Code != c.code || r.Status != c.status {
			t.Errorf("%d %s: %+v", c.status, c.code, r)
		}
	}
	r = serve("DELETE /api/v1/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, 404, "not_found", "no token with this id")
	}, "DELETE", "/api/v1/tokens/"+rig.secrets["bot"])
	if strings.Contains(r.Target, rig.secrets["bot"]) || strings.HasPrefix(r.Target, store.TokenSecretPrefix) {
		t.Fatalf("secret kept as target: %+v", r)
	}
	// Pasted with a newline in front, or as a whole header value: still not kept.
	for _, raw := range []string{"%0A" + rig.secrets["bot"], "Bearer%20" + rig.secrets["bot"]} {
		r = serve("DELETE /api/v1/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
			writeErr(w, 404, "not_found", "no token with this id")
		}, "DELETE", "/api/v1/tokens/"+raw)
		if strings.Contains(r.Target, rig.secrets["bot"]) {
			t.Fatalf("secret kept as target: %+v", r)
		}
	}
	// A real id is kept.
	r = serve("DELETE /api/v1/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{})
	}, "DELETE", "/api/v1/tokens/"+rig.ids["bot"])
	if r.Target != rig.ids["bot"] {
		t.Fatalf("token id not kept: %+v", r)
	}
}
