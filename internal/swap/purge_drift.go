package swap

// The purge of an undone copy's last name after a reboot renumbered it
// (docs/decisions/2026-12-16-file-identity-across-reboots.md, conditions 4-5).
//
// Identity.Same stays strict. When it fails on the purge's first read, the
// name may still go only when every one of these holds:
//
//   - it is the last name of an undone copy (PurgeUndoneCopy or
//     PurgeUndoneCopyLinkOnly; never a second name, never an original);
//   - its file name is one the service derives for the copy's own job, which
//     carries the fix id (CarriesJob);
//   - the journal holds the copy's provenance token and full SHA-256
//     (fsops.DriftEvidence): copies journaled before them, and roots without
//     extended attributes, stay strict;
//   - the live file passes fsops.DriftCheck: only device and/or inode differ,
//     the journaled token is on it;
//   - the rebind is audited (Swapper.Audit), on this purge's own record,
//     before the unlink;
//   - fsops.UnlinkOwnedReboundChecked then checks, on one descriptor, the
//     token and the full hash once more, asks the candidate's Recheck (a
//     change refuses the purge, nothing removed), runs the branch guard and
//     re-reads the name right before the unlink.
//
// Anything else is a conflict and nothing is touched. A purge interrupted
// here is never resumed by an unlink (resumePurge): the next run plans it
// again and it passes this same gate from its first read.

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// partialSuffix is the end of a fix's partial name (internal/fix.PartialSuffix:
// `.<name>.<job>.dpd-partial`); the purge package's tests hold the two equal.
const partialSuffix = ".dpd-partial"

// stepPurgeRenumbered is what a purge's rebind recognises the copy for. It
// is audited before the full SHA-256 is read: whether that matched is the
// outcome note's.
const stepPurgeRenumbered = "retention purge of an undone copy's last name after a reboot renumbered it: token and sampled bytes equal; the full SHA-256 is compared next, on the unlink's own descriptor"

// CarriesJob reports whether path's file name is one the service derives for
// the copy of job (a fix id and its attempt): the hidden name an undo gives
// it (UndoneName) or the partial name the fix wrote it under. Only such a
// name may be purged after a renumbering.
func CarriesJob(path, job string) bool {
	base := filepath.Base(path)
	if job == "" || !strings.HasPrefix(base, ".") || strings.ContainsAny(job, "/\x00") {
		return false
	}
	return strings.HasSuffix(base, ".dpd-undone-"+job) || strings.HasSuffix(base, "."+job+partialSuffix)
}

// driftPurgeWhy returns why the candidate c, whose name failed the strict
// check with the live identity at, may not be purged as a renumbered copy, or
// "" when it may go on to the audited, descriptor-checked unlink.
func driftPurgeWhy(c PurgeCandidate, at fsops.Identity) string {
	switch {
	case c.Member != nil:
		return onlyStrictOnMember
	case c.Kind != PurgeUndoneCopy && c.Kind != PurgeUndoneCopyLinkOnly:
		return "only the last name of an undone copy is ever recognised after a renumbering, not a " + string(c.Kind)
	case c.Keep != "":
		return "a second name is removed only while it is the very file the journal recorded"
	case !CarriesJob(c.Path, c.Job):
		return "the name does not carry the service's name for job " + c.Job
	}
	return fsops.DriftCheck(c.Identity, at)
}

func (s *Swapper) unlinkRenumbered(ctx context.Context, dir, base string, journaled fsops.Identity, dirID fsops.DirIdentity, recheck func() string) (fsops.Identity, error) {
	if s.unlinkRebound != nil {
		return s.unlinkRebound(ctx, dir, base, journaled, dirID, recheck)
	}
	return fsops.UnlinkOwnedReboundChecked(ctx, dir, base, journaled, dirID, recheck)
}

// purgeRenumbered finishes a purge whose planned record r is saved and whose
// first read passed driftPurgeWhy: it audits the rebind, then removes the name
// through fsops.UnlinkOwnedRebound. The outcome goes into the audit note and
// the journal.
func (s *Swapper) purgeRenumbered(r Record, c PurgeCandidate, dirID fsops.DirIdentity) (Record, error) {
	n, ok, why, err := s.rebind(&r, stepPurgeRenumbered, c.Path, c.Identity)
	if err != nil {
		return r, err
	}
	if !ok {
		return s.conflictPurge(r, "the name "+c.Path+" no longer holds the file the journal recorded (not recognised as renumbered: "+why+")")
	}
	notes := []RebindNote{n}
	if s.Hooks.BeforePurgeUnlink != nil {
		s.Hooks.BeforePurgeUnlink()
	}
	ctx := c.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// The candidate's re-check is asked between the full read and the
	// unlink, as on the main route (PurgeCandidate.Recheck).
	rechecked := ""
	var recheck func() string
	if c.Recheck != nil {
		recheck = func() string {
			rechecked = c.Recheck()
			return rechecked
		}
	}
	_, err = s.unlinkRenumbered(ctx, filepath.Dir(c.Path), filepath.Base(c.Path), c.Identity, dirID, recheck)
	switch {
	case errors.Is(err, fsops.ErrRechecked):
		s.auditOutcome(&r, notes, "not removed: "+rechecked)
		return s.refusePurge(r, rechecked)
	case err == nil, errors.Is(err, fsops.ErrUnlinkedNotSynced):
		s.auditOutcome(&r, notes, "removed")
		return r, s.save(&r, StateDone, purgeRemovedNote+c.Path+"; "+renumbered(n)+", provenance token and full SHA-256 equal")
	case errors.Is(err, fsops.ErrNameGone):
		s.auditOutcome(&r, notes, "not removed: the name was already gone")
		return r, s.save(&r, StateDone, "the name "+c.Path+" was already gone before the unlink; this run removed nothing")
	case errors.Is(err, fsops.ErrMismatch), errors.Is(err, fsops.ErrBranches):
		s.auditOutcome(&r, notes, "conflict: "+err.Error())
		return s.conflictPurge(r, err.Error())
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// Stopped during the full read (a stop, or playback): nothing was
		// removed, and the next run reads the copy again from the start.
		s.auditOutcome(&r, notes, "not removed: stopped during the full read")
		return s.refusePurge(r, "stopped while the copy was read whole for its SHA-256; nothing removed, the next run decides again")
	case errors.Is(err, fsops.ErrUnsupported):
		s.auditOutcome(&r, notes, "refused: this platform cannot remove a name safely")
		return s.refusePurge(r, "this platform cannot remove a name safely")
	default:
		s.auditOutcome(&r, notes, "refused: "+err.Error())
		return s.refusePurge(r, "the checked unlink failed: "+err.Error())
	}
}
