package server

import (
	"fmt"
	"testing"
)

// A Telegram press refused by the server-version gate is a refusal with its
// own code, never a store error.
func TestResolveRefusalNamesAnUntestedServer(t *testing.T) {
	err := fmt.Errorf("approve: %w", &UntestedServerError{Name: "Jellyfin", Version: "12.5.0", Tested: []string{"12.4"}})
	if code, words := resolveRefusal(err); code != RefuseServerVersionUntested || words == "" {
		t.Fatalf("%q %q", code, words)
	}
}
