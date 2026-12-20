package fix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// Claim is a partial file this job created. The muxer is handed its path
// right after the claim; nothing else may ever pass an existing partial to a
// writer. That closes the retry hazard the council raised (2026-11-21, D2):
// after a link(2) publish the partial name is a second name of the published
// copy, so writing to it again would change a published file. A retry gets
// a fresh attempt name, and the O_EXCL claim fails on any name that exists.
type Claim struct {
	Path     string
	dev, ino uint64
	// Token is the hex of the provenance token written to the partial
	// (fsops.TokenAttr); "" where the filesystem keeps no user attributes or
	// the token did not read back, and TokenErr then says why.
	Token    string
	TokenErr error

	// at is the name the service itself opens, reads and removes: Path, or
	// for a member job Path's name inside the pinned folder. pin and pool are
	// set for a member job only (claimMember): the folder, and the partial's
	// name through the pool.
	at   string
	pin  PinnedFolder
	pool string
}

// Threat model: the partial's name carries the job id, which no other
// process can predict, and its identity (device, inode, single link) is
// checked again just before publish. A process that already has write access
// to the library folder can still race that last check and swap the file;
// such a process could damage the library directly, so this is out of scope.
// A swapped file never replaces anything: publish still refuses to overwrite.

// ErrClaimChanged means the partial is no longer the file this job created
// (replaced, linked elsewhere or turned into something else); the job stops.
var ErrClaimChanged = errors.New("fix: the partial file is no longer the one this job created")

// ClaimPartial creates path, which must not exist, as an empty regular file
// and remembers its identity. perm is applied as given (umask aside). The new
// file gets a provenance token through its descriptor (fsops.WriteToken), so
// that a later rebind can recognise the copy by the bytes the service wrote;
// a filesystem without user attributes, or a token that does not read back,
// leaves Token empty and the claim goes on.
func ClaimPartial(path string, perm os.FileMode) (Claim, error) {
	return claimAt(path, path, perm)
}

// claimAt is ClaimPartial of path, reached by the name at.
func claimAt(path, at string, perm os.FileMode) (Claim, error) {
	f, err := os.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, perm)
	if err != nil {
		return Claim{}, fmt.Errorf("claim %s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Claim{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() || fi.Size() != 0 || st.Nlink != 1 {
		return Claim{}, fmt.Errorf("claim %s: %w", path, ErrClaimChanged)
	}
	c := Claim{Path: path, at: at, dev: uint64(st.Dev), ino: uint64(st.Ino)} //nolint:unconvert
	c.Token, c.TokenErr = writeToken(f)
	return c, nil
}

// writeToken is fsops.WriteToken; a test seam.
var writeToken = fsops.WriteToken

// tokenWarned holds the filesystems (by device) on which a missing token was
// logged already: once per filesystem, not once per copy.
var tokenWarned sync.Map

// warnNoToken logs, once per filesystem, that a copy got no provenance token.
func (c Claim) warnNoToken(logf func(string, ...any)) {
	if c.TokenErr == nil || logf == nil {
		return
	}
	if _, seen := tokenWarned.LoadOrStore(c.dev, true); seen {
		return
	}
	logf("fixes: copies in %s get no provenance token (%s): %v; a copy renumbered by a reboot is then recognised without it",
		filepath.Dir(c.Path), fsops.TokenAttr, c.TokenErr)
}

// hashStream is fsops.HashStream; a test seam.
var hashStream = fsops.HashStream

// fullHash reads the claimed file whole, in one sequential read through one
// descriptor opened without following a link, and returns the hex of its
// SHA-256 (fsops.Identity.FullHash). A descriptor that is not the claimed
// regular file wraps ErrClaimChanged; a read error wraps ErrNotVerified (the
// copy cannot be vouched for, as after a failed check); a stop returns ctx's
// error.
func (c Claim) fullHash(ctx context.Context) (string, error) {
	f, err := os.OpenFile(c.at, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", fmt.Errorf("%w: opening the copy for its SHA-256: %v", ErrNotVerified, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("%w: reading the copy for its SHA-256: %v", ErrNotVerified, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() || uint64(st.Dev) != c.dev || uint64(st.Ino) != c.ino { //nolint:unconvert
		return "", fmt.Errorf("%s: %w", c.Path, ErrClaimChanged)
	}
	sum, err := hashStream(ctx, f)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return "", cerr
		}
		return "", fmt.Errorf("%w: reading the copy whole for its SHA-256: %v", ErrNotVerified, err)
	}
	return sum, nil
}

// Check confirms the path still names the claimed file, as a regular file
// with exactly one name. Run it before handing the path to the muxer, after
// the muxer exits and before verification and publishing. For a member job it
// also confirms that the folder's path still leads to the pinned folder, so
// the tools' path and the service's name the same file.
func (c Claim) Check() error {
	if c.pin != nil {
		if err := c.pin.Recheck(); err != nil {
			return fmt.Errorf("%s: %w", c.Path, err)
		}
	}
	fi, err := os.Lstat(c.at)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrClaimChanged, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() || uint64(st.Dev) != c.dev || uint64(st.Ino) != c.ino || st.Nlink != 1 { //nolint:unconvert
		return fmt.Errorf("%s: %w", c.Path, ErrClaimChanged)
	}
	return nil
}

// PartialLeftError is joined into an attempt's error when its partial could
// not be discarded and stays on disk: Path is the partial, Err why (an error
// wrapping fsops.ErrBranches when the mergerfs branch guard refused,
// ErrClaimChanged when it is no longer the claimed single-name file).
type PartialLeftError struct {
	Path string
	Err  error
}

func (e *PartialLeftError) Error() string { return "fix: partial left in place: " + e.Err.Error() }

// Unwrap returns why the partial stayed.
func (e *PartialLeftError) Unwrap() error { return e.Err }

// checkUnlinkBranches is fsops.CheckUnlinkBranches; a test seam.
var checkUnlinkBranches = fsops.CheckUnlinkBranches

// DiscardLeftover removes the partial an interrupted attempt left at path,
// only while it is a regular file with a single name (a partial that became
// a published copy's second name has two). It reports whether it removed one.
// On a mergerfs pool the branch guard runs first; the single-name check runs
// again after it, so that check is the last thing before the unlink.
func DiscardLeftover(path string) (bool, error) {
	if exists, err := singleNamePartial(path); !exists || err != nil {
		return false, err
	}
	// On a mergerfs pool the name must sit on one member disk, or the unlink
	// would also remove a file of the same name on another disk.
	if err := checkUnlinkBranches(path); err != nil {
		return false, err
	}
	if exists, err := singleNamePartial(path); !exists || err != nil {
		return false, err
	}
	return true, os.Remove(path)
}

// singleNamePartial reads path by lstat: false without an error when nothing
// is there, an error wrapping ErrClaimChanged when it is not a regular file
// with a single name.
func singleNamePartial(path string) (bool, error) {
	fi, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() || st.Nlink != 1 {
		return false, fmt.Errorf("%s: %w", path, ErrClaimChanged)
	}
	return true, nil
}

// Discard removes a partial that failed, only while it is still the claimed
// file with one name: a partial that became a published copy's second name
// is never removed here (that is the retention purge's decision). The branch
// guard runs between two checks of the claim, so a check is the last thing
// before the unlink; refused, the partial stays and the error says why. A
// member job's guard asks the pool (fsops.PoolGuard): its own disk is no pool,
// and the plain guard would let every name there pass.
func (c Claim) Discard() error {
	guard := func() error { return checkUnlinkBranches(c.Path) }
	refused := func(err error) error { return err }
	if c.pin != nil {
		guard = func() error { return poolGuard(c.pool, c.Path) }
		refused = memberConflict
	}
	if err := c.Check(); err != nil {
		return refused(err)
	}
	if err := guard(); err != nil {
		return refused(err)
	}
	if err := c.Check(); err != nil {
		return refused(err)
	}
	return os.Remove(c.at)
}
