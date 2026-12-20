package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Token roles (design product-surface-v1 §7), ordered read < agent < owner.
const (
	RoleOwner = "owner"
	RoleAgent = "agent"
	RoleRead  = "read"
)

// Token states as a caller sees them at a given time.
const (
	TokenLive    = "live"
	TokenExpired = "expired"
	TokenRevoked = "revoked"
)

// TokenNameMax is the longest token name, in characters.
const TokenNameMax = 40

// TokenSecretPrefix marks a secret as this service's, so that a leaked one is
// recognisable by secret scanners and people.
const TokenSecretPrefix = "dpd_"

// touchEvery is how often a token's last use is written at most.
const touchEvery = time.Minute

var (
	ErrTokenName      = errors.New("a token name is 1–40 letters, digits, spaces, '-', '_' or '.', with no space at either end")
	ErrTokenRole      = errors.New("a token role is owner, agent or read")
	ErrTokenDuplicate = errors.New("a token that is not revoked already has this name")
)

// Token is a named API token as listed: never its secret, never its hash.
// Zero times are not set.
type Token struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Role       string    `json:"role"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at,omitzero"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	RevokedAt  time.Time `json:"revoked_at,omitzero"`
}

// State says whether the token can be used at now: revoked wins over expired.
func (t Token) State(now time.Time) string {
	switch {
	case !t.RevokedAt.IsZero():
		return TokenRevoked
	case !t.ExpiresAt.IsZero() && !now.Before(t.ExpiresAt):
		return TokenExpired
	}
	return TokenLive
}

// ValidRole reports whether role is one of the three roles.
func ValidRole(role string) bool {
	return role == RoleOwner || role == RoleAgent || role == RoleRead
}

// ValidTokenName reports whether name may name a token.
// ValidTokenID is the shape of an id CreateToken makes: 24 lower-case hex
// characters. Ids made before that change (16 base64url characters) are
// accepted too, so that they can still be revoked.
func ValidTokenID(id string) bool {
	if len(id) == 24 && strings.Trim(id, "0123456789abcdef") == "" {
		return true
	}
	if len(id) != 16 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func ValidTokenName(name string) bool {
	n := utf8.RuneCountInString(name)
	if n < 1 || n > TokenNameMax || !utf8.ValidString(name) || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != ' ' && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

// HashSecret is how a token secret is stored and looked up: hex sha256.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// randomHex is a token id: hex, so that no id starts with '-' and a CLI never
// reads one as a flag.
func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b) // crypto/rand.Read never fails (Go 1.24+): it crashes the program instead
	return hex.EncodeToString(b)
}

func randomURLSafe(n int) string {
	b := make([]byte, n)
	rand.Read(b) // crypto/rand.Read never fails (Go 1.24+): it crashes the program instead
	return base64.RawURLEncoding.EncodeToString(b)
}

// CreateToken makes a token and returns it with its secret — the only time
// the secret exists outside the caller that receives it. A zero expires means
// the token does not expire.
func (s *Store) CreateToken(name, role string, expires time.Time) (Token, string, error) {
	if !ValidTokenName(name) {
		return Token{}, "", ErrTokenName
	}
	if !ValidRole(role) {
		return Token{}, "", ErrTokenRole
	}
	t := Token{ID: randomHex(12), Name: name, Role: role,
		CreatedAt: fromNS(time.Now().UnixNano()), ExpiresAt: fromNS(ns(expires))}
	secret := TokenSecretPrefix + randomURLSafe(32)

	tx, err := s.db.Begin()
	if err != nil {
		return Token{}, "", err
	}
	defer tx.Rollback()
	var taken int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE name = ? AND revoked_at IS NULL`, name).Scan(&taken); err != nil {
		return Token{}, "", err
	}
	if taken > 0 {
		return Token{}, "", ErrTokenDuplicate
	}
	if _, err := tx.Exec(`INSERT INTO api_tokens(id, name, role, secret_hash, created_at, expires_at) VALUES(?,?,?,?,?,?)`,
		t.ID, t.Name, t.Role, HashSecret(secret), ns(t.CreatedAt), nullNS(t.ExpiresAt)); err != nil {
		// The secret is never part of an error: the insert's own message names
		// columns only, and this wrap adds none of the values.
		return Token{}, "", fmt.Errorf("create token: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Token{}, "", err
	}
	return t, secret, nil
}

const tokenCols = `id, name, role, created_at, expires_at, last_used_at, revoked_at`

func scanToken(sc scanner) (Token, error) {
	var t Token
	var created int64
	var expires, used, revoked sql.NullInt64
	if err := sc.Scan(&t.ID, &t.Name, &t.Role, &created, &expires, &used, &revoked); err != nil {
		return Token{}, err
	}
	t.CreatedAt = fromNS(created)
	t.ExpiresAt, t.LastUsedAt, t.RevokedAt = fromNS(expires.Int64), fromNS(used.Int64), fromNS(revoked.Int64)
	return t, nil
}

// Tokens lists every token, revoked and expired ones too, newest first.
func (s *Store) Tokens() ([]Token, error) {
	rows, err := s.db.Query(`SELECT ` + tokenCols + ` FROM api_tokens ORDER BY created_at DESC, rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TokenByHash finds the token whose secret hashes to hash, whatever its
// state: the caller decides with State whether it may be used.
func (s *Store) TokenByHash(hash string) (Token, bool, error) {
	t, err := scanToken(s.db.QueryRow(`SELECT `+tokenCols+` FROM api_tokens WHERE secret_hash = ?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, false, nil
	}
	if err != nil {
		return Token{}, false, err
	}
	return t, true, nil
}

// RevokeToken revokes a token for good. Revoking a revoked token changes
// nothing (the first time stays); an unknown id is ErrNotFound.
func (s *Store) RevokeToken(id string, at time.Time) error {
	if at.IsZero() {
		return errors.New("revoke token: no time")
	}
	res, err := s.db.Exec(`UPDATE api_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, ns(at), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	var exists int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE id = ?`, id).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}
	return nil
}

// tokenTouches is the in-memory side of TouchToken.
type tokenTouches struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// TouchToken records that a token was used at. It writes at most once a
// minute per token; uses in between are dropped, so last use is accurate to
// a minute.
func (s *Store) TouchToken(id string, at time.Time) error {
	s.touched.mu.Lock()
	if prev, ok := s.touched.last[id]; ok && at.Sub(prev) < touchEvery {
		s.touched.mu.Unlock()
		return nil
	}
	if s.touched.last == nil {
		s.touched.last = map[string]time.Time{}
	}
	s.touched.last[id] = at
	s.touched.mu.Unlock()
	// The condition keeps the minute also across restarts and never moves the
	// time backwards.
	_, err := s.db.Exec(`UPDATE api_tokens SET last_used_at = ?
		WHERE id = ? AND (last_used_at IS NULL OR last_used_at <= ?)`, ns(at), id, ns(at.Add(-touchEvery)))
	return err
}

func nullNS(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixNano()
}
