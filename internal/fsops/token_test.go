package fsops

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"syscall"
	"testing"
)

// fixedRand makes the token predictable for one test.
func fixedRand(t *testing.T, b byte) []byte {
	t.Helper()
	want := bytes.Repeat([]byte{b}, tokenBytes)
	old := tokenRand
	tokenRand = bytes.NewReader(want)
	t.Cleanup(func() { tokenRand = old })
	return want
}

func TestWriteTokenStoresAndReadsBack(t *testing.T) {
	want := fixedRand(t, 0x5a)
	var stored []byte
	tok, err := writeToken(
		func(v []byte) error { stored = append([]byte(nil), v...); return nil },
		func() ([]byte, error) { return stored, nil },
	)
	if err != nil || tok != hex.EncodeToString(want) || len(tok) != 2*tokenBytes {
		t.Fatalf("token %q, err %v", tok, err)
	}
}

func TestWriteTokenWithoutSupportLeavesItEmpty(t *testing.T) {
	for name, e := range map[string]error{"EOPNOTSUPP": syscall.EOPNOTSUPP, "ENOTSUP": syscall.ENOTSUP, "ENOSYS": syscall.ENOSYS} {
		t.Run(name, func(t *testing.T) {
			fixedRand(t, 1)
			read := false
			tok, err := writeToken(func([]byte) error { return e },
				func() ([]byte, error) { read = true; return nil, nil })
			if tok != "" || !errors.Is(err, e) || read {
				t.Fatalf("token %q, err %v, read back %v", tok, err, read)
			}
		})
	}
}

func TestWriteTokenFailedReadBackLeavesItEmpty(t *testing.T) {
	for name, get := range map[string]func() ([]byte, error){
		"read error": func() ([]byte, error) { return nil, syscall.ENODATA },
		"other bytes": func() ([]byte, error) {
			return bytes.Repeat([]byte{2}, tokenBytes), nil
		},
		"short": func() ([]byte, error) { return []byte{1}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			fixedRand(t, 1)
			tok, err := writeToken(func([]byte) error { return nil }, get)
			if tok != "" || !errors.Is(err, ErrTokenReadBack) {
				t.Fatalf("token %q, err %v", tok, err)
			}
		})
	}
}

func TestTokenOf(t *testing.T) {
	if got := tokenOf(nil, syscall.ENODATA); got != "" {
		t.Fatalf("missing attribute: %q", got)
	}
	if got := tokenOf([]byte{}, nil); got != "" {
		t.Fatalf("empty attribute: %q", got)
	}
	if got := tokenOf([]byte{0xab, 0xcd}, nil); got != "abcd" {
		t.Fatalf("value: %q", got)
	}
}

var journaledToken = strings.Repeat("ab", tokenBytes)

// A journaled token must be on the renumbered file; without one in the
// journal nothing more is checked.
func TestRebindChecksTheToken(t *testing.T) {
	renumbered := journaledCopy
	renumbered.Device, renumbered.Inode = 2065, 91
	for _, tc := range []struct {
		name            string
		journaled, live string
		ok              bool
		why             string
	}{
		{"same token", journaledToken, journaledToken, true, ""},
		{"none journaled, none live", "", "", true, ""},
		{"none journaled, one live", "", journaledToken, true, ""},
		{"wrong token", journaledToken, strings.Repeat("cd", tokenBytes), false, "is not the journaled one"},
		{"missing token", journaledToken, "", false, "carries no provenance token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, live := journaledCopy, renumbered
			j.Token, live.Token = tc.journaled, tc.live
			_, ok, why := rebind(j, "/lib/Film/a.mkv", readAs(live, nil), plainFS)
			if ok != tc.ok || !strings.Contains(why, tc.why) {
				t.Fatalf("got %v %q, want %v %q", ok, why, tc.ok, tc.why)
			}
			if !ok && !strings.Contains(why, TokenAttr) {
				t.Fatalf("the reason does not name the attribute: %q", why)
			}
		})
	}
}

// Same stays strict and ignores the token, so records written before tokens
// existed are judged as before.
func TestSameIgnoresTheToken(t *testing.T) {
	a, b := journaledCopy, journaledCopy
	a.Token = journaledToken
	if !a.Same(b) || !b.Same(a) {
		t.Fatal("Same compares the token")
	}
}
