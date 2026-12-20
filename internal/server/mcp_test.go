package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/store"
)

// mcpPost sends one body to POST /mcp with an optional bearer and headers
// ("Host" sets the request's Host) and returns the status, the headers, the
// decoded answer and the raw body.
func mcpPost(t *testing.T, base, bearer string, hdr map[string]string, body string) (int, http.Header, map[string]any, string) {
	t.Helper()
	return mcpDo(t, "POST", base, bearer, hdr, body)
}

func mcpDo(t *testing.T, method, base, bearer string, hdr map[string]string, body string) (int, http.Header, map[string]any, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	m := map[string]any{}
	json.Unmarshal(raw, &m)
	return resp.StatusCode, resp.Header, m, string(raw)
}

// rpc is one JSON-RPC request body.
func rpc(id int, method string, params any) string {
	m := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// modernHeaders are the headers of a stateless-revision request.
func modernHeaders(method, name string) map[string]string {
	h := map[string]string{"MCP-Protocol-Version": mcpModern, "Mcp-Method": method}
	if name != "" {
		h["Mcp-Name"] = name
	}
	return h
}

// rpcErr is the code and data.code of an answer's error (0, "" for none).
func rpcErr(m map[string]any) (float64, string) {
	e, _ := m["error"].(map[string]any)
	if e == nil {
		return 0, ""
	}
	code, _ := e["code"].(float64)
	data, _ := e["data"].(map[string]any)
	dc, _ := data["code"].(string)
	return code, dc
}

func storeAudit(t *testing.T, db *store.Store) []store.AuditRow {
	t.Helper()
	rows, err := db.AuditRows(100, 0)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// Only a bearer agent token reaches /mcp: none or a bad one is 401 with
// WWW-Authenticate, an owner token is refused with a hint, a read token too,
// and a session cookie counts for nothing. Each refusal is audited.
func TestMCPAuthentication(t *testing.T) {
	const env = "env-owner-secret"
	rig := newAccessRig(t, env, func(c *Config) { c.Audit = c.Tokens.(*store.Store) })
	list := rpc(1, "tools/list", nil)
	for _, c := range []struct {
		bearer string
		status int
		code   string
	}{
		{"", 401, "unauthorized"},
		{"dpd_not-a-token", 401, "unauthorized"},
		{rig.secrets["gone"], 401, "token_revoked"},
		{rig.secrets["old"], 401, "token_expired"},
		{env, 403, mcpOwnerTokenRefused},
		{rig.secrets["admin"], 403, mcpOwnerTokenRefused},
		{rig.secrets["viewer"], 403, mcpAgentTokenNeeded},
	} {
		st, h, m, raw := mcpPost(t, rig.url, c.bearer, nil, list)
		if _, dc := rpcErr(m); st != c.status || dc != c.code {
			t.Errorf("bearer %q: %d %s", c.bearer, st, raw)
		}
		if st == 401 && !strings.HasPrefix(h.Get("WWW-Authenticate"), "Bearer") {
			t.Errorf("bearer %q: no WWW-Authenticate: %v", c.bearer, h)
		}
		if strings.Contains(raw, "result") || (c.code == mcpOwnerTokenRefused && !strings.Contains(raw, "create an agent token in Settings")) {
			t.Errorf("bearer %q: %s", c.bearer, raw)
		}
	}
	// A signed-in page's cookie is not a credential here.
	req, _ := http.NewRequest("POST", rig.url+"/mcp", strings.NewReader(list))
	req.AddCookie(&http.Cookie{Name: "dpd_session", Value: "x"})
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 401 {
		t.Fatalf("a cookie: %v %v", resp, err)
	}
	st, _, m, raw := mcpPost(t, rig.url, rig.secrets["bot"], nil, list)
	if tools, _ := m["result"].(map[string]any)["tools"].([]any); st != 200 || len(tools) != 11 {
		t.Fatalf("an agent token: %d %s", st, raw)
	}
	refused := map[string]int{}
	for _, row := range storeAudit(t, rig.tokens) {
		if row.Route == "POST /mcp" && row.Outcome == store.AuditRefused {
			refused[row.Code]++
		}
		if row.Code == mcpOwnerTokenRefused && row.TokenName != "env" && row.TokenName != "admin" {
			t.Errorf("an owner refusal names %q", row.TokenName)
		}
	}
	if refused["unauthorized"] != 3 || refused[mcpOwnerTokenRefused] != 2 || refused[mcpAgentTokenNeeded] != 1 ||
		refused["token_revoked"] != 1 || refused["token_expired"] != 1 {
		t.Fatalf("audited refusals: %v", refused)
	}
}

// A browser Origin passes only when the owner listed it; on loopback a Host
// that is not a loopback name is refused (DNS rebinding); beyond loopback the
// Host is not judged.
func TestMCPOriginAndHost(t *testing.T) {
	rig := newAccessRig(t, "", func(c *Config) { c.Audit = c.Tokens.(*store.Store) })
	bot, list := rig.secrets["bot"], rpc(1, "ping", nil)
	for _, c := range []struct {
		hdr    map[string]string
		status int
		code   string
	}{
		{map[string]string{"Origin": "https://evil.example"}, 403, mcpOriginNotAllowed},
		{map[string]string{"Origin": "null"}, 403, mcpOriginNotAllowed},
		{map[string]string{"Host": "evil.example"}, 403, mcpHostNotLoopback},
		{map[string]string{"Host": "rebind.example:8787"}, 403, mcpHostNotLoopback},
		{map[string]string{"Host": "localhost:8787"}, 200, ""},
		{map[string]string{"Host": "[::1]:8787"}, 200, ""},
		{map[string]string{"Host": "127.0.0.2"}, 200, ""},
		{nil, 200, ""},
	} {
		st, _, m, raw := mcpPost(t, rig.url, bot, c.hdr, list)
		if _, dc := rpcErr(m); st != c.status || dc != c.code {
			t.Errorf("%v: %d %s", c.hdr, st, raw)
		}
	}
	// The refusal comes before the token is read.
	if st, _, m, _ := mcpPost(t, rig.url, "", map[string]string{"Origin": "https://evil.example"}, list); st != 403 {
		t.Fatalf("an unlisted Origin without a token: %d %v", st, m)
	}

	// The owner lists an Origin; an agent cannot.
	if st, m := call(t, "PUT", rig.url+"/api/v1/settings/agents", bot, "", `{"mcp_allowed_origins":["https://evil.example"]}`); st != 403 ||
		m["error"] != "agent_namespace_only" {
		t.Fatalf("an agent lists an Origin: %d %v", st, m)
	}
	if st, m := call(t, "GET", rig.url+"/api/v1/settings/agents", rig.secrets["viewer"], "", ""); st != 403 {
		t.Fatalf("a read token reads the agents settings: %d %v", st, m)
	}
	st, m := call(t, "GET", rig.url+"/api/v1/settings/agents", "", "", "")
	if st != 200 || m["saved"] != false || fmt.Sprint(m["settings"].(map[string]any)["mcp_allowed_origins"]) != "[]" {
		t.Fatalf("the defaults: %d %v", st, m)
	}
	for _, bad := range []string{`{"mcp_allowed_origins":["chat.example.org"]}`, `{"mcp_allowed_origins":["https://chat.example.org/path"]}`,
		`{"mcp_allowed_origins":["ftp://chat.example.org"]}`, `{"mcp_allowed_origins":["https://u:p@chat.example.org"]}`,
		`{"mcp_allowed_origins":["null"]}`, `{"other":1}`} {
		if st, m := call(t, "PUT", rig.url+"/api/v1/settings/agents", "", "", bad); st != 400 {
			t.Errorf("%s: %d %v", bad, st, m)
		}
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("https://h%d.example", i)
	}
	b, _ := json.Marshal(map[string]any{"mcp_allowed_origins": many})
	if st, m := call(t, "PUT", rig.url+"/api/v1/settings/agents", "", "", string(b)); st != 400 {
		t.Fatalf("21 Origins: %d %v", st, m)
	}
	st, m = call(t, "PUT", rig.url+"/api/v1/settings/agents", "", "",
		`{"mcp_allowed_origins":[" HTTPS://Chat.Example.org:443/ ","https://chat.example.org","http://127.0.0.1:3000"]}`)
	if got := fmt.Sprint(m["settings"].(map[string]any)["mcp_allowed_origins"]); st != 200 || got != "[https://chat.example.org http://127.0.0.1:3000]" {
		t.Fatalf("saved: %d %v", st, m)
	}
	for _, o := range []string{"https://chat.example.org", "https://CHAT.example.org", "http://127.0.0.1:3000"} {
		if st, _, _, raw := mcpPost(t, rig.url, bot, map[string]string{"Origin": o}, list); st != 200 {
			t.Errorf("listed Origin %s: %d %s", o, st, raw)
		}
	}
	for _, o := range []string{"http://chat.example.org", "https://chat.example.org:8443", "http://127.0.0.1:3001"} {
		if st, _, _, _ := mcpPost(t, rig.url, bot, map[string]string{"Origin": o}, list); st != 403 {
			t.Errorf("unlisted Origin %s: %d", o, st)
		}
	}
	// A listed Origin's page may read the answer, and its preflight is let
	// through; an unlisted one's is not.
	if _, h, _, _ := mcpPost(t, rig.url, bot, map[string]string{"Origin": "https://chat.example.org"}, list); h.Get("Access-Control-Allow-Origin") != "https://chat.example.org" ||
		!strings.Contains(h.Get("Vary"), "Origin") {
		t.Errorf("CORS headers on a listed Origin's POST: %v", h)
	}
	pre := map[string]string{"Origin": "https://chat.example.org", "Access-Control-Request-Method": "POST",
		"Access-Control-Request-Headers": "authorization, content-type, mcp-protocol-version"}
	if st, h, _, _ := mcpDo(t, "OPTIONS", rig.url, "", pre, ""); st != 204 || h.Get("Access-Control-Allow-Origin") != "https://chat.example.org" ||
		h.Get("Access-Control-Allow-Methods") != "POST" || !strings.Contains(h.Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Errorf("a listed Origin's preflight: %d %v", st, h)
	}
	pre["Origin"] = "https://evil.example"
	if st, h, _, _ := mcpDo(t, "OPTIONS", rig.url, "", pre, ""); st != 403 || h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("an unlisted Origin's preflight: %d %v", st, h)
	}
	if _, h, _, _ := mcpPost(t, rig.url, bot, map[string]string{"Origin": "https://evil.example"}, list); h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("CORS headers on an unlisted Origin's POST: %v", h)
	}

	// The audit keeps the field's name, not the list.
	var saved bool
	for _, row := range storeAudit(t, rig.tokens) {
		if row.Route == "PUT /api/v1/settings/agents" && row.Outcome == store.AuditOK {
			saved = true
			if row.Fields != "mcp_allowed_origins" || strings.Contains(fmt.Sprint(row), "chat.example") {
				t.Errorf("the audit row: %+v", row)
			}
		}
	}
	if !saved {
		t.Fatal("the change is not audited")
	}

	// Beyond loopback the service is reached by its own name.
	wide := newAccessRig(t, "", func(c *Config) { c.LoginRequired = true })
	if st, _, _, raw := mcpPost(t, wide.url, wide.secrets["bot"], map[string]string{"Host": "nas.example:8787"}, list); st != 200 {
		t.Fatalf("beyond loopback: %d %s", st, raw)
	}
}

// The transport: POST only, one message per request, notifications and
// client answers 202 with nothing, a body over the cap refused.
func TestMCPTransport(t *testing.T) {
	rig := newAccessRig(t, "")
	bot := rig.secrets["bot"]
	for _, method := range []string{"GET", "DELETE", "PUT"} {
		st, h, _, _ := mcpDo(t, method, rig.url, bot, map[string]string{"Mcp-Session-Id": "abc"}, "")
		if st != 405 || h.Get("Allow") != "POST" {
			t.Errorf("%s: %d %v", method, st, h)
		}
	}
	if st, _, m, _ := mcpPost(t, rig.url, bot, nil, `[`+rpc(1, "ping", nil)+`]`); st != 400 {
		t.Fatalf("a batch: %d %v", st, m)
	} else if code, _ := rpcErr(m); code != rpcInvalidRequest {
		t.Fatalf("a batch: %v", m)
	}
	for _, c := range []struct {
		body string
		code float64
	}{{`{`, rpcParseError}, {`{"jsonrpc":"1.0","id":1,"method":"ping"}`, rpcInvalidRequest}, {`{"jsonrpc":"2.0","id":null,"method":"ping"}`, rpcInvalidRequest}} {
		if st, _, m, _ := mcpPost(t, rig.url, bot, nil, c.body); st != 400 {
			t.Errorf("%s: %d %v", c.body, st, m)
		} else if code, _ := rpcErr(m); code != c.code {
			t.Errorf("%s: %v", c.body, m)
		}
	}
	for _, body := range []string{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`,
		`{"jsonrpc":"2.0","id":7,"result":{}}`} {
		st, h, _, raw := mcpPost(t, rig.url, bot, map[string]string{"Mcp-Session-Id": "abc", "Last-Event-ID": "9"}, body)
		if st != 202 || raw != "" || h.Get("Mcp-Session-Id") != "" {
			t.Errorf("%s: %d %q %v", body, st, raw, h)
		}
	}
	// A notification of the stateless revision still repeats its method.
	n := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	if st, _, _, raw := mcpPost(t, rig.url, bot, modernHeaders("notifications/initialized", ""), n); st != 202 || raw != "" {
		t.Fatalf("a modern notification: %d %q", st, raw)
	}
	if st, _, _, _ := mcpPost(t, rig.url, bot, map[string]string{"MCP-Protocol-Version": mcpModern}, n); st != 400 {
		t.Fatalf("a modern notification without Mcp-Method: %d", st)
	}
	big := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("x", mcpBodyMax) + `"}}`
	if st, _, _, _ := mcpPost(t, rig.url, bot, nil, big); st != 413 {
		t.Fatalf("a large body: %d", st)
	}
	// Answers are JSON, never a stream, and no session is minted.
	st, h, m, _ := mcpPost(t, rig.url, bot, nil, rpc(3, "ping", nil))
	if st != 200 || !strings.HasPrefix(h.Get("Content-Type"), "application/json") || h.Get("Mcp-Session-Id") != "" || m["id"] != float64(3) {
		t.Fatalf("ping: %d %v %v", st, h, m)
	}
}

// The stateless revision: Mcp-Method always and Mcp-Name for tools/call
// repeat the body (the name may be base64 in the =?base64?…?= form), a
// revision in params._meta must match the header, an unsupported revision
// names the supported ones, an unknown method is 404; server/discover
// describes the server.
func TestMCPModernHeaders(t *testing.T) {
	rig := newAccessRig(t, "")
	bot := rig.secrets["bot"]
	call := rpc(1, "tools/call", map[string]any{"name": "status", "arguments": map[string]any{}})
	b64 := func(s string) string { return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?=" }
	for _, c := range []struct {
		what   string
		hdr    map[string]string
		body   string
		status int
		code   float64
	}{
		{"no Mcp-Method", map[string]string{"MCP-Protocol-Version": mcpModern}, rpc(1, "tools/list", nil), 400, rpcHeaderMismatch},
		{"Mcp-Method differs", modernHeaders("ping", ""), rpc(1, "tools/list", nil), 400, rpcHeaderMismatch},
		{"no Mcp-Name", modernHeaders("tools/call", ""), call, 400, rpcHeaderMismatch},
		{"Mcp-Name differs", modernHeaders("tools/call", "diagnose"), call, 400, rpcHeaderMismatch},
		{"Mcp-Name not base64", modernHeaders("tools/call", "=?base64?***?="), call, 400, rpcHeaderMismatch},
		{"base64 Mcp-Name", modernHeaders("tools/call", b64("status")), call, 200, 0},
		{"base64 Mcp-Method", modernHeaders(b64("tools/call"), "status"), call, 200, 0},
		{"_meta revision differs", modernHeaders("ping", ""),
			rpc(1, "ping", map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "2025-06-18"}}), 400, rpcHeaderMismatch},
		{"_meta revision matches", modernHeaders("ping", ""),
			rpc(1, "ping", map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": mcpModern}}), 200, 0},
		{"unknown method", modernHeaders("resources/list", ""), rpc(1, "resources/list", nil), 404, rpcMethodNotFound},
		{"initialize is the older handshake", modernHeaders("initialize", ""), rpc(1, "initialize", nil), 404, rpcMethodNotFound},
		{"unknown tool", modernHeaders("tools/call", "get_settings"), rpc(1, "tools/call", map[string]any{"name": "get_settings"}), 400, rpcInvalidParams},
	} {
		st, _, m, raw := mcpPost(t, rig.url, bot, c.hdr, c.body)
		if code, _ := rpcErr(m); st != c.status || code != c.code {
			t.Errorf("%s: %d %s", c.what, st, raw)
		}
	}
	st, _, m, raw := mcpPost(t, rig.url, bot, map[string]string{"MCP-Protocol-Version": "2099-01-01", "Mcp-Method": "ping"}, rpc(1, "ping", nil))
	e, _ := m["error"].(map[string]any)
	if data, _ := e["data"].(map[string]any); st != 400 || e["code"] != float64(rpcUnsupportedVersion) || data["requested"] != "2099-01-01" ||
		fmt.Sprint(data["supported"]) != fmt.Sprint(mcpVersions) {
		t.Fatalf("an unsupported revision: %d %s", st, raw)
	}

	st, _, m, raw = mcpPost(t, rig.url, bot, modernHeaders("server/discover", ""), rpc(2, "server/discover", nil))
	res, _ := m["result"].(map[string]any)
	info, _ := res["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"].(map[string]any)
	if st != 200 || res["resultType"] != "complete" || fmt.Sprint(res["supportedVersions"]) != fmt.Sprint(mcpVersions) ||
		res["cacheScope"] != "private" || res["ttlMs"] == nil || res["instructions"] == "" || info["name"] != "playdocarr" ||
		res["capabilities"].(map[string]any)["tools"] == nil {
		t.Fatalf("server/discover: %d %s", st, raw)
	}
	st, _, m, raw = mcpPost(t, rig.url, bot, modernHeaders("tools/list", ""), rpc(3, "tools/list", nil))
	res, _ = m["result"].(map[string]any)
	if st != 200 || res["resultType"] != "complete" || res["cacheScope"] != "private" || res["ttlMs"] == nil {
		t.Fatalf("tools/list: %d %s", st, raw)
	}
	st, _, m, raw = mcpPost(t, rig.url, bot, modernHeaders("tools/call", "status"), call)
	res, _ = m["result"].(map[string]any)
	if st != 200 || res["resultType"] != "complete" || res["isError"] != false || res["structuredContent"].(map[string]any)["token"].(map[string]any)["name"] != "bot" {
		t.Fatalf("tools/call: %d %s", st, raw)
	}
}

// The older revisions: initialize echoes a revision it speaks, or offers the
// newest older one; then ping, tools/list and tools/call without a session.
func TestMCPLegacyClients(t *testing.T) {
	rig := newAccessRig(t, "")
	bot := rig.secrets["bot"]
	for _, c := range []struct{ asked, want string }{
		{"2025-03-26", "2025-03-26"}, {"2025-06-18", "2025-06-18"}, {"2025-11-25", "2025-11-25"},
		{"2024-11-05", "2025-11-25"}, {mcpModern, "2025-11-25"},
	} {
		st, _, m, raw := mcpPost(t, rig.url, bot, nil, rpc(1, "initialize", map[string]any{"protocolVersion": c.asked,
			"capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}}))
		res, _ := m["result"].(map[string]any)
		if st != 200 || res["protocolVersion"] != c.want || res["serverInfo"].(map[string]any)["name"] != "playdocarr" ||
			res["capabilities"].(map[string]any)["tools"] == nil || res["resultType"] != nil {
			t.Errorf("initialize %s: %d %s", c.asked, st, raw)
		}
	}
	hdr := map[string]string{"MCP-Protocol-Version": "2025-06-18"}
	if st, _, _, raw := mcpPost(t, rig.url, bot, hdr, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); st != 202 || raw != "" {
		t.Fatalf("initialized: %d %q", st, raw)
	}
	if st, _, m, _ := mcpPost(t, rig.url, bot, hdr, rpc(2, "ping", nil)); st != 200 || m["result"] == nil {
		t.Fatalf("ping: %d %v", st, m)
	}
	st, _, m, _ := mcpPost(t, rig.url, bot, hdr, rpc(3, "tools/list", nil))
	tools, _ := m["result"].(map[string]any)["tools"].([]any)
	if st != 200 || len(tools) != len(AgentOperations()) {
		t.Fatalf("tools/list: %d %v", st, m)
	}
	for i, op := range AgentOperations() {
		def := tools[i].(map[string]any)
		schema, _ := def["inputSchema"].(map[string]any)
		if def["name"] != op.Tool || def["description"] == "" || schema["type"] != "object" {
			t.Errorf("tool %d: %v, want %s", i, def, op.Tool)
		}
	}
	st, _, m, raw := mcpPost(t, rig.url, bot, hdr, rpc(4, "tools/call", map[string]any{"name": "list_devices"}))
	res, _ := m["result"].(map[string]any)
	if st != 200 || res["isError"] != false || res["resultType"] != nil || res["content"].([]any)[0].(map[string]any)["type"] != "text" {
		t.Fatalf("tools/call: %d %s", st, raw)
	}
	// No header at all is the oldest revision.
	if st, _, m, _ := mcpPost(t, rig.url, bot, nil, rpc(5, "tools/list", nil)); st != 200 || m["result"] == nil {
		t.Fatalf("no header: %d %v", st, m)
	}
	// An error of the older revisions is a JSON-RPC answer with status 200.
	if st, _, m, _ := mcpPost(t, rig.url, bot, nil, rpc(6, "server/discover", nil)); st != 200 {
		t.Fatalf("server/discover on an older revision: %d %v", st, m)
	} else if code, _ := rpcErr(m); code != rpcMethodNotFound {
		t.Fatalf("server/discover on an older revision: %v", m)
	}
	for _, args := range []map[string]any{{"name": "get_file"}, {"name": "get_file", "arguments": map[string]any{"file_id": 7}},
		{"name": "status", "arguments": map[string]any{"path": "/etc"}}, {"name": "get_plan", "arguments": "x"}} {
		if st, _, m, raw := mcpPost(t, rig.url, bot, nil, rpc(7, "tools/call", args)); st != 200 {
			t.Errorf("%v: %d %s", args, st, raw)
		} else if code, _ := rpcErr(m); code != rpcInvalidParams {
			t.Errorf("%v: %s", args, raw)
		}
	}
}

// mcpTool calls one tool through /mcp as the rig's agent with the stateless
// revision; it returns the tool's result and the raw answer.
func mcpToolCall(t *testing.T, pr *planRig, tool string, args map[string]any) (map[string]any, string) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	st, _, m, raw := mcpPost(t, pr.url, pr.bot, modernHeaders("tools/call", tool), rpc(1, "tools/call", map[string]any{"name": tool, "arguments": args}))
	res, _ := m["result"].(map[string]any)
	if st != 200 || res == nil {
		t.Fatalf("%s: %d %s", tool, st, raw)
	}
	return res, raw
}

// Every tool reaches its agent operation through the API itself: the same
// answers, the agent's own token in the audit with the client label mcp, the
// service's refusals as tool errors — and no answer carries a path, a raw
// title, a raw player name or a person's note.
func TestMCPToolsReachTheirRoutes(t *testing.T) {
	pr := newSentinelRig(t)
	do(t, "PUT", pr.url+"/api/v1/settings/work", "", `{"agent_may_approve_lossy":true}`)
	called := map[string]bool{}
	tool := func(name string, args map[string]any, wantErr bool) map[string]any {
		t.Helper()
		res, raw := mcpToolCall(t, pr, name, args)
		for _, bad := range []string{pathMark, noteMark, "/srv/"} {
			if strings.Contains(raw, bad) {
				t.Errorf("%s: the answer holds %q: %s", name, bad, raw)
			}
		}
		sc, _ := res["structuredContent"].(map[string]any)
		b, _ := json.Marshal(sc)
		checkNoLeak(t, "mcp "+name, string(b))
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		var fromText map[string]any
		if json.Unmarshal([]byte(text), &fromText) != nil || fmt.Sprint(fromText) != fmt.Sprint(sc) {
			t.Errorf("%s: the text and the structured content differ: %s", name, raw)
		}
		if res["isError"] != wantErr {
			t.Fatalf("%s %v: isError %v: %s", name, args, res["isError"], raw)
		}
		called[name] = true
		return sc
	}
	if st := tool("status", nil, false); st["token"].(map[string]any)["name"] != "bot" {
		t.Fatalf("status: %v", st)
	}
	tool("list_devices", nil, false)
	if d := tool("diagnose", map[string]any{"finding": "dv_profile_7", "page_size": 2}, false); d["total"] != float64(3) || len(d["files"].([]any)) != 2 {
		t.Fatalf("diagnose: %v", d)
	}
	if f := tool("get_file", map[string]any{"file_id": "s-mel", "device": "living room tv"}, false); f["file"].(map[string]any)["file_id"] != "s-mel" {
		t.Fatalf("get_file: %v", f)
	}
	if e := tool("get_file", map[string]any{"file_id": "../../etc/passwd"}, true); e["code"] != "not_found" {
		t.Fatalf("get_file of a path: %v", e)
	}
	prop := tool("propose_plan", map[string]any{"device": pr.devID, "idempotency_key": "m"}, false)
	plan := prop["plan"].(map[string]any)
	id, hash := plan["id"].(string), plan["plan_hash"].(string)
	tool("get_plan", map[string]any{"plan_id": id}, false)
	tool("approve_lossy", map[string]any{"plan_id": id, "plan_hash": hash, "note": "ok"}, false)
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
	tool("cancel_plan", map[string]any{"plan_id": id}, false)
	if e := tool("cancel_plan", map[string]any{"plan_id": id}, true); e["code"] != "plan_not_open" {
		t.Fatalf("a second cancel: %v", e)
	}
	tool("undo_fix", map[string]any{"fix_id": fixID}, false)
	if e := tool("undo_fix", map[string]any{"fix_id": fixID}, true); e["code"] == nil {
		t.Fatalf("a second undo: %v", e)
	}
	if a := tool("list_activity", map[string]any{"page": 1, "page_size": 10}, false); a["page_size"] != float64(10) {
		t.Fatalf("list_activity: %v", a)
	}
	tool("report_symptom", map[string]any{"file_id": "s-mel", "kind": "stutter", "note": noteMark + " at /srv/x"}, false)
	for _, op := range AgentOperations() {
		if !called[op.Tool] {
			t.Errorf("%s was not called through /mcp", op.Tool)
		}
	}
	// Each write is the agent operation's own audit row: the agent's token,
	// the label mcp, the route of the tool.
	routes := map[string]bool{}
	for _, row := range storeAudit(t, pr.db) {
		if row.Client == "mcp" {
			if row.TokenName != "bot" || row.Role != "agent" {
				t.Errorf("an mcp row: %+v", row)
			}
			routes[row.Route] = true
		}
	}
	for _, want := range []string{"POST /api/v1/agent/plans", "POST /api/v1/agent/plans/{id}/approve-lossy", "POST /api/v1/agent/plans/{id}/cancel",
		"POST /api/v1/agent/fixes/{id}/undo", "POST /api/v1/agent/symptoms"} {
		if !routes[want] {
			t.Errorf("no audit row for %s: %v", want, routes)
		}
	}
}

// The tool list follows the agent operations one to one.
func TestMCPToolsMatchTheAgentOperations(t *testing.T) {
	ops, tools := AgentOperations(), mcpTools()
	if len(ops) != 11 || len(tools) != len(ops) {
		t.Fatalf("%d operations, %d tools", len(ops), len(tools))
	}
	for i, op := range ops {
		tl := tools[i]
		if tl.Name != op.Tool {
			t.Errorf("tool %d is %s, operation %s", i, tl.Name, op.Tool)
		}
		if (tl.PathArg != "") != strings.Contains(op.Path, "{id}") {
			t.Errorf("%s: path argument %q for path %s", tl.Name, tl.PathArg, op.Path)
		}
		for _, r := range tl.Required {
			if _, ok := tl.Properties[r]; !ok {
				t.Errorf("%s: required %s is no property", tl.Name, r)
			}
		}
		if tl.ReadOnly != (op.Method == http.MethodGet) {
			t.Errorf("%s: read-only %v, method %s", tl.Name, tl.ReadOnly, op.Method)
		}
		if len(tl.Description) < 40 || len(tl.Description) > 700 {
			t.Errorf("%s: a description of %d bytes", tl.Name, len(tl.Description))
		}
		// An undo of an SRT sidecar removes the subtitle file: no tool tells
		// every undo as hiding a film copy.
		if tl.Name == "undo_fix" && (!strings.Contains(tl.Description, "srt_sidecar") ||
			!strings.Contains(tl.Description, "the subtitle file is removed from the library and the film is untouched")) {
			t.Errorf("undo_fix tells every undo as a copy's: %q", tl.Description)
		}
	}
}
