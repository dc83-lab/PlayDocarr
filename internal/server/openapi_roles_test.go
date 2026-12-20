package server

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// openAPIRoles reads every operation of openapi.yaml's paths and the
// x-dpd-role its first line names ("" when it names none), keyed like a
// registered pattern: "GET /api/v1/tokens".
func openAPIRoles(t *testing.T) map[string]string {
	t.Helper()
	doc, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pathRe := regexp.MustCompile(`^  (/\S*):$`)
	opRe := regexp.MustCompile(`^    (get|post|put|delete|patch):$`)
	roleRe := regexp.MustCompile(`^      x-dpd-role: (\S+)$`)
	out := map[string]string{}
	lines := strings.Split(string(doc), "\n")
	path, in := "", false
	for i, ln := range lines {
		switch {
		case ln == "paths:":
			in = true
		case ln == "components:":
			in = false
		}
		if !in {
			continue
		}
		if m := pathRe.FindStringSubmatch(ln); m != nil {
			path = m[1]
			continue
		}
		if m := opRe.FindStringSubmatch(ln); m != nil {
			key := strings.ToUpper(m[1]) + " /api/v1" + path
			out[key] = ""
			if i+1 < len(lines) {
				if r := roleRe.FindStringSubmatch(lines[i+1]); r != nil {
					out[key] = r[1]
				}
			}
		}
	}
	return out
}

// Every operation in the OpenAPI document names the role it needs, and that
// role is the one the server enforces; every registered route is documented.
func TestOpenAPIRolesMatchThePolicy(t *testing.T) {
	doc := openAPIRoles(t)
	_, routes := New(Config{}).routes()
	registered := map[string]string{}
	for _, rt := range routes {
		registered[rt.Pattern] = rt.Role
	}
	if len(doc) < 40 {
		t.Fatalf("only %d operations read from openapi.yaml", len(doc))
	}
	for op, role := range doc {
		want, ok := registered[op]
		if !ok {
			t.Errorf("%s is documented but not registered", op)
			continue
		}
		if want == roleOpen {
			want = "none"
		}
		if role == "" {
			t.Errorf("%s: no x-dpd-role", op)
		} else if role != want {
			t.Errorf("%s: x-dpd-role %s, the server enforces %s", op, role, want)
		}
	}
	for p := range registered {
		if _, ok := doc[p]; !ok {
			t.Errorf("%s is registered but not documented", p)
		}
	}
	// Closing a complaint about a copy is the owner's, in the document too.
	if op := "POST /api/v1/fixes/{id}/complaints/{complaint}/dismiss"; doc[op] != roleOwner || registered[op] != roleOwner {
		t.Errorf("%s: documented for %q, registered for %q", op, doc[op], registered[op])
	}
	// The error codes of identification and roles are documented.
	b, _ := os.ReadFile("openapi.yaml")
	for _, code := range []string{"role_forbidden", "token_expired", "token_revoked", "agent_undo_off", "unauthorized",
		"bad_token_name", "bad_token_role", "bad_token_expiry", "token_name_taken", "no-token", "read < agent < owner",
		"agent_namespace_only", "AgentError"} {
		if !strings.Contains(string(b), code) {
			t.Errorf("openapi.yaml does not mention %s", code)
		}
	}
}
