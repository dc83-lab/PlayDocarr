package swap

// The replace after seeding of files a reboot renumbered
// (docs/decisions/2026-12-23-later-replace-after-renumbering.md).
//
// Identity.Same stays strict, and a replace whose files pass it never comes
// here. When nothing but device and/or inode differs from what was journaled,
// this one operation may still run, on the whole content of both files: the
// original against the SHA-256 journaled when its copy was published to wait
// (Record.MadeFrom), the copy against its own and its provenance token.
//
//  1. ProveRenumbered opens the folder and both files once and reads both whole
//     (fsops.Pair). It takes minutes, holds no lock, journals nothing, and ends
//     with ctx.
//  2. Proof.Replace runs under the caller's lock, on the same descriptors. It
//     journals the numbers the files have now, the first evidence apart from
//     them (Record.Renumbered) and an audit note for each renumbered file, then
//     checks both names against the open files right before and right after the
//     exchange.
//
// A proof is worth one exchange by the process that made it. A job found
// planned at a start either never reached its exchange, and then ends refused
// with nothing touched and asks for a new proof (ProofPending), or did, and is
// recognised and finished like any other. Nothing here ever exchanges the names
// back: what the exchange put where is then not certain, so another one could
// move an unrelated file.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// Waiting is a side-by-side publish of a copy that is to replace its original
// later. MadeFrom is the original it was made from, with its full SHA-256.
type Waiting struct {
	JobID, Converted, Sibling, FullHash string
	MadeFrom                            fsops.Identity
	On                                  *DiskFolder // as in PublishSiblingOnDisk; nil publishes as PublishSibling
}

// PublishWaiting is PublishSibling, or PublishSiblingOnDisk, that also journals
// what the copy was made from.
func (s *Swapper) PublishWaiting(p Waiting) (Record, error) {
	from := p.MadeFrom
	if p.On != nil {
		return s.publishOnDisk(p.JobID, p.Converted, p.Sibling, p.FullHash, *p.On, &from)
	}
	return s.publishSibling(p.JobID, p.Converted, p.Sibling, p.FullHash, &from)
}

// RenumberedFile is one of the two files of a Renumbered replace.
type RenumberedFile struct {
	Name      string         // as the library names it
	Journaled fsops.Identity // the evidence, with its FullHash
	Live      fsops.Identity // read under Name now
	OnDisk    fsops.Identity // read where the exchange runs: Live itself, or the file on the pool's disk
}

// Renumbered is a replace after seeding whose original, copy or both have
// other device or inode numbers than the journal holds.
type Renumbered struct {
	JobID           string // LaterReplaceJob of the publication
	Path, Converted string // the names to exchange; the disk's with a Route
	Original, Copy  RenumberedFile
	Route           *MemberRoute
	// Earlier are the audit notes of an attempt of this job that stopped before
	// its exchange (ProofPending); the new record keeps them.
	Earlier []RebindNote
}

// RenumberedEvidence is, on a replace that ran on a proof, what the journal
// held before: the record's own Original and NewFile are the files as they were
// proven, with the numbers they had then.
type RenumberedEvidence struct {
	Original fsops.Identity `json:"original"`
	NewFile  fsops.Identity `json:"new_file"`
	Reason   string         `json:"reason"`
	ProvenAt time.Time      `json:"proven_at"`
}

// renumberedReason is RenumberedEvidence.Reason, and the audit notes' step.
const renumberedReason = "replace after seeding of a file with another device or inode number: the original and the copy were each read whole and equal their journaled SHA-256"

// ProofAgain begins the note of a renumbered replace that stopped before its
// exchange.
const ProofAgain = "the exchange was not made and nothing was renamed; both files are read whole again before a new try"

// ProofPending: r is a renumbered replace that never exchanged. It is no
// outcome: the job may be tried again, on a new proof.
func ProofPending(r Record) bool {
	return r.State == StateRefused && r.Renumbered != nil && strings.HasPrefix(r.Note, ProofAgain)
}

// RenumberedWhy says why q's files cannot even be tried for a proof, or "". It
// reads nothing: a file that fails here is never read whole.
func RenumberedWhy(original, cp RenumberedFile) string {
	if why := fsops.PairEvidence(original.Journaled, cp.Journaled); why != "" {
		return why
	}
	for _, f := range []RenumberedFile{original, cp} {
		for _, at := range []fsops.Identity{f.Live, f.OnDisk} {
			if why := fsops.RenumberedWhy(f.Journaled, at); why != "" {
				return f.Name + ": " + why
			}
		}
	}
	return ""
}

// heldPair is what a proof holds open (*fsops.Pair).
type heldPair interface {
	Prove(ctx context.Context) error
	Original() fsops.Identity
	Copy() fsops.Identity
	Exchange() error
	Exchanged() error
	Close() error
}

// Proof is a passed ProveRenumbered. It holds the files open until Close.
type Proof struct {
	s    *Swapper
	q    Renumbered
	pair heldPair
	pin  pinnedFolder // the pair's folder
	at   time.Time
}

// Proven is what a caller does with a Proof.
type Proven interface {
	Replace() (Record, error)
	Close() error
}

func (s *Swapper) openProof(dir string, id fsops.DirIdentity, original, cp fsops.PairFile) (heldPair, pinnedFolder, error) {
	if s.openPair != nil {
		return s.openPair(dir, id, original, cp)
	}
	p, err := fsops.OpenPair(dir, id, original, cp)
	if err != nil {
		return nil, nil, err // never a nil *Pair inside the interface
	}
	return p, p.Pin(), nil
}

// ProveRenumbered reads both files of q whole and returns the proof to replace
// on, or why there is none: an error that wraps fsops.ErrNotProven is about what
// the files are, and a later try would find the same. It writes nothing. The
// caller closes the proof.
func (s *Swapper) ProveRenumbered(ctx context.Context, q Renumbered) (Proven, error) {
	dir := filepath.Dir(q.Path)
	switch {
	case PublicationJob(q.JobID) == q.JobID:
		return nil, errors.New("swap: only a replace after seeding is proven by its files' whole content")
	case s.Audit == nil:
		return nil, errors.New("swap: no audit journal is set, so a renumbered file is not recognised")
	case dir != filepath.Dir(q.Converted):
		return nil, errors.New("swap: the copy is not in the original's folder")
	case q.Original.Journaled.Same(q.Original.Live) && q.Copy.Journaled.Same(q.Copy.Live):
		return nil, errors.New("swap: neither file was renumbered")
	}
	if why := RenumberedWhy(q.Original, q.Copy); why != "" {
		return nil, fmt.Errorf("%w: %s", fsops.ErrNotProven, why)
	}
	var id fsops.DirIdentity
	if q.Route != nil {
		if why := q.Route.check(dir); why != "" {
			return nil, fmt.Errorf("swap: the route through the pool's disk: %s", why)
		}
		id = q.Route.DirID
	} else {
		var err error
		if id, err = s.identifyDir(dir); err != nil {
			return nil, fmt.Errorf("swap: %w", err)
		}
	}
	pair, pin, err := s.openProof(dir, id,
		fsops.PairFile{Base: filepath.Base(q.Path), Journaled: q.Original.Journaled, Live: q.Original.OnDisk},
		fsops.PairFile{Base: filepath.Base(q.Converted), Journaled: q.Copy.Journaled, Live: q.Copy.OnDisk})
	if err != nil {
		return nil, err
	}
	if err := pair.Prove(ctx); err != nil {
		pair.Close()
		return nil, err
	}
	return &Proof{s: s, q: q, pair: pair, pin: pin, at: s.now()}, nil
}

// Close lets the files go.
func (p *Proof) Close() error { return p.pair.Close() }

// Replace is Swapper.Replace, or ReplaceOnMember with a route, on the proven
// files. It exchanges at most once.
func (p *Proof) Replace() (Record, error) {
	q := p.q
	r := Record{JobID: q.JobID, Op: OpReplace, Path: q.Path, Converted: q.Converted,
		Original: p.pair.Original(), NewFile: p.pair.Copy(), Member: q.Route.place(),
		Renumbered: &RenumberedEvidence{Original: q.Original.Journaled, NewFile: q.Copy.Journaled, Reason: renumberedReason, ProvenAt: p.at},
		Rebinds:    q.Earlier[:len(q.Earlier):len(q.Earlier)]}
	r.Retention, r.Quarantine = Names(q.Path, q.JobID)
	c := *p.s
	c.proof = p.pair
	if q.Route != nil {
		c.pin, c.pinDir = p.pin, filepath.Dir(q.Path)
	}
	s := &c

	if why, conflict := s.replaceCheck(r.Path, r.Converted, r.Original, r.NewFile); why != "" {
		if !conflict {
			return Record{}, fmt.Errorf("swap: %s", why)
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
		return r, fmt.Errorf("swap: job %s: %s", r.JobID, NoHiddenName)
	}
	for _, f := range []RenumberedFile{q.Original, q.Copy} {
		if f.Journaled.Same(f.Live) {
			continue
		}
		n := RebindNote{JobID: r.JobID, Step: renumberedReason, Path: f.Name, Journaled: f.Journaled, Live: f.Live, At: s.now()}
		if err := s.Audit(n); err != nil {
			return Record{}, fmt.Errorf("swap: job %s: the renumbering could not be audited: %w", r.JobID, err)
		}
		s.proofNotes = append(s.proofNotes, n)
		r.Rebinds = append(r.Rebinds, n)
	}
	// The plan, the numbers it holds, the first evidence and the notes are
	// durable in one write, before anything moves.
	if err := s.save(&r, StatePlanned, ""); err != nil {
		return r, err
	}
	return s.advance(r)
}

// exchangeProven is advance's exchange for a renumbered replace that moved
// nothing yet.
func (s *Swapper) exchangeProven(r Record) (Record, error) {
	if s.proof == nil {
		return s.unmade(r)
	}
	if s.Hooks.BeforeExchange != nil {
		s.Hooks.BeforeExchange()
	}
	if why, conflict := s.memberCheck(r); why != "" {
		s.auditOutcome(&r, s.proofNotes, "not exchanged: "+why)
		if conflict {
			r.Untouched = true
			return s.conflict(r, why)
		}
		return s.proveAgain(r, why)
	}
	pair := s.proof
	s.proof, s.proofSpent = nil, true
	if err := pair.Exchange(); err != nil {
		s.auditOutcome(&r, s.proofNotes, "not exchanged: "+err.Error())
		if errors.Is(err, fsops.ErrUnsupported) {
			r.Untouched = true
			_ = s.save(&r, StateRefused, "this filesystem cannot exchange two names atomically; nothing moved")
			return r, fmt.Errorf("swap: exchange: %w", err)
		}
		return s.proveAgain(r, err.Error())
	}
	if s.Hooks.AfterExchange != nil {
		s.Hooks.AfterExchange()
	}
	if err := pair.Exchanged(); err != nil {
		// What is where is read afresh, as after a crash: never exchanged again,
		// in either direction.
		s.auditOutcome(&r, s.proofNotes, "exchanged, and then not recognised: "+err.Error())
		return s.advance(r)
	}
	s.auditOutcome(&r, s.proofNotes, "exchanged")
	if err := s.save(&r, StateExchanged, ""); err != nil {
		return r, err
	}
	return s.park(r)
}

// unmade ends a renumbered replace that finds both files under their own names
// and has no proof to exchange on. One that is known to have exchanged is never
// repeated: another program put the files back.
func (s *Swapper) unmade(r Record) (Record, error) {
	if r.State == StateExchanged || s.proofSpent {
		return s.untouched(r, "the exchange was made, and another program put both files back since; the copy is"+underOwnName+r.Converted)
	}
	return s.proveAgain(r, "the service stopped before it")
}

// proveAgain ends a renumbered replace that did not exchange, so that it may be
// tried again on a new proof.
func (s *Swapper) proveAgain(r Record, why string) (Record, error) {
	r.Untouched = true
	note := ProofAgain + " (" + why + ")"
	if err := s.save(&r, StateRefused, note); err != nil {
		return r, err
	}
	return r, fmt.Errorf("swap: job %s: %s", r.JobID, note)
}

// sighted settles a renumbered replace a start finds unfinished whose files
// have other numbers again, as after a power cut: the exact checks of advance
// would recognise neither. It goes by everything but the numbers, the copy's
// token included, and only says how far the job came; it renames nothing. ok
// false leaves the job to advance.
func (s *Swapper) sighted(r Record) (got Record, err error, ok bool) {
	if r.Renumbered == nil {
		return r, nil, false
	}
	is := func(name string, want fsops.Identity) (exact, like bool) {
		at, err := s.identifyName(name)
		return err == nil && at.Same(want), err == nil && fsops.RenumberedWhy(want, at) == ""
	}
	_, origHome := is(r.Path, r.Original)
	_, copyHome := is(r.Converted, r.NewFile)
	if origHome && copyHome {
		got, err = s.unmade(r)
		return got, err, true
	}
	copyThere, copyThereLike := is(r.Path, r.NewFile)
	if copyThere || !copyThereLike {
		return r, nil, false
	}
	for _, at := range []string{r.Converted, r.Retention} {
		if _, like := is(at, r.Original); like {
			r.OriginalAt, r.OriginalUnsure = at, true
			got, err = s.untouched(r, OriginalNotParked+"; both have other device or inode numbers again, so nothing was touched; the original is probably at "+at)
			return got, err, true
		}
	}
	return r, nil, false
}
