package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/store"
)

// A lock-out by the sign-in limit is audited on any route and any method, but
// once per address per limiter window: a locked address hammering reads,
// sign-ins and /mcp leaves one row, not one per request. A new lock-out after
// an owner sign-in cleared the address is audited again.
func TestLimiterRefusalsAuditedOncePerWindow(t *testing.T) {
	rig := newSessionRig(t, "env-secret", true, nil)
	lockOut := func() {
		t.Helper()
		for i := 0; i < signInMaxFails; i++ {
			if resp, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("guess")); resp.StatusCode != 401 {
				t.Fatalf("guess %d: %d", i, resp.StatusCode)
			}
		}
	}
	limited := func() []store.AuditRow {
		t.Helper()
		rows, err := rig.db.AuditRows(500, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []store.AuditRow
		for _, row := range rows {
			if row.Status == http.StatusTooManyRequests {
				out = append(out, row)
			}
		}
		return out
	}
	lockOut()
	// Before this change a GET refused 429 left no row at all.
	for i := 0; i < 5; i++ {
		if resp, _ := sreq(t, "GET", rig.url+"/api/v1/whoami", "", "", "", "Authorization", "Bearer env-secret"); resp.StatusCode != 429 {
			t.Fatalf("read %d: %d", i, resp.StatusCode)
		}
		rig.clock.add(time.Minute)
	}
	rows := limited()
	if len(rows) != 1 || rows[0].Method != "GET" || rows[0].Route != "GET /api/v1/whoami" ||
		rows[0].Outcome != store.AuditRefused || rows[0].Code != "too_many_attempts" {
		t.Fatalf("after five locked reads: %+v", rows)
	}
	// Sign-ins and /mcp from the same address in the same window add nothing.
	for i := 0; i < 3; i++ {
		if resp, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("env-secret")); resp.StatusCode != 429 {
			t.Fatalf("sign-in %d: %d", i, resp.StatusCode)
		}
		if st, _, _, raw := mcpPost(t, rig.url, "env-secret", nil, rpc(1, "tools/list", nil)); st != 429 {
			t.Fatalf("/mcp %d: %d %s", i, st, raw)
		}
	}
	if rows := limited(); len(rows) != 1 {
		t.Fatalf("after sign-ins and /mcp: %d rows %+v", len(rows), rows)
	}
	// The lock ages out; the owner signs in, which clears the address; a new
	// lock-out is a new trace, here on /mcp.
	rig.clock.add(signInWindow)
	signIn(t, rig.url, "env-secret")
	lockOut()
	for i := 0; i < 3; i++ {
		if st, _, _, raw := mcpPost(t, rig.url, "env-secret", nil, rpc(1, "tools/list", nil)); st != 429 {
			t.Fatalf("/mcp after the second lock-out: %d %s", st, raw)
		}
	}
	rows = limited()
	if len(rows) != 2 || rows[0].Route != "POST /mcp" || rows[0].Outcome != store.AuditRefused || rows[0].Code != "too_many_attempts" {
		t.Fatalf("after the second lock-out: %+v", rows)
	}
}

// auditDue is true once per address per window, per address, and an owner's
// success resets it; its memory stays bounded.
func TestLimiterAuditDue(t *testing.T) {
	var l signInLimit
	now := time.Now()
	if !l.auditDue("192.0.2.1", now) {
		t.Fatal("the first lock-out is not audited")
	}
	if l.auditDue("192.0.2.1", now.Add(signInWindow-time.Second)) {
		t.Fatal("audited twice inside the window")
	}
	if !l.auditDue("192.0.2.2", now) {
		t.Fatal("another address shares the window")
	}
	if !l.auditDue("192.0.2.1", now.Add(signInWindow)) {
		t.Fatal("not audited again once the window passed")
	}
	l.succeeded("192.0.2.2")
	if !l.auditDue("192.0.2.2", now.Add(time.Second)) {
		t.Fatal("a success did not reset the address")
	}
	for i := 0; i < signInAddrCap+10; i++ {
		l.auditDue("198.51.100."+strconv.Itoa(i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(l.audited) > signInAddrCap {
		t.Fatalf("%d addresses kept, cap %d", len(l.audited), signInAddrCap)
	}
}

// A tool call whose inner API call is refused 429 (the address got locked out
// between /mcp's own check and the call) is not a tool result with HTTP 200:
// it is the rpcRefused error a locked-out POST /mcp gets, HTTP 429 with
// Retry-After, in every protocol revision, and data carries the code and the
// seconds to wait. Any other inner refusal stays a tool result.
func TestMCPToolCallPassesAnInner429On(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, bot, err := db.CreateToken("bot", store.RoleAgent, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{Tokens: db, Version: "test"})
	call := func(h http.HandlerFunc, hdr map[string]string) (*httptest.ResponseRecorder, map[string]any) {
		r := localRequest("POST", "/mcp", strings.NewReader(rpc(7, "tools/call", map[string]any{"name": "status", "arguments": map[string]any{}})))
		r.Header.Set("Authorization", "Bearer "+bot)
		r.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h(w, r)
		m := map[string]any{}
		json.Unmarshal(w.Body.Bytes(), &m)
		return w, m
	}
	locked := s.mcpHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		writeErr(w, http.StatusTooManyRequests, "too_many_attempts", "too many failed sign-ins from this address; try again in 2 minutes")
	}))
	for _, hdr := range []map[string]string{modernHeaders("tools/call", "status"), {"MCP-Protocol-Version": "2025-06-18"}, nil} {
		w, m := call(locked, hdr)
		code, dc := rpcErr(m)
		e, _ := m["error"].(map[string]any)
		data, _ := e["data"].(map[string]any)
		if w.Code != 429 || w.Header().Get("Retry-After") != "120" || code != rpcRefused || dc != "too_many_attempts" ||
			data["retry_after"] != float64(120) || m["result"] != nil || m["id"] != float64(7) {
			t.Fatalf("revision %v: %d Retry-After %q %s", hdr, w.Code, w.Header().Get("Retry-After"), w.Body.String())
		}
		if msg, _ := e["message"].(string); !strings.Contains(msg, "try again in 2 minutes") {
			t.Fatalf("message %q", msg)
		}
	}
	forbidden := s.mcpHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusForbidden, "role_forbidden", "no")
	}))
	if w, _ := call(forbidden, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"isError":true`) || w.Header().Get("Retry-After") != "" {
		t.Fatalf("a 403 inside: %d %s", w.Code, w.Body.String())
	}
}
