package purge

// What a person is shown of one held original beside its state: every rule of
// held.go with its own answer, not only the first that holds it, the open
// complaints, and what the person can do about the missing evidence. It
// explains the judgement and takes no part in it: State and Reason are
// judgeHeld's, and nothing here makes a name eligible.

import (
	"slices"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/words"
)

// Rules of a held original (HeldCheck.Rule), in the order a view lists them.
const (
	// RulePermanent: the copy was not superseded before it was seen playing.
	RulePermanent = "permanent"
	// RuleIdentity: the film's library name holds the copy the exchange
	// journaled, and neither it nor the held name was renumbered.
	RuleIdentity = "identity"
	// RuleComplaint: nobody's "something was wrong" is open.
	RuleComplaint = "complaint"
	// RuleConflict: no later job on the film failed, conflicted or is open.
	RuleConflict = "conflict"
	// RuleTime: the library's retention days passed since the exchange.
	RuleTime = "time"
	// RuleKinds: every fix kind the job applied is confirmed on the device.
	RuleKinds = "kinds"
	// RuleLinks: the held original has no other link.
	RuleLinks = "links"
	// RuleOwnSighting: this very copy was seen playing directly.
	RuleOwnSighting = "own_sighting"
	// RuleSwitch: the automatic purge of held originals is on.
	RuleSwitch = "switch"
)

// What a person can do about a held original (HeldView.Actions).
const (
	ActWait             = "wait"              // nothing: time, a link or an unfinished job ends by itself
	ActTestKind         = "test_kind"         // test the fix's kind on its device
	ActPlayCopy         = "play_copy"         // play the film on its device, from the beginning
	ActDismissComplaint = "dismiss_complaint" // dismiss an open complaint
	ActLookAtFile       = "look_at_file"      // look at the film's files; the service does not decide
)

// heldActions is the order a view lists its actions in.
var heldActions = []string{ActWait, ActTestKind, ActPlayCopy, ActDismissComplaint, ActLookAtFile}

const (
	heldSwitchOff = "the automatic purge of held originals is off in this version"
	heldNoFix     = "no fix record holds this replace"
	// TestNotAnswered is why a test film's original stays whatever else passes.
	TestNotAnswered = "this film is the test of its kind of fix and nobody answered it yet; the original stays until " +
		"the test is answered \"played right\" or the waiting films are let go without it"
	heldNoClock = "no exchange time journaled, so whether a later job on this film failed is not known"
)

// HeldCheck is one rule's answer. Anything unknown or unreadable is not OK.
type HeldCheck struct {
	Rule string `json:"rule"`
	OK   bool   `json:"ok"`
	Why  string `json:"why,omitempty"` // why not; "" when OK
}

// HeldView is every rule of one held original and what a person can do.
type HeldView struct {
	Checks     []HeldCheck `json:"checks"`
	Complaints []Complaint `json:"complaints,omitempty"`
	// Actions is empty when nothing a person does here changes the answer: an
	// original kept for good, or one only the switch holds.
	Actions []string `json:"actions"`
}

// Fail marks rule as not passed for one more reason, found by the caller
// (the worker knows of an unanswered question the planner does not read).
func (v *HeldView) Fail(rule, why string) {
	for i := range v.Checks {
		k := &v.Checks[i]
		if k.Rule != rule {
			continue
		}
		if k.Why != "" && !k.OK {
			why = k.Why + "; " + why
		}
		k.OK, k.Why = false, why
		return
	}
	v.Checks = append(v.Checks, HeldCheck{Rule: rule, Why: why})
}

// heldView evaluates every rule of the held original of pub on what judgeHeld
// read of it.
func (p *planner) heldView(held Candidate, pub swap.Record, f *Fix, read HeldRead) *HeldView {
	v := &HeldView{}
	can := map[string]bool{}
	check := func(rule, why string, acts ...string) {
		v.Checks = append(v.Checks, HeldCheck{Rule: rule, OK: why == "", Why: why})
		if why != "" {
			for _, a := range acts {
				can[a] = true
			}
		}
	}

	forGood, renumbered := false, read.Visible == VisibleRenumbered || read.HeldMoved != ""
	switch {
	case f == nil:
		check(RulePermanent, heldNoFix)
	case !f.SupersededUnseenAt.IsZero(), read.Visible == VisibleNotCopy && !f.SeenDirectPlay:
		forGood = true
		check(RulePermanent, SupersededUnseen)
	default:
		check(RulePermanent, "")
	}

	switch {
	case read.OtherDisk:
		check(RuleIdentity, read.HeldMoved)
	case read.Visible == VisibleNotCopy:
		check(RuleIdentity, notCopyWhy(read, pub), ActLookAtFile)
	case read.Visible == VisibleRenumbered:
		check(RuleIdentity, Renumbered)
	case read.HeldMoved != "":
		check(RuleIdentity, Renumbered+" ("+read.HeldMoved+")")
	case read.Visible != VisibleCopy:
		check(RuleIdentity, unreadWhy(read), ActWait)
	default:
		check(RuleIdentity, "")
	}

	switch {
	case f == nil:
		check(RuleComplaint, heldNoFix)
	case len(f.Complaints) > 0:
		v.Complaints = slices.Clone(f.Complaints)
		check(RuleComplaint, complaintsReason(f.Complaints), ActDismissComplaint)
	default:
		check(RuleComplaint, "")
	}

	if pub.ExchangedAt.IsZero() {
		check(RuleConflict, heldNoClock)
		check(RuleTime, NoExchangeTime)
	} else {
		st, why := p.heldChain(pub)
		check(RuleConflict, why, actionOf(st))
		days, at, st, why := p.heldPeriod(held, pub)
		if st == "" && p.in.Now.Before(at) {
			st, why = Waiting, heldAgeWhy(pub, days, at)
		}
		check(RuleTime, why, actionOf(st))
	}

	if f == nil {
		check(RuleKinds, heldNoFix)
	} else if f.TestOpen {
		check(RuleKinds, TestNotAnswered, ActTestKind)
	} else {
		check(RuleKinds, kindsWhy(*f), ActTestKind)
	}

	// The link rule alone, as the judgement asks it: everything else passes.
	_, why := placement.PurgeAllowed(placement.Settings{HoldWhileLinked: true},
		placement.Held{Since: p.in.Now, KindsConfirmed: true, FixedHasLibraryName: true, Links: read.Links}, p.in.Now)
	check(RuleLinks, why, ActWait)

	switch {
	case f == nil:
		check(RuleOwnSighting, heldNoFix)
	case !f.SeenDirectPlay:
		check(RuleOwnSighting, NotSeenSinceReplace, ActPlayCopy)
	default:
		check(RuleOwnSighting, "")
	}

	if heldOriginalPurgeOn {
		check(RuleSwitch, "")
	} else {
		check(RuleSwitch, heldSwitchOff)
	}

	switch {
	case forGood:
		can = nil
	case f == nil, renumbered, pub.ExchangedAt.IsZero():
		// No evidence given later releases it; only the person's own look at
		// the files settles it.
		can = map[string]bool{ActLookAtFile: true}
	}
	v.Actions = []string{}
	for _, a := range heldActions {
		if can[a] {
			v.Actions = append(v.Actions, a)
		}
	}
	return v
}

// actionOf is what a person does about a rule that gives state st.
func actionOf(st State) string {
	if st == NeedsPerson {
		return ActLookAtFile
	}
	return ActWait
}

// notCopyWhy is why the film's library name is not the copy (conflict c).
func notCopyWhy(read HeldRead, pub swap.Record) string {
	if read.Why != "" {
		return read.Why
	}
	return "the film's library name " + pub.Path + " does not hold the verified copy"
}

// unreadWhy is why it is not known what the film's library name holds.
func unreadWhy(read HeldRead) string {
	if read.Why != "" {
		return read.Why
	}
	return "the film's library name could not be read"
}

// kindsWhy is why not every kind f applied is confirmed, "" when they are.
func kindsWhy(f Fix) string {
	switch {
	case f.KindsConfirmed:
		return ""
	case strings.TrimSpace(f.KindsWhy) == "":
		return KindsNotRead
	}
	return f.KindsWhy
}

// heldAgeWhy is why a held original waits for its time.
func heldAgeWhy(pub swap.Record, days int, at time.Time) string {
	from := "the exchange"
	if pub.Member != nil {
		from = "the pool was seen to serve the copy"
	}
	return "kept " + words.Count(days, "day", "") + " after " + from + "; eligible at " +
		at.UTC().Format("2006-01-02 15:04 UTC") + " at the earliest"
}
