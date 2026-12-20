package purge

// The rules a replace's held original is judged on
// (docs/decisions/2026-12-18-held-original-purge-evidence.md). Each rule only
// ever holds more: anything unknown, missing or unreadable holds the original,
// with a reason. The first rule that holds it gives the reason the list shows.

import (
	"fmt"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// heldOriginalPurgeOn is the switch for the automatic purge of held
// originals. Off, every held original stays Kept even when every rule below
// passes. The wider playback watcher the decision's item 6 asks for is built
// (part 2 of the decision's work); this switch and swap's heldOriginalUnlinkOn
// still stay off until a separate decision the owner sees turns them on
// together (docs/decisions/2026-12-18-held-original-purge-evidence.md). A var only so
// the tests can judge the rules with it on; nothing else sets it.
var heldOriginalPurgeOn = false

// HeldOriginalPurgeOn: the service deletes held originals by itself.
func HeldOriginalPurgeOn() bool { return heldOriginalPurgeOn }

// Reasons a held original is kept, as the list shows them.
const (
	// SupersededUnseen: the copy at the library name was replaced (an *arr
	// upgrade, a deletion) before it was ever seen playing; the original is
	// held for good (decision item 3, spec §2.13), even once the exact copy
	// is back.
	SupersededUnseen = "superseded before it was seen playing; never deleted by the service"
	// HeldPurgeOff: every rule passes, and only the switch holds it.
	HeldPurgeOff = "its time is up and every check passed, but this version does not delete held originals by itself"
	// ReportedWrong begins the reason of an original held by an open
	// complaint about its copy (conflict a); the devices and dates follow.
	ReportedWrong = `this copy was reported "something was wrong"`
	// NotSeenSinceReplace: no direct play of this very copy is on record
	// (decision item 6: nothing is purged before a sighting).
	NotSeenSinceReplace = "its copy has not been seen playing directly on its device since it took the film's name"
	// Renumbered: the copy at the film's name, or the held original, is
	// there only under device or inode numbers a reboot changed. Not
	// another file (it is not conflict c and marks nothing), but the purge
	// never deletes an original it can no longer recognise strictly
	// (docs/decisions/2026-12-16-file-identity-across-reboots.md).
	Renumbered = "renumbered by a reboot; the service never deletes an original after that, a person may"
	// KindsNotRead: no answer whether the fix's kinds are confirmed.
	KindsNotRead = "whether this fix's kind is confirmed on its device could not be read; the original stays"
)

// VisibleState is what a read of the film's library name found.
type VisibleState int

const (
	// VisibleUnknown: the name could not be read (or this platform cannot
	// tell); the original stays and the next plan reads it again.
	VisibleUnknown VisibleState = iota
	// VisibleCopy: the name holds the copy the exchange journaled, strictly:
	// the same device, inode, size and modification time.
	VisibleCopy
	// VisibleNotCopy: the name is missing or holds anything else (conflict c).
	VisibleNotCopy
	// VisibleRenumbered: the name holds the journaled copy's content under
	// device or inode numbers a reboot changed. Not conflict c, but the
	// original is kept (Renumbered).
	VisibleRenumbered
)

// HeldRead is what the disk says of one held original: whether the film's
// library name still holds the journaled copy, why not, and the held
// original's link count (0 = unknown). HeldMoved, when set, says that the
// held name no longer has the device and inode numbers the exchange
// journaled (a reboot renumbered it, or it is another file): the original
// is kept.
type HeldRead struct {
	Visible   VisibleState
	Why       string
	Links     int
	HeldMoved string
	// OtherDisk, with HeldMoved, says that it is about the disks of a pool: the
	// replace ran on one disk, and the pool now has the film's copy or the held
	// original on another, or on several. HeldMoved says where each is. Visible is
	// then unknown: a moved copy is not a superseded one.
	OtherDisk bool
}

// judgeHeld decides a held original of a finished, not undone, not released
// replace pub whose fix is f (nil when the fix record is not found). held is
// the candidate with Since set from swap.ServedSince. It returns the candidate
// with its state, reason and, when conflict c is seen on a copy never seen
// playing, MarkSupersededUnseen. With Input.Explain an original still there
// also carries every rule's answer (Candidate.Held).
func (p *planner) judgeHeld(held Candidate, pub swap.Record, f *Fix) Candidate {
	if !p.in.Explain && f != nil && !f.SupersededUnseenAt.IsZero() {
		return p.present(held, Kept, SupersededUnseen) // kept whatever the disk holds: not read
	}
	read := HeldRead{Why: "this version cannot read the film's library name"}
	if p.in.ReadHeld != nil {
		read = p.in.ReadHeld(pub)
	}
	c := p.judgeRead(held, pub, f, read)
	if p.in.Explain && c.State != Gone {
		c.Held = p.heldView(held, pub, f, read)
	}
	return c
}

// judgeRead is judgeHeld on what was read of the film's name and the held one.
func (p *planner) judgeRead(held Candidate, pub swap.Record, f *Fix, read HeldRead) Candidate {
	if f != nil && !f.SupersededUnseenAt.IsZero() {
		return p.present(held, Kept, SupersededUnseen)
	}
	if read.OtherDisk {
		// Not present: the held name itself may be gone from its disk.
		return hold(held, NeedsPerson, read.HeldMoved+"; a person decides")
	}
	switch read.Visible {
	case VisibleNotCopy:
		why := notCopyWhy(read, pub)
		if f != nil && !f.SeenDirectPlay {
			c := p.present(held, Kept, SupersededUnseen+" ("+why+")")
			c.MarkSupersededUnseen = c.State == Kept // a held name already gone holds nothing to keep
			return c
		}
		return p.present(held, NeedsPerson, why+"; a person decides")
	case VisibleRenumbered:
		// The copy is there, so nothing is marked; but the purge never
		// deletes after a renumbering, so the original is never offered.
		return p.present(held, Kept, Renumbered)
	}
	if read.HeldMoved != "" {
		return p.present(held, Kept, Renumbered+" ("+read.HeldMoved+")")
	}
	if pub.ExchangedAt.IsZero() {
		// The retention clock starts at the exchange, and only the journal
		// says when that was; a file's time is never read for it.
		return p.present(held, NeedsPerson, NoExchangeTime)
	}
	if f == nil {
		return p.present(held, NeedsPerson, "no fix record holds this replace; a person decides")
	}
	if len(f.Complaints) > 0 {
		return p.present(held, NeedsPerson, complaintsReason(f.Complaints))
	}
	if st, why := p.heldChain(pub); st != "" {
		return p.switched(p.present(held, st, why))
	}
	if read.Visible != VisibleCopy {
		return p.switched(p.present(held, Waiting, unreadWhy(read)+"; the next run reads it again"))
	}

	days, ends, st, why := p.heldPeriod(held, pub)
	if st != "" {
		return p.switched(p.present(held, st, why))
	}
	held.EligibleAt = ends
	// Hold-while-linked is always on here: a held original that still
	// reports another link is probably seeding, whatever the library says.
	settings := placement.Settings{RetentionDays: days, HoldWhileLinked: true}
	ok, why := placement.PurgeAllowed(settings, placement.Held{Since: swap.ServedSince(pub), KindsConfirmed: f.KindsConfirmed,
		KindsWhy: kindsWhy(*f), FixedHasLibraryName: true, Links: read.Links}, p.in.Now)
	switch {
	case !ok && p.in.Now.Before(held.EligibleAt):
		return p.switched(p.present(held, Waiting, heldAgeWhy(pub, days, held.EligibleAt)))
	case !ok:
		return p.switched(p.present(held, Waiting, why))
	case !f.SeenDirectPlay:
		return p.switched(p.present(held, Waiting, NotSeenSinceReplace))
	case days == 0:
		why = "every rule passes; this library keeps a replaced original no days"
	default:
		why = fmt.Sprintf("every rule passes; replaced more than %d days ago", days)
	}
	return p.switched(p.present(held, Eligible, why))
}

// heldPeriod is the retention period of the held original of pub and when it
// ends, counted from the exchange (on a pool's member disk from when the pool
// was seen to serve the copy, swap.ServedSince); or the state and reason that
// hold it when the period cannot be counted.
func (p *planner) heldPeriod(held Candidate, pub swap.Record) (days int, ends time.Time, st State, why string) {
	days, known := p.in.RetentionDays[held.Root]
	since := swap.ServedSince(pub)
	switch {
	case pub.Member != nil && pub.Member.Visibility == swap.VisibilitySuperseded:
		return 0, ends, NeedsPerson, "the film's name held another file before the pool was seen to serve the copy, " +
			"so the retention period never started; a person decides"
	case since.IsZero():
		return 0, ends, Waiting, visibilityWhy(pub)
	case held.Root == "":
		return 0, ends, NeedsPerson, "the film " + swap.PoolName(pub, pub.Path) + " is not under a configured library root; the purge acts only inside them"
	case !known || days < 0:
		return 0, ends, Waiting, "the retention period of this library is not known"
	case days > maxRetentionDays:
		return 0, ends, Waiting, fmt.Sprintf("a retention period of %d days is beyond what this version counts; kept", days)
	}
	return days, since.Add(time.Duration(days) * 24 * time.Hour), "", ""
}

// visibilityWhy is why the clock of a replace on a pool's member disk has not
// started: the pool was not seen to serve the copy yet.
func visibilityWhy(pub swap.Record) string {
	if pub.Member == nil {
		return NoExchangeTime
	}
	why := "pool visibility pending"
	if at := pub.Member.PendingSince; !at.IsZero() {
		why += " since " + at.UTC().Format("2006-01-02 15:04 UTC")
	}
	if n := pub.Member.VisibleNote; n != "" {
		why += " (" + n + ")"
	}
	return why + "; the retention period starts once the pool is seen to serve the copy"
}

// complaintsReason names the device and the day of every open complaint.
func complaintsReason(cs []Complaint) string {
	var where []string
	for _, c := range cs {
		dev := c.Device
		if dev == "" {
			dev = c.DeviceID
		}
		if dev == "" {
			dev = "a device not recorded"
		}
		day := "on a day not recorded"
		if !c.At.IsZero() {
			day = "on " + c.At.UTC().Format("2 January 2006")
		}
		where = append(where, "on "+dev+" "+day)
	}
	what := "that complaint"
	if len(cs) > 1 {
		what = "every one of these complaints"
	}
	return ReportedWrong + " " + strings.Join(where, ", ") + "; the original stays until a person dismisses " + what
}

// switched keeps a held original Kept while the automatic purge of held
// originals is off: an eligible one says it would be, a waiting one keeps the
// reason it waits for. Any other state is left as it is.
func (p *planner) switched(c Candidate) Candidate {
	if heldOriginalPurgeOn {
		return c
	}
	switch c.State {
	case Eligible:
		return hold(c, Kept, HeldPurgeOff)
	case Waiting:
		return hold(c, Kept, c.Reason+"; and this version does not delete held originals by itself")
	}
	return c
}

// heldChain is conflict b: a journal job on the film's library name or the
// held name, other than the replace itself, that ended after the exchange in
// conflict or refused — unless a later job on that file finished done. A
// refused purge of this original changed nothing and is the purge's own retry
// (still seeding, not idle, a read that failed: swap.ErrPurgeRefused never
// blocks the next run); a purge of it that stopped at a conflict holds it. An
// unfinished job waits. It returns "" when nothing holds the original.
func (p *planner) heldChain(pub swap.Record) (State, string) {
	touches := func(r swap.Record) bool {
		if r.Purges == pub.JobID || r.Undoes == pub.JobID {
			return true
		}
		for _, a := range []string{r.Path, r.Converted, r.Retention, r.Quarantine, r.Keep, r.Source} {
			if a != "" && (a == pub.Path || a == pub.Retention) {
				return true
			}
		}
		return false
	}
	var open []swap.Record
	lastDone := time.Time{}
	waiting := ""
	for _, id := range p.order {
		r := p.jobs[id]
		if r.JobID == pub.JobID || !touches(r) || !r.UpdatedAt.After(pub.ExchangedAt) {
			continue
		}
		switch r.State {
		case swap.StateDone:
			if r.UpdatedAt.After(lastDone) {
				lastDone = r.UpdatedAt
			}
		case swap.StateConflict:
			open = append(open, r)
		case swap.StateRefused:
			if r.Op == swap.OpPurge && r.Purges == pub.JobID {
				continue
			}
			open = append(open, r)
		default:
			if waiting == "" {
				waiting = fmt.Sprintf("job %s (%s) on this film is unfinished; the next start finishes it", r.JobID, opOf(r))
			}
		}
	}
	for _, r := range open {
		if r.Op == swap.OpPurge && r.Purges == pub.JobID {
			// A purge of this very original that found the name or the film
			// not as journaled: no later job closes it.
			return NeedsPerson, fmt.Sprintf("an earlier purge of this original (job %s) stopped at a conflict; a person decides", r.JobID)
		}
		if lastDone.After(r.UpdatedAt) {
			continue
		}
		return NeedsPerson, fmt.Sprintf("job %s (%s) on this film ended %s after the exchange; a person decides", r.JobID, opOf(r), r.State)
	}
	if waiting != "" {
		return Waiting, waiting
	}
	return "", ""
}
