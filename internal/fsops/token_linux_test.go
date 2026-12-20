//go:build linux

package fsops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// tokenFile is a fresh file in a temporary folder, open for writing.
func tokenFile(t *testing.T) (string, *os.File) {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".F.mkv.j1.dpd-partial")
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return p, f
}

// WriteToken creates the attribute by its name through the file's descriptor,
// never replacing one, and reads it back the same way.
func TestWriteTokenUsesTheDescriptor(t *testing.T) {
	_, f := tokenFile(t)
	var setFd, getFd int
	var setAttr, getAttr string
	var setFlags int
	var stored []byte
	oldSet, oldGet := setxattrFd, getxattrFd
	t.Cleanup(func() { setxattrFd, getxattrFd = oldSet, oldGet })
	setxattrFd = func(fd int, attr string, v []byte, flags int) error {
		setFd, setAttr, setFlags, stored = fd, attr, flags, append([]byte(nil), v...)
		return nil
	}
	getxattrFd = func(fd int, attr string) ([]byte, error) {
		getFd, getAttr = fd, attr
		return stored, nil
	}
	tok, err := WriteToken(f)
	if err != nil || tok == "" {
		t.Fatalf("token %q, err %v", tok, err)
	}
	if setFd != int(f.Fd()) || getFd != setFd || setAttr != TokenAttr || getAttr != TokenAttr || setFlags != xattrCreate {
		t.Fatalf("set fd %d %q flags %d, get fd %d %q", setFd, setAttr, setFlags, getFd, getAttr)
	}
}

func TestWriteTokenUnsupportedLeavesItEmpty(t *testing.T) {
	_, f := tokenFile(t)
	old := setxattrFd
	t.Cleanup(func() { setxattrFd = old })
	setxattrFd = func(int, string, []byte, int) error {
		return &os.SyscallError{Syscall: "fsetxattr", Err: syscall.EOPNOTSUPP}
	}
	if tok, err := WriteToken(f); tok != "" || !errors.Is(err, syscall.EOPNOTSUPP) {
		t.Fatalf("token %q, err %v", tok, err)
	}
}

// On a real filesystem the token is read into the file's identity, through
// any of its names, and Rebind refuses a renumbered file without it.
func TestTokenOnARealFile(t *testing.T) {
	p, f := tokenFile(t)
	if _, err := f.WriteString("copy"); err != nil {
		t.Fatal(err)
	}
	tok, err := WriteToken(f)
	if err != nil {
		t.Skipf("this filesystem keeps no user attributes: %v", err)
	}
	id, err := Identify(p)
	if err != nil || id.Token != tok {
		t.Fatalf("identity token %q, want %q (%v)", id.Token, tok, err)
	}
	second := p + ".second"
	if err := os.Link(p, second); err != nil {
		t.Fatal(err)
	}
	if id2, err := IdentifyOwned(second); err != nil || id2.Token != tok {
		t.Fatalf("second name's token %q (%v)", id2.Token, err)
	}
	// A second token is never written over the first.
	if _, err := WriteToken(f); err == nil {
		t.Fatal("a second token replaced the first")
	}
	journaled := id
	journaled.Device += 16
	if _, ok, why := Rebind(journaled, p); !ok {
		t.Fatalf("a renumbered file with its token was refused: %s", why)
	}
	if err := syscall.Setxattr(p, TokenAttr, []byte("another token"), 0); err != nil {
		t.Fatal(err)
	}
	if _, ok, why := Rebind(journaled, p); ok || !strings.Contains(why, "is not the journaled one") {
		t.Fatalf("a renumbered file with another token: %v %q", ok, why)
	}
	if err := syscall.Removexattr(p, TokenAttr); err != nil {
		t.Fatal(err)
	}
	if live, err := Identify(p); err != nil || live.Token != "" {
		t.Fatalf("token after removal %q (%v)", live.Token, err)
	}
	if _, ok, why := Rebind(journaled, p); ok || !strings.Contains(why, "carries no provenance token") {
		t.Fatalf("a renumbered file without its token: %v %q", ok, why)
	}
}
