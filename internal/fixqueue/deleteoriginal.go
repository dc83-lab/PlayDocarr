package fixqueue

// "Delete original" for a film kept as both
// (docs/decisions/2026-12-07-originals-choice-at-setup.md, item 4). A fix
// published side by side leaves the original untouched; a person may later
// ask to delete that original. The verified copy then takes the original's
// name by the journaled exchange (swap.Swapper.Replace under
// swap.LaterReplaceJob of the publication, as a replace after seeding does),
// the original moves to its held hidden name, and that held original is due
// for the retention purge at once (purge kind released_original): the same
// purge a person runs, with every one of its checks. A name the purge could
// not remove now (something started playing, a link appeared) stays due; the
// automatic purge removes it at the next quiet moment.
//
// Only behind an open replace gate. Refused, with the reason, while the
// original has another link (seeding), on a library a torrent client seeds
// from directly or whose person has not said (shared_path true or
// unanswered), while the copy is not verified or not
// published, while its test is unanswered or failed, while a person's
// "something was wrong" for its kind on its device is unanswered (read again
// right before the exchange, and by the purge before the unlink), when the original is not
// the very file the copy was verified against (Record.VerifiedOriginal: device,
// inode, size, time and sampled content; a fix without one is held), and when the library's filesystem refused
// the trial exchange. A person confirms what they saw: each film has a confirm
// token, and the request is refused when the film changed since.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// Errors of DeleteOriginals a caller tells apart. A refusal of one film is a
// *NotDeletableError, which wraps ErrNotDeletable.
var (
	// ErrReplaceGateClosed: replacing originals is not offered in this
	// version, and deleting an original is a replace.
	ErrReplaceGateClosed = errors.New("fixqueue: deleting originals is not offered in this version: until the replace acceptance test passes, a fix only adds a verified copy next to the original")
	// ErrNotDeletable: the original of this fix cannot be deleted now.
	ErrNotDeletable = errors.New("fixqueue: the original of this fix cannot be deleted now")
	// ErrOriginalsChanged: a film is not as it was when the person saw it
	// (its confirm token differs); nothing was changed.
	ErrOriginalsChanged = errors.New("fixqueue: the film changed since it was shown; nothing was deleted, look at it again")
)

// NotDeletableError is a refusal of one film, with the plain reason.
type NotDeletableError struct {
	FixID  string
	Reason string
}

func (e *NotDeletableError) Error() string {
	return "the original of fix " + e.FixID + " cannot be deleted now: " + e.Reason
}
func (e *NotDeletableError) Unwrap() error { return ErrNotDeletable }

// KeptOriginal is one fix whose copy sits next to its original: whether the
// original may be deleted now, what that frees, and the token that confirms it.
type KeptOriginal struct {
	FixID    string `json:"fix_id"`
	Title    string `json:"title,omitempty"`
	SourceID string `json:"source_id"`
	// Original is the original's library path; Copy the copy beside it,
	// which takes that path when the original goes.
	Original string `json:"original"`
	Copy     string `json:"copy"`
	// FreesBytes is the original's size: what deleting it frees.
	FreesBytes int64 `json:"frees_bytes"`
	Eligible   bool  `json:"eligible"`
	// Reason says, when not eligible, why not now.
	Reason string `json:"reason,omitempty"`
	// Hold is HoldSeeding when the reason is that the original may still be
	// seeding (another link, qBittorrent, or a library a torrent client seeds
	// from or whose person has not said); empty otherwise.
	Hold string `json:"hold,omitempty"`
	// HoldSource names the signal that held it, when the connectors were
	// asked (seeding decision 2026-12-09): qbittorrent (the torrent of its
	// import still seeds), qbittorrent_hint (a torrent holds a file of the
	// same name and size), links (another link to this file exists). Absent
	// without connectors and for a hold by the library's settings.
	HoldSource string `json:"hold_source,omitempty"`
	// Torrent is the torrent qBittorrent answered about, when it did.
	Torrent string `json:"torrent,omitempty"`
	// SeedingNotes name the connectors that could not answer, so a later
	// signal decided: "qBittorrent could not be read: unreachable".
	SeedingNotes []string `json:"seeding_notes,omitempty"`
	// ConfirmToken names the film as it is now (the copy, its publication
	// and the original's identity); a delete is refused when it changed.
	ConfirmToken string `json:"confirm_token,omitempty"`
}

// HoldSeeding is KeptOriginal.Hold when the original stays because it may
// still be seeding.
const HoldSeeding = "seeding"

// Outcomes of one film in a DeleteOriginalsRun.
const (
	DeleteDeleted = "deleted" // the copy took the original's name and the original was removed
	DeleteHeld    = "held"    // the copy took the original's name; the original is held and due, removed at the next quiet moment
	DeleteRefused = "refused" // nothing was changed for this film
	// DeleteConflict: the exchange found a different file, or a name it could
	// not read. Note says what it found, and that nothing was overwritten only
	// when that is known: an exchange that did not end cleanly says so instead.
	DeleteConflict = "conflict"
	// DeleteFailed: the exchange did not finish, or its original is not parked
	// yet; the next start of the service finishes it, and nothing is due before.
	DeleteFailed = "failed"
)

// DeleteOriginalOutcome is what a run did with one film.
type DeleteOriginalOutcome struct {
	FixID   string `json:"fix_id"`
	Title   string `json:"title,omitempty"`
	Outcome string `json:"outcome"`
	// HeldOriginal is the hidden name the original was held under.
	HeldOriginal string `json:"held_original,omitempty"`
	FreedBytes   int64  `json:"freed_bytes,omitempty"`
	Note         string `json:"note,omitempty"`
}

// DeleteOriginalsRun is one person's request: the exchanges, then the purge
// of the originals they held.
type DeleteOriginalsRun struct {
	At         time.Time               `json:"at"`
	Films      []DeleteOriginalOutcome `json:"films"`
	Removed    int                     `json:"removed"`
	FreedBytes int64                   `json:"freed_bytes"`
	// Stopped says why the run ended before every film was acted on, or why
	// the purge of the held originals was left to the automatic purge.
	Stopped  string   `json:"stopped,omitempty"`
	StopCode string   `json:"stop_code,omitempty"`
	Waiting  *Waiting `json:"waiting,omitempty"`
	// Purge is the purge of the held originals, as a person's purge run
	// reports it; nil when no exchange was made, or when the run stopped (or
	// saw playback) before purging: its held originals then go by the
	// automatic purge.
	Purge *PurgeRun `json:"purge,omitempty"`
}

// ReleasedBy is what the journal (and the audit journal, whose names hold at
// most 40 bytes) says of an original a person asked to delete and the
// automatic purge removed later.
const ReleasedBy = "automatic, a person asked to delete it"

// keptFacts is what a check of one film read: the copy's publication, the
// original's identity recorded when the copy was verified (the file under the
// name now is that one), and the library root.
type keptFacts struct {
	pub  swap.Record
	orig fsops.Identity
	root string
}

// keptCandidate: the fix holds a copy published next to its original that
// nothing else will put in the original's place.
func keptCandidate(rec Record) bool {
	// A keep-both-only copy (the remux) never stands in for its original.
	return rec.State == StateDone && !KeepBothOnly(rec.Remedy) && rec.Result != nil && rec.Result.Sibling != "" && !rec.Result.Replaced &&
		rec.Result.KeptCopy == "" && rec.LocalPath != "" && (rec.LaterReplace == nil || rec.LaterReplace.Stopped != "")
}

// KeptOriginals lists every fix whose copy sits next to its original, each
// with whether its original may be deleted now and, if not, why. It changes
// nothing. Refused with ErrReplaceGateClosed while the gate is shut.
func (w *Worker) KeptOriginals() ([]KeptOriginal, error) {
	if !replaceOpen() {
		return nil, ErrReplaceGateClosed
	}
	if w.cfg.Journal == nil {
		return []KeptOriginal{}, nil
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return nil, storeErr(err)
	}
	probes := map[string]probeResult{}
	out := []KeptOriginal{}
	for _, rec := range recs {
		if !keptCandidate(rec) {
			continue
		}
		ko, _ := w.keptOf(rec, probes, w.askSeeding(context.Background(), rec.LocalPath, rec.AnalysedSize))
		out = append(out, ko)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].FixID < out[j].FixID })
	return out, nil
}

type probeResult struct {
	caps fsops.Capabilities
	err  error
}

// keptOf checks one fix kept as both. probes caches each root's probe for
// one listing. pre is the connectors' seeding answer for the original, asked
// outside any lock (the zero Answer when not asked: the link count alone).
func (w *Worker) keptOf(rec Record, probes map[string]probeResult, pre seeding.Answer) (KeptOriginal, keptFacts) {
	ko := KeptOriginal{FixID: rec.ID, Title: rec.Title, SourceID: rec.SourceID, Original: rec.LocalPath, Copy: rec.Result.Sibling}
	var f keptFacts
	no := func(why string) (KeptOriginal, keptFacts) { ko.Reason = why; return ko, f }
	held := func(why string) (KeptOriginal, keptFacts) { ko.Hold = HoldSeeding; return no(why) }

	root, ok := rootOf(rec.LocalPath, w.cfg.Roots)
	if !ok {
		return no("the original is no longer under a configured library root")
	}
	f.root = root
	// A torrent client that seeds straight from the library's files seeds
	// from the original's own name, with one link: the link count cannot tell
	// (seeding decision, 2026-11-21 item 6). The original stays on such a
	// library, and on one whose person has not said.
	if w.cfg.Placement == nil {
		return no("the library's placement settings are not known here, so whether a torrent client seeds from its files is not known")
	}
	switch ps, err := w.cfg.Placement(root); {
	case err != nil:
		return no("the library's placement settings could not be read (" + err.Error() + ")")
	case ps.SharedPath == nil:
		return held("whether a torrent client seeds from this library's files is not answered (Settings, per library); until it is, the original may be seeding and stays")
	case *ps.SharedPath:
		return held("a torrent client seeds from this library's files, so the original must stay")
	}
	if !rec.Result.Report.OK() {
		return no("the copy did not pass every check")
	}
	switch rec.CanaryStatus() {
	case CanaryWaiting:
		return no("the test of this copy on your device is not answered yet")
	case CanaryFailed:
		return no("the test of this copy did not pass")
	}
	pub, ok, err := w.cfg.Journal.Job(rec.JobID())
	switch {
	case err != nil:
		return no("the journal could not be read: " + err.Error())
	case !ok || pub.Op != swap.OpKeepBoth || pub.State != swap.StateDone || pub.Path != rec.Result.Sibling:
		return no("the journal holds no finished publication of this copy")
	}
	f.pub = pub
	if later, ok, err := w.cfg.Journal.Job(swap.LaterReplaceJob(pub.JobID)); err != nil {
		return no("the journal could not be read: " + err.Error())
	} else if ok && !swap.ProofPending(later) {
		why := later.Note
		if why == "" {
			why = string(later.State)
		}
		return no("an earlier exchange of this copy with its original did not end cleanly (" + why + "); a person looks at it first")
	}
	if filepath.Dir(pub.Path) != filepath.Dir(rec.LocalPath) {
		return no("the copy is not in the original's folder")
	}
	if at, err := w.cfg.Identify(pub.Path); err != nil || !at.Same(pub.NewFile) {
		return no("the copy " + pub.Path + " is not the file that was published (it changed or is gone)")
	}
	orig, err := w.cfg.Identify(rec.LocalPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return no("the original is no longer there")
	case err != nil:
		return no("the original could not be read: " + err.Error())
	case rec.AnalysedSize <= 0 || rec.AnalysedModTime.IsZero():
		return no("this fix did not record the original it was made from, so the original cannot be matched")
	case orig.Size != rec.AnalysedSize || !time.Unix(0, orig.MTimeNanos).Equal(rec.AnalysedModTime):
		return no("the original is not the file the copy was made from (it changed since)")
	case rec.VerifiedOriginal == nil:
		return no(originalNotRecorded)
	case *rec.VerifiedOriginal == (fsops.Identity{}):
		return no("the original could not be read, or was another file, when this copy was verified, so which file the copy stands in for is not known")
	case !orig.Same(*rec.VerifiedOriginal):
		// Same size and time, yet another file: never parked. A library moved
		// to another disk or mounted anew may read the same way; held too.
		return no("the original is not the very file this copy was verified against (another file of the same size and time took its name, or the library was moved or mounted anew)")
	}
	// The exchange expects the recorded file, not whatever this check read.
	f.orig = *rec.VerifiedOriginal
	ko.FreesBytes = orig.Size
	if pre.State != "" {
		// The connectors were asked (seeding decision 2026-12-09): any
		// "seeding" holds; a definite "not seeding" from qBittorrent while
		// another link exists is no seeding hold, but deleting the original
		// would free nothing until that other name goes.
		ans := seeding.WithLinks(pre, int(orig.Links))
		ko.Torrent, ko.SeedingNotes = ans.Torrent, ans.Notes
		switch {
		case ans.Holds() && ans.Source == seeding.SourceLinks:
			ko.HoldSource = ans.Source
			return held(fmt.Sprintf("the original has %d links, probably still seeding; it can be deleted once seeding ends", orig.Links))
		case ans.Holds():
			ko.HoldSource = ans.Source
			return held(ans.Reason + "; it can be deleted once seeding ends")
		case orig.Links > 1:
			return no(fmt.Sprintf("%s, but the original has %d links: another name still holds this file, so deleting it would free nothing until that name goes",
				ans.Reason, orig.Links))
		}
	} else if orig.Links > 1 {
		return held(fmt.Sprintf("the original has %d links, probably still seeding; it can be deleted once seeding ends", orig.Links))
	}
	pr, seen := probes[root]
	if !seen {
		pr.caps, pr.err = w.cfg.Probe(root)
		probes[root] = pr
	}
	switch {
	case pr.err != nil:
		return no("the library's filesystem could not be probed (" + pr.err.Error() + ")")
	case !pr.caps.ReplaceAllowed():
		return no("this library's filesystem refused the trial exchange, so the copy cannot take the original's name safely")
	case !pr.caps.MoveNoReplace:
		// The exchange would park the original by link: the copy's old name
		// would stay a second name of the original, and nothing would be freed.
		return no("this library's filesystem has no no-replace rename, so the original would keep a second name and nothing would be freed")
	}
	ko.Eligible, ko.ConfirmToken = true, keptToken(rec.ID, pub, f.orig)
	return ko, f
}

// originalNotRecorded holds a fix verified before its original's identity was
// kept. A fixed film is not queued again while its copy stands, so the way
// there starts with the undo.
const originalNotRecorded = "verified before this release; analyse it again to delete its original (undo this copy first, then analyse and fix the film again)"

// keptToken names a film as a person saw it: the fix, its publication, the
// copy's and the original's identities.
func keptToken(fixID string, pub swap.Record, orig fsops.Identity) string {
	h := sha256.New()
	for _, id := range []fsops.Identity{pub.NewFile, orig} {
		fmt.Fprintf(h, "%d\x00%d\x00%d\x00%d\x00%s\x00", id.Device, id.Inode, id.Size, id.MTimeNanos, id.SampleHash)
	}
	fmt.Fprintf(h, "%s\x00%s\x00%s", fixID, pub.JobID, pub.Path)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// OriginalsToken names a list of eligible films (the list's confirm token):
// a bulk delete acts only on the list a person saw.
func OriginalsToken(items []KeptOriginal) string {
	var keys []string
	for _, k := range items {
		if k.Eligible {
			keys = append(keys, k.FixID+"\x00"+k.ConfirmToken)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// DeleteOriginals deletes the originals of the films in want (fix id →
// confirm token), at most PurgeMaxNames of them in fix id order: each copy
// takes its original's name by the journaled exchange, then the purge removes
// the held originals with every check of a person's run. by is who asked.
//
// Refused before anything is touched: the gate shut (ErrReplaceGateClosed),
// fixes off (ErrPurgeOff), a purge running (ErrPurgeRunning), something
// playing (ErrPurgeWaiting), an unknown fix (ErrNotFound), a film that may
// not be deleted (*NotDeletableError) or changed since it was shown
// (ErrOriginalsChanged). Once past them it returns nil and says in the run
// what it did and why it stopped.
func (w *Worker) DeleteOriginals(ctx context.Context, want map[string]string, by string) (DeleteOriginalsRun, error) {
	run := DeleteOriginalsRun{At: w.clock.Now(), Films: []DeleteOriginalOutcome{}}
	switch {
	case !replaceOpen():
		return run, ErrReplaceGateClosed
	case w.cfg.Disabled:
		return run, ErrPurgeOff
	case w.cfg.Journal == nil || w.cfg.Swapper == nil:
		return run, errNoJournal
	case len(want) == 0:
		return run, ErrOriginalsChanged
	}
	if !w.purging.TryLock() {
		return run, ErrPurgeRunning
	}
	defer w.purging.Unlock()
	w.Replay()

	if b, why := w.purgeBusy(ctx); b {
		run.Waiting = &Waiting{Reason: why, Detail: busyDetail(why, false), Since: run.At}
		return run, fmt.Errorf("%w: %s", ErrPurgeWaiting, run.Waiting.Detail)
	}

	// Every film first, as the person saw it.
	ids := make([]string, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	probes := map[string]probeResult{}
	// The connectors' seeding answers, asked once per film outside the
	// worker's lock; the exchange's check under the lock reads them again.
	seeds := map[string]seeding.Answer{}
	problem, perr := w.problemsNow()
	for _, id := range ids {
		rec, ok, err := w.cfg.Store.Fix(id)
		switch {
		case err != nil:
			return run, storeErr(err)
		case !ok:
			return run, fmt.Errorf("%w: %s", ErrNotFound, id)
		case !keptCandidate(rec):
			return run, &NotDeletableError{FixID: id, Reason: notKeptReason(rec)}
		}
		if why := problemWhy(id, problem, perr); why != "" {
			return run, &NotDeletableError{FixID: id, Reason: why}
		}
		seeds[id] = w.askSeeding(ctx, rec.LocalPath, rec.AnalysedSize)
		ko, _ := w.keptOf(rec, probes, seeds[id])
		switch {
		case !ko.Eligible:
			return run, &NotDeletableError{FixID: id, Reason: ko.Reason}
		case ko.ConfirmToken != want[id]:
			return run, ErrOriginalsChanged
		}
	}

	allowed := map[string]bool{}
	held := map[string]int{} // held name → index in run.Films
	for _, id := range ids {
		if len(run.Films) == PurgeMaxNames {
			run.Stopped = fmt.Sprintf("a request acts on at most %d films; ask again for the rest", PurgeMaxNames)
			run.StopCode = PurgeStopCap
			break
		}
		if ctx.Err() != nil {
			run.Stopped, run.StopCode = "the request ended before the run did", PurgeStopRequestEnded
			break
		}
		if len(run.Films) > 0 {
			if b, why := w.purgeBusy(ctx); b {
				code := PurgeStopPlaying
				if why == analysis.WaitUnreachable {
					code = PurgeStopUnreachable
				}
				run.Waiting = &Waiting{Reason: why, Detail: busyDetail(why, true), Since: w.clock.Now()}
				run.Stopped, run.StopCode = run.Waiting.Detail+"; the rest waits for the next request", code
				break
			}
		}
		// A "something was wrong" a person reported since the list was shown
		// (or since the film before) stops the exchange; read outside the
		// worker's lock, as the plans service answers it.
		problem, perr := w.problemsNow()
		out := w.exchangeOriginal(id, want[id], by, probes, seeds[id], problemWhy(id, problem, perr))
		run.Films = append(run.Films, out)
		if out.Outcome != DeleteHeld {
			run.Stopped = out.Note
			switch out.Outcome {
			case DeleteConflict:
				run.StopCode = PurgeStopConflict
			case DeleteRefused:
				run.StopCode = PurgeStopRefused
			default:
				run.StopCode = PurgeStopFailed
			}
			break
		}
		allowed[out.HeldOriginal] = true
		held[out.HeldOriginal] = len(run.Films) - 1
	}
	if len(allowed) == 0 {
		return run, nil
	}
	// A run the exchanges stopped (playback, a media server that stopped
	// answering, a conflict, a refusal, a failure, the request's end) purges
	// nothing now: the originals it held stay due, and the automatic purge
	// removes them at the next quiet moment under every rule of a run. Only
	// the cap lets the purge go on.
	if run.StopCode != "" && run.StopCode != PurgeStopCap {
		return run, nil
	}
	// The idle rule again before the first unlink: purgeNames asks it only
	// between two names, and the exchanges took time.
	if b, why := w.purgeBusy(ctx); b {
		code := PurgeStopPlaying
		if why == analysis.WaitUnreachable {
			code = PurgeStopUnreachable
		}
		run.Waiting = &Waiting{Reason: why, Detail: busyDetail(why, true), Since: w.clock.Now()}
		run.Stopped, run.StopCode = run.Waiting.Detail+"; the held originals are deleted at the next quiet moment", code
		return run, nil
	}

	// The purge of the held originals, as a person's run.
	pr := PurgeRun{At: w.clock.Now(), Acted: []PurgeAction{}}
	err := w.purgeNames(ctx, &pr, w.purgeSetup(true), allowed, "")
	run.Purge, run.Removed, run.FreedBytes = &pr, pr.Removed, pr.FreedBytes
	for _, a := range pr.Acted {
		i, ok := held[a.Item.Name]
		if !ok {
			continue
		}
		switch a.Outcome {
		case PurgeRemoved:
			run.Films[i].Outcome, run.Films[i].FreedBytes = DeleteDeleted, a.Item.Size
			run.Films[i].Note = "the copy took the original's name and the original was deleted"
		default:
			run.Films[i].Note = heldNote + " (" + a.Outcome + ": " + a.Note + ")"
		}
	}
	if run.Stopped == "" && pr.Stopped != "" {
		run.Stopped, run.StopCode, run.Waiting = pr.Stopped, pr.StopCode, pr.Waiting
	}
	if run.Removed > 0 {
		w.cfg.Logf("delete original: %d original(s) deleted, %s freed", run.Removed, gb(run.FreedBytes))
	}
	return run, err
}

// heldNote is what a film whose original waits under its hidden name reads.
const heldNote = "the copy took the original's name; the original is held under a hidden name and deleted at the next quiet moment"

// notParkedNote: the exchange was good, but the original is not known to be
// under its hidden name yet, so its deletion is not promised.
const notParkedNote = "the copy took the original's name, but the original could not be moved to its hidden name yet; " +
	"the next start of the service tries that again, and the original is deleted only after it"

func busyDetail(why string, started bool) string {
	switch {
	case why == analysis.WaitUnreachable && started:
		return "the media server stopped answering, so whether something plays is not known"
	case why == analysis.WaitUnreachable:
		return "the media server does not answer, so whether something plays is not known"
	case started:
		return "something started playing"
	}
	return "something is playing on the media server"
}

// notKeptReason says why a fix is not one kept as both.
func notKeptReason(rec Record) string {
	switch {
	case rec.State != StateDone:
		return "this fix is " + string(rec.State) + ", not a published copy"
	case rec.Result == nil || rec.Result.Sibling == "":
		return "this fix published no copy"
	case rec.Result.Replaced:
		return "the copy already holds the original's name"
	case rec.Result.KeptCopy != "":
		return "the copy was not published"
	case rec.LaterReplace != nil:
		return "the copy takes the original's place by itself once seeding has ended"
	}
	return "this fix has no original kept next to its copy"
}

// exchangeOriginal checks one film again under the worker's lock and, when it
// is still as the person saw it, makes the exchange that puts the copy in the
// original's place. The request is recorded on the fix before the exchange,
// so an exchange a crash interrupts is still known as a person's. problem is
// why an unanswered "something was wrong" holds the film (problemWhy, read
// just before), or "": the exchange is refused when it is set.
func (w *Worker) exchangeOriginal(id, token, by string, probes map[string]probeResult, pre seeding.Answer, problem string) DeleteOriginalOutcome {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := DeleteOriginalOutcome{FixID: id, Outcome: DeleteRefused}
	rec, ok, err := w.cfg.Store.Fix(id)
	switch {
	case err != nil:
		out.Outcome, out.Note = DeleteFailed, "the local database failed: "+err.Error()
		return out
	case !ok:
		out.Note = "the fix is gone"
		return out
	case !keptCandidate(rec):
		out.Title, out.Note = rec.Title, notKeptReason(rec)
		return out
	}
	out.Title = rec.Title
	if problem != "" {
		out.Note = "the original was not deleted: " + problem + ". Nothing in the library was changed"
		return out
	}
	ko, f := w.keptOf(rec, probes, pre)
	switch {
	case !ko.Eligible:
		out.Note = ko.Reason
		return out
	case ko.ConfirmToken != token:
		out.Note = "the film changed since it was shown; nothing was changed"
		return out
	}
	if w.cur != nil {
		if r, ok := rootOf(w.cur.rec.LocalPath, w.cfg.Roots); ok && r == f.root {
			out.Note = fmt.Sprintf("%q is being fixed on this library now; try again when it ends", w.cur.rec.Title)
			return out
		}
	}
	rec.DeleteOriginal = &DeleteOriginal{At: w.clock.Now(), By: by}
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		out.Outcome, out.Note = DeleteFailed, "the local database failed: "+err.Error()
		return out
	}
	// The exchange reads both names again right before it moves anything:
	// the original recorded when the copy was verified, and the copy its publication journaled.
	got, err := w.cfg.Swapper.Replace(swap.LaterReplaceJob(f.pub.JobID), rec.LocalPath, f.pub.Path, f.orig, f.pub.NewFile)
	applyDeleteOriginal(&rec, got, err)
	if serr := w.cfg.Store.SaveFix(rec); serr != nil {
		w.cfg.Logf("delete original: saving fix %s: %v", rec.ID, serr)
	} else {
		w.tellLostCopy(rec)
	}
	if rec.Result.Replaced {
		w.afterPlacement(rec, RescanAfterReplace)
	}
	switch d := rec.DeleteOriginal; {
	case d.Stopped != "" && got.State == swap.StateConflict: // also when the copy was found under the film's name
		out.Outcome, out.Note = DeleteConflict, d.Stopped
	case rec.Result.Replaced && rec.Result.HeldOriginal != "":
		out.Outcome, out.HeldOriginal, out.Note = DeleteHeld, rec.Result.HeldOriginal, heldNote
		w.cfg.Logf("delete original: fix %s: the copy took the original's name %s; the original is held under %s and due",
			rec.ID, rec.Result.Sibling, rec.Result.HeldOriginal)
	case d.Stopped != "":
		out.Outcome, out.Note = DeleteRefused, d.Stopped
	default:
		out.Outcome, out.Note = DeleteFailed, d.Note
	}
	return out
}

// problemWhy is why an unanswered "something was wrong" keeps the original of
// fix id (problemsNow's answer), or "" when nothing holds it.
func problemWhy(id string, problem map[string]bool, err error) string {
	switch {
	case err != nil:
		return "whether a problem was reported with this copy could not be read (" + err.Error() + ")"
	case problem[id]:
		return ProblemOpenReason
	}
	return ""
}

// applyDeleteOriginal carries the outcome of a delete-original exchange into
// its fix: published (done, or exchanged with only the parking left to a
// later start) makes the copy's place the original's name. The original is held
// only when the job is done; until then the fix says where it may be
// (placeOriginal) and the request that it was not parked yet (notParkedNote).
// A conflict or refusal stops the request for good, and one that lost or moved
// the copy corrects the fix (correctAfterConflict), and with it what an earlier
// stopped replace said of the files (moveStaleStop). Anything else waits for
// the next start, which finishes the journal's job.
func applyDeleteOriginal(rec *Record, r swap.Record, err error) {
	d := *rec.DeleteOriginal
	switch r.State {
	case swap.StateDone, swap.StateExchanged:
		rec.Result.Sibling, rec.Result.Replaced = r.Path, true
		placeOriginal(rec.Result, r)
		// An end told before may not have reached the journal, and the next start
		// found the exchange good: its stop no longer holds the purge back.
		rec.LaterReplace, d.Stopped, d.Note = nil, "", ""
		if rec.Result.HeldOriginal == "" {
			d.Note = notParkedNote
		}
	case swap.StateConflict, swap.StateRefused:
		why := r.Note
		if why == "" && err != nil {
			why = err.Error()
		}
		lead := "the original was not deleted: "
		if uncleanReplace(r) {
			lead = "the original was not deleted, and the exchange did not end cleanly: "
		}
		d.Stopped, d.Note = lead+why+nothingOverwritten(r), ""
		if at := copyPlace(r); at != "" && at != r.Converted {
			d.Stopped += "; the copy was set aside at " + at
		}
		correctAfterConflict(rec, r, d.Stopped)
		moveStaleStop(rec)
	default:
		d.Note = "the exchange that deletes the original did not finish"
		if err != nil {
			d.Note += " (" + err.Error() + ")"
		}
		d.Note += "; the next start of the service finishes it"
	}
	rec.DeleteOriginal = &d
}

// releasedNames is the eligible names of originals a person asked to delete.
func releasedNames(items []purge.Candidate) []purge.Candidate {
	var out []purge.Candidate
	for _, c := range items {
		if c.State == purge.Eligible && c.Kind == swap.PurgeReleasedOriginal {
			out = append(out, c)
		}
	}
	return out
}
