package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The schema before API tokens were kept.
const schemaBeforeTokens = 10

func TestTokenCreateListLookupRevoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	exp := time.Now().Add(48 * time.Hour)
	a, secretA, err := s.CreateToken("home assistant", RoleAgent, exp)
	if err != nil {
		t.Fatal(err)
	}
	b, secretB, err := s.CreateToken("dashboard", RoleRead, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == "" || a.ID == b.ID || secretA == secretB {
		t.Fatalf("%+v %+v", a, b)
	}
	if strings.Trim(a.ID, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		t.Fatalf("id %q is not URL-safe", a.ID)
	}
	if !strings.HasPrefix(secretA, "dpd_") || len(secretA) != len("dpd_")+43 {
		t.Fatalf("secret shape: %d chars", len(secretA))
	}
	if a.Role != RoleAgent || a.Name != "home assistant" || a.CreatedAt.IsZero() ||
		a.ExpiresAt.UnixNano() != exp.UnixNano() || !b.ExpiresAt.IsZero() {
		t.Fatalf("%+v %+v", a, b)
	}
	if a.State(time.Now()) != TokenLive || b.State(time.Now()) != TokenLive {
		t.Fatal("new tokens are not live")
	}
	s.Close()

	s = open(t, path) // survives a reopen
	defer s.Close()
	list, err := s.Tokens()
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	if list[0].ID != b.ID || list[1].ID != a.ID { // newest first
		t.Fatalf("order: %+v", list)
	}
	if list[1] != a || list[0] != b {
		t.Fatalf("listed %+v, created %+v %+v", list, a, b)
	}

	got, ok, err := s.TokenByHash(HashSecret(secretA))
	if err != nil || !ok || got != a {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if _, ok, err := s.TokenByHash(HashSecret("dpd_wrong")); err != nil || ok {
		t.Fatalf("a wrong secret found a token: %v %v", ok, err)
	}
	if _, ok, _ := s.TokenByHash(secretA); ok {
		t.Fatal("the secret itself works as a hash")
	}

	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if err := s.RevokeToken(a.ID, at); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeToken(a.ID, at.Add(time.Hour)); err != nil { // idempotent
		t.Fatal(err)
	}
	got, ok, err = s.TokenByHash(HashSecret(secretA))
	if err != nil || !ok || !got.RevokedAt.Equal(at) || got.State(time.Now()) != TokenRevoked {
		t.Fatalf("revoked token: %+v %v %v", got, ok, err)
	}
	if err := s.RevokeToken("no-such-id", at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if err := s.RevokeToken(b.ID, time.Time{}); err == nil {
		t.Fatal("revoked without a time")
	}
}

func TestTokenNameAndRoleRules(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	for _, name := range []string{"a", "Agent-1_v2.0", "café bot", strings.Repeat("x", 40)} {
		if _, _, err := s.CreateToken(name, RoleRead, time.Time{}); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"", " lead", "trail ", strings.Repeat("x", 41), "semi;colon", "slash/", "new\nline", "tab\t", "<b>", "\xff"} {
		if _, _, err := s.CreateToken(name, RoleRead, time.Time{}); !errors.Is(err, ErrTokenName) {
			t.Fatalf("%q: %v", name, err)
		}
	}
	for _, role := range []string{"", "admin", "Owner", "reader"} {
		if _, _, err := s.CreateToken("ok", role, time.Time{}); !errors.Is(err, ErrTokenRole) {
			t.Fatalf("%q: %v", role, err)
		}
	}
	for _, role := range []string{RoleOwner, RoleAgent, RoleRead} {
		if _, _, err := s.CreateToken("role "+role, role, time.Time{}); err != nil {
			t.Fatalf("%q: %v", role, err)
		}
	}
}

func TestTokenLiveNameIsUniqueUntilRevoked(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	first, _, err := s.CreateToken("agent", RoleAgent, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateToken("agent", RoleRead, time.Time{}); !errors.Is(err, ErrTokenDuplicate) {
		t.Fatalf("duplicate live name: %v", err)
	}
	// An expired token still holds its name until it is revoked.
	if _, _, err := s.CreateToken("old", RoleRead, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateToken("old", RoleRead, time.Time{}); !errors.Is(err, ErrTokenDuplicate) {
		t.Fatalf("expired name reused: %v", err)
	}
	if err := s.RevokeToken(first.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	second, _, err := s.CreateToken("agent", RoleRead, time.Time{})
	if err != nil {
		t.Fatalf("revoked name not reusable: %v", err)
	}
	if second.ID == first.ID {
		t.Fatal("same id")
	}
	if list, _ := s.Tokens(); len(list) != 3 {
		t.Fatalf("%+v", list)
	}
}

func TestExpiredAndRevokedTokensAreFoundButNotUsable(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	now := time.Now()
	_, expSecret, err := s.CreateToken("expired", RoleAgent, now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	rev, revSecret, err := s.CreateToken("revoked", RoleAgent, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeToken(rev.ID, now); err != nil {
		t.Fatal(err)
	}
	if tok, ok, err := s.TokenByHash(HashSecret(expSecret)); err != nil || !ok || tok.State(now) != TokenExpired {
		t.Fatalf("%+v %v %v", tok, ok, err)
	}
	if tok, ok, err := s.TokenByHash(HashSecret(revSecret)); err != nil || !ok || tok.State(now) != TokenRevoked {
		t.Fatalf("%+v %v %v", tok, ok, err)
	}
	// Expiry is exact: live just before, expired at the moment.
	exp := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	tok := Token{ExpiresAt: exp}
	if tok.State(exp.Add(-time.Nanosecond)) != TokenLive || tok.State(exp) != TokenExpired {
		t.Fatal("expiry boundary")
	}
	// Revoked wins over expired.
	tok.RevokedAt = exp
	if tok.State(exp.Add(time.Hour)) != TokenRevoked {
		t.Fatal("revoked and expired")
	}
}

// The database keeps the hash only; no listed column holds the secret.
func TestTokenSecretIsNeverStoredOrListed(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	_, secret, err := s.CreateToken("agent", RoleAgent, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	hash := HashSecret(secret)
	if hash == secret || len(hash) != 64 {
		t.Fatalf("hash %q", hash)
	}
	var stored string
	if err := s.db.QueryRow(`SELECT secret_hash FROM api_tokens`).Scan(&stored); err != nil || stored != hash {
		t.Fatalf("%q %v", stored, err)
	}
	// Every column of every row, as text.
	rows, err := s.db.Query(`SELECT id, name, role, secret_hash, created_at, IFNULL(expires_at,''),
		IFNULL(last_used_at,''), IFNULL(revoked_at,'') FROM api_tokens`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var cols [8]string
		if err := rows.Scan(&cols[0], &cols[1], &cols[2], &cols[3], &cols[4], &cols[5], &cols[6], &cols[7]); err != nil {
			t.Fatal(err)
		}
		for _, c := range cols {
			if strings.Contains(c, secret) || strings.Contains(c, strings.TrimPrefix(secret, "dpd_")) {
				t.Fatalf("the secret is stored: %q", c)
			}
		}
	}
	rows.Close()
	list, err := s.Tokens()
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(list)
	if strings.Contains(string(out), secret) || strings.Contains(string(out), hash) ||
		strings.Contains(fmt.Sprintf("%+v", list), hash) {
		t.Fatalf("listed: %s", out)
	}
	if strings.Contains(string(out), "secret") || strings.Contains(string(out), "hash") {
		t.Fatalf("a listed field names the secret or hash: %s", out)
	}
}

func TestTouchTokenWritesAtMostOnceAMinute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	tok, secret, err := s.CreateToken("agent", RoleAgent, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	lastUsed := func(s *Store) time.Time {
		t.Helper()
		got, ok, err := s.TokenByHash(HashSecret(secret))
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return got.LastUsedAt
	}
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if !lastUsed(s).IsZero() {
		t.Fatal("used before any use")
	}
	steps := []struct {
		at   time.Time
		want time.Time
	}{
		{t0, t0},
		{t0.Add(30 * time.Second), t0},
		{t0.Add(59 * time.Second), t0},
		{t0.Add(time.Minute), t0.Add(time.Minute)},
		{t0.Add(time.Minute + time.Second), t0.Add(time.Minute)},
		{t0.Add(-time.Hour), t0.Add(time.Minute)}, // never backwards
	}
	for i, st := range steps {
		if err := s.TouchToken(tok.ID, st.at); err != nil {
			t.Fatal(err)
		}
		if got := lastUsed(s); !got.Equal(st.want) {
			t.Fatalf("step %d: last used %v, want %v", i, got, st.want)
		}
	}
	s.Close()

	// A restart forgets the in-memory minute; the database still keeps it.
	s = open(t, path)
	defer s.Close()
	if err := s.TouchToken(tok.ID, t0.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(s); !got.Equal(t0.Add(time.Minute)) {
		t.Fatalf("after restart: %v", got)
	}
	if err := s.TouchToken(tok.ID, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(s); !got.Equal(t0.Add(3 * time.Minute)) {
		t.Fatalf("after restart, a minute later: %v", got)
	}
	// Touching an unknown token is harmless.
	if err := s.TouchToken("no-such-id", t0); err != nil {
		t.Fatal(err)
	}
}

// An existing database gains the table and keeps its rows.
func TestMigrationAddsTokens(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeTokens], "CREATE TABLE api_tokens") {
		t.Fatalf("migration %d is not the tokens one", schemaBeforeTokens+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeTokens] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeTokens)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO settings(key, value) VALUES('k','v')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO purge_runs(at_ns, who, removed, freed_bytes, conflict, stopped) VALUES(1,'web',2,3,0,'')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeTokens || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	var v string
	if err := s.db.QueryRow(`SELECT value FROM settings WHERE key='k'`).Scan(&v); err != nil || v != "v" {
		t.Fatalf("%q %v", v, err)
	}
	if runs, err := s.PurgeRuns(0); err != nil || len(runs) != 1 || runs[0].Removed != 2 {
		t.Fatalf("%+v %v", runs, err)
	}
	if _, _, err := s.CreateToken("agent", RoleAgent, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

// A token id never starts with '-', so a CLI never reads one as a flag.
func TestTokenIDsAreHex(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	for i := 0; i < 64; i++ {
		tok, _, err := s.CreateToken(fmt.Sprint("t", i), RoleRead, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if len(tok.ID) != 24 || strings.Trim(tok.ID, "0123456789abcdef") != "" {
			t.Fatalf("id %q", tok.ID)
		}
	}
}
