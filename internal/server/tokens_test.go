package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// rawGet answers a GET as the raw body.
func rawGet(t *testing.T, url, bearer string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// An owner creates a token, its secret is shown once and works with the
// token's role, the list never shows it, and a revoked token stops working.
func TestTokenLifecycleThroughTheAPI(t *testing.T) {
	const env = "env-owner-secret"
	rig := newAuditRig(t, env)

	status, m := call(t, "POST", rig.url+"/api/v1/tokens", env, "cli", `{"name":"home assistant","role":"agent"}`)
	if status != 201 {
		t.Fatalf("create: %d %v", status, m)
	}
	secret, _ := m["secret"].(string)
	id, _ := m["id"].(string)
	if !strings.HasPrefix(secret, "dpd_") || id == "" || m["name"] != "home assistant" || m["role"] != "agent" ||
		m["state"] != "live" || m["expires_at"] != nil {
		t.Fatalf("create answer: %v", m)
	}

	// The secret is an agent's: an agent route passes, an owner route does not.
	if status, m := call(t, "GET", rig.url+"/api/v1/agent/status", secret, "", ""); status != 200 || m["token"].(map[string]any)["name"] != "home assistant" {
		t.Fatalf("agent call with the new token: %d %v", status, m)
	}
	if status, m := call(t, "GET", rig.url+"/api/v1/tokens", secret, "", ""); status != 403 || m["error"] != "agent_namespace_only" {
		t.Fatalf("agent lists tokens: %d %v", status, m)
	}

	// The list shows it, live, without its secret or hash.
	status, body := rawGet(t, rig.url+"/api/v1/tokens", env)
	if status != 200 || !strings.Contains(body, `"name":"home assistant"`) || strings.Contains(body, secret) ||
		strings.Contains(body, store.HashSecret(secret)) || strings.Contains(body, "secret") {
		t.Fatalf("list: %d %s", status, body)
	}
	var list struct {
		Tokens []map[string]any `json:"tokens"`
	}
	json.Unmarshal([]byte(body), &list)
	states := map[string]any{}
	for _, tk := range list.Tokens {
		states[tk["name"].(string)] = tk["state"]
	}
	for name, want := range map[string]string{"home assistant": "live", "admin": "live", "old": "expired", "gone": "revoked"} {
		if states[name] != want {
			t.Errorf("%s: state %v, want %s", name, states[name], want)
		}
	}

	// Revoke: the answer is the token, revoked; the secret is refused from now on.
	if status, m := call(t, "DELETE", rig.url+"/api/v1/tokens/"+id, env, "", ""); status != 200 || m["state"] != "revoked" || m["revoked_at"] == nil {
		t.Fatalf("revoke: %d %v", status, m)
	}
	if status, m := call(t, "GET", rig.url+"/api/v1/reports", secret, "", ""); status != 401 || m["error"] != "token_revoked" {
		t.Fatalf("revoked token: %d %v", status, m)
	}
	if status, _ := call(t, "DELETE", rig.url+"/api/v1/tokens/"+id, env, "", ""); status != 200 {
		t.Fatalf("revoke again: %d", status)
	}
	if status, m := call(t, "DELETE", rig.url+"/api/v1/tokens/no-such-id", env, "", ""); status != 404 || m["error"] != "not_found" {
		t.Fatalf("revoke unknown: %d %v", status, m)
	}

	// A revoked name may be used again.
	if status, m := call(t, "POST", rig.url+"/api/v1/tokens", env, "", `{"name":"home assistant","role":"read"}`); status != 201 {
		t.Fatalf("reuse a revoked name: %d %v", status, m)
	}

	// The secret is in no audit entry, and the creation and revocations are.
	routes := map[string]int{}
	for _, row := range auditRows(t, rig) {
		b, _ := json.Marshal(row)
		if strings.Contains(string(b), secret) || strings.Contains(string(b), store.HashSecret(secret)) {
			t.Fatalf("the secret is in the audit: %s", b)
		}
		routes[row.Route]++
	}
	if routes["POST /api/v1/tokens"] != 2 || routes["DELETE /api/v1/tokens/{id}"] != 3 || routes["GET /api/v1/tokens"] != 1 {
		t.Fatalf("audit routes: %v", routes)
	}
}

func TestTokenCreationRefusesBadInput(t *testing.T) {
	const env = "env-owner-secret"
	rig := newAccessRig(t, env)
	for body, want := range map[string]struct {
		status int
		code   string
	}{
		`not json`:                                                  {400, "bad_request"},
		`{"name":"","role":"agent"}`:                                {400, "bad_token_name"},
		`{"name":" padded","role":"agent"}`:                         {400, "bad_token_name"},
		`{"name":"semi;colon","role":"agent"}`:                      {400, "bad_token_name"},
		`{"name":"` + strings.Repeat("a", 41) + `","role":"agent"}`: {400, "bad_token_name"},
		`{"name":"x","role":"admin"}`:                               {400, "bad_token_role"},
		`{"name":"x","role":""}`:                                    {400, "bad_token_role"},
		`{"name":"x","role":"read","expires_in_days":-1}`:           {400, "bad_token_expiry"},
		`{"name":"x","role":"read","expires_in_days":3651}`:         {400, "bad_token_expiry"},
		`{"name":"x","role":"read","expires_in_days":1.5}`:          {400, "bad_request"},
		`{"name":"admin","role":"read"}`:                            {409, "token_name_taken"},
	} {
		if status, m := call(t, "POST", rig.url+"/api/v1/tokens", env, "", body); status != want.status || m["error"] != want.code {
			t.Errorf("%s: %d %v, want %d %s", body, status, m, want.status, want.code)
		}
	}
	// An expiry in days sets expires_at that many days ahead; 0 is none.
	status, m := call(t, "POST", rig.url+"/api/v1/tokens", env, "", `{"name":"month","role":"read","expires_in_days":30}`)
	if status != 201 {
		t.Fatalf("%d %v", status, m)
	}
	exp, err := time.Parse(time.RFC3339Nano, m["expires_at"].(string))
	if err != nil || exp.Before(time.Now().Add(29*24*time.Hour)) || exp.After(time.Now().Add(31*24*time.Hour)) {
		t.Fatalf("expires_at %v (%v)", m["expires_at"], err)
	}
	if status, m := call(t, "POST", rig.url+"/api/v1/tokens", env, "", `{"name":"forever","role":"read","expires_in_days":0}`); status != 201 || m["expires_at"] != nil {
		t.Fatalf("no expiry: %d %v", status, m)
	}
}

// The token routes are an owner's; agent and read callers are refused.
func TestTokenRoutesAreOwnerOnly(t *testing.T) {
	rig := newAccessRig(t, "env-owner-secret")
	for who, refusal := range map[string]string{"bot": "agent_namespace_only", "viewer": "role_forbidden"} {
		for _, req := range [][3]string{{"GET", "/api/v1/tokens", ""}, {"POST", "/api/v1/tokens", `{"name":"x","role":"read"}`},
			{"DELETE", "/api/v1/tokens/" + rig.ids["admin"], ""}} {
			if status, m := call(t, req[0], rig.url+req[1], rig.secrets[who], "", req[2]); status != 403 || m["error"] != refusal {
				t.Errorf("%s %s %s: %d %v", who, req[0], req[1], status, m)
			}
		}
	}
	if status, _ := call(t, "GET", rig.url+"/api/v1/tokens", rig.secrets["admin"], "", ""); status != 200 {
		t.Fatalf("named owner lists tokens: %d", status)
	}
}

func TestTokenRoutesWithoutAStore(t *testing.T) {
	s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Version: "t"}).Handler())
	defer s.Close()
	if status, m := call(t, "GET", s.URL+"/api/v1/tokens", "", "", ""); status != 503 || m["error"] != "tokens_unavailable" {
		t.Fatalf("%d %v", status, m)
	}
}
