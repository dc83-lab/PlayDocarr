// Package purge plans the retention purge: which hidden names the service
// left behind may be removed now, which wait, and which are never removed.
//
// The planner is pure. It reads the placement journal, the fix records, the
// retention period of each library root, the clock and one existence check
// per name, and returns a list; it removes nothing. Removing an eligible name
// is swap.Swapper.Purge, which re-checks the name through the descriptors it
// unlinks with. The rules are the decision record's
// (docs/decisions/2026-12-06-retention-purge-open-questions.md):
//
//   - a name is a candidate only when it is recomputed from a finished
//     journal record and equals that record's name byte for byte, inside a
//     configured library root and the record's own folder;
//   - the copy's undo is done and its fix reads undone;
//   - the library's retention days have passed since the later of the undo
//     record's time and the fix's undone time;
//   - no unfinished, conflicting or refused record touches the same file,
//     and no earlier purge of it stopped at a conflict.
//
// Never removed: visible copies, originals, quarantine names, the hidden
// second name of a live copy (kept), a verified copy kept after a failed
// publish (needs a person), a held name of a job with any undo_replace record,
// and held originals until their rules pass (held.go). The one held
// original that is due is one a person asked to delete ("Delete original" on
// a film kept as both): due at once, as a released_original.
//
// A replace's held original is judged on the rules of
// docs/decisions/2026-12-18-held-original-purge-evidence.md (held.go): the
// time since the exchange, every fix kind confirmed on the device, no open
// conflict, the copy still at the library name, and never after the copy was
// superseded before it was seen playing. While heldOriginalPurgeOn is off it
// stays kept even when every rule passes.
package purge

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// State is where one listed name stands.
type State string

const (
	// Eligible: a person's run may remove the name now.
	Eligible State = "eligible"
	// Waiting: the name becomes eligible later (retention days, an
	// unfinished record, a fix not yet recorded as undone).
	Waiting State = "waiting"
	// NeedsPerson: the purge never removes the name on its own; a person
	// looks at it (a conflict, a kept copy, a name the journal disagrees on).
	NeedsPerson State = "needs_person"
	// Kept: the purge does not remove the name as things stand; the reason
	// says why.
	Kept State = "kept"
	// Gone: the name is no longer there.
	Gone State = "gone"
)

// Kinds the planner lists beside swap's purge kinds. Neither is a kind
// swap.Swapper.Purge accepts, so neither can reach an unlink.
const (
	// KindLiveSecondName is the hidden second name a link-route publish left
	// on a copy that is still published.
	KindLiveSecondName swap.PurgeKind = "live_second_name"
	// KindKeptCopy is a verified copy kept under its hidden name after its
	// publish did not complete.
	KindKeptCopy swap.PurgeKind = "kept_copy"
)

// Fix states the planner reads (fixqueue.State values).
const (
	FixDone   = "done"
	FixFailed = "failed"
	FixUndone = "undone"
)

// Fix is one fix record as the planner needs it.
type Fix struct {
	ID    string
	State string // a fixqueue state: done, failed, undone, …
	// JobID is the attempt whose publication the fix holds (fixqueue
	// Record.JobID).
	JobID    string
	UndoneAt time.Time
	// KeptCopy is where a verified copy was left after its publish did not
	// complete (fix.Result.KeptCopy).
	KeptCopy string
	// DeleteOriginalAt is when a person asked to delete the original of this
	// fix, kept as both until then ("Delete original"); zero otherwise. The
	// original the exchange then holds is due at once.
	DeleteOriginalAt time.Time
	// KindsConfirmed is whether every fix kind the job applied is confirmed
	// now for the plan's device and its bound app; KindsWhy says why not ("":
	// it could not be told). Only a replaced fix's is read.
	KindsConfirmed bool
	KindsWhy       string
	// TestOpen: this film tests its kind and nobody answered yet, neither
	// "played right" nor by letting the waiting films go without the test. It
	// holds the original even where another film confirmed the kind before.
	TestOpen bool
	// Complaints are the open "something was wrong" complaints about this
	// very copy (its test answered so, or the copy reported later): each is
	// closed only by a person dismissing it, and any one holds the original.
	Complaints []Complaint
	// SeenDirectPlay: the media server's direct play of this very copy is on
	// record (a sighting the server recorded; a person's answer alone is
	// not one). False when it is not known.
	SeenDirectPlay bool
	// SupersededUnseenAt is when the copy at the library name was first found
	// replaced or gone while it had no direct play on record; never cleared.
	// Its held original is never purged.
	SupersededUnseenAt time.Time
}

// Complaint is one open complaint about a fix's copy.
type Complaint struct {
	ID string `json:"id"`
	// DeviceID is the device the copy was not right on and Device its name;
	// either may be "" when it is not known.
	DeviceID string    `json:"device_id,omitempty"`
	Device   string    `json:"device,omitempty"`
	At       time.Time `json:"at,omitzero"` // zero: not recorded
}

// Input is everything one plan is made from.
type Input struct {
	// Journal is the placement journal: the latest record of every job,
	// finished or not. Earlier purge conflicts are its purge records in the
	// conflict state.
	Journal []swap.Record
	Fixes   []Fix
	// Roots are the configured library roots.
	Roots []string
	// RetentionDays is each root's retention period (placement settings);
	// 0 = eligible as soon as the undo is done. A root missing here, or a
	// negative period, keeps its names waiting.
	RetentionDays map[string]int
	Now           time.Time
	// Exists reports whether a name is there now (an lstat). It is the
	// planner's only read of the disk; an error keeps the name waiting.
	Exists func(path string) (bool, error)
	// ReadHeld reads, for a finished replace, whether the film's library
	// name still holds the journaled copy and the held original's link
	// count. nil: nothing can be read, and every held original stays.
	ReadHeld func(pub swap.Record) HeldRead
	// Explain asks for Candidate.Held on every held original: a list a person
	// reads. It changes no state or reason; without it an original already
	// kept for good is not read from the disk, which the automatic purge's
	// look would otherwise do at every turn.
	Explain bool
}

// Candidate is one listed name.
type Candidate struct {
	Kind  swap.PurgeKind `json:"kind"`
	FixID string         `json:"fix_id,omitempty"`
	// Job is the publication or undo job whose name this is.
	Job  string `json:"job_id"`
	Name string `json:"name"`
	// Pool and Disk, for a name of a job on a pool's member disk, are the same
	// file under the library root (PoolName) and the disk's top folder: what a
	// person is shown beside Name. Nothing is decided from them.
	Pool string `json:"pool_name,omitempty"`
	Disk string `json:"disk,omitempty"`
	// Keep, for a second name, is the copy's other name, which stays.
	Keep       string    `json:"keep,omitempty"`
	Root       string    `json:"root,omitempty"`
	Size       int64     `json:"size"`
	Since      time.Time `json:"since,omitzero"`
	EligibleAt time.Time `json:"eligible_at,omitzero"`
	State      State     `json:"state"`
	Reason     string    `json:"reason"`
	// Held, on a held original judged by the rules of held.go, is every rule's
	// answer and what a person can do (Input.Explain). Nil for any other kind,
	// for one gone, and for one no rule could release (an undone replace, a
	// held name the service does not derive).
	Held *HeldView `json:"held,omitempty"`
	// Identity is the copy's journaled identity, what Purge re-checks.
	Identity fsops.Identity `json:"-"`
	// Visible and VisibleIdentity, for a held original, are the library name
	// the exchange gave the copy and the copy's journaled identity: Purge
	// removes the original only while that name still holds that copy.
	Visible         string         `json:"-"`
	VisibleIdentity fsops.Identity `json:"-"`
	// Member is the route of a job that ran on a pool's member disk: Purge
	// reaches the name through the folder recorded there.
	Member *swap.MemberRoute `json:"-"`
	// Due: every rule of the plan lets it go; what may still hold it (a fix
	// running on its library, originals paused there) ends by itself or with
	// the owner's next yes.
	Due bool `json:"-"`
	// MarkSupersededUnseen, on a held original, asks the caller to record on
	// the fix that its copy was superseded before it was seen playing
	// (Fix.SupersededUnseenAt): this plan was the first to see it.
	MarkSupersededUnseen bool `json:"-"`
}

// PoolName is how the pool names the file of a job on a member disk
// (swap.PoolName); Name itself otherwise. It is the name under the library root.
func (c Candidate) PoolName() string { return swap.PoolName(swap.Record{Member: c.Member}, c.Name) }

// Swap is the candidate as swap.Swapper.Purge takes it.
func (c Candidate) Swap() swap.PurgeCandidate {
	return swap.PurgeCandidate{Kind: c.Kind, Job: c.Job, Path: c.Name, Keep: c.Keep, Identity: c.Identity,
		Visible: c.Visible, VisibleIdentity: c.VisibleIdentity, Member: c.Member}
}

// NoExchangeTime is why a held original whose replace journaled no exchange
// time is held (swap.Record.ExchangedAt).
const NoExchangeTime = "no exchange time journaled (written before this version); a person decides"

// ErrNoExists: a plan needs Input.Exists.
var ErrNoExists = errors.New("purge: the plan needs an existence check")

// Plan lists every hidden name the journal and the fix records account for,
// each with its state and the reason. Undone copies come in fix id order, a
// second name before the name that stays; held originals follow in job order.
func Plan(in Input) ([]Candidate, error) {
	if in.Exists == nil {
		return nil, ErrNoExists
	}
	p := newPlanner(in)
	fixes := append([]Fix(nil), in.Fixes...)
	sort.SliceStable(fixes, func(i, j int) bool { return fixes[i].ID < fixes[j].ID })
	var out []Candidate
	for _, f := range fixes {
		switch {
		case f.State == FixUndone && p.replaced(f.JobID):
			// An undone replace: its names (the held original, the converted
			// file's hidden name) are listed with the held originals below.
		case f.State == FixUndone, f.State == FixDone && p.doneUndo(f.JobID) != nil:
			out = append(out, p.undoneCopy(f)...)
		case f.State == FixDone:
			out = append(out, p.liveSecondName(f)...)
		case f.State == FixFailed && f.KeptCopy != "":
			out = append(out, p.keptCopy(f)...)
		}
	}
	out = append(out, p.heldOriginals()...)
	for i := range out {
		if c := &out[i]; c.Member != nil && c.Name != "" {
			c.Pool, c.Disk = c.PoolName(), c.Member.Branch
		}
	}
	return out, nil
}

type planner struct {
	in   Input
	jobs map[string]swap.Record
	// fixes is the fix records by id.
	fixes map[string]Fix
	// order is the job ids sorted, for deterministic walks.
	order []string
}

func newPlanner(in Input) *planner {
	p := &planner{in: in, jobs: map[string]swap.Record{}, fixes: map[string]Fix{}}
	for _, f := range in.Fixes {
		p.fixes[f.ID] = f
	}
	for _, r := range in.Journal {
		if old, ok := p.jobs[r.JobID]; ok && old.UpdatedAt.After(r.UpdatedAt) {
			continue
		}
		p.jobs[r.JobID] = r
	}
	for id := range p.jobs {
		p.order = append(p.order, id)
	}
	sort.Strings(p.order)
	return p
}

// replaced: the fix's publication pubJob is a replace, or a side-by-side
// publish whose copy later replaced the original (swap.LaterReplaceJob) by an
// exchange that did not stop at a conflict or refusal.
func (p *planner) replaced(pubJob string) bool {
	if r, ok := p.jobs[pubJob]; ok && opOf(r) == swap.OpReplace {
		return true
	}
	r, ok := p.jobs[swap.LaterReplaceJob(pubJob)]
	return ok && opOf(r) == swap.OpReplace && r.State != swap.StateConflict && r.State != swap.StateRefused
}

// doneUndo is the finished undo of a keep-both publication, or nil.
func (p *planner) doneUndo(pubJob string) *swap.Record {
	for _, id := range p.order {
		r := p.jobs[id]
		if r.Op == swap.OpUndoKeepBoth && r.Undoes == pubJob && r.State == swap.StateDone {
			return &r
		}
	}
	return nil
}

// undoneCopy lists the names that hold the copy of one undone fix: the
// UndoneName a rename-route undo moved it to, the partial name a link-route
// publish left (the copy's only name after a link-only undo), or both.
func (p *planner) undoneCopy(f Fix) []Candidate {
	base := Candidate{Kind: swap.PurgeUndoneCopy, FixID: f.ID, Job: f.JobID}
	pub, ok := p.jobs[f.JobID]
	if !ok || pub.Op != swap.OpKeepBoth || pub.State != swap.StateDone {
		return []Candidate{hold(base, NeedsPerson, "the journal holds no finished side-by-side publication of this fix; the purge never guesses a name")}
	}
	base.Identity, base.Size = pub.NewFile, pub.NewFile.Size
	undo := p.doneUndo(pub.JobID)
	if undo == nil {
		if r, ok := p.openUndo(pub.JobID); ok {
			return []Candidate{hold(base, Waiting, "the undo "+r.JobID+" of this copy is unfinished; the next start finishes it")}
		}
		return []Candidate{hold(base, NeedsPerson, "the journal holds no finished undo of this copy")}
	}
	base.Identity, base.Size = undo.NewFile, undo.NewFile.Size

	hidden := swap.UndoneName(pub.Path, pub.JobID)
	base.Name = hidden
	if hidden != undo.Quarantine {
		return []Candidate{hold(base, NeedsPerson, fmt.Sprintf("the undo journaled the hidden name %q, not %q as the service derives it; never purged", undo.Quarantine, hidden))}
	}
	partial := ""
	if pub.Converted != "" {
		want, err := fix.PartialPath(pub.Path, pub.JobID)
		if err != nil || want != pub.Converted || undo.Converted != pub.Converted {
			return []Candidate{hold(base, NeedsPerson, fmt.Sprintf("the journal's partial name %q is not the one the service derives for this copy; never purged", pub.Converted))}
		}
		partial = want
	}
	root, why := p.place(pub, undo, hidden, partial)
	base.Root = root
	if why != "" {
		return []Candidate{hold(base, NeedsPerson, why)}
	}

	hidEx, err := p.in.Exists(hidden)
	if err != nil {
		return []Candidate{hold(base, Waiting, "the name cannot be read now ("+err.Error()+"); the next run decides again")}
	}
	partEx := false
	if partial != "" {
		if partEx, err = p.in.Exists(partial); err != nil {
			base.Name = partial
			return []Candidate{hold(base, Waiting, "the name cannot be read now ("+err.Error()+"); the next run decides again")}
		}
	}

	var items []Candidate
	switch {
	case hidEx && partEx:
		second := base
		second.Kind, second.Name, second.Keep = swap.PurgeSecondName, partial, hidden
		items = []Candidate{second, base}
	case hidEx:
		items = []Candidate{base}
	case partEx:
		only := base
		only.Kind, only.Name = swap.PurgeUndoneCopyLinkOnly, partial
		items = []Candidate{only}
	default:
		gone := base
		if r, ok := p.donePurge(pub.JobID); ok {
			gone.Kind, gone.Name = r.Kind, r.Path
			return []Candidate{hold(gone, Gone, "removed by purge job "+r.JobID)}
		}
		return []Candidate{hold(gone, Gone, "the copy's hidden names are no longer there")}
	}

	since := undo.UpdatedAt
	if f.UndoneAt.After(since) {
		since = f.UndoneAt
	}
	present := make([]string, 0, len(items))
	for _, c := range items {
		present = append(present, c.Name)
	}
	chain, chainWhy := p.chainState(f, pub, *undo, []string{hidden, partial}, present)
	for i := range items {
		items[i].Since = since
		if days, ok := p.in.RetentionDays[root]; ok && days >= 0 && days <= maxRetentionDays {
			items[i].EligibleAt = since.Add(time.Duration(days) * 24 * time.Hour)
		}
		st, why := chain, chainWhy
		if st == "" {
			st, why = p.ageState(items[i], root)
		}
		items[i] = hold(items[i], st, why)
	}
	return items
}

// place checks that every name of the chain is a hidden name in the folder of
// the published copy, inside one configured root, and is none of the names a
// purge must never touch. It returns the root, or why the chain is held.
func (p *planner) place(pub swap.Record, undo *swap.Record, names ...string) (string, string) {
	root, ok := rootOf(pub.Path, p.in.Roots)
	if !ok {
		return "", "the copy " + pub.Path + " is not under a configured library root; the purge acts only inside them"
	}
	dir := filepath.Dir(pub.Path)
	for _, n := range names {
		if n == "" {
			continue
		}
		base := filepath.Base(n)
		switch {
		case filepath.Clean(n) != n || !filepath.IsAbs(n):
			return root, "the name " + n + " is not a clean absolute path; never purged"
		case filepath.Dir(n) != dir:
			return root, "the name " + n + " is not in the copy's own folder; never purged"
		case !strings.HasPrefix(base, "."):
			return root, "the name " + n + " is not one of the service's hidden names; never purged"
		case strings.Contains(base, ".dpd-quarantine-"), strings.Contains(base, ".dpd-original-"):
			return root, "the name " + n + " is a quarantine or held original's name; never purged"
		case n == pub.Path, undo != nil && n == filepath.Clean(undo.Source):
			return root, "the name " + n + " is a visible copy or an original; never purged"
		}
		if r, ok := rootOf(n, p.in.Roots); !ok || r != root {
			return root, "the name " + n + " is not under the copy's library root; never purged"
		}
	}
	return root, ""
}

// chainState is the state a record on the same file imposes on every name of
// an undone copy, or "" when none does. names are all the chain's names,
// present the ones there now. The publication and the undo the names come
// from are not counted; a refused purge changed nothing and does not block,
// nor does a refused undo of the same publication that a later undo, the done
// one the names come from, retried successfully, nor an undo of it that ended
// in conflict before touching any name (swap.Record.Untouched) with the same
// later retry. Any other refused or conflict record blocks.
func (p *planner) chainState(f Fix, pub, undo swap.Record, names, present []string) (State, string) {
	touches := func(r swap.Record) bool {
		if r.Undoes == pub.JobID || r.Purges == pub.JobID {
			return true
		}
		for _, a := range []string{r.Path, r.Converted, r.Retention, r.Quarantine, r.Keep} {
			if a == "" {
				continue
			}
			if a == pub.Path {
				return true
			}
			for _, n := range names {
				if n != "" && a == n {
					return true
				}
			}
		}
		return false
	}
	var waiting string
	for _, id := range p.order {
		r := p.jobs[id]
		if r.JobID == pub.JobID || r.JobID == undo.JobID || !touches(r) {
			continue
		}
		switch r.State {
		case swap.StateDone:
			if r.Op == swap.OpPurge {
				for _, n := range present {
					if n == r.Path {
						// Exists found the name again after this purge removed it.
						return NeedsPerson, "a file is under " + n + " again after purge job " + r.JobID + " removed it; a person decides"
					}
				}
			}
		case swap.StateConflict:
			if r.Op == swap.OpPurge {
				return NeedsPerson, "an earlier purge of this copy (job " + r.JobID + ") stopped at a conflict; a person decides before any purge of it"
			}
			if r.Op == swap.OpUndoKeepBoth && r.Undoes == pub.JobID && r.Untouched && undo.UpdatedAt.After(r.UpdatedAt) {
				// An undo that stopped before touching any name, and a later
				// undo of the same publication is done: the retry superseded it.
				continue
			}
			return NeedsPerson, fmt.Sprintf("job %s (%s) on this file ended in conflict; a person decides before any purge of it", r.JobID, opOf(r))
		case swap.StateRefused:
			if r.Op == swap.OpPurge {
				continue
			}
			if r.Op == swap.OpUndoKeepBoth && r.Undoes == pub.JobID && undo.UpdatedAt.After(r.UpdatedAt) {
				// A refused undo moved nothing, and a later undo of the
				// same publication is done: the retry superseded it.
				continue
			}
			return NeedsPerson, fmt.Sprintf("job %s (%s) on this file was refused; a person decides before any purge of it", r.JobID, opOf(r))
		default:
			if waiting == "" {
				waiting = fmt.Sprintf("job %s (%s) on this file is unfinished; the next start finishes it", r.JobID, opOf(r))
			}
		}
	}
	if waiting != "" {
		return Waiting, waiting
	}
	if f.State != FixUndone {
		return Waiting, "the undo is finished in the journal but the fix is not recorded as undone yet; the next start records it"
	}
	return "", ""
}

// maxRetentionDays is placement.MaxRetentionDays (not imported, to keep this
// package free of the settings): a longer period is never counted, so a date
// cannot overflow into the past and make a copy eligible at once.
const maxRetentionDays = 36500

// ageState is eligible once the root's retention days have passed since the
// undo (at once with 0 days), waiting before.
func (p *planner) ageState(c Candidate, root string) (State, string) {
	days, known := p.in.RetentionDays[root]
	switch {
	case !known || days < 0:
		return Waiting, "the retention period of this library is not known"
	case days > maxRetentionDays || c.EligibleAt.IsZero():
		return Waiting, fmt.Sprintf("a retention period of %d days is beyond what this version counts; kept", days)
	case p.in.Now.Before(c.EligibleAt):
		return Waiting, fmt.Sprintf("kept %d days after the undo; eligible at %s", days, c.EligibleAt.UTC().Format("2006-01-02 15:04 UTC")) // read by people; eligible_at carries the machine time
	case days == 0:
		return Eligible, "undone; this library keeps an undone copy no days"
	}
	return Eligible, fmt.Sprintf("undone more than %d days ago", days)
}

// liveSecondName lists the hidden partial name a link-route publish left on a
// copy that is still published. It holds no extra space, and a link-only undo
// needs it to keep the data; it is never purged.
func (p *planner) liveSecondName(f Fix) []Candidate {
	pub, ok := p.jobs[f.JobID]
	if !ok || pub.Op != swap.OpKeepBoth || pub.State != swap.StateDone || pub.Converted == "" {
		return nil
	}
	if ex, err := p.in.Exists(pub.Converted); err != nil || !ex {
		return nil
	}
	root, _ := rootOf(pub.Path, p.in.Roots)
	c := Candidate{Kind: KindLiveSecondName, FixID: f.ID, Job: pub.JobID, Name: pub.Converted, Root: root,
		Size: pub.NewFile.Size, Identity: pub.NewFile}
	return []Candidate{hold(c, Kept, "the hidden second name of a published copy: it takes no extra space and an undo on this library needs it; never purged")}
}

// keptCopy lists a verified copy kept after its publish did not complete. A
// person decides what happens to it; the purge never removes it.
func (p *planner) keptCopy(f Fix) []Candidate {
	if ex, err := p.in.Exists(f.KeptCopy); err != nil || !ex {
		return nil
	}
	root, _ := rootOf(f.KeptCopy, p.in.Roots)
	c := Candidate{Kind: KindKeptCopy, FixID: f.ID, Job: f.JobID, Name: f.KeptCopy, Root: root}
	if pub, ok := p.jobs[f.JobID]; ok {
		c.Size, c.Identity = pub.NewFile.Size, pub.NewFile
	}
	return []Candidate{hold(c, NeedsPerson, "a verified copy kept after its publish did not complete; a person decides, the purge never removes it")}
}

// heldOriginals lists the originals finished replaces hold under their
// retention names, and the converted files of undone replaces. A held
// original is judged on the rules of held.go and stays kept while the
// automatic purge of held originals is off; the converted file of an undone
// replace is judged by undonereplace.go. A replace that followed a side-by-side publish
// (swap.LaterReplaceJob) belongs to the fix of that publish.
//
// A held original's retention clock starts at the exchange the journal
// recorded, or, on a pool's member disk, when the pool was seen to serve the
// copy (swap.ServedSince, the candidate's Since); a finished
// replace journaled before that field existed is held for a person.
func (p *planner) heldOriginals() []Candidate {
	var out []Candidate
	for _, id := range p.order {
		pub := p.jobs[id]
		if (pub.Op != "" && pub.Op != swap.OpReplace) || pub.State != swap.StateDone {
			continue
		}
		fixID, _ := fixIDOf(swap.PublicationJob(pub.JobID))
		root, _ := rootOf(swap.PoolName(pub, pub.Path), p.in.Roots)
		held := Candidate{Kind: swap.PurgeHeldOriginal, FixID: fixID, Job: pub.JobID, Name: pub.Retention, Root: root,
			Size: pub.Original.Size, Identity: pub.Original, Visible: pub.Path, VisibleIdentity: pub.NewFile,
			Since: swap.ServedSince(pub), Member: pub.Member}
		undos := p.undoReplaces(pub.JobID)
		why := ""
		retention, _ := swap.Names(pub.Path, pub.JobID)
		switch {
		case retention == "" || retention != pub.Retention:
			why = fmt.Sprintf("the journal's held name %q is not the one the service derives; never purged", pub.Retention)
		case len(undos) > 0:
			// An undone replace never starts a clock.
			held.Since = time.Time{}
			why = "its replace was undone, so the held name may be a second name of the converted file; never purged"
		case p.released(fixID, pub) != nil:
			out = append(out, p.releasedOriginal(held, pub, *p.released(fixID, pub)))
			continue
		default:
			var f *Fix
			if x, ok := p.fixes[fixID]; ok {
				f = &x
			}
			// A held item never stops the plan of the others.
			out = append(out, p.judgeHeld(held, pub, f))
			continue
		}
		out = append(out, p.present(held, Kept, why))
		for _, u := range undos {
			if u.State != swap.StateDone {
				continue
			}
			c := Candidate{Kind: swap.PurgeUndoneReplace, FixID: fixID, Job: u.JobID, Name: u.Quarantine, Root: root,
				Size: u.NewFile.Size, Identity: u.NewFile, Since: u.UpdatedAt, Member: u.Member}
			out = append(out, p.judgeUndoneReplace(c, pub, u))
		}
	}
	return out
}

// released is the fix whose person asked to delete the original that the
// finished exchange pub holds, or nil: pub must be the exchange that followed
// that fix's own side-by-side publish (swap.LaterReplaceJob), and the fix
// still done.
func (p *planner) released(fixID string, pub swap.Record) *Fix {
	f, ok := p.fixes[fixID]
	if !ok || f.DeleteOriginalAt.IsZero() || f.State != FixDone || pub.JobID != swap.LaterReplaceJob(f.JobID) {
		return nil
	}
	return &f
}

// releasedOriginal lists an original a person asked to delete: due at once,
// unless an earlier purge of it stopped at a conflict (a person looks first)
// or one has not finished (the next run's replay ends it).
func (p *planner) releasedOriginal(held Candidate, pub swap.Record, f Fix) Candidate {
	held.Kind, held.Since, held.EligibleAt = swap.PurgeReleasedOriginal, pub.UpdatedAt, pub.UpdatedAt
	for _, id := range p.order {
		r := p.jobs[id]
		if r.Op != swap.OpPurge || r.Purges != pub.JobID {
			continue
		}
		switch r.State {
		case swap.StateConflict:
			if strings.Contains(r.Note, swap.VisibleNotCopy) {
				return p.present(held, NeedsPerson, "an earlier purge of this original found the film's visible file was not the verified copy any more; the original is kept and a person decides")
			}
			return p.present(held, NeedsPerson, "an earlier purge of this original found a different file under its name; a person decides")
		case swap.StatePlanned:
			return p.present(held, Waiting, "a purge of this original has not finished; the next run ends it first")
		}
	}
	return p.present(held, Eligible, fmt.Sprintf("a person asked on %s to delete this original; the fixed copy holds its name",
		f.DeleteOriginalAt.UTC().Format("2006-01-02")))
}

func (p *planner) undoReplaces(pubJob string) []swap.Record {
	var out []swap.Record
	for _, id := range p.order {
		if r := p.jobs[id]; r.Op == swap.OpUndoReplace && r.Undoes == pubJob {
			out = append(out, r)
		}
	}
	return out
}

// present gives c state st, or gone when its name is no longer there. A name
// that cannot be read keeps st. One gone from the pool's disk its job ran on is
// gone only when the pool does not have it either: on another disk it is for a
// person.
func (p *planner) present(c Candidate, st State, why string) Candidate {
	if c.Name != "" {
		if ex, err := p.in.Exists(c.Name); err == nil && !ex {
			if c.Member != nil {
				if ex, err := p.in.Exists(c.PoolName()); err != nil || ex {
					return hold(c, NeedsPerson, swap.NotOnItsDisk+": "+c.Name+" is gone, and the pool may still have "+
						c.PoolName()+" on another disk; a person decides")
				}
			}
			return hold(c, Gone, "the name is no longer there")
		}
	}
	return hold(c, st, why)
}

func (p *planner) openUndo(pubJob string) (swap.Record, bool) {
	for _, id := range p.order {
		r := p.jobs[id]
		if r.Op == swap.OpUndoKeepBoth && r.Undoes == pubJob &&
			r.State != swap.StateDone && r.State != swap.StateConflict && r.State != swap.StateRefused {
			return r, true
		}
	}
	return swap.Record{}, false
}

func (p *planner) donePurge(pubJob string) (swap.Record, bool) {
	var last swap.Record
	found := false
	for _, id := range p.order {
		r := p.jobs[id]
		if r.Op == swap.OpPurge && r.Purges == pubJob && r.State == swap.StateDone &&
			(!found || r.UpdatedAt.After(last.UpdatedAt)) {
			last, found = r, true
		}
	}
	return last, found
}

func hold(c Candidate, st State, why string) Candidate {
	c.State, c.Reason = st, why
	if st != Eligible && st != Waiting {
		c.EligibleAt = time.Time{}
	}
	return c
}

// rootOf is the longest configured root that holds path. Unlike the worker's
// form it reads nothing from disk: journaled names are compared as written.
func rootOf(path string, roots []string) (string, bool) {
	best := ""
	for _, r := range roots {
		r = filepath.Clean(r)
		rel, err := filepath.Rel(r, path)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
			continue
		}
		if len(r) > len(best) {
			best = r
		}
	}
	return best, best != ""
}

// fixIDOf is the fix id in an attempt's job id (id-attempt).
func fixIDOf(jobID string) (string, bool) {
	i := strings.LastIndexByte(jobID, '-')
	if i <= 0 {
		return "", false
	}
	return jobID[:i], true
}

func opOf(r swap.Record) swap.Op {
	if r.Op == "" {
		return swap.OpReplace
	}
	return r.Op
}

// PlanHash names the set of eligible names in items: a person's run acts only
// on the list that person saw, so a run is started with the hash of that list
// and refused when the list has changed since (a name became eligible, one
// went, a size changed). The hash covers only eligible names, in a fixed
// order; "" means none is eligible.
func PlanHash(items []Candidate) string {
	var keys []string
	for _, c := range items {
		if c.State == Eligible {
			keys = append(keys, fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d", c.Kind, c.Job, c.Name, c.Keep, c.Size))
		}
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// EligibleNames is the set of eligible names in items, by name.
func EligibleNames(items []Candidate) map[string]bool {
	out := map[string]bool{}
	for _, c := range items {
		if c.State == Eligible {
			out[c.Name] = true
		}
	}
	return out
}
