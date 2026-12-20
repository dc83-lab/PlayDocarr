package fix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// sha256Hex is the hex SHA-256 of the file at p as it is now.
func sha256Hex(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// The publisher of a keep-both copy is handed the complete copy's SHA-256
// (read whole once, after every check passed, as its own stage between verify
// and publish), so that the journal keeps it with the copy's identity.
func TestRunHandsThePublisherTheCopysFullHash(t *testing.T) {
	f, j := setup(t)
	var got, want string
	j.Publish = func(jobID, partial, final string, verified fsops.Identity) (bool, error) {
		got, want = verified.FullHash, sha256Hex(t, partial)
		if verified != (fsops.Identity{FullHash: verified.FullHash}) {
			t.Errorf("a keep-both publisher got more than the hash: %+v", verified)
		}
		return keepBoth(jobID, partial, final, verified)
	}
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	if got == "" || got != want || got != sha256Hex(t, res.Sibling) {
		t.Fatalf("full hash %q, want %q", got, want)
	}
	names := stageNames(res.Stages)
	if i := slices.Index(names, StageHash); i < 1 || names[i-1] != StageVerify || names[i+1] != StagePublish {
		t.Fatalf("stages %v: hash not between verify and publish", names)
	}
}

// A replace's publisher gets the verified copy's identity with its full hash.
func TestRunReplaceHandsThePublisherTheIdentityWithItsFullHash(t *testing.T) {
	statCopyIdentity(t)
	f, j := setup(t)
	j.Replace = true
	var got fsops.Identity
	var want string
	j.Publish = func(_, partial, _ string, verified fsops.Identity) (bool, error) {
		got, want = verified, sha256Hex(t, partial)
		return false, errors.New("journal: disk full") // nothing journaled: discarded
	}
	if _, err := Run(context.Background(), f, j); err == nil {
		t.Fatal("ran to the end")
	}
	if got.FullHash == "" || got.FullHash != want || got.Inode == 0 || got.SampleHash == "" {
		t.Fatalf("verified %+v, want its identity and hash %q", got, want)
	}
}

// A copy that cannot be read whole fails the fix as a failed check does: it
// is discarded and nothing is published. A stop while it is read is a stop.
func TestRunFailsWhenTheCopyCannotBeHashed(t *testing.T) {
	for name, tc := range map[string]struct {
		read func(ctx context.Context, cancel context.CancelFunc, r io.Reader) (string, error)
		want error
	}{
		"read error": {func(context.Context, context.CancelFunc, io.Reader) (string, error) {
			return "", errors.New("input/output error")
		}, ErrNotVerified},
		"stopped": {func(ctx context.Context, cancel context.CancelFunc, r io.Reader) (string, error) {
			cancel()
			return fsops.HashStream(ctx, r)
		}, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			prev := hashStream
			hashStream = func(ctx context.Context, r io.Reader) (string, error) { return tc.read(ctx, cancel, r) }
			t.Cleanup(func() { hashStream = prev })
			f, j := setup(t)
			j.Publish = func(string, string, string, fsops.Identity) (bool, error) {
				t.Error("published")
				return false, nil
			}
			res, err := Run(ctx, f, j)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("names: %v", names)
			}
			if names := stageNames(res.Stages); names[len(names)-1] != StageHash {
				t.Fatalf("stages %v", names)
			}
		})
	}
}

// The hash is read only from the claimed file: a partial that another file
// took the place of is refused, not hashed.
func TestClaimFullHashRefusesAnotherFile(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/.partial"
	c, err := ClaimPartial(p, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := c.fullHash(context.Background()); err != nil || got != sha256Hex(t, p) {
		t.Fatalf("own file: %q %v", got, err)
	}
	other := dir + "/other" // written while the claimed file exists: never its inode
	if err := os.WriteFile(other, []byte("copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, p); err != nil {
		t.Fatal(err)
	}
	if got, err := c.fullHash(context.Background()); !errors.Is(err, ErrClaimChanged) || got != "" {
		t.Fatalf("another file: %q %v", got, err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"/elsewhere", p); err != nil {
		t.Fatal(err)
	}
	if _, err := c.fullHash(context.Background()); err == nil {
		t.Fatal("followed a link")
	}
}
