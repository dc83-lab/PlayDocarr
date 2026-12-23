//go:build !linux

package fsops

import (
	"context"
	"os"
	"time"
)

// The doctor changes library files only on Linux. Other platforms build so
// that the report-only parts and the CLI can be developed anywhere.

func Exchange(a, b string) error               { return ErrUnsupported }
func MoveNoReplace(src, dst string) error      { return ErrUnsupported }
func Identify(path string) (Identity, error)   { return Identity{}, ErrUnsupported }
func UnlinkSecondName(name, keep string) error { return ErrUnsupported }
func IdentifyOwned(path string) (Identity, error) {
	return Identity{}, ErrUnsupported
}
func IdentifyDir(dir string) (DirIdentity, error) {
	return DirIdentity{}, ErrUnsupported
}
func UnlinkOwnedName(dir, base string, want Identity, dirID DirIdentity, keep string) (Identity, error) {
	return Identity{}, ErrUnsupported
}
func UnlinkOwnedOriginal(dir, base string, want Identity, dirID DirIdentity, visible string, visibleWant Identity) (Identity, error) {
	return Identity{}, ErrUnsupported
}
func UnlinkOwnedRebound(_ context.Context, dir, base string, journaled Identity, dirID DirIdentity) (Identity, error) {
	return Identity{}, ErrUnsupported
}
func UnlinkOwnedReboundChecked(_ context.Context, dir, base string, journaled Identity, dirID DirIdentity, recheck func() string) (Identity, error) {
	return Identity{}, ErrUnsupported
}
func HashOwned(_ context.Context, path string, want Identity) (string, error) {
	return "", ErrUnsupported
}

// MountKind needs Linux's mount table.
func MountKind(dir string) (UnionKind, string, error) { return UnionNone, "", ErrUnsupported }

// MemberPaths needs Linux's extended attributes.
func MemberPaths(path string) ([]string, error) { return nil, ErrUnsupported }

// MemberLinks is Linux-only (mergerfs pools); elsewhere it is unsupported.
func MemberLinks(path string) (uint64, error) { return 0, ErrUnsupported }

// CheckUnlinkBranches passes off Linux: the library unlinks above return
// ErrUnsupported here, and the only unlink left (a fix's own partial, during
// development on another platform) has no mergerfs pool beneath it.
func CheckUnlinkBranches(names ...string) error { return nil }

// probeMembers needs Linux's mount table and extended attributes.
func probeMembers(root string, exchangeErr error) *MemberProbe { return nil }

// fsType is informational only; it is not reported off Linux.
func fsType(string) string { return "" }

// WriteToken needs Linux's descriptor-based extended attributes: off Linux a
// claimed partial carries no token.
func WriteToken(f *os.File) (string, error) { return "", ErrUnsupported }

// Rebind needs Linux's identities and mount table.
func Rebind(journaled Identity, path string) (Identity, bool, string) {
	return Identity{}, false, "this platform cannot read a file's identity"
}

// The member-disk reads need Linux's mount table, extended attributes and
// /proc.

func ResolveMember(_ context.Context, poolPath string, cache time.Duration) (MemberFile, error) {
	return MemberFile{}, ErrUnsupported
}
func PoolGuard(poolName, memberName string) error {
	return branchUncounted(poolName, "this platform cannot ask mergerfs")
}
func PoolShows(_ context.Context, poolName, memberName string, want Identity) (bool, string) {
	return false, "this platform cannot read a file's identity"
}
func PoolShowsFile(_ context.Context, poolName, memberName string, want Identity, full func() (string, error)) (bool, string) {
	return false, "this platform cannot read a file's identity"
}
func PoolCachePeriod(poolName string) (time.Duration, error) { return 0, ErrUnsupported }

// PinnedDir cannot be made off Linux: PinDir always fails.
type PinnedDir struct{}

func PinDir(dir string, want DirIdentity) (*PinnedDir, error) { return nil, ErrUnsupported }
func (*PinnedDir) ID() DirIdentity                            { return DirIdentity{} }
func (*PinnedDir) Path(base string) string                    { return "/proc/self/fd/-1/invalid" }
func (*PinnedDir) Recheck() error                             { return ErrUnsupported }
func (*PinnedDir) Close() error                               { return nil }

// Pair cannot be made off Linux: OpenPair always fails.
type Pair struct{}

func OpenPair(dir string, id DirIdentity, original, cp PairFile) (*Pair, error) {
	return nil, ErrUnsupported
}
func (*Pair) Prove(context.Context) error { return ErrUnsupported }
func (*Pair) Original() Identity          { return Identity{} }
func (*Pair) Copy() Identity              { return Identity{} }
func (*Pair) Pin() *PinnedDir             { return &PinnedDir{} }
func (*Pair) Exchange() error             { return ErrUnsupported }
func (*Pair) Exchanged() error            { return ErrUnsupported }
func (*Pair) Close() error                { return nil }

// OwnHandlesUnder cannot tell off Linux, and says so instead of "none".
func OwnHandlesUnder(path string) []string {
	return []string{"unknown: this platform does not list open files"}
}
