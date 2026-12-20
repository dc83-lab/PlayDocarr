//go:build linux

package fsops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestHashOwned(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Film (2020).mkv")
	body := []byte("the verified copy")
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	want, err := Identify(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)

	got, err := HashOwned(context.Background(), p, want)
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("equal file: %q %v", got, err)
	}

	other := want
	other.Inode++
	if _, err := HashOwned(context.Background(), p, other); !errors.Is(err, ErrMismatch) {
		t.Fatalf("another identity: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := HashOwned(ctx, p, want); !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped read: %v", err)
	}

	link := filepath.Join(dir, "link.mkv")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if _, err := HashOwned(context.Background(), link, want); !errors.Is(err, ErrMismatch) {
		t.Fatalf("a symlink must not be followed: %v", err)
	}

	if _, err := HashOwned(context.Background(), filepath.Join(dir, "gone.mkv"), want); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a gone name: %v", err)
	}
}
