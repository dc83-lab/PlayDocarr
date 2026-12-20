package fix

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// stubToken replaces the token writer for one test.
func stubToken(t *testing.T, f func(*os.File) (string, error)) {
	t.Helper()
	old := writeToken
	writeToken = f
	t.Cleanup(func() { writeToken = old })
}

func TestClaimPartialWritesAToken(t *testing.T) {
	var on string
	stubToken(t, func(f *os.File) (string, error) { on = f.Name(); return "ab12", nil })
	p := filepath.Join(t.TempDir(), ".F.mkv.j1.dpd-partial")
	c, err := ClaimPartial(p, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if c.Token != "ab12" || c.TokenErr != nil || on != p {
		t.Fatalf("token %q (%v) written on %q", c.Token, c.TokenErr, on)
	}
}

// A filesystem without user attributes: the claim goes on without a token,
// and the service log says so once per filesystem.
func TestClaimPartialWithoutTokenSupportGoesOn(t *testing.T) {
	stubToken(t, func(*os.File) (string, error) {
		return "", &os.SyscallError{Syscall: "fsetxattr", Err: syscall.EOPNOTSUPP}
	})
	tokenWarned.Clear()
	t.Cleanup(tokenWarned.Clear)
	dir := t.TempDir()
	var logged []string
	logf := func(format string, a ...any) { logged = append(logged, fmt.Sprintf(format, a...)) }
	for i := range 3 {
		c, err := ClaimPartial(filepath.Join(dir, fmt.Sprintf(".F.mkv.j%d.dpd-partial", i)), 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if c.Token != "" || !errors.Is(c.TokenErr, syscall.EOPNOTSUPP) {
			t.Fatalf("token %q, err %v", c.Token, c.TokenErr)
		}
		if err := c.Check(); err != nil {
			t.Fatalf("the claim without a token: %v", err)
		}
		c.warnNoToken(logf)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], fsops.TokenAttr) || !strings.Contains(logged[0], dir) {
		t.Fatalf("want one log line naming the folder and the attribute, got %q", logged)
	}
}

func TestClaimWithATokenLogsNothing(t *testing.T) {
	stubToken(t, func(*os.File) (string, error) { return "ab12", nil })
	c, err := ClaimPartial(filepath.Join(t.TempDir(), ".F.mkv.j1.dpd-partial"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	c.warnNoToken(func(string, ...any) { t.Fatal("logged a claim that has its token") })
}
