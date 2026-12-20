package main

import (
	"bytes"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// The token and audit commands against a real server: create prints the
// secret once, the secret works, list never shows it, revoke ends it, and
// the audit lists what was done.
func TestCLITokenCommandsAgainstTheServer(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	api := httptest.NewServer(server.New(server.Config{Profiles: []diagnose.Profile{{ID: "p", Name: "P"}},
		Tokens: db, Audit: db, Version: "t"}).Handler())
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	t.Setenv("PLAYDOCARR_API_TOKEN", "") // no-token loopback mode: the CLI is the owner "local"

	var out bytes.Buffer
	if err := tokenCmd([]string{"create", "home assistant", "--role", "agent", "--expires-days", "30"}, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], `created agent token "home assistant", id `) ||
		!strings.Contains(lines[0], ", expires ") || !strings.HasPrefix(lines[1], "dpd_") || !strings.HasPrefix(lines[2], "Shown once") {
		t.Fatalf("create:\n%s", out.String())
	}
	secret := lines[1]
	id := strings.TrimSpace(lines[0][strings.LastIndex(lines[0], "id ")+3 : strings.Index(lines[0], ", expires")])

	// The secret is an agent's.
	t.Setenv("PLAYDOCARR_API_TOKEN", secret)
	out.Reset()
	if err := tokenCmd([]string{"list"}, &out); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("an agent listed tokens: %v %s", err, out.String())
	}
	t.Setenv("PLAYDOCARR_API_TOKEN", "")

	out.Reset()
	if err := tokenCmd([]string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), id+`  "home assistant"  agent  [live]`, "last used ")
	if strings.Contains(out.String(), secret) {
		t.Fatalf("list shows the secret:\n%s", out.String())
	}

	out.Reset()
	if err := tokenCmd([]string{"revoke", id}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "revoked: "+id+` "home assistant" (agent)`)
	out.Reset()
	tokenCmd([]string{"list"}, &out)
	wantText(t, out.String(), "[revoked]")

	out.Reset()
	if err := auditCmd([]string{"--limit", "10"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "ok 201  local (owner, cli)  POST /api/v1/tokens",
		"refused 403 agent_namespace_only  home assistant (agent, cli)  GET /api/v1/tokens",
		"ok 200  local (owner, cli)  DELETE /api/v1/tokens/{id} "+id)
	if strings.Contains(out.String(), secret) {
		t.Fatalf("the audit shows the secret:\n%s", out.String())
	}

	// Usage errors.
	for _, args := range [][]string{{}, {"create"}, {"create", "x"}, {"revoke"}, {"revoke", "a", "b"}, {"nope"}} {
		if err := tokenCmd(args, &out); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
}

func TestCLIPrintsTokensAndAudit(t *testing.T) {
	var out bytes.Buffer
	if err := printTokens(&out, []byte(`{"tokens":[]}`)); err != nil || !strings.Contains(out.String(), "no named tokens") {
		t.Fatalf("%v %q", err, out.String())
	}
	out.Reset()
	if err := printTokens(&out, []byte(`{"tokens":[{"id":"t1","name":"viewer","role":"read","created_at":"2026-01-02T03:04:05Z","state":"expired",
		"expires_at":"2026-02-01T00:00:00Z"}]}`)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), `t1  "viewer"  read  [expired]`, "never used, expires 2026-0")
	out.Reset()
	if err := printAudit(&out, []byte(`{"entries":[]}`)); err != nil || !strings.Contains(out.String(), "empty") {
		t.Fatalf("%v %q", err, out.String())
	}
	out.Reset()
	if err := printAudit(&out, []byte(`{"entries":[{"id":2,"at":"2026-01-02T03:04:05Z","method":"PUT","route":"PUT /api/v1/settings/work",
		"outcome":"ok","status":200,"token_name":"env","role":"owner","fields":"window_end,window_start"},
		{"id":1,"at":"2026-01-02T03:04:05Z","method":"POST","outcome":"refused","status":401,"code":"token_revoked","client":"web"}]}`)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "env (owner)  PUT /api/v1/settings/work  fields: window_end,window_start",
		"refused 401 token_revoked  unidentified (web)  POST (no route)")
	if err := printCreatedToken(&out, []byte(`{"id":"x"}`)); err == nil {
		t.Fatal("an answer without a secret was accepted")
	}
}
