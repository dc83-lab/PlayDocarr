package store

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// The owner account: a name and a password a person types into the page's
// sign-in, made in the first-visit set-up. The password is kept only as a
// PBKDF2-SHA256 key with its own salt; nothing can read it back.

// AccountPasswordMin and AccountPasswordMax bound a password, in characters.
const (
	AccountPasswordMin = 8
	AccountPasswordMax = 256
)

// accountIterations is the PBKDF2-SHA256 work factor for a new password
// (OWASP 2023 advice); a stored row keeps its own count, so raising this
// leaves older passwords working.
const accountIterations = 600_000

var (
	ErrAccountName     = errors.New("an account name is 1–40 letters, digits, spaces, '-', '_' or '.', with no space at either end")
	ErrAccountPassword = fmt.Errorf("a password is %d to %d characters", AccountPasswordMin, AccountPasswordMax)
)

// Account is the owner account as listed: never its key or salt.
type Account struct {
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
	// PasswordAt is when the password was last set: a session opened before
	// it is over.
	PasswordAt time.Time `json:"password_at"`
}

// ValidAccountName applies the token name rule to an account name.
func ValidAccountName(name string) bool { return ValidTokenName(name) }

// ValidAccountPassword reports whether a password may be set: its length in
// characters only, so a phrase in any language is fine.
func ValidAccountPassword(p string) bool {
	n := utf8.RuneCountInString(p)
	return utf8.ValidString(p) && n >= AccountPasswordMin && n <= AccountPasswordMax
}

func accountKey(password string, salt []byte, iter int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, iter, 32)
}

// SetAccount makes the owner account, or replaces it: there is one, so a new
// name replaces the old one too. Every session of the old one ends, since its
// PasswordAt moves.
func (s *Store) SetAccount(name, password string, at time.Time) (Account, error) {
	if !ValidAccountName(name) {
		return Account{}, ErrAccountName
	}
	if !ValidAccountPassword(password) {
		return Account{}, ErrAccountPassword
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return Account{}, err
	}
	key, err := accountKey(password, salt, accountIterations)
	if err != nil {
		return Account{}, err
	}
	created := at
	if cur, ok, err := s.Account(); err != nil {
		return Account{}, err
	} else if ok && cur.Name == name {
		created = cur.CreatedAt
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM accounts`); err != nil {
		return Account{}, err
	}
	if _, err := tx.Exec(`INSERT INTO accounts(name, role, salt, key, iterations, created_at, password_at) VALUES(?,?,?,?,?,?,?)`,
		name, RoleOwner, base64.StdEncoding.EncodeToString(salt), base64.StdEncoding.EncodeToString(key),
		accountIterations, ns(created), ns(at)); err != nil {
		// The insert's own message names columns only, never the values.
		return Account{}, fmt.Errorf("save the account: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Account{}, err
	}
	return Account{Name: name, Role: RoleOwner, CreatedAt: created, PasswordAt: at}, nil
}

// Account is the owner account; ok is false while none was made.
func (s *Store) Account() (Account, bool, error) {
	var a Account
	var created, pw int64
	err := s.db.QueryRow(`SELECT name, role, created_at, password_at FROM accounts LIMIT 1`).Scan(&a.Name, &a.Role, &created, &pw)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, false, nil
	}
	if err != nil {
		return Account{}, false, err
	}
	a.CreatedAt, a.PasswordAt = fromNS(created), fromNS(pw)
	return a, true, nil
}

// CheckAccount reports whether name and password match the owner account.
// The name compares without regard to letter case; a wrong name costs the
// same work as a wrong password, so timing does not tell which was wrong.
func (s *Store) CheckAccount(name, password string) (Account, bool, error) {
	var a Account
	var saltB64, keyB64 string
	var created, pw int64
	var iter int
	err := s.db.QueryRow(`SELECT name, role, salt, key, iterations, created_at, password_at FROM accounts LIMIT 1`).
		Scan(&a.Name, &a.Role, &saltB64, &keyB64, &iter, &created, &pw)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Account{}, false, err
	}
	salt, _ := base64.StdEncoding.DecodeString(saltB64)
	want, _ := base64.StdEncoding.DecodeString(keyB64)
	if !found || iter < 1 || len(salt) == 0 {
		salt, iter, want = make([]byte, 16), accountIterations, nil
	}
	got, err := accountKey(password, salt, iter)
	if err != nil {
		return Account{}, false, err
	}
	if !found || len(want) == 0 || !strings.EqualFold(strings.TrimSpace(name), a.Name) || subtle.ConstantTimeCompare(got, want) != 1 {
		return Account{}, false, nil
	}
	a.CreatedAt, a.PasswordAt = fromNS(created), fromNS(pw)
	return a, true, nil
}
