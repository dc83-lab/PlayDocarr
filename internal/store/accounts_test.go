package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The password is kept only as a salted PBKDF2 key: never as typed, and two
// accounts with one password do not share a key.
func TestAccountKeepsNoPassword(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, ok, err := s.Account(); err != nil || ok {
		t.Fatalf("account before any: %v %v", ok, err)
	}
	if _, ok, err := s.CheckAccount("Ann", "correct horse"); err != nil || ok {
		t.Fatalf("check without an account: %v %v", ok, err)
	}
	for _, bad := range []string{"short", strings.Repeat("x", AccountPasswordMax+1)} {
		if _, err := s.SetAccount("Ann", bad, time.Now()); err != ErrAccountPassword {
			t.Fatalf("password of %d characters: %v", len(bad), err)
		}
	}
	if _, err := s.SetAccount("Ann!", "correct horse", time.Now()); err != ErrAccountName {
		t.Fatalf("bad name: %v", err)
	}
	at := time.Unix(1000, 0)
	if _, err := s.SetAccount("Ann", "correct horse", at); err != nil {
		t.Fatal(err)
	}
	var key1, salt1 string
	var iter int
	if err := s.db.QueryRow(`SELECT key, salt, iterations FROM accounts`).Scan(&key1, &salt1, &iter); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(key1+salt1, "correct horse") || iter != accountIterations {
		t.Fatalf("stored %q %q %d", key1, salt1, iter)
	}
	a, ok, err := s.CheckAccount("ANN", "correct horse")
	if err != nil || !ok || a.Name != "Ann" || !a.PasswordAt.Equal(at) {
		t.Fatalf("check: %+v %v %v", a, ok, err)
	}
	if _, ok, _ := s.CheckAccount("Ann", "correct horsE"); ok {
		t.Fatal("wrong password accepted")
	}
	// Setting the same password again makes a new salt and key; one row only.
	if _, err := s.SetAccount("Bob", "correct horse", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var key2 string
	var n int
	s.db.QueryRow(`SELECT key, (SELECT COUNT(*) FROM accounts) FROM accounts`).Scan(&key2, &n)
	if key2 == key1 || n != 1 {
		t.Fatalf("second key same as first: %v, rows %d", key2 == key1, n)
	}
	if _, ok, _ := s.CheckAccount("Ann", "correct horse"); ok {
		t.Fatal("replaced account still signs in")
	}
}
