package swap

// A replace on a mergerfs pool through the member disk that holds the file
// (docs/decisions/2026-12-18-replace-via-member-disk.md, conditions 4-5).
//
// The job is an ordinary one whose names and identities are the disk's. Two
// things differ. Every system call reaches its name through one descriptor of
// the disk's folder, pinned when the job is entered and checked against the
// folder the journal recorded, so a folder renamed or replaced meanwhile
// cannot redirect it. And the pool is asked, never written through: right
// before the exchange it must serve both names from this disk and no other.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// Visibility says whether the pool was seen to serve the new file yet.
type Visibility string

const (
	VisibilityPending   Visibility = "pending"
	VisibilityConfirmed Visibility = "confirmed"
	// VisibilitySuperseded: the film's name on the disk held another file
	// before the pool was seen to serve this job's (an upgrade, say). It is
	// final, and never counts as confirmed.
	VisibilitySuperseded Visibility = "superseded"
)

// MemberRoute is the pool side of a job that runs on a member disk. The
// record's own names and identities are the disk's; a pool identity is never
// compared with one of them.
type MemberRoute struct {
	PoolDir string `json:"pool_dir"` // the film's folder through the pool
	Branch  string `json:"branch"`   // the disk's top folder, as the pool lists it
	// DirID is the film's folder on the disk when the job was planned.
	DirID        fsops.DirIdentity `json:"dir_id"`
	PoolOriginal fsops.Identity    `json:"pool_original"` // the original, read through the pool

	// Visibility is empty until the exchange (an undo's exchange back, on the
	// undo's own record) is journaled, then pending until the pool is seen to
	// serve the content now under the library name, or the name holds another
	// file (visible.go). VisibleAt is
	// set once, with confirmed; VisibleReadAt is when the latest full read
	// through the pool began.
	Visibility    Visibility `json:"visibility,omitempty"`
	PendingSince  time.Time  `json:"pending_since,omitzero"`
	VisibleAt     time.Time  `json:"visible_at,omitzero"`
	VisibleNote   string     `json:"visible_note,omitempty"` // why it is still pending
	VisibleReadAt time.Time  `json:"visible_read_at,omitzero"`
}

// place is the route without what one job learned about visibility.
func (m *MemberRoute) place() *MemberRoute {
	if m == nil {
		return nil
	}
	return &MemberRoute{PoolDir: m.PoolDir, Branch: m.Branch, DirID: m.DirID, PoolOriginal: m.PoolOriginal}
}

// check says why the route cannot be that of a job in the disk's folder dir,
// or "". It reads nothing.
func (m *MemberRoute) check(dir string) string {
	clean := func(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }
	switch {
	case !clean(m.PoolDir) || !clean(m.Branch) || !clean(dir):
		return "a folder of the route is not a clean absolute path"
	case m.PoolDir == dir:
		return "the pool's folder is given as the disk's"
	case m.DirID == (fsops.DirIdentity{}):
		return "the disk's folder was not recorded"
	case m.PoolOriginal == (fsops.Identity{}):
		return "the original's identity through the pool was not recorded"
	}
	rel, err := filepath.Rel(m.Branch, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return dir + " is not on the disk " + m.Branch
	}
	if rel != "." && !strings.HasSuffix(m.PoolDir, "/"+rel) {
		return m.PoolDir + " is not the pool's name of " + dir
	}
	return ""
}

// PoolName is how the pool names the file the record calls name: the same
// base in the pool's folder. Without a member route it is name itself.
func PoolName(r Record, name string) string {
	if r.Member == nil || name == "" {
		return name
	}
	return filepath.Join(r.Member.PoolDir, filepath.Base(name))
}

// FolderChanged begins the note of a job on a member disk whose folder there
// is not the one the journal recorded. This run touched nothing.
const FolderChanged = "the film's folder on the pool's disk is not the one the job was planned in"

// NotOnItsDisk begins the reason of a job on a member disk that stops because
// the pool serves one of its names from another disk, or from several; where
// each name is follows. Nothing was touched.
const NotOnItsDisk = "a file of this job is not on the one disk the job put it on"

// PoolPlaces asks guard (fsops.PoolGuard) whether the pool serves each of names,
// as r calls them, from the job's own disk alone. It returns "" when it does,
// otherwise where the pool has each name. moved: the pool answered that a name is
// elsewhere, which a person settles; false means it gave no usable answer, and a
// later try may get one. Empty names are skipped.
func PoolPlaces(r Record, guard func(poolName, memberName string) error, names ...string) (why string, moved bool) {
	var places []string
	failed := false
	for _, name := range names {
		if name == "" {
			continue
		}
		err := guard(PoolName(r, name), name)
		var be *fsops.BranchError
		switch {
		case err == nil:
			places = append(places, PoolName(r, name)+" is on "+r.Member.Branch)
			continue
		case errors.As(err, &be):
			places = append(places, be.Name+": "+be.Reason)
			moved = moved || !be.Uncounted
		default:
			places = append(places, PoolName(r, name)+": "+err.Error())
		}
		failed = true
	}
	at := strings.Join(places, "; ")
	switch {
	case !failed:
		return "", false
	case moved:
		return NotOnItsDisk + ": " + at, true
	}
	return "the pool did not say which disk holds each file of this job: " + at, false
}

// poolPlaces is PoolPlaces for a job on a member disk, whose folder's path must
// still lead to the pinned folder (another folder there counts as moved). Off a
// member disk it returns "".
func (s *Swapper) poolPlaces(r Record, names ...string) (why string, moved bool) {
	if s.pin == nil {
		return "", false
	}
	if err := s.pin.Recheck(); err != nil {
		return FolderChanged + " (" + err.Error() + ")", errors.Is(err, fsops.ErrMismatch)
	}
	guard := fsops.PoolGuard
	if s.poolGuard != nil {
		guard = s.poolGuard
	}
	return PoolPlaces(r, guard, names...)
}

// ServedSince is when the copy of a replace is first known to be what a player
// gets under the film's name: the exchange, or, on a member disk, when the pool
// was seen to serve it. Zero while that is not known.
func ServedSince(r Record) time.Time {
	switch {
	case r.Member == nil:
		return r.ExchangedAt
	case r.ExchangedAt.IsZero() || r.Member.Visibility != VisibilityConfirmed:
		return time.Time{}
	}
	return r.Member.VisibleAt
}

// onlyStrictOnMember is why no job on a member disk is ever rebound.
const onlyStrictOnMember = "a file on a pool's disk is never recognised after a renumbering"

// pinnedFolder is a folder held open (*fsops.PinnedDir).
type pinnedFolder interface {
	ID() fsops.DirIdentity
	Path(base string) string // base inside the folder; "." is the folder
	Recheck() error          // the folder's path still leads to it
}

// onMember returns the Swapper that performs a job of route m in the folder of
// path: s itself without a route, otherwise a copy that reaches every name
// through the pinned folder. The caller calls done when the job returns. An
// error wrapping fsops.ErrMismatch means another folder is there.
func (s *Swapper) onMember(m *MemberRoute, path string) (on *Swapper, done func(), err error) {
	if m == nil {
		return s, func() {}, nil
	}
	dir := filepath.Dir(path)
	if why := m.check(dir); why != "" {
		return nil, nil, fmt.Errorf("swap: the route through the pool's disk: %s", why)
	}
	var pin pinnedFolder
	var unpin func() error
	if s.pinFolder != nil {
		pin, unpin, err = s.pinFolder(dir, m.DirID)
	} else if p, perr := fsops.PinDir(dir, m.DirID); perr != nil {
		err = perr
	} else {
		pin, unpin = p, p.Close
	}
	if err != nil {
		return nil, nil, fmt.Errorf("swap: %w", err)
	}
	c := *s
	c.pin, c.pinDir = pin, dir
	return &c, func() { _ = unpin() }, nil
}

// notOnMember ends a job that could not enter its folder on the disk with
// err. Another folder there is a journaled conflict; any other failure
// journals nothing, and the caller tries again. began: the job was journaled
// by an earlier run, which may have moved files. For such a job a folder that is
// not there at all decides nothing either: one disk of the pool may be mounted
// later than the pool, so the job stays open for the next start.
func (s *Swapper) notOnMember(r Record, err error, began bool) (Record, error) {
	var mm *fsops.MismatchError
	absent := errors.As(err, &mm) && mm.Absent
	if !errors.Is(err, fsops.ErrMismatch) || began && absent {
		if began {
			return r, err
		}
		return Record{}, err
	}
	r.Untouched = !began
	note := FolderChanged + " (" + err.Error() + "); nothing was touched"
	if began && opOf(r) == OpReplace {
		r.OriginalAt, r.OriginalUnsure = "", true
		note += "; in the job's own folder the original is at " + r.Path + ", " + r.Converted + " or " + r.Retention
	}
	return s.untouched(r, note)
}

// memberCheck runs right before the exchange on a member disk and says why it
// must not happen, or "": the folder's path still leads to the pinned folder,
// the pool serves both names from this disk alone, the copy has one name and
// carries the token it was claimed with, and both names still hold their
// files. conflict: the library or the copy changed, as in replaceCheck. Off a
// member disk it passes.
func (s *Swapper) memberCheck(r Record) (why string, conflict bool) {
	if s.pin == nil {
		return "", false
	}
	if why, _ := s.poolPlaces(r, r.Path, r.Converted); why != "" {
		return why + "; nothing was renamed", false
	}
	// The identities are read last: nothing but the exchange comes after.
	if why, conflict := s.replaceCheck(r.Path, r.Converted, r.Original, r.NewFile); why != "" {
		return why, conflict
	}
	cp, err := s.identifyName(r.Converted)
	switch {
	case err != nil:
		return "the copy could not be read: " + err.Error() + "; nothing was renamed", false
	case !cp.Same(r.NewFile), r.NewFile.Token == "", cp.Token != r.NewFile.Token:
		return CopyNotVerified + " (" + r.Converted + " does not carry the token it was written with)", true
	case cp.Links != 1:
		return fmt.Sprintf("the copy has %d names on the disk, want one; nothing was renamed", cp.Links), false
	}
	return "", false
}

// startVisibility marks a replace or its undo on a member disk, about to be
// journaled as exchanged at the time at, as not yet seen through the pool. The route is
// copied: records already handed out share it.
func startVisibility(r *Record, at time.Time) {
	if r.Member == nil || r.Member.Visibility != "" {
		return
	}
	m := *r.Member
	m.Visibility, m.PendingSince = VisibilityPending, at
	r.Member = &m
}

// at is the path a system call uses for name: name itself, or, on a member
// disk, the same name inside the pinned folder. A name outside that folder
// gets a path that never exists; no name stays none.
func (s *Swapper) at(name string) string {
	if s.pin == nil || name == "" {
		return name
	}
	if filepath.Dir(name) != s.pinDir {
		return s.pin.Path("")
	}
	return s.pin.Path(filepath.Base(name))
}

// dirAt is at for a folder.
func (s *Swapper) dirAt(dir string) string {
	if s.pin == nil {
		return dir
	}
	if dir != s.pinDir {
		return s.pin.Path("")
	}
	return s.pin.Path(".")
}

// named makes the text of err, from a call on a pinned path, name the folder a
// person knows. What err is stays the same.
func (s *Swapper) named(err error) error {
	if err == nil || s.pin == nil {
		return err
	}
	return &pinnedError{err: err, via: filepath.Dir(s.pin.Path("x")) + "/", dir: s.pinDir + "/"}
}

type pinnedError struct {
	err      error
	via, dir string
}

func (e *pinnedError) Error() string { return strings.ReplaceAll(e.err.Error(), e.via, e.dir) }
func (e *pinnedError) Unwrap() error { return e.err }

func (s *Swapper) lstat(name string) error {
	_, err := os.Lstat(s.at(name))
	return s.named(err)
}

func (s *Swapper) identifyDir(dir string) (fsops.DirIdentity, error) {
	if s.pin != nil {
		return s.pin.ID(), nil
	}
	return fsops.IdentifyDir(dir)
}

func (s *Swapper) syncDir(dir string) error { return s.named(syncDir(s.dirAt(dir))) }

// ReplaceOnMember is Replace on the disk of a mergerfs pool: path, converted
// and both identities are the disk's, route says where the pool has them. On
// top of Replace's checks the folder must be the route's, verified must carry
// its token and full SHA-256 (without them the pool's view of the copy could
// never be confirmed), and memberCheck must pass right before the exchange; a
// pool that does not serve both names from this disk alone ends the job
// refused, with nothing renamed. An exchange that follows a side-by-side
// publish is not done here.
func (s *Swapper) ReplaceOnMember(jobID, path, converted string, original, verified fsops.Identity, route MemberRoute) (Record, error) {
	switch {
	case PublicationJob(jobID) != jobID:
		return Record{}, errors.New("swap: a replace after a side-by-side publish does not run on a pool's disk")
	case verified.Token == "" || verified.FullHash == "":
		return Record{}, errors.New("swap: the copy has no provenance token or full SHA-256, so the pool's view of it could not be confirmed")
	}
	return s.replace(jobID, path, converted, original, verified, route.place())
}
