package swap

// The retention purge's journaled deletion of one hidden name.
//
// The purge is the only deletion the service performs
// (docs/decisions/2026-12-06-retention-purge-open-questions.md). A planner
// outside this package derives each name from finished journal records and
// decides it is eligible; Purge then re-reads the name, journals the plan, and
// removes the name through fsops.UnlinkOwnedName, which checks the folder, the
// file and any kept second name once more through the descriptors it unlinks
// with. A link count is never what allows a removal; a last name that still
// reports another link only delays it to a later run.
//
// Every removed name gets a purge job of its own, so the records of the
// publication and the undo that made the name are never overwritten.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// PurgeKind says what a hidden name the purge may list is.
type PurgeKind string

const (
	// PurgeUndoneCopy is the hidden UndoneName an undo of a keep-both moved
	// the copy to on a root with a no-replace rename.
	PurgeUndoneCopy PurgeKind = "undone_copy"
	// PurgeUndoneCopyLinkOnly is the hidden temp name that keeps the copy's
	// data after a link-only undo unlinked its visible name.
	PurgeUndoneCopyLinkOnly PurgeKind = "undone_copy_link_only"
	// PurgeSecondName is another hidden name of an undone copy, removed while
	// the copy's last name (Keep) stays; that name is purged after it.
	PurgeSecondName PurgeKind = "second_name"
	// PurgeUndoneReplace is the converted file of an undone replace. It goes
	// only while the film's visible name holds the original the undo put back,
	// or the copy of a later replace.
	PurgeUndoneReplace PurgeKind = "undone_replace"
	// PurgeHeldOriginal is an original a replace parked under its retention
	// name. Listed only while heldOriginalUnlinkOn is off; the rules for when
	// it may go are internal/purge/held.go
	// (docs/decisions/2026-12-18-held-original-purge-evidence.md).
	PurgeHeldOriginal PurgeKind = "held_original"
	// PurgeReleasedOriginal is a held original whose deletion a person asked
	// for ("Delete original" on a film kept as both): the copy took the
	// original's name by the journaled exchange, and the original, parked
	// under its retention name, is due at once under the purge's rules.
	PurgeReleasedOriginal PurgeKind = "released_original"
)

// ListOnly reports whether names of this kind are shown but never removed
// while heldOriginalUnlinkOn is off.
func (k PurgeKind) ListOnly() bool {
	return k == PurgeHeldOriginal
}

// heldOriginalUnlinkOn lets Purge act on a PurgeHeldOriginal despite
// ListOnly. On since 1.1 (owner 2026-12-22), together with the planner's own
// switch (internal/purge heldOriginalPurgeOn) and the replace gate
// (docs/decisions/2026-12-18-held-original-purge-evidence.md). A var only so
// the tests can judge it off; nothing else sets it.
var heldOriginalUnlinkOn = true

// HeldOriginalUnlinkOn: Purge acts on held originals.
func HeldOriginalUnlinkOn() bool { return heldOriginalUnlinkOn }

// listOnlyNow reports whether Purge refuses names of kind k as list-only.
func listOnlyNow(k PurgeKind) bool {
	return k.ListOnly() && !(k == PurgeHeldOriginal && heldOriginalUnlinkOn)
}

// holdsOriginal reports whether names of this kind are an original an exchange
// parked: such a name goes only while the film's visible name still holds the
// service's verified copy (PurgeCandidate.Visible).
func (k PurgeKind) holdsOriginal() bool {
	return k == PurgeReleasedOriginal || k == PurgeHeldOriginal
}

// checksVisible reports whether a name of this kind goes only while the
// film's visible name holds the file it is checked against
// (PurgeCandidate.Visible).
func (k PurgeKind) checksVisible() bool {
	return k.holdsOriginal() || k == PurgeUndoneReplace
}

func (k PurgeKind) known() bool {
	switch k {
	case PurgeUndoneCopy, PurgeUndoneCopyLinkOnly, PurgeSecondName, PurgeUndoneReplace, PurgeHeldOriginal, PurgeReleasedOriginal:
		return true
	}
	return false
}

// PurgeCandidate is one name the planner found eligible.
type PurgeCandidate struct {
	Kind PurgeKind
	// Job is the publication or undo job whose name is removed.
	Job string
	// Path is the hidden name to remove.
	Path string
	// Keep, set only for PurgeSecondName, is the copy's other name in the same
	// folder; it must still be the same file when Path goes.
	Keep string
	// Identity is the journaled identity of the file behind the name: the
	// service's copy, or for PurgeReleasedOriginal the original the exchange
	// displaced.
	Identity fsops.Identity
	// Visible and VisibleIdentity, required for an original and for the
	// converted file of an undone replace (there: the original the undo put
	// back, or a later replace's copy; checksVisible) and empty otherwise, are the library name the exchange gave the
	// service's copy and that copy's journaled identity. They are read again
	// immediately before the unlink: if the visible name no longer holds that
	// copy, the original may be the film's only remaining file and is kept.
	Visible         string
	VisibleIdentity fsops.Identity
	// Member is the route of the job whose name is removed, when that job ran
	// on a pool's member disk: every name above is then the disk's, and the
	// purge is refused unless the route's visibility is confirmed.
	Member *MemberRoute
	// By is journaled with the purge: "" for a person's run, the consent an
	// automatic run acts on otherwise.
	By string
	// Recheck, when set, is asked after the long read and before the unlink
	// (a held original: after the full read of its copy, visibleHashCheck,
	// and before the last read of the film's visible name; a renumbered
	// undone copy: between its full hash and the unlink, purge_drift.go): what the name was chosen on and a person may have
	// changed during that read (consent, retention, a report of a problem,
	// the kind's confirmation) is read again. A non-empty answer refuses the
	// purge with nothing removed (ErrPurgeRefused), and says why.
	Recheck func() string
	// Ctx, when set, stops the one long step of a purge, the full read of a
	// renumbered copy (purge_drift.go) or of a held original's copy at the
	// library name (visibleHashCheck), between blocks: the purge is refused
	// with nothing removed and the next run decides again. Nil never stops it.
	Ctx context.Context
}

// ErrNotPurgeable means the candidate is not a name Purge may remove: a
// list-only kind, a malformed name, or a job id that would overwrite another
// record. Nothing was journaled or removed.
var ErrNotPurgeable = errors.New("swap: not a name the purge may remove; nothing journaled, nothing removed")

// ErrPurgeDelayed means the name still reports another link where it should
// be the copy's last name. Link counts read through a pooled filesystem can be
// stale, so this only delays the removal: nothing was journaled or removed,
// and the next run decides again.
var ErrPurgeDelayed = errors.New("swap: the name still reports another link; nothing removed, the next run decides again")

// ErrPurgeRefused means the purge stopped before the unlink without finding a
// different file: the platform cannot remove a name safely, a read or the
// unlink failed, or a run was interrupted. Nothing was removed, and the
// journal record does not block the next run.
var ErrPurgeRefused = errors.New("swap: purge refused; nothing removed")

func (s *Swapper) identifyName(p string) (fsops.Identity, error) {
	do := fsops.Identify
	if s.identify != nil {
		do = s.identify
	}
	id, err := do(s.at(p))
	return id, s.named(err)
}

// identifyHiddenName is the purge's first read of the service's own hidden
// name, and its read of a film's visible name before an original goes: it
// never follows a symlink and never blocks on a FIFO (fsops.IdentifyOwned),
// and a non-regular entry is an fsops.ErrMismatch.
func (s *Swapper) identifyHiddenName(p string) (fsops.Identity, error) {
	do := fsops.IdentifyOwned
	if s.identify != nil {
		do = s.identify
	}
	id, err := do(s.at(p))
	return id, s.named(err)
}

// unlinkName is the checked unlink of base in dir. For an original (visible
// set: the film's visible name in the same folder and its verified copy) the
// unlink also re-reads the visible name as its last step
// (fsops.UnlinkOwnedOriginal).
func (s *Swapper) unlinkName(dir, base string, want fsops.Identity, dirID fsops.DirIdentity, keep, visible string, visibleWant fsops.Identity) (id fsops.Identity, err error) {
	dir = s.dirAt(dir)
	switch {
	case s.unlinkOwned != nil:
		id, err = s.unlinkOwned(dir, base, want, dirID, keep, visible, visibleWant)
	case visible != "":
		id, err = fsops.UnlinkOwnedOriginal(dir, base, want, dirID, visible, visibleWant)
	default:
		id, err = fsops.UnlinkOwnedName(dir, base, want, dirID, keep)
	}
	return id, s.named(err)
}

// purgeCheck returns why c cannot be handed to Purge under job id jobID, or
// "" when its shape is acceptable. It reads nothing from disk.
func purgeCheck(jobID string, c PurgeCandidate) string {
	p := c.Path
	switch {
	case !c.Kind.known():
		return fmt.Sprintf("unknown kind %q", c.Kind)
	case listOnlyNow(c.Kind):
		return fmt.Sprintf("names of kind %s are listed only in this release", c.Kind)
	case jobID == "" || c.Job == "":
		return "the purge and the job whose name it removes both need a job id"
	case jobID == c.Job:
		return "the purge needs its own job id, so the record of job " + c.Job + " is not overwritten"
	case p == "" || !filepath.IsAbs(p) || filepath.Clean(p) != p:
		return fmt.Sprintf("the name %q is not a clean absolute path", p)
	case !strings.HasPrefix(filepath.Base(p), "."):
		return "the name " + p + " is not one of the service's hidden names"
	case c.Kind.holdsOriginal() && !heldOriginalName(p):
		return "the name " + p + " is not a held original's name"
	case !c.Kind.holdsOriginal() && heldOriginalName(p):
		return "the name " + p + " is a held original's name"
	case c.Kind == PurgeSecondName && c.Keep == "":
		return "a second name is removed only while the copy's other name is kept"
	case c.Kind != PurgeSecondName && c.Keep != "":
		return "only a second name is removed with a kept name"
	case c.Kind.checksVisible() && (c.Visible == "" || c.VisibleIdentity == fsops.Identity{}):
		return "this name is removed only while the film's visible name is checked to hold the film"
	case !c.Kind.checksVisible() && (c.Visible != "" || c.VisibleIdentity != fsops.Identity{}):
		return "a name of this kind is removed without a checked visible name"
	}
	if c.Visible != "" {
		v := c.Visible
		switch {
		case filepath.Clean(v) != v || filepath.Dir(v) != filepath.Dir(p):
			return "the visible name " + v + " is not beside " + p
		case v == p || strings.HasPrefix(filepath.Base(v), "."):
			return "the visible name " + v + " is one of the service's hidden names"
		}
	}
	if c.Keep != "" {
		switch {
		case filepath.Clean(c.Keep) != c.Keep || filepath.Dir(c.Keep) != filepath.Dir(p):
			return "the kept name " + c.Keep + " is not beside " + p
		case c.Keep == p:
			return "the kept name is the name to remove"
		}
	}
	return ""
}

// Purge removes the hidden name c.Path under its own job id jobID, journaling
// planned → done, conflict or refused:
//
//   - the name is read first, inside its folder, never following a symlink
//     and never blocking on a FIFO: gone means nothing to do
//     (fsops.ErrNameGone, nothing journaled); a different file, or an entry
//     that is not a regular file (symlink, FIFO, folder), is a conflict; a last name that
//     still reports another link is ErrPurgeDelayed (nothing journaled); a
//     journaled provenance token must be on the file; an undone copy's last
//     name renumbered by a reboot takes the route in purge_drift.go;
//   - the folder's identity is read and journaled with the planned state;
//   - for a held original (PurgeHeldOriginal), the copy at the film's visible
//     name is read whole and must match its journaled full SHA-256: no hash,
//     a read error, another file or another hash is a conflict, a stop
//     (c.Ctx) a refusal (visibleHashCheck);
//   - c.Recheck, when set, reads again what the name was chosen on after the
//     long read (here, or between the full hash and the unlink on the
//     renumbered route): a change refuses the purge;
//   - for an original, the film's visible name is read last and must still
//     hold the verified copy: gone or another file is a conflict
//     (VisibleNotCopy), unreadable a refusal, and the original stays;
//   - fsops.UnlinkOwnedName re-checks folder, file and kept name and unlinks
//     (for an original fsops.UnlinkOwnedOriginal, which reads the film's
//     visible name again through the same folder descriptor as its last step
//     before the unlink: anything but the verified copy is a conflict,
//     VisibleNotCopy); done is written only after the folders of the names
//     are synced;
//   - a name on a pool's member disk (c.Member) goes only after the pool was
//     seen to serve what the job put there, and while it serves every name the
//     purge reads from that disk alone, asked before the long read and again
//     before the unlink: a name on another disk is a conflict (NotOnItsDisk), no
//     answer a refusal. A held original's copy is also read whole through the
//     pool once more.
//
// A conflict says nothing was removed and must stop the run; a refusal leaves
// the next run to decide again.
func (s *Swapper) Purge(jobID string, c PurgeCandidate) (Record, error) {
	if why := purgeCheck(jobID, c); why != "" {
		return Record{}, fmt.Errorf("%w: %s", ErrNotPurgeable, why)
	}
	r := Record{
		JobID: jobID, Op: OpPurge, Purges: c.Job, Kind: c.Kind,
		Path: c.Path, Keep: c.Keep, NewFile: c.Identity, By: c.By, Member: c.Member.place(),
	}
	on, unpin, err := s.onMember(r.Member, c.Path)
	if err != nil {
		return s.notOnMember(r, err, false)
	}
	defer unpin()
	s = on
	if m := c.Member; m != nil && (m.Visibility != VisibilityConfirmed || m.VisibleAt.IsZero()) {
		return s.refusePurge(r, "the pool was not seen to serve the file this job put under the film's name yet")
	}

	at, err := s.identifyHiddenName(c.Path)
	drift := false
	switch {
	case errors.Is(err, fsops.ErrUnsupported):
		return s.refusePurge(r, "this platform cannot remove a name safely")
	case errors.Is(err, fsops.ErrMismatch):
		return s.conflictPurge(r, "the name "+c.Path+" is not the regular file the journal recorded ("+err.Error()+")")
	case errors.Is(err, fs.ErrNotExist):
		if why, moved := s.poolPlaces(r, c.Path, c.Keep, c.Visible); moved {
			return s.conflictPurge(r, why)
		}
		return Record{}, fmt.Errorf("%w: %s", fsops.ErrNameGone, c.Path)
	case err != nil:
		return Record{}, fmt.Errorf("swap: reading %s before the purge: %w; nothing removed", c.Path, err)
	case !at.Same(c.Identity):
		// Strict Same failed. Only the last name of the service's own undone
		// copy, renumbered by a reboot and carrying the journaled token and
		// full hash, may still go (purge_drift.go).
		if why := driftPurgeWhy(c, at); why != "" {
			return s.conflictPurge(r, "the name "+c.Path+" no longer holds the file the journal recorded (not recognised as renumbered: "+why+")")
		}
		drift = true
	case c.Identity.Token != "" && at.Token != c.Identity.Token:
		return s.conflictPurge(r, "the name "+c.Path+" does not carry the provenance token the journal recorded for the copy")
	}
	if c.Keep == "" && at.Links > 1 {
		return Record{}, fmt.Errorf("%w: %s reports %d links", ErrPurgeDelayed, c.Path, at.Links)
	}
	if why, moved := s.poolPlaces(r, c.Path, c.Keep, c.Visible); why != "" {
		return s.stopPurge(r, why, moved)
	}

	dir := filepath.Dir(c.Path)
	dirID, err := s.identifyDir(dir)
	switch {
	case errors.Is(err, fsops.ErrUnsupported):
		return s.refusePurge(r, "this platform cannot remove a name safely")
	case err != nil:
		return Record{}, fmt.Errorf("swap: reading the folder %s before the purge: %w; nothing removed", dir, err)
	}
	r.Dir = &dirID
	if err := s.save(&r, StatePlanned, ""); err != nil {
		return r, err
	}
	if drift {
		return s.purgeRenumbered(r, c, dirID)
	}

	if c.Kind == PurgeHeldOriginal {
		// The copy at the library name is re-proven whole before its original
		// may go (decision 2026-12-18): equal identity is not enough when the
		// original is the only other source of the film.
		switch why, conflict := s.visibleHashCheck(c); {
		case why != "" && conflict:
			return s.conflictPurge(r, why)
		case why != "":
			return s.refusePurge(r, why)
		}
		if why := s.poolCopyCheck(r, c); why != "" {
			return s.refusePurge(r, why)
		}
	}
	if s.Hooks.BeforePurgeUnlink != nil {
		s.Hooks.BeforePurgeUnlink()
	}
	if c.Recheck != nil {
		if why := c.Recheck(); why != "" {
			return s.refusePurge(r, why)
		}
	}
	if why, moved := s.poolPlaces(r, c.Path, c.Keep, c.Visible); why != "" {
		return s.stopPurge(r, why, moved)
	}
	if c.Visible != "" {
		// Last read before the unlink: the exchange that made this original
		// removable is history; what counts is that the film's visible name
		// holds the verified copy now.
		switch why, conflict := s.visibleCopyCheck(c); {
		case why != "" && conflict:
			return s.conflictPurge(r, why)
		case why != "":
			return s.refusePurge(r, why)
		}
	}
	keep, visible := "", ""
	if c.Keep != "" {
		keep = filepath.Base(c.Keep)
	}
	if c.Visible != "" {
		visible = filepath.Base(c.Visible)
	}
	_, err = s.unlinkName(dir, filepath.Base(c.Path), c.Identity, dirID, keep, visible, c.VisibleIdentity)
	switch {
	case err == nil, errors.Is(err, fsops.ErrUnlinkedNotSynced):
		// A failed folder sync inside the unlink is retried by save, which
		// keeps the job open if it fails again; a replay then finds the name
		// gone and ends it done.
		return r, s.save(&r, StateDone, purgeRemovedNote+c.Path)
	case errors.Is(err, fsops.ErrNameGone):
		return r, s.save(&r, StateDone, "the name "+c.Path+" was already gone before the unlink; this run removed nothing")
	case visible != "" && mismatchOf(err, visible):
		return s.conflictPurge(r, c.notVisible()+" ("+err.Error()+")")
	case errors.Is(err, fsops.ErrMismatch), errors.Is(err, fsops.ErrBranches):
		return s.conflictPurge(r, err.Error())
	case errors.Is(err, fsops.ErrUnsupported):
		return s.refusePurge(r, "this platform cannot remove a name safely")
	default:
		return s.refusePurge(r, "the checked unlink failed: "+err.Error())
	}
}

// mismatchOf reports whether err is a failed check of the name base
// (fsops.MismatchError).
func mismatchOf(err error, base string) bool {
	var me *fsops.MismatchError
	return errors.As(err, &me) && me.Name == base
}

// CopyHashNotJournaled and CopyHashMismatch are the plain reasons a held
// original is kept when the copy at the film's library name cannot be
// re-proven by its full SHA-256 (visibleHashCheck).
const (
	CopyHashNotJournaled = "the journal holds no full SHA-256 of the copy at the film's name, so it cannot be re-proven; the original is kept"
	CopyHashMismatch     = "the copy at the film's name no longer matches the full SHA-256 journaled when it was published; the original is kept"
	// CopyUnreadable starts the reason when the copy could not be read whole.
	CopyUnreadable = "the copy at the film's name could not be read whole for its SHA-256"
)

// CopyConflict reports whether a purge conflict's note is about the copy at
// the film's visible name (gone, another file, a different or missing full
// SHA-256, unreadable) rather than about the hidden name the purge would have
// removed: then the original under that hidden name is the good file and
// the person is sent to the copy.
func CopyConflict(note string) bool {
	for _, s := range []string{VisibleNotCopy, CopyHashMismatch, CopyHashNotJournaled, CopyUnreadable} {
		if strings.Contains(note, s) {
			return true
		}
	}
	return false
}

func (s *Swapper) hashName(ctx context.Context, path string, want fsops.Identity) (string, error) {
	do := fsops.HashOwned
	if s.hashVisible != nil {
		do = s.hashVisible
	}
	sum, err := do(ctx, s.at(path), want)
	return sum, s.named(err)
}

// visibleHashCheck reads the copy at the film's visible name c.Visible whole
// and returns "" while its SHA-256 equals the one journaled at publication
// (c.VisibleIdentity.FullHash). Otherwise it returns why the original is
// kept, and whether that is a conflict (no journaled hash, a read error, a
// different file or a different hash: a person decides) or a refusal (the
// read was stopped by c.Ctx, or the platform cannot read identities: the
// next run decides again). It reads, never changes, anything.
func (s *Swapper) visibleHashCheck(c PurgeCandidate) (why string, conflict bool) {
	if c.VisibleIdentity.FullHash == "" {
		return CopyHashNotJournaled + " (" + c.Visible + ")", true
	}
	ctx := c.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	sum, err := s.hashName(ctx, c.Visible, c.VisibleIdentity)
	switch {
	case errors.Is(err, fsops.ErrUnsupported):
		return "this platform cannot remove a name safely", false
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "stopped while the copy " + c.Visible + " was read whole for its SHA-256; the original is kept; the next run decides again", false
	case errors.Is(err, fs.ErrNotExist):
		return VisibleNotCopy + " (" + c.Visible + " is gone)", true
	case errors.Is(err, fsops.ErrMismatch):
		return VisibleNotCopy + " (" + err.Error() + ")", true
	case err != nil:
		return CopyUnreadable + " (" + c.Visible + ": " + err.Error() + "); the original is kept", true
	case sum != c.VisibleIdentity.FullHash:
		return CopyHashMismatch + " (" + c.Visible + ")", true
	}
	return "", false
}

// poolCopyCheck reads the copy of a held original on a member disk whole once
// more, through the pool, and returns why the original stays, or "" when the pool
// serves the verified copy (and off a member disk). What it finds may pass (a
// program holds the old file open), so it only refuses.
func (s *Swapper) poolCopyCheck(r Record, c PurgeCandidate) string {
	if s.pin == nil {
		return ""
	}
	ctx := c.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	shows := fsops.PoolShows
	if s.poolShows != nil {
		shows = func(ctx context.Context, pool, member string, want fsops.Identity) (bool, string) {
			return s.poolShows(ctx, pool, member, want, func() (string, error) { return want.FullHash, nil })
		}
	}
	pool := PoolName(r, c.Visible)
	ok, why := shows(ctx, pool, c.Visible, c.VisibleIdentity)
	switch {
	case ok:
		return ""
	case ctx.Err() != nil:
		return "stopped while the copy " + pool + " was read whole through the pool; the original is kept; the next run decides again"
	}
	return "the pool does not serve the verified copy at " + pool + " (" + why + "); the original is kept; the next run decides again"
}

// VisibleNotCopy is the plain reason a held original is kept when the film's
// visible name no longer holds the verified copy at the moment of the unlink.
const VisibleNotCopy = "the film's visible file is not the verified copy any more; the original is kept"

// VisibleNotFilm is the same for the converted file of an undone replace.
const VisibleNotFilm = "the film's visible file is not the one the undo or a later replace left there; the converted file is kept"

func (c PurgeCandidate) notVisible() string {
	if c.Kind == PurgeUndoneReplace {
		return VisibleNotFilm
	}
	return VisibleNotCopy
}

// visibleCopyCheck reads the film's visible name c.Visible, never through a
// symlink (fsops.IdentifyOwned), and returns "" while it holds the journaled
// copy. Otherwise it returns why the original is kept, and whether that is a
// conflict (the name is gone, is not a regular file or holds another file: a
// person decides) or a refusal (it could not be read: the next run decides
// again). The unlink reads the name once more (fsops.UnlinkOwnedOriginal).
func (s *Swapper) visibleCopyCheck(c PurgeCandidate) (why string, conflict bool) {
	at, err := s.identifyHiddenName(c.Visible)
	switch {
	case errors.Is(err, fsops.ErrUnsupported):
		return "this platform cannot remove a name safely", false
	case errors.Is(err, fs.ErrNotExist):
		return c.notVisible() + " (" + c.Visible + " is gone)", true
	case errors.Is(err, fsops.ErrMismatch):
		return c.notVisible() + " (" + err.Error() + ")", true
	case err != nil:
		return "the film's visible file " + c.Visible + " could not be read (" + err.Error() + "); nothing was removed; the next run decides again", false
	case !at.Same(c.VisibleIdentity):
		return c.notVisible() + " (" + c.Visible + " holds another file)", true
	}
	return "", false
}

// purgeRemovedNote starts the note of a purge that removed its name itself.
const purgeRemovedNote = "removed "

// PurgeRemoved reports whether r is a finished purge whose own unlink removed
// its name, as opposed to one that found the name already gone.
func PurgeRemoved(r Record) bool {
	return r.Op == OpPurge && r.State == StateDone && strings.HasPrefix(r.Note, purgeRemovedNote)
}

// resumePurge finishes a purge an earlier process left open. It never
// performs the unlink: a name already gone ends done; a name still present
// ends refused, and the next run plans it again from scratch, through every
// check of Purge, the renumbered copy's token and full-hash gate included.
func (s *Swapper) resumePurge(r Record) (Record, error) {
	err := s.lstat(r.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return r, s.save(&r, StateDone, "recovered from disk: the name "+r.Path+" is gone")
	case err != nil:
		return s.refusePurge(r, "interrupted, and the name could not be checked ("+err.Error()+"); the replay removed nothing; the next run decides again")
	}
	return s.refusePurge(r, "interrupted before the unlink; nothing removed; the next run decides again")
}

// saveUnmoved journals an outcome reached without removing or renaming
// anything (a purge's, or a resumed replace's: untouched).
// Unlike save it syncs no folder: no name changed, and a failing sync must
// not turn a refusal into an open job that a replay would read as removed.
func (s *Swapper) saveUnmoved(r *Record, st State, note string) error {
	r.State, r.Note = st, note
	if s.Now != nil {
		r.UpdatedAt = s.Now()
	} else {
		r.UpdatedAt = time.Now()
	}
	return s.Journal.Save(*r)
}

// stopPurge ends a purge poolPlaces stopped: a conflict when a name moved to
// another disk, a refusal when the pool gave no answer.
func (s *Swapper) stopPurge(r Record, why string, moved bool) (Record, error) {
	if moved {
		return s.conflictPurge(r, why)
	}
	return s.refusePurge(r, why)
}

func (s *Swapper) refusePurge(r Record, why string) (Record, error) {
	note := why
	if !strings.Contains(note, "nothing removed") {
		note += "; nothing removed"
	}
	if err := s.saveUnmoved(&r, StateRefused, note); err != nil {
		return r, errors.Join(fmt.Errorf("%w: %s", ErrPurgeRefused, note), err)
	}
	return r, fmt.Errorf("%w: %s", ErrPurgeRefused, note)
}

func (s *Swapper) conflictPurge(r Record, why string) (Record, error) {
	note := why
	if !strings.Contains(note, "nothing removed") {
		note += "; nothing removed"
	}
	note += "; a person decides before any purge of this file"
	if err := s.saveUnmoved(&r, StateConflict, note); err != nil {
		return r, errors.Join(fmt.Errorf("%w: %s", ErrConflict, note), err)
	}
	return r, fmt.Errorf("%w: %s", ErrConflict, note)
}
