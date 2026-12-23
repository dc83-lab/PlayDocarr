// Package swap publishes a converted file into a library without ever
// overwriting a name.
//
// Two publications exist. Replace puts the converted file under the
// original's name and keeps the original beside it under a retention name;
// it needs an atomic exchange. KeepBoth publishes the converted file as a
// sibling and leaves the original untouched. Both are journaled, and both can
// be undone while the files they placed still hold their names (undo.go).
// The retention purge removes the hidden names undos leave, one journaled job
// per name (purge.go); it is the only deletion.
//
// The failure this package is built around: between "the original was
// checked" and "the new file took its name", another program (a download
// manager importing an upgrade, the user) may put a different file under that
// name. A rename-over would destroy that file and report success. Here the
// displaced file is examined after the exchange, and if it is not the planned
// original the exchange is reversed. The same holds for the other name: the
// file the exchange published is examined too, and if it is not the verified
// copy the exchange is reversed. A restart is too late for that second
// reversal: an unknown file it finds under the library name may be a later
// import, so it moves nothing.
package swap

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// ErrConflict means the library changed under the job. Nothing was lost; the
// converted file was set aside. The caller must stop the batch and must not
// purge anything until a human or a fresh plan resolves it.
var ErrConflict = errors.New("swap: the file changed since the plan was made")

// State is a journal position. Every transition is written before the step
// that follows it is attempted, so an interrupted job can be resumed by
// looking at the journal and at the disk.
type State string

const (
	StatePlanned   State = "planned"   // identities recorded, nothing moved
	StateExchanged State = "exchanged" // converted file is under the library name
	StateDone      State = "done"      // original parked under its retention name
	StateConflict  State = "conflict"  // reversed or refused; a copy never published is quarantined
	StateRefused   State = "refused"   // nothing moved: the filesystem cannot do this step safely
	// StateUnlinking: an undo of a keep-both on a root without a no-replace
	// rename passed every check of the link-only exception and is about to
	// unlink the copy's visible name (undo.go).
	StateUnlinking State = "unlinking"
)

// Op says which publication or undo a record journals. Records written before
// the field existed carry no op and are replaces.
type Op string

const (
	OpReplace      Op = "replace"
	OpKeepBoth     Op = "keep_both"
	OpUndoReplace  Op = "undo_replace"
	OpUndoKeepBoth Op = "undo_keep_both"
	// OpPurge journals the retention purge's removal of one hidden name
	// (purge.go). Each removed name gets a purge job of its own.
	OpPurge Op = "purge"
)

// Record is one journal entry. It is plain data so that any store can keep it.
//
// Field use per op: replace as documented on each field. keep_both: Path is
// the sibling, Converted the temp name, NewFile the published file (on the
// link route, the identity read under the sibling name after the link).
// undo_replace: Path is the library name, Retention the held original,
// Quarantine the hidden name the converted file is moved to. undo_keep_both:
// Path is the sibling, Quarantine its hidden name, Converted the publish's
// temp name (on the link route a second name of the sibling), Source the
// library file the copy was made from. Undo records name the job they undo in
// Undoes. purge: Path is the hidden name removed, NewFile the identity of the
// file behind it (the service's copy; an original only for a released_original,
// whose deletion a person asked for), Purges the
// job whose name it is, Keep a second name of the same file that stays, Kind
// what the name is, Dir the folder as read before the unlink.
type Record struct {
	JobID      string             `json:"job_id"`
	Op         Op                 `json:"op,omitempty"`     // absent on old records: replace
	Undoes     string             `json:"undoes,omitempty"` // undo ops: the job being undone
	Path       string             `json:"path"`             // the library name
	Converted  string             `json:"converted"`        // temp name, same directory
	Retention  string             `json:"retention"`        // where the original is parked
	Quarantine string             `json:"quarantine"`       // where a refused converted file goes
	Source     string             `json:"source,omitempty"` // undo_keep_both: the copy's original
	Purges     string             `json:"purges,omitempty"` // purge: the job whose name is removed
	Keep       string             `json:"keep,omitempty"`   // purge: a second name of the file that stays
	Kind       PurgeKind          `json:"purge_kind,omitempty"`
	By         string             `json:"by,omitempty"`  // purge: "" for a person's run; an automatic run's consent, or that a person asked to delete the original
	Dir        *fsops.DirIdentity `json:"dir,omitempty"` // purge: the folder the name is removed from
	Original   fsops.Identity     `json:"original"`
	NewFile    fsops.Identity     `json:"new_file"`
	State      State              `json:"state"`
	Note       string             `json:"note,omitempty"`
	// Untouched marks a conflict that changed no name: nothing was moved,
	// linked or removed by the job. An undo of a keep-both sets it where it
	// stops before touching a file, so a later done undo of the same
	// publication supersedes it in the purge planner.
	Untouched bool      `json:"untouched,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`

	// ExchangedAt, on a replace (a replace after seeding included), is when
	// the journal first said the copy is under the library name: set once by
	// the save that records the exchange (or recognises it from disk) and
	// carried unchanged by every later save. It starts the held original's
	// retention clock, except on a pool's member disk (ServedSince). It is never derived from a file's time; a record
	// written before the field existed has none, and the purge then holds its
	// original for a person.
	ExchangedAt time.Time `json:"exchanged_at,omitzero"`

	// OriginalAt and OriginalUnsure: only on a replace that ended in conflict
	// and left, or may have left, its original anywhere but under Path.
	// OriginalAt is the name it was recognised under, Retention or Converted: a
	// hidden name, or, when the copy was published side by side first
	// (besideOriginal), the visible name the copy had before. With
	// OriginalUnsure it was not recognised: it may be at OriginalAt, or, when
	// that is empty, no name is known (OriginalAway).
	OriginalAt     string `json:"original_at,omitempty"`
	OriginalUnsure bool   `json:"original_unsure,omitempty"`

	// Rebinds is the append-only audit of every rebind made for this job
	// (rebind.go): each note is saved before the step acts on the renumbered
	// file, and again with its outcome with the step's next save. Notes are
	// only ever appended; none authorises a later step.
	Rebinds []RebindNote `json:"rebinds,omitempty"`

	// Renumbered is set on a replace after seeding that ran on a proof of both
	// files' whole content, because a reboot gave one or both other numbers
	// (renumbered.go).
	Renumbered *RenumberedEvidence `json:"renumbered,omitempty"`

	// MadeFrom is set on a side-by-side publish of a copy that waits to replace
	// its original: the original as the attempt read it, by the library's name,
	// with the SHA-256 of the bytes the copy was made from (FullHash). Absent when
	// the original was not still from the first read to the publish, and on
	// records written before it existed; it is never filled in later.
	MadeFrom *fsops.Identity `json:"made_from,omitempty"`

	// Member is set on a job that runs on a member disk of a mergerfs pool
	// (member.go): every name and identity above is then the disk's.
	Member *MemberRoute `json:"member,omitempty"`

	// Via is set on a side-by-side publish in a mergerfs pool whose copy was
	// built on the disk that holds the original (besidemember.go), and on its
	// undo: both rename in that folder. Every name and identity above is still
	// the pool's, so a purge and a reader need not know of it.
	Via *DiskFolder `json:"via,omitempty"`
}

// Journal persists records. Save must be durable before it returns.
type Journal interface {
	Save(Record) error
}

// Hooks let tests interleave a concurrent actor at the exact points where a
// real one could strike. They are nil in production.
type Hooks struct {
	BeforeExchange func()
	// AfterExchange runs after the exchange. In a replace the published name
	// has been read by then (at once, so that the read is of what the exchange
	// put there) and the displaced file has not.
	AfterExchange func()
	// BeforeMove runs just before an undo moves a file to its hidden name.
	BeforeMove func()
	// AfterMove runs just after an undo moved a file to its hidden name,
	// before the identity check of the moved file. A crash here leaves
	// whatever was moved under the hidden name.
	AfterMove func()
	// BeforeUnlink runs in the link-only undo after the unlinking state was
	// journaled and before the last check of both names and the unlink.
	BeforeUnlink func()
	// BeforePurgeUnlink runs in Purge after the planned state was journaled
	// and before the checked unlink. A crash here leaves the name in place.
	BeforePurgeUnlink func()
}

// Swapper performs publications. The zero value is not usable; set Journal.
type Swapper struct {
	Journal Journal
	Hooks   Hooks
	Now     func() time.Time

	// MoveNoReplace replaces fsops.MoveNoReplace in tests that need a
	// filesystem without flagged renames: the link-only route. Nil in
	// production. It is exported for the end-to-end tests of other packages
	// (internal/fixqueue's publish → undo → purge on a link-only root).
	MoveNoReplace func(src, dst string) error
	// linkNoReplace replaces fsops.LinkNoReplace in the keep-both publish, for
	// tests that need a filesystem whose links report their own inode. Nil in
	// production.
	linkNoReplace func(src, dst string) error
	// unlinkOwned replaces fsops.UnlinkOwnedName in the purge, and identify
	// replaces fsops.IdentifyOwned in the purge's first read of the name and fsops.Identify in
	// every read of a replace, for tests that need a failing unlink, a stale
	// link count or a platform without identities. Nil in production.
	// It is handed the film's visible name and its verified copy too ("" and
	// zero unless the name is an original), so a test sees what the unlink
	// would re-check.
	unlinkOwned func(dir, base string, want fsops.Identity, dirID fsops.DirIdentity, keep, visible string, visibleWant fsops.Identity) (fsops.Identity, error)
	identify    func(path string) (fsops.Identity, error)
	// unlinkRebound replaces fsops.UnlinkOwnedRebound in the purge of a
	// renumbered copy (purge_drift.go), for tests. Nil in production.
	unlinkRebound func(ctx context.Context, dir, base string, journaled fsops.Identity, dirID fsops.DirIdentity, recheck func() string) (fsops.Identity, error)
	// hashVisible replaces fsops.HashOwned in the purge of a held original
	// (the copy at the library name read whole), for tests on a platform
	// without identities. Nil in production.
	hashVisible func(ctx context.Context, path string, want fsops.Identity) (string, error)
	// unlinkSecond replaces fsops.UnlinkSecondName in the link-only undo, for
	// tests that need its branch guard to refuse. Nil in production.
	unlinkSecond func(name, keep string) error
	// mountKind and memberPaths replace fsops.MountKind and fsops.MemberPaths
	// in the advice of a refused link-only undo (refuseLinkOnly), for tests
	// of a pool. Nil in production.
	mountKind   func(dir string) (fsops.UnionKind, string, error)
	memberPaths func(path string) ([]string, error)
	// exchangeNames replaces fsops.Exchange in a replace, for tests on a
	// platform without an atomic exchange. Nil in production.
	exchangeNames func(a, b string) error
	// pinFolder and poolGuard replace fsops.PinDir and fsops.PoolGuard in a job
	// on a pool's member disk, for tests. Nil in production.
	pinFolder func(dir string, want fsops.DirIdentity) (pinnedFolder, func() error, error)
	poolGuard func(poolName, memberName string) error
	// poolShows and poolCachePeriod replace fsops.PoolShowsFile and
	// fsops.PoolCachePeriod in ConfirmVisible, for tests. Nil in production.
	poolShows       func(ctx context.Context, poolName, memberName string, want fsops.Identity, full func() (string, error)) (bool, string)
	poolCachePeriod func(poolName string) (time.Duration, error)
	// pin, with the path pinDir it was opened at, is the folder every name is
	// reached through: set only on the copy onMember makes for one call.
	pin    pinnedFolder
	pinDir string
	// via is the pinned folder on a pool's disk the publish of a side-by-side
	// copy and its undo rename in, while the names are the pool's: set only on
	// the copy throughDisk makes for one call.
	via pinnedFolder

	// proof and proofNotes are the open files and the audit notes of the
	// renumbered replace in hand: set only on the copy Proof.Replace makes.
	// proofSpent: its one exchange was asked for.
	proof      heldPair
	proofNotes []RebindNote
	proofSpent bool
	// openPair replaces fsops.OpenPair, for tests. Nil in production.
	openPair func(dir string, id fsops.DirIdentity, original, cp fsops.PairFile) (heldPair, pinnedFolder, error)

	// Audit receives every rebind note (rebind.go) for the service log: one
	// before the step a renumbered file is recognised for, one with the
	// outcome after. The durable audit is the job's own journal record
	// (Record.Rebinds). Nil means no rebind is ever made: every identity check
	// stays strict.
	Audit func(RebindNote) error
	// rebindName replaces fsops.Rebind, for tests. Nil in production.
	rebindName func(journaled fsops.Identity, path string) (fsops.Identity, bool, string)
}

func (s *Swapper) exchange(a, b string) error {
	do := fsops.Exchange
	if s.exchangeNames != nil {
		do = s.exchangeNames
	}
	return s.named(do(s.at(a), s.at(b)))
}

func (s *Swapper) move(src, dst string) error {
	do := fsops.MoveNoReplace
	if s.MoveNoReplace != nil {
		do = s.MoveNoReplace
	}
	if s.via != nil {
		return do(s.via.Path(filepath.Base(src)), s.via.Path(filepath.Base(dst)))
	}
	return s.named(do(s.at(src), s.at(dst)))
}

func (s *Swapper) link(src, dst string) error {
	do := fsops.LinkNoReplace
	if s.linkNoReplace != nil {
		do = s.linkNoReplace
	}
	return s.named(do(s.at(src), s.at(dst)))
}

// syncDir makes a directory's names durable (fsops.SyncDir). Tests replace
// it to see which directories are synced, and when.
var syncDir = fsops.SyncDir

// terminal reports whether replay skips a record in this state: nothing will
// ever look at its files again.
func terminal(st State) bool {
	return st == StateDone || st == StateConflict || st == StateRefused
}

// save journals r in state st. Before a terminal state it syncs the
// directories of the record's names: SQLite makes the journal write durable,
// but a rename before it may still be only in memory, and after a power cut
// the disk would come back as before the rename while replay skips the record
// for good. If the sync fails the record keeps its previous, open state (so
// the next start re-checks the disk) and the error is returned.
func (s *Swapper) save(r *Record, st State, note string) error {
	var syncErr error
	if terminal(st) {
		if syncErr = s.syncNames(*r); syncErr != nil {
			if st = r.State; st == "" || terminal(st) {
				st = StatePlanned
			}
			if note != "" {
				note += "; "
			}
			note += "the folder could not be made durable, so the job stays open: " + syncErr.Error()
		}
	}
	r.State, r.Note = st, note
	if s.Now != nil {
		r.UpdatedAt = s.Now()
	} else {
		r.UpdatedAt = time.Now()
	}
	if exchangedNow(*r) && r.ExchangedAt.IsZero() {
		r.ExchangedAt = r.UpdatedAt
	}
	if exchangedNow(*r) || undoneNow(*r) {
		startVisibility(r, r.UpdatedAt)
	}
	if err := s.Journal.Save(*r); err != nil {
		return errors.Join(syncErr, err)
	}
	if syncErr != nil {
		return fmt.Errorf("swap: job %s: %w", r.JobID, syncErr)
	}
	return nil
}

// exchangedNow reports whether r, about to be journaled, records a replace
// whose copy the exchange put under the library name: exchanged, or done
// (parked; a resume may recognise a parked original whose "exchanged" save was
// lost, and that is the first time the journal says the exchange happened).
// An undo never starts the clock.
func exchangedNow(r Record) bool {
	return opOf(r) == OpReplace && (r.State == StateExchanged || r.State == StateDone)
}

// undoneNow reports whether r, about to be journaled, records an undo of a
// replace whose exchange put the original back under the library name.
func undoneNow(r Record) bool {
	return r.Op == OpUndoReplace && (r.State == StateExchanged || r.State == StateDone)
}

// syncNames syncs every directory that holds one of the record's names, each
// once. Publications keep all names in one directory; the set guards a record
// whose names were ever spread over two.
func (s *Swapper) syncNames(r Record) error {
	seen := map[string]bool{}
	for _, p := range []string{r.Path, r.Converted, r.Retention, r.Quarantine, r.Keep} {
		if p == "" {
			continue
		}
		d := filepath.Dir(p)
		if seen[d] {
			continue
		}
		seen[d] = true
		if err := s.syncDir(d); err != nil {
			return err
		}
	}
	if s.via != nil { // the rename was made there, behind the pool's back
		return syncDir(s.via.Path("."))
	}
	return nil
}

// Names derives the sibling names used for one job. All of them live in the
// library file's own directory, so every move stays inside one filesystem.
//
// Each is `.<name>.dpd-original-<job>` (or `.dpd-quarantine-`), with <name> cut
// at its end, on a character boundary, when the whole would be longer than a
// file name may be (as fix.PartialPath cuts the partial's). The answer depends
// on path and jobID alone, so the purge derives the very name the journal
// holds. A name is "" when the job id leaves no room for any of <name>.
func Names(path, jobID string) (retention, quarantine string) {
	return hiddenName(path, ".dpd-original-"+jobID), hiddenName(path, ".dpd-quarantine-"+jobID)
}

func hiddenName(path, tail string) string {
	dir, base := filepath.Split(path)
	room := maxNameBytes - 1 - len(tail)
	if room <= 0 {
		return ""
	}
	if len(base) > room {
		for room > 0 && !utf8.RuneStart(base[room]) {
			room--
		}
		base = base[:room]
	}
	return filepath.Join(dir, "."+base+tail)
}

// NoHiddenName is the note of a replace refused because no hidden name could
// hold the original after the exchange.
const NoHiddenName = "the film's name is too long for this filesystem to hold the original beside it under a hidden name; nothing was renamed"

// namesFit reports whether both hidden names of a replace exist and are short
// enough for the folder's own filesystem, which may allow less than
// maxNameBytes. Only a definite "too long" answer counts; any other error is
// left to the step that uses the name.
func namesFit(r Record) bool {
	for _, n := range []string{r.Retention, r.Quarantine} {
		if n == "" {
			return false
		}
		if _, err := os.Lstat(n); errors.Is(err, syscall.ENAMETOOLONG) {
			return false
		}
	}
	return true
}

// laterReplaceSuffix ends the job id of an exchange that follows a side-by-side
// publish (LaterReplaceJob).
const laterReplaceSuffix = "-replace"

// LaterReplaceJob is the job id of the exchange that, once seeding has ended,
// puts a copy published side by side under pubJob in the original's place
// (docs/decisions/2026-11-22-copy-then-replace-after-seeding.md). The copy's
// sibling name is the exchange's Converted.
func LaterReplaceJob(pubJob string) string { return pubJob + laterReplaceSuffix }

// PublicationJob is the job of the fix attempt jobID belongs to: the
// side-by-side publish a later exchange follows, or jobID itself.
func PublicationJob(jobID string) string { return strings.TrimSuffix(jobID, laterReplaceSuffix) }

// Replace publishes converted under path. original is the identity of the
// file the copy was made from, recorded by the caller long before this call;
// verified is the identity of converted read when the caller's verification
// of it passed. converted must sit in the same directory as path.
//
// Right before anything is journaled or moved, both names are read again
// (replaceCheck): a library name that no longer holds the original, or a
// converted file that is no longer the verified copy, is journaled as a
// conflict and nothing is renamed — not even the copy into quarantine. The
// exchange itself (advance) checks both once more and then examines both the
// published and the displaced file, for a change that lands after this check.
// A replace whose original no hidden name could hold is refused before the
// exchange too (NoHiddenName): after it, the original could never be parked.
func (s *Swapper) Replace(jobID, path, converted string, original, verified fsops.Identity) (Record, error) {
	return s.replace(jobID, path, converted, original, verified, nil)
}

func (s *Swapper) replace(jobID, path, converted string, original, verified fsops.Identity, route *MemberRoute) (Record, error) {
	if filepath.Dir(path) != filepath.Dir(converted) {
		return Record{}, fmt.Errorf("swap: converted file must be in the library file's directory")
	}
	r := Record{JobID: jobID, Op: OpReplace, Path: path, Converted: converted, Original: original, NewFile: verified, Member: route}
	r.Retention, r.Quarantine = Names(path, jobID)
	on, done, err := s.onMember(route, path)
	if err != nil {
		return s.notOnMember(r, err, false)
	}
	defer done()
	s = on
	if why, conflict := s.replaceCheck(path, converted, original, verified); why != "" {
		if !conflict {
			return Record{}, fmt.Errorf("swap: %s", why) // nothing journaled, nothing moved
		}
		if err := s.save(&r, StateConflict, why); err != nil {
			return r, err
		}
		return r, fmt.Errorf("%w: %s", ErrConflict, why)
	}
	if !namesFit(Record{Retention: s.at(r.Retention), Quarantine: s.at(r.Quarantine)}) {
		if err := s.save(&r, StateRefused, NoHiddenName); err != nil {
			return r, err
		}
		return r, fmt.Errorf("swap: job %s: %s", jobID, NoHiddenName)
	}
	if err := s.save(&r, StatePlanned, ""); err != nil {
		return r, err
	}
	return s.advance(r)
}

// Why a replace was refused before anything moved (replaceCheck).
const (
	OriginalNotVerified = "the library name no longer holds the original the copy was verified against; nothing was renamed"
	CopyNotVerified     = "the copy is not the verified file any more; nothing was renamed"
)

// Why a replace ended in conflict without the verified copy known to be under
// the temp name. Each begins the record's note (CopyLost).
const (
	// ReversalFailed: a check after the exchange failed and the exchange back
	// failed too, so each name may still hold the other's file. It comes before
	// the check's own reason.
	ReversalFailed = "the exchange could not be reversed"
	// CopySwapped: the exchange published a file that is not the verified
	// copy. The exchange is reversed.
	CopySwapped = "another file took the copy's name during the replace"
	// CopyOverwritten: the exchange published the verified copy (the journal
	// says so) and a restart finds another file there, put by another program.
	// It keeps the name.
	CopyOverwritten = "another file took the library name after the copy was published there"
	// CopyUnconfirmed: a restart finds another file at the library name and the
	// original under the temp name, and the journal does not say "exchanged".
	// Either the exchange published that file, or it published the copy, the
	// journal write after it failed and another program replaced the copy
	// since. Nothing tells the two apart, so every file stays where it is.
	CopyUnconfirmed = "another file holds the library name, and the journal does not say whether the copy was published there before it"
	// CopyUnread: the file could not be read, so nothing vouches for it.
	CopyUnread = "the copy could not be recognised after the exchange"
	// NeitherMatches: a restart finds names that fit no step of the replace,
	// and whatever is under the temp name is not known to be the verified copy
	// (it is another file, it is gone, or it could not be read).
	NeitherMatches = "neither file matches the plan"
)

// OriginalNotParked begins the note of a replace whose copy is published while
// the original is not under its retention name. The copy is at the library
// name; a file under the temp name is not it, and may be the original.
const OriginalNotParked = "converted file is published but the original is not where it was parked"

// OriginalUnread begins the note instead when a name the original may be under
// (OriginalAt) could not be read: the place and the error follow. Nothing then
// says that the original is not there.
const OriginalUnread = "converted file is published but a place its original may be at could not be read: "

// CopyPublished reports whether a replace ended with the verified copy seen
// under the library name and the original not recognised where it was parked.
func CopyPublished(r Record) bool {
	return opOf(r) == OpReplace && (strings.HasPrefix(r.Note, OriginalNotParked) || strings.HasPrefix(r.Note, OriginalUnread))
}

// originalAt comes before the original's place in the note of a resumed replace
// that moved nothing.
const originalAt = "; nothing was touched, the original is at "

// OriginalHeld reports whether a replace ended in conflict with the original
// found under its retention name: the copy was published and the original
// parked, and the library name changed (or could not be read) afterwards.
func OriginalHeld(r Record) bool {
	return opOf(r) == OpReplace && r.State == StateConflict && r.Retention != "" && strings.HasSuffix(r.Note, originalAt+r.Retention)
}

// OriginalAway reports whether a replace ended in conflict with its original
// left, or possibly left, anywhere but under the library name. The record of
// it is then the way back to the file: it must not be dropped.
func OriginalAway(r Record) bool {
	return opOf(r) == OpReplace && r.State == StateConflict && (r.OriginalAt != "" || r.OriginalUnsure)
}

// underOwnName comes before the copy's place in the note of a replace that left
// a copy published beside its original where it was.
const underOwnName = " under its own name "

// CopyStays reports whether a replace that ended in conflict left the copy's
// name as the job found it: the copy is (or, where it could not be read, may
// be) under the name it was published by beside its original, or the job
// renamed nothing (CopyNotVerified), even though that name was already gone or
// held another file. It qualifies CopyLost: a replace that is CopyLost and not
// CopyStays left no name known, or likely, to hold the copy.
func CopyStays(r Record) bool {
	return opOf(r) == OpReplace && r.State == StateConflict &&
		(strings.HasPrefix(r.Note, CopyNotVerified) || strings.HasSuffix(r.Note, underOwnName+r.Converted) ||
			r.Untouched && besideOriginal(r)) // a job on a pool's disk that ended before it renamed anything
}

// besideOriginal reports whether the job's copy was published beside the
// original before this job: it is a library file the person sees, so whatever
// the job finds under the library name, the copy is never quarantined.
func besideOriginal(r Record) bool { return PublicationJob(r.JobID) != r.JobID }

// CopyLost reports whether a replace ended without knowing where the verified
// copy is: the temp name may hold another file (or the original), which must
// never be presented as the copy.
func CopyLost(r Record) bool {
	for _, why := range []string{CopyNotVerified, ReversalFailed, CopySwapped, CopyOverwritten, CopyUnconfirmed, CopyUnread, NeitherMatches, FolderChanged} {
		if opOf(r) == OpReplace && strings.HasPrefix(r.Note, why) {
			return true
		}
	}
	return false
}

// replaceCheck reads the library name and the converted file immediately
// before a replace is journaled. It returns "" when the name still holds the
// original and the converted file is still the verified copy; otherwise why
// not, and whether that is a conflict (the library or the copy changed: the
// job ends for good) rather than a refusal to try (a name could not be read:
// nothing is journaled and a later attempt may read it). A zero identity
// expected on either side is never matched: an unrecorded original or copy
// is not one.
func (s *Swapper) replaceCheck(path, converted string, original, verified fsops.Identity) (why string, conflict bool) {
	if original == (fsops.Identity{}) || verified == (fsops.Identity{}) {
		return "the original or the verified copy was not recorded, so neither can be recognised; nothing was renamed", true
	}
	at, err := s.identifyName(path)
	switch {
	case errors.Is(err, fsops.ErrUnsupported):
		return "this platform cannot read a file's identity: " + err.Error(), false
	case errors.Is(err, fs.ErrNotExist):
		return OriginalNotVerified + " (" + path + " is gone)", true
	case err != nil:
		return "the library file could not be read: " + err.Error(), false
	case !at.Same(original):
		return OriginalNotVerified + " (" + path + " holds another file)", true
	}
	cp, err := s.identifyName(converted)
	switch {
	case errors.Is(err, fsops.ErrUnsupported):
		return "this platform cannot read a file's identity: " + err.Error(), false
	case errors.Is(err, fs.ErrNotExist):
		return CopyNotVerified + " (" + converted + " is gone)", true
	case err != nil:
		return "converted file: " + err.Error(), false
	case !cp.Same(verified):
		return CopyNotVerified + " (" + converted + " holds another file or was changed)", true
	}
	return "", false
}

// Resume continues an interrupted job from its last journal record. It trusts
// the disk over the journal: the journal says what was intended, identities
// say what happened.
func (s *Swapper) Resume(r Record) (Record, error) {
	switch r.State {
	case StateDone, StateConflict, StateRefused:
		return r, nil
	}
	if r.Member != nil && (r.Op == OpKeepBoth || r.Op == OpUndoKeepBoth) {
		return r, fmt.Errorf("swap: job %s: a side-by-side copy never runs on a pool's disk", r.JobID)
	}
	if got, err, ok := s.sighted(r); ok {
		return got, err
	}
	on, done, err := s.onMember(r.Member, r.Path)
	if err != nil {
		return s.notOnMember(r, err, true)
	}
	defer done()
	s = on
	switch r.Op {
	case "", OpReplace:
		return s.advance(r)
	case OpKeepBoth:
		s, leave := s.enterVia(r)
		defer leave()
		return s.advanceKeepBoth(r)
	case OpUndoReplace:
		return s.advanceUndoReplace(r)
	case OpUndoKeepBoth:
		s, leave := s.enterVia(r)
		defer leave()
		return s.advanceUndoKeepBoth(r)
	case OpPurge:
		return s.resumePurge(r)
	}
	return r, fmt.Errorf("swap: job %s: unknown op %q", r.JobID, r.Op)
}

// ResumeSettled is Resume for a caller that keeps its own account of the job.
// settle is given the record as the journal is about to close it (done,
// conflict or refused); the journal closes the job only once settle returned
// nil. When it fails, or the service stops in between, the job stays open and
// the next start comes back to it. settle is not called for a job that stays
// open, nor for one that was closed before.
func (s *Swapper) ResumeSettled(r Record, settle func(Record) error) (Record, error) {
	c := *s
	c.Journal = settling{s.Journal, settle}
	return c.Resume(r)
}

// settling is a journal that asks settle before it closes a job.
type settling struct {
	Journal
	settle func(Record) error
}

func (j settling) Save(r Record) error {
	if terminal(r.State) {
		if err := j.settle(r); err != nil {
			return fmt.Errorf("swap: job %s stays open: %w", r.JobID, err)
		}
	}
	return j.Journal.Save(r)
}

func (s *Swapper) advance(r Record) (Record, error) {
	atPath, errPath := s.identifyName(r.Path)
	atTemp, errTemp := s.identifyName(r.Converted)
	// An earlier end that could not be saved may have set these.
	r.OriginalAt, r.OriginalUnsure, r.Untouched = "", false, false

	// Where are we really? Three recognisable pictures, anything else is a conflict.
	switch {
	case errPath == nil && errTemp == nil && atPath.Same(r.Original) && atTemp.Same(r.NewFile):
		// Nothing moved yet.
		if r.Renumbered != nil {
			return s.exchangeProven(r)
		}
		if s.Hooks.BeforeExchange != nil {
			s.Hooks.BeforeExchange()
		}
		if why, conflict := s.memberCheck(r); why != "" {
			r.Untouched = true
			if conflict {
				return s.conflict(r, why)
			}
			if err := s.save(&r, StateRefused, why); err != nil {
				return r, err
			}
			return r, fmt.Errorf("swap: job %s: %s", r.JobID, why)
		}
		if err := s.exchange(r.Converted, r.Path); err != nil {
			if errors.Is(err, fsops.ErrUnsupported) {
				// A restart must not retry what this filesystem cannot do.
				_ = s.save(&r, StateRefused, "this filesystem cannot exchange two names atomically; nothing moved")
			}
			if errors.Is(err, fs.ErrNotExist) {
				// One of the names went away after the last check, so nothing
				// moved: the job ends now, not at the next start.
				if why, conflict := s.replaceCheck(r.Path, r.Converted, r.Original, r.NewFile); conflict {
					r.Untouched = true
					return s.conflict(r, why)
				}
			}
			return r, fmt.Errorf("swap: exchange: %w", err)
		}
		// The file now behind the library name is whatever was under the temp
		// name at the instant of the exchange. Only the verified copy may stay
		// published. It is read before anything else: the later the read, the
		// likelier a mismatch is an importer's own new file instead.
		published, errPub := s.identifyName(r.Path)
		if s.Hooks.AfterExchange != nil {
			s.Hooks.AfterExchange()
		}
		// Likewise the file now behind the temp name is whatever was under the
		// library name. Only the planned original may stay displaced.
		displaced, err := s.identifyName(r.Converted)
		switch {
		case err != nil:
			return s.reverse(r, "the file the exchange displaced could not be read ("+err.Error()+")", "exchange reversed")
		case !displaced.Same(r.Original):
			return s.reverse(r, "another file took the library name before the exchange", "exchange reversed")
		case errPub != nil:
			return s.reverse(r, CopyUnread+" ("+errPub.Error()+")", "both files were put back")
		case !published.Same(r.NewFile):
			return s.reverse(r, CopySwapped, "both files were put back")
		}
		// From here on the journal vouches for the published file.
		if err := s.save(&r, StateExchanged, ""); err != nil {
			return r, err
		}
		return s.park(r)

	case errPath == nil && errTemp == nil && atPath.Same(r.NewFile) && atTemp.Same(r.Original):
		// Exchanged, original still under the temp name (crash before parking).
		if r.State != StateExchanged {
			if err := s.save(&r, StateExchanged, "recovered from disk"); err != nil {
				return r, err
			}
		}
		return s.park(r)

	case errTemp == nil && atTemp.Same(r.NewFile) && besideOriginal(r):
		// The copy has its own name beside the original, and the library name
		// holds another file, is gone or cannot be read: nothing speaks against
		// the copy, and it may be the film's only visible file.
		note := "library file differs from the planned original"
		if errPath != nil {
			note = "the library file could not be read (" + errPath.Error() + ")"
		}
		stays := "; nothing was touched, the copy is still" + underOwnName + r.Converted
		if r.State == StateExchanged {
			err := s.seekOriginal(&r, nil)
			return s.untouched(r, note+mayBeAt(r, err)+stays)
		}
		return s.conflict(r, note+stays) // synced: a reversal may be only in memory

	case errTemp == nil && atTemp.Same(r.NewFile):
		// Converted file is intact but the library name holds something else
		// (or nothing): the library changed since the plan.
		note := "library file differs from the planned original"
		if r.State == StateExchanged { // the exchange moved it, and someone has moved the copy back since
			err := s.seekOriginal(&r, nil)
			note += mayBeAt(r, err)
		}
		return s.quarantine(r, note)

	case r.State == StatePlanned && errPath == nil && errTemp == nil && atPath.Same(r.NewFile) && r.Renumbered == nil:
		// Interrupted between the exchange and the check of the displaced
		// file, and the displaced file is not the planned original: another
		// program put it under the library name before the exchange. The
		// journal never said "exchanged", so the exchange is ours to reverse.
		return s.reverse(r, "recovered from disk: another file took the library name before the exchange", "exchange reversed")

	case errPath == nil && atPath.Same(r.NewFile):
		// Exchanged and parked; only the final journal write was lost. A file
		// under the temp name now is neither the copy nor the original.
		err := s.seekOriginal(&r, errTemp)
		if !r.OriginalUnsure { // recognised under its retention name
			r.OriginalAt = "" // set only on a conflict
			err = s.save(&r, StateDone, "recovered from disk")
			return r, err
		}
		note := OriginalNotParked
		if err != nil {
			note = OriginalUnread + r.OriginalAt + " (" + err.Error() + ")"
		}
		_ = s.save(&r, StateConflict, note)
		return r, ErrConflict

	case errTemp == nil && atTemp.Same(r.Original) && errPath != nil:
		// Exchanged, but the library name cannot be read (or is gone), so it is
		// not known to hold the verified copy.
		r.OriginalAt = s.originalPlace(r)
		return s.untouched(r, CopyUnread+" ("+errPath.Error()+")"+originalAt+r.OriginalAt)

	case errTemp == nil && atTemp.Same(r.Original) && !atPath.Same(r.Original):
		// The original is under the temp name, so the exchange ran, but the
		// library name does not hold the verified copy. Whatever the journal
		// says, this file may be another program's later import, so it keeps
		// its name: an exchange back would put it under the hidden temp name.
		// Only the check right after the exchange (above) may reverse.
		why := CopyUnconfirmed
		if r.State == StateExchanged {
			why = CopyOverwritten
		}
		r.OriginalAt = s.originalPlace(r)
		return s.untouched(r, why+originalAt+r.OriginalAt)

	case errPath == nil && errTemp == nil && atPath.Same(r.Original):
		// The original holds its name and the file under the temp name is not
		// the verified copy: it was changed before the exchange, or an exchange
		// was reversed and the journal write after it was lost.
		note := CopySwapped + originalAt + r.Path
		if r.State == StateExchanged {
			return s.untouched(r, note)
		}
		return s.conflict(r, note) // synced: a reversal may be only in memory

	case r.State == StateExchanged && s.originalPlace(r) == r.Retention:
		// Exchanged and parked, the final save was lost, and the library name no
		// longer holds the copy: another program replaced it or moved it away
		// since, or the name cannot be read. The save may have been lost to a
		// failed folder sync, so the parking is synced once more; the job ends
		// whether or not that works (untouched).
		why := CopyOverwritten
		if errPath != nil {
			why = CopyUnread + " (" + errPath.Error() + ")"
		}
		_ = s.syncNames(r)
		r.OriginalAt = r.Retention
		return s.untouched(r, why+originalAt+r.Retention)

	default:
		note := NeitherMatches + "; nothing was touched"
		mayStay := r.State == StatePlanned && besideOriginal(r) && unreadable(errTemp)
		if errPath != nil || !atPath.Same(r.Original) {
			err := s.seekOriginal(&r, errTemp)
			if !mayStay || r.OriginalAt != r.Converted { // the copy's own name is told below
				note += mayBeAt(r, err)
			}
		}
		if mayStay {
			note += "; the copy could not be read (" + errTemp.Error() + ") and may still be" + underOwnName + r.Converted
		}
		_ = s.save(&r, StateConflict, note)
		return r, ErrConflict
	}
}

// originalPlace is the name that holds the original of an exchanged replace:
// its retention name when it is recognised there (on the link route of park
// the temp name stays a second name of it), otherwise the temp name, which is
// the copy's former visible name when it was published side by side first.
func (s *Swapper) originalPlace(r Record) string {
	if held, err := s.identifyName(r.Retention); err == nil && held.Same(r.Original) {
		return r.Retention
	}
	return r.Converted
}

// unreadable: a read failed for another reason than that the name is gone.
func unreadable(err error) bool { return err != nil && !errors.Is(err, fs.ErrNotExist) }

// seekOriginal records where the original is of a replace that found it
// neither under the library name nor, recognised, under the temp name
// (errTemp is that read's error): under its retention name when it is
// recognised there, else unsure, with the one of these two names that could not
// be read, if any. It returns that read's error.
func (s *Swapper) seekOriginal(r *Record, errTemp error) error {
	held, err := s.identifyName(r.Retention)
	switch {
	case err == nil && held.Same(r.Original):
		r.OriginalAt = r.Retention
		return nil
	case unreadable(err):
		r.OriginalAt, r.OriginalUnsure = r.Retention, true
		return err
	case unreadable(errTemp):
		r.OriginalAt, r.OriginalUnsure = r.Converted, true
		return errTemp
	}
	r.OriginalUnsure = true
	return nil
}

// mayBeAt is what a note says when seekOriginal answered err: the name the
// original may be under, and why it could not be read. "" without err.
func mayBeAt(r Record, err error) string {
	if err == nil {
		return ""
	}
	return "; the original may be at " + r.OriginalAt + ", which could not be read (" + err.Error() + ")"
}

// reverse exchanges the library name and the temp name back, so that each
// file has the name it had before the exchange, and quarantines the converted
// file, unless it was published beside the original before this job: that copy
// stays under its own name. A file under the temp name that is not the verified
// copy is another program's: it stays where it is. cause is why, undone what
// the note says once the names are back.
func (s *Swapper) reverse(r Record, cause, undone string) (Record, error) {
	if back := s.exchange(r.Converted, r.Path); back != nil {
		r.OriginalAt, r.OriginalUnsure = r.Converted, true
		return s.conflict(r, fmt.Sprintf("%s, look at %s and %s: %v; %s", ReversalFailed, r.Path, r.Converted, back, cause))
	}
	note := cause + "; " + undone
	cp, err := s.identifyName(r.Converted)
	if err == nil && cp.Same(r.NewFile) {
		if besideOriginal(r) {
			return s.conflict(r, note+"; the copy is back"+underOwnName+r.Converted)
		}
		return s.quarantine(r, note)
	}
	if !strings.HasPrefix(cause, CopySwapped) && !strings.HasPrefix(cause, CopyUnread) {
		why := CopySwapped
		if err != nil {
			why = CopyUnread + " (" + err.Error() + ")"
		}
		note = why + "; " + note
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) && besideOriginal(r) {
		note += "; the copy may still be" + underOwnName + r.Converted
	}
	return s.conflict(r, note)
}

// conflict ends the job with nothing (more) moved.
func (s *Swapper) conflict(r Record, note string) (Record, error) {
	_ = s.save(&r, StateConflict, note)
	return r, fmt.Errorf("%w: %s", ErrConflict, note)
}

// untouched ends a resumed job in conflict when this run renamed nothing. No
// folder is synced (saveUnmoved): a failing sync would leave the record
// open, and the caller reads "exchanged" as a published copy.
func (s *Swapper) untouched(r Record, note string) (Record, error) {
	err := fmt.Errorf("%w: %s", ErrConflict, note)
	if serr := s.saveUnmoved(&r, StateConflict, note); serr != nil {
		err = errors.Join(err, serr)
	}
	return r, err
}

func (s *Swapper) park(r Record) (Record, error) {
	err := s.move(r.Converted, r.Retention)
	if errors.Is(err, fsops.ErrUnsupported) {
		// Filesystem performs exchange but not a flagged rename: give the
		// original its retention name by link. The temp name stays as a
		// second name of the original; it is harmless and is reported.
		err = s.link(r.Converted, r.Retention)
	}
	if err != nil {
		_ = s.save(&r, StateExchanged, "original is safe under the temp name; parking failed: "+err.Error())
		return r, fmt.Errorf("swap: parking the original: %w", err)
	}
	return r, s.save(&r, StateDone, "")
}

// quarantine ends the job in conflict and sets a copy that was never published
// aside under its hidden name.
func (s *Swapper) quarantine(r Record, why string) (Record, error) {
	note := why
	if err := s.move(r.Converted, r.Quarantine); err != nil {
		// Leaving the converted file under its temp name is also safe.
		note += "; converted file left at " + r.Converted
	} else {
		note += "; converted file moved to " + r.Quarantine
	}
	return s.conflict(r, note)
}

// KeepBoth publishes converted as sibling without touching the original. It
// works wherever link(2) works, including union filesystems that refuse
// renameat2 flags. When only the link route is available the temp name
// remains as a second name of the same file; removing it is the retention
// purge's job, the one place allowed to delete.
//
// Swapper.PublishSibling is the journaled form of the same placement; on the
// link route it journals as NewFile the identity read under the sibling name,
// which on some union filesystems carries an inode of its own.
func KeepBoth(converted, sibling string) (leftoverTemp bool, err error) {
	return keepBothDurable(fsops.MoveNoReplace, fsops.LinkNoReplace, converted, sibling)
}

func keepBoth(move, link func(src, dst string) error, converted, sibling string) (leftoverTemp bool, err error) {
	if filepath.Dir(converted) != filepath.Dir(sibling) {
		return false, fmt.Errorf("swap: sibling must be in the same directory")
	}
	err = move(converted, sibling)
	if errors.Is(err, fsops.ErrUnsupported) {
		if err = link(converted, sibling); err == nil {
			return true, nil
		}
	}
	return false, err
}

// keepBothDurable is KeepBoth's unjournaled publish: with no journal to
// re-check the disk later, the new name is made durable before success is
// reported. A failed sync is an error; the sibling is in place but may not
// survive a power cut.
func keepBothDurable(move, link func(src, dst string) error, converted, sibling string) (bool, error) {
	leftover, err := keepBoth(move, link, converted, sibling)
	if err != nil {
		return leftover, err
	}
	if err := syncDir(filepath.Dir(sibling)); err != nil {
		return leftover, fmt.Errorf("swap: published %s but could not make it durable: %w", sibling, err)
	}
	return leftover, nil
}
