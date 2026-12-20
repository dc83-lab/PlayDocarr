package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// bridgeRun relays the lines and returns stdout's lines and stderr.
func bridgeRun(t *testing.T, srv, token string, lines ...string) ([]string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	if err := mcpRelay(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, &errOut, srv, token); err != nil {
		t.Fatal(err)
	}
	s := strings.TrimSpace(out.String())
	if s == "" {
		return nil, errOut.String()
	}
	return strings.Split(s, "\n"), errOut.String()
}

func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("not one JSON line: %q", line)
	}
	return m
}

// realServer is the service itself with an owner, an agent and a read token.
func realServer(t *testing.T) (string, map[string]string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	secrets := map[string]string{}
	for name, role := range map[string]string{"admin": store.RoleOwner, "bot": store.RoleAgent, "viewer": store.RoleRead} {
		_, secret, err := db.CreateToken(name, role, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		secrets[name] = secret
	}
	prof := diagnose.Profile{ID: "p", Name: "P", Tier: 4, Source: "test", Containers: []string{"mkv"},
		VideoCodecs: []string{"hevc"}, AudioCodecs: []string{"ac3"}}
	api := httptest.NewServer(server.New(server.Config{Profiles: []diagnose.Profile{prof}, Version: "t",
		Tokens: db, Settings: db, Prefs: db, Audit: db}).Handler())
	t.Cleanup(api.Close)
	return api.URL, secrets
}

// A modern and a legacy client, each through the bridge to the real server:
// the tool list is the server's, a notification writes nothing.
func TestMCPBridgeRelaysToTheServer(t *testing.T) {
	url, secrets := realServer(t)
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
	lines, stderr := bridgeRun(t, url, secrets["bot"],
		`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"status","arguments":{},`+meta+`}}`,
	)
	if len(lines) != 3 || stderr != "" {
		t.Fatalf("modern: %d lines %v, stderr %q", len(lines), lines, stderr)
	}
	disc := decodeLine(t, lines[0])
	if r, _ := disc["result"].(map[string]any); disc["id"] != 1.0 || r["resultType"] != "complete" || r["supportedVersions"] == nil {
		t.Fatalf("server/discover: %s", lines[0])
	}
	list := decodeLine(t, lines[1])
	tools, _ := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 11 || list["result"].(map[string]any)["cacheScope"] != "private" {
		t.Fatalf("tools/list: %s", lines[1])
	}
	call := decodeLine(t, lines[2])
	if r, _ := call["result"].(map[string]any); call["id"] != 3.0 || r["isError"] != false || r["resultType"] != "complete" ||
		!strings.Contains(lines[2], `bot`) {
		t.Fatalf("tools/call status: %s", lines[2])
	}

	lines, stderr = bridgeRun(t, url, secrets["bot"],
		`{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"b","method":"ping"}`,
		`{"jsonrpc":"2.0","id":"c","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":"d","method":"tools/call","params":{"name":"list_devices","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":"e","method":"tools/call","params":{"name":"queue_fixes","arguments":{}}}`,
	)
	if len(lines) != 5 || stderr != "" {
		t.Fatalf("legacy: want 5 answers (the notification gets none), got %d %v, stderr %q", len(lines), lines, stderr)
	}
	ini := decodeLine(t, lines[0])
	if r, _ := ini["result"].(map[string]any); ini["id"] != "a" || r["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %s", lines[0])
	}
	if strings.Contains(lines[2], "resultType") || len(decodeLine(t, lines[2])["result"].(map[string]any)["tools"].([]any)) != 11 {
		t.Fatalf("legacy tools/list: %s", lines[2])
	}
	if r, _ := decodeLine(t, lines[3])["result"].(map[string]any); r == nil || r["isError"] != false {
		t.Fatalf("legacy list_devices: %s", lines[3])
	}
	// A tool of the old bridge is gone: the server says so.
	if e := decodeLine(t, lines[4]); e["id"] != "e" || e["error"] == nil {
		t.Fatalf("old tool: %s", lines[4])
	}
}

// An owner token is refused by the server; the bridge says on stderr what to
// fix, once, and the client gets the refusal under its own request's id.
func TestMCPBridgeOwnerTokenWarning(t *testing.T) {
	url, secrets := realServer(t)
	lines, stderr := bridgeRun(t, url, secrets["admin"],
		`{"jsonrpc":"2.0","id":7,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	)
	if len(lines) != 2 || strings.Count(stderr, "owner token") != 1 || !strings.Contains(stderr, "Settings → Agents & access") ||
		!strings.Contains(stderr, "--role agent") {
		t.Fatalf("owner token: %v, stderr %q", lines, stderr)
	}
	for i, want := range []float64{7, 8} {
		m := decodeLine(t, lines[i])
		e, _ := m["error"].(map[string]any)
		if m["id"] != want || e == nil || !strings.Contains(lines[i], "owner_token_refused") {
			t.Fatalf("answer %d: %s", i, lines[i])
		}
	}
	// A read token and a token the server does not know are named too.
	_, stderr = bridgeRun(t, url, secrets["viewer"], `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	if !strings.Contains(stderr, "agent token") {
		t.Fatalf("read token: %q", stderr)
	}
	_, stderr = bridgeRun(t, url, "dpd_unknown", `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	if !strings.Contains(stderr, "does not accept the token") {
		t.Fatalf("unknown token: %q", stderr)
	}
}

func TestMCPBridgeNeedsAToken(t *testing.T) {
	var out, errOut bytes.Buffer
	err := mcpRelay(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`), &out, &errOut, "http://127.0.0.1:1", " ")
	if err == nil || out.Len() != 0 || !strings.Contains(errOut.String(), "PLAYDOCARR_API_TOKEN") ||
		!strings.Contains(errOut.String(), "Settings → Agents & access") || !strings.Contains(errOut.String(), "playdocarr token create NAME --role agent") {
		t.Fatalf("no token: %v %q %q", err, out.String(), errOut.String())
	}
}

// The headers come from the line itself: the revision in params._meta, else
// the one initialize agreed; Mcp-Method always, Mcp-Name for a tool call,
// base64 when the value is not printable ASCII.
func TestMCPBridgeHeaders(t *testing.T) {
	type seen struct{ auth, client, version, method, name, body string }
	var mu sync.Mutex
	var got []seen
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, seen{r.Header.Get("Authorization"), r.Header.Get("X-DPD-Client"), r.Header.Get("MCP-Protocol-Version"),
			r.Header.Get("Mcp-Method"), r.Header.Get("Mcp-Name"), string(b)})
		mu.Unlock()
		if r.URL.Path != "/mcp" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		json.Unmarshal(b, &m)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case m.ID == nil:
			w.WriteHeader(http.StatusAccepted)
		case m.Method == "initialize":
			io.WriteString(w, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": "+string(m.ID)+",\n  \"result\": {\"protocolVersion\": \"2025-11-25\"}\n}\n")
		default:
			io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":{}}`)
		}
	}))
	defer api.Close()

	lines, _ := bridgeRun(t, api.URL+"/", "dpd_agent",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_file","arguments":{"id":"f"},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"stätus","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		``,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"status","arguments":{}}}`,
	)
	want := []seen{
		{"Bearer dpd_agent", "mcp", "2026-07-28", "tools/call", "get_file", ""},
		{"Bearer dpd_agent", "mcp", "2026-07-28", "tools/call", "=?base64?c3TDpHR1cw==?=", ""},
		{"Bearer dpd_agent", "mcp", "", "tools/list", "", ""},
		{"Bearer dpd_agent", "mcp", "", "initialize", "", ""},
		{"Bearer dpd_agent", "mcp", "2025-11-25", "notifications/initialized", "", ""},
		{"Bearer dpd_agent", "mcp", "2025-11-25", "tools/call", "status", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("requests: %+v", got)
	}
	for i := range want {
		g := got[i]
		g.body = ""
		if g != want[i] {
			t.Errorf("request %d: %+v, want %+v", i, g, want[i])
		}
	}
	// The line goes as it is.
	if !strings.Contains(got[0].body, `"arguments":{"id":"f"}`) {
		t.Errorf("body: %s", got[0].body)
	}
	// Five answers, each one line (the indented one compacted), none for the notification.
	if len(lines) != 5 || lines[3] != `{"jsonrpc":"2.0","id":4,"result":{"protocolVersion":"2025-11-25"}}` {
		t.Fatalf("answers: %q", lines)
	}
}

// What the bridge cannot relay becomes an error under the request's id; a
// notification still gets nothing.
func TestMCPBridgeLocalErrors(t *testing.T) {
	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "<html>not here</html>")
	}))
	defer html.Close()
	lines, _ := bridgeRun(t, html.URL, "dpd_agent",
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if len(lines) != 1 || !strings.Contains(lines[0], `"id":1`) || !strings.Contains(lines[0], "PLAYDOCARR_SERVER") {
		t.Fatalf("not a JSON-RPC server: %q", lines)
	}

	gone := httptest.NewServer(http.NotFoundHandler())
	addr := gone.URL
	gone.Close()
	lines, stderr := bridgeRun(t, addr, "dpd_agent",
		`{"jsonrpc":"2.0","id":"x","method":"ping"}`,
		`{"jsonrpc":"2.0","id":"y","method":"ping"}`)
	if len(lines) != 2 || !strings.Contains(lines[0], `"id":"x"`) || !strings.Contains(lines[1], "could not be reached") ||
		strings.Count(stderr, "could not be reached") != 1 {
		t.Fatalf("unreachable: %q %q", lines, stderr)
	}
}

// The tool list lives only on the server: the bridge names no tool and no
// API route.
func TestMCPBridgeHoldsNoTools(t *testing.T) {
	src, err := os.ReadFile("mcp.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"/api/v1", "inputSchema", "doctor_status", "diagnose_library", "queue_fixes", "propose_plan",
		"get_work_settings", "/purge"} {
		if strings.Contains(string(src), s) {
			t.Errorf("mcp.go still names %q", s)
		}
	}
}
