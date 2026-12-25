package plans

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/words"
)

// Decision kinds: one thing that needs the owner.
const (
	KindPlan       = "plan"       // a plan's lossless part was not approved by the server
	KindLossy      = "lossy"      // a plan has lossy items waiting
	KindWhenNow    = "when_now"   // a plan asks to run now, outside the work window
	KindCanary     = "canary"     // a test copy waits for "did it play right?"
	KindRegression = "regression" // a copy plays worse than its original, or its canary failed
	KindError      = "error"      // a fix failed
	KindRelease    = "release"    // a kind's test passed: the held films of the kind wait for a click
	KindWrong      = "wrong"      // a copy of a kind was not right on the device: what now
	// KindPurgeConflict: an automatic purge stopped because a name no longer
	// held the file the journal recorded; every automatic purge waits until
	// a person dismisses it (fixqueue autopurge.go).
	KindPurgeConflict = "purge_conflict"
)

// Resolutions. ResolutionClosed is the server's: the decision's question went
// away (its plan ended, or the fix was answered another way).
const (
	ResolutionApprove      = "approve"
	ResolutionLosslessOnly = "lossless_only"
	ResolutionReject       = "reject"
	ResolutionUndo         = "undo"
	ResolutionDismiss      = "dismiss"
	ResolutionRetry        = "retry"
	ResolutionClosed       = "closed"

	// A test's answers (design user-flow-v1 §6–§7).
	ResolutionPlayedRight     = "played_right"
	ResolutionSomethingWrong  = "something_wrong"
	ResolutionDidntWatch      = "didnt_watch"
	ResolutionReleaseUntested = "release_untested"
	// A release's answers: when the held films of a kind run.
	ResolutionTonight     = "tonight"
	ResolutionNowWhenIdle = "now_when_idle"
	ResolutionLater       = "later"
	// What to do after something was wrong, cheapest first.
	ResolutionTestAnother = "test_another"
	ResolutionDontOffer   = "dont_offer"
	ResolutionHideCopy    = "hide_copy"
	ResolutionHideKind    = "hide_kind"

	// ResolutionContinue and ResolutionStop are a test's answers of an older
	// build: still taken, as played_right and something_wrong (no symptom).
	ResolutionContinue = "continue"
	ResolutionStop     = "stop"
)

// Resolutions lists what a person may answer to a decision of each kind.
var Resolutions = map[string][]string{
	KindPlan:       {ResolutionApprove, ResolutionLosslessOnly, ResolutionReject},
	KindLossy:      {ResolutionApprove, ResolutionReject},
	KindWhenNow:    {ResolutionApprove, ResolutionReject},
	KindCanary:     {ResolutionPlayedRight, ResolutionSomethingWrong, ResolutionDidntWatch, ResolutionReleaseUntested},
	KindRegression: {ResolutionUndo, ResolutionDismiss},
	KindError:      {ResolutionRetry, ResolutionDismiss},
	KindRelease:    {ResolutionTonight, ResolutionNowWhenIdle, ResolutionLater},
	KindWrong:      {ResolutionTestAnother, ResolutionDontOffer, ResolutionHideCopy, ResolutionHideKind, ResolutionDismiss},
	// Dismiss = the person looked at the file; automatic purges may go on.
	// The name itself is never purged after its conflict (purge.Plan).
	KindPurgeConflict: {ResolutionDismiss},
}

// legacyAnswers maps the answers an older build gave a decision to today's.
var legacyAnswers = map[string]map[string]string{
	KindCanary: {ResolutionContinue: ResolutionPlayedRight, ResolutionStop: ResolutionSomethingWrong},
}

func validResolution(kind, res string) bool {
	for _, r := range Resolutions[kind] {
		if r == res {
			return true
		}
	}
	return false
}

// Decision is one thing that needs the owner: about a plan, about one fix,
// or both.
type Decision struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	PlanID string `json:"plan_id,omitempty"`
	FixID  string `json:"fix_id,omitempty"`
	State  string `json:"state"` // open or resolved
	// Note is what the owner reads about it.
	Note       string `json:"note,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	ResolvedBy *Actor `json:"resolved_by,omitempty"`
	// ResolutionNote says why the server closed it, or the note sent with
	// the resolution.
	ResolutionNote string `json:"resolution_note,omitempty"`
	// Evidence is what the server saw while the decision waited, oldest
	// first: a canary's copy seen transcoding on its plan's device, say. It
	// informs the person; it never answers the decision.
	Evidence []string `json:"evidence,omitempty"`
	// Seen is what the server saw of a test copy on the plan's device since
	// the media server listed it (a canary decision only).
	Seen *Seen `json:"seen,omitempty"`
	// PlacementBegun, on an error decision: the fix failed once putting its copy
	// in the library had begun (fixqueue.Record.PlacementBegun), so nobody may
	// say that the original is unchanged.
	PlacementBegun bool `json:"placement_begun,omitempty"`
	Card
	CreatedAt  time.Time `json:"created_at"`
	ResolvedAt time.Time `json:"resolved_at,omitzero"`
}

// Card is what a test, release or wrong decision shows beyond its note: the
// kind of fix it is about, a test's answer that left it open and why, what
// is left to release, and what was wrong and what may help.
type Card struct {
	// DeviceID and Recipe name the device and the kind of fix (release and
	// wrong decisions); KindName is the kind in plain words.
	DeviceID string `json:"device_id,omitempty"`
	Recipe   string `json:"recipe,omitempty"`
	KindName string `json:"kind_name,omitempty"`
	// Answered is a person's answer that left the decision open
	// (played_right not confirmed, didnt_watch, later, hide_copy, hide_kind),
	// AnsweredAt when, and AnswerWords what it did, in plain words.
	Answered    string    `json:"answered,omitempty"`
	AnsweredAt  time.Time `json:"answered_at,omitzero"`
	AnswerWords string    `json:"answer_words,omitempty"`
	// UnconfirmedReason says why a "played right" did not confirm the test
	// (not_seen, original_played or copy_converted); UnconfirmedWords says it
	// in plain words.
	UnconfirmedReason string `json:"unconfirmed_reason,omitempty"`
	UnconfirmedWords  string `json:"unconfirmed_words,omitempty"`
	// Remainder is what a release would fix now (a release decision; read
	// fresh while it is open).
	Remainder *Remainder `json:"remainder,omitempty"`
	// Symptom is what was wrong (a wrong decision; "" = not named),
	// SymptomWords in plain words, Advice what may help, cheapest first.
	Symptom      string   `json:"symptom,omitempty"`
	SymptomWords string   `json:"symptom_words,omitempty"`
	Advice       []string `json:"advice,omitempty"`
	// Held is how many films of the kind wait on the device; Copies and
	// CopyBytes the copies of the kind already published for it (a wrong
	// decision; read fresh while it is open).
	Held      int   `json:"held,omitempty"`
	Copies    int   `json:"copies,omitempty"`
	CopyBytes int64 `json:"copy_bytes,omitempty"`
	// CopyNames are the file names (no folder) of those copies, sorted, at
	// most maxCopyNames of them: what hiding the kind would take out of the
	// library, shown before the answer (Copies counts them all).
	CopyNames []string `json:"copy_names,omitempty"`
}

// Remainder is what is left of a kind to release: films, how many of them
// are lossy (each of those needs its own yes) and how many get an added audio
// track, their size and about how many nights of the work window they take.
type Remainder struct {
	Films    int   `json:"films"`
	Lossy    int   `json:"lossy"`
	Additive int   `json:"additive,omitempty"`
	Bytes    int64 `json:"bytes"`
	Nights   int   `json:"nights"`
}

type decisionBody struct {
	Note           string   `json:"note,omitempty"`
	Resolution     string   `json:"resolution,omitempty"`
	ResolvedBy     *Actor   `json:"resolved_by,omitempty"`
	ResolutionNote string   `json:"resolution_note,omitempty"`
	Evidence       []string `json:"evidence,omitempty"`
	Seen           *Seen    `json:"seen,omitempty"`
	PlacementBegun bool     `json:"placement_begun,omitempty"`
	// PurgeJob, on a purge_conflict decision, is the purge job that stopped
	// at the conflict: what PurgeConflictsJournaled matches a journaled
	// conflict by. An older build wrote none.
	PurgeJob string `json:"purge_job,omitempty"`
	// AddsTrack, on a lossy decision of an older build, says that it also, or
	// only, asked for a yes per film that gets an added audio track. Nothing
	// sets it now that the library's approval covers those films
	// (docs/decisions/2026-12-12-added-track-approved-per-library.md);
	// askedPerFile reads it.
	AddsTrack bool `json:"adds_track,omitempty"`
	Card
}

func decisionOf(r store.DecisionRow) Decision {
	var b decisionBody
	_ = json.Unmarshal(r.Body, &b) // a body this version cannot read shows only the columns
	if b.Seen != nil {
		b.Seen.settle()
	}
	return Decision{ID: r.ID, Kind: r.Kind, PlanID: r.PlanID, FixID: r.FixID, State: r.State, Note: b.Note,
		Resolution: b.Resolution, ResolvedBy: b.ResolvedBy, ResolutionNote: b.ResolutionNote, Evidence: b.Evidence,
		Seen: b.Seen, PlacementBegun: b.PlacementBegun, Card: b.Card, CreatedAt: r.CreatedAt, ResolvedAt: r.ResolvedAt}
}

// DecisionFilter selects decisions; an empty field does not filter.
type DecisionFilter = store.DecisionFilter

// DecisionCount counts the decisions f selects, whatever its limit, offset
// and order.
func (s *Service) DecisionCount(f DecisionFilter) (int, error) { return s.cfg.Store.DecisionCount(f) }

// Decisions lists decisions newest first, or oldest first by f.Order.
func (s *Service) Decisions(f DecisionFilter) ([]Decision, error) {
	rows, err := s.cfg.Store.Decisions(f)
	if err != nil {
		return nil, err
	}
	out := make([]Decision, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.fresh(decisionOf(r)))
	}
	return out, nil
}

// Decision returns one decision.
func (s *Service) Decision(id string) (Decision, error) {
	r, err := s.cfg.Store.Decision(id)
	if errors.Is(err, store.ErrNotFound) {
		return Decision{}, ErrNotFound
	}
	if err != nil {
		return Decision{}, err
	}
	return s.fresh(decisionOf(r)), nil
}

// openDecision opens a decision unless one of its kind is open for the same
// plan and fix already. A store failure is logged: the plan or fix it is
// about is in its own state either way, and the next change asks again.
// fileTitle is the title of the file a fix's decision is about ("" for a
// plan's own); only a decision that opens now is told to Config.OnOpen.
func (s *Service) openDecision(kind, planID, fixID, fileTitle, note string) {
	s.openDecisionWith(kind, planID, fixID, fileTitle, decisionBody{Note: note})
}

// openDecisionWith is openDecision with the whole body it opens with.
func (s *Service) openDecisionWith(kind, planID, fixID, fileTitle string, b decisionBody) {
	if err := s.tryOpenDecision(kind, planID, fixID, fileTitle, b); err != nil {
		s.cfg.Logf("decisions: opening a %s decision (plan %q, fix %q): %v", kind, planID, fixID, err)
	}
}

// tryOpenDecision is openDecisionWith for a caller that must know the
// decision is there: it returns the store's error instead of logging it.
func (s *Service) tryOpenDecision(kind, planID, fixID, fileTitle string, b decisionBody) error {
	body, _ := json.Marshal(b)
	got, created, err := s.cfg.Store.OpenDecision(store.DecisionRow{Kind: kind, PlanID: planID, FixID: fixID,
		CreatedAt: s.cfg.Now(), Body: body})
	if err != nil {
		return err
	}
	if created && s.cfg.OnOpen != nil {
		s.cfg.OnOpen(decisionOf(got), fileTitle)
	}
	return nil
}

func (s *Service) hasOpen(kind, planID, fixID string) bool {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: kind, PlanID: planID, FixID: fixID})
	return err == nil && len(rows) > 0
}

// closeDecisions resolves the open decisions of a kind about a plan or a fix
// (planID "" or fixID "" does not narrow) with resolution by by.
func (s *Service) closeDecisions(kind, planID, fixID, resolution string, by Actor, note string) {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: kind, PlanID: planID, FixID: fixID})
	if err != nil {
		s.cfg.Logf("decisions: reading open %s decisions: %v", kind, err)
		return
	}
	for _, r := range rows {
		note := note
		if note == "" {
			s.notesMu.Lock()
			note = s.notes[r.ID] // the answer's own note, when its action closes it
			s.notesMu.Unlock()
		}
		// A test's direct sighting on an app no longer bound is set aside as
		// it closes, so its record and the shadow tally do not count it.
		counts, known := s.decisionCounts(decisionOf(r))
		got, err := s.cfg.Store.ResolveDecision(r.ID, s.cfg.Now(), func(cur store.DecisionRow) (json.RawMessage, error) {
			var b decisionBody
			_ = json.Unmarshal(cur.Body, &b)
			if known && b.Seen != nil && b.Seen.dropUnbound(counts) {
				b.Seen.settle()
			}
			who := by
			b.Resolution, b.ResolvedBy, b.ResolutionNote = resolution, &who, note
			return json.Marshal(b)
		})
		switch {
		case err != nil && !errors.Is(err, store.ErrDecisionResolved):
			s.cfg.Logf("decisions: resolving %s: %v", r.ID, err)
		case err == nil:
			if kind == KindCanary {
				s.shadowTally(decisionOf(got))
			}
			if s.cfg.OnResolve != nil {
				s.cfg.OnResolve(decisionOf(got))
			}
		}
	}
}

// settleDecisions opens the plan's own decisions its items need and closes
// those whose question went away: a plan decision while items that lose
// nothing wait for the plan's approval, a lossy decision while lossy items wait; an ended plan closes all three of
// its kinds. how names the resolution of a decision a person's act answered.
func (s *Service) settleDecisions(p Plan, how closeAs) {
	close := func(kind, why string) {
		if !s.hasOpen(kind, p.ID, "") {
			return
		}
		if c, ok := how[kind]; ok {
			s.closeDecisions(kind, p.ID, "", c.resolution, c.by, "")
			return
		}
		s.closeDecisions(kind, p.ID, "", ResolutionClosed, server, why)
	}
	if !p.Open() {
		why := "the plan is " + p.State
		close(KindPlan, why)
		close(KindLossy, why)
		close(KindWhenNow, why)
		close(KindRelease, why)
		if p.State != StateDone {
			// A failed fix of an ended plan is no longer retried from here.
			close(KindError, why)
		}
		return
	}
	// subtitles counts the lossy items that make an SRT sidecar: what they
	// lose is styling, not picture data.
	lossless, lossy, additive, subtitles := 0, 0, 0, 0
	for _, it := range p.Items {
		if !it.waits() || it.awaitsLibrary() {
			continue
		}
		switch {
		case it.lossy() && it.Remedy == fixqueue.RemedySRTSidecar:
			subtitles++
		case it.lossy():
			lossy++
		case it.ActionClass == ClassAdditive:
			additive++
		default:
			lossless++
		}
	}
	if lossless > 0 || additive > 0 {
		var parts []string
		if lossless > 0 {
			parts = append(parts, words.Count(lossless, "lossless fix", "lossless fixes"))
		}
		if additive > 0 {
			parts = append(parts, words.Count(additive, "fix that adds", "fixes that add")+" a compatible audio track")
		}
		s.openDecision(KindPlan, p.ID, "", "", "Approve "+strings.Join(parts, " and ")+" of this plan?")
	} else {
		close(KindPlan, "no lossless item waits any more")
	}
	if s.askedPerFile(p.ID) {
		// An older build's question also asked for a yes per added track.
		// What is left of it, the lossy films, is asked afresh below, in
		// words (and buttons) that fit them alone.
		s.closeDecisions(KindLossy, p.ID, "", ResolutionClosed, server,
			"an added audio track needs no yes of its own any more: its library's approval covers it")
	}
	// The lossy items, which need a person's approval of each file, share one
	// decision.
	replaced := "unless you chose to replace originals in its library: there it is kept aside and may be deleted once its " +
		"keep time is up, and what the copy lost cannot come back then. Each film's preview says which."
	switch {
	case subtitles > 0:
		original := "The original stays unchanged."
		if lossy > 0 && s.cfg.ReplacesOriginals {
			original = "An SRT file leaves the film as it is. The original of a lossy fix stays next to the copy, " + replaced
		}
		var parts []string
		if lossy > 0 {
			parts = append(parts, words.Count(lossy, "lossy fix", "lossy fixes")+" (they lose picture data the device cannot show)")
		}
		parts = append(parts, words.Count(subtitles, "SRT subtitle file", "SRT subtitle files")+
			" made from styled subtitles (the styling is lost; the text and timing stay)")
		s.openDecision(KindLossy, p.ID, "", "", "Approve "+strings.Join(parts, " and ")+" of this plan? "+original)
	case lossy > 0:
		original := "The original stays next to the copy, so nothing is lost for good."
		if s.cfg.ReplacesOriginals {
			original = "The original stays next to the copy, " + replaced
		}
		s.openDecision(KindLossy, p.ID, "", "", "Approve "+words.Count(lossy, "lossy fix", "lossy fixes")+" of this plan? They lose picture data the device cannot show. "+
			original)
	default:
		close(KindLossy, "no lossy item waits any more")
	}
	if p.RunNow != "" {
		close(KindWhenNow, "answered")
	}
	// A release whose kind holds no film any more has nothing to release.
	if s.hasOpen(KindRelease, p.ID, "") {
		rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindRelease, PlanID: p.ID})
		if err == nil {
			for _, r := range rows {
				d := decisionOf(r)
				if heldOf(p, d.Recipe) > 0 {
					continue
				}
				if c, ok := how[KindRelease]; ok {
					s.closeDecisions(KindRelease, p.ID, d.FixID, c.resolution, c.by, "")
				} else {
					s.closeDecisions(KindRelease, p.ID, d.FixID, ResolutionClosed, server, "no film of this kind waits any more")
				}
			}
		}
	}
}

// Answer is a person's answer to a decision with what some answers carry.
type Answer struct {
	Resolution string
	// PlanHash goes with a plan approval; "" approves the plan as it is now.
	PlanHash string
	Note     string
	// Symptom names what was wrong (something_wrong; one of Symptoms).
	Symptom string
	// RemindOn is the day a test the person did not watch yet reminds them
	// (didnt_watch; zero = RemindAfter from now).
	RemindOn time.Time
	// When the films a release_untested lets go run: tonight (the default)
	// or now_when_idle.
	When string
	// LossyYes names the lossy held films (source ids) a release approves
	// with the same click; lossy films not named wait for their own yes.
	LossyYes []string
}

// Resolve answers an open decision with a resolution alone (Answer).
func (s *Service) Resolve(id, resolution, planHash string, by Actor, note string) (Decision, error) {
	return s.ResolveWith(id, Answer{Resolution: resolution, PlanHash: planHash, Note: note}, by)
}

// ResolveWith answers an open decision and runs its action through the same
// code as the API: approve → plan approve, lossless_only → plan approve of
// every item that loses nothing (lossless, or an added audio track), reject → plan reject (or, for a lossy decision, the
// lossy items rejected), when_now → the plan may or may not run outside the
// window, undo → undo of the fix, retry → the failed fix queued again,
// dismiss → resolved only. A test takes played_right, something_wrong (with
// a symptom), didnt_watch or release_untested (answers.go); a release
// tonight, now_when_idle or later; a wrong decision test_another,
// dont_offer, hide_copy, hide_kind or dismiss. An answer that leaves the
// question open (a "played right" the server's observations do not support,
// didnt_watch, later, a hide while films of the kind still wait) is kept on
// the decision and the decision stays open. Only the owner resolves, except
// that an agent approves a lossy decision while the owner's switch allows
// it.
func (s *Service) ResolveWith(id string, a Answer, by Actor) (Decision, error) {
	d, err := s.Decision(id)
	if err != nil {
		return Decision{}, err
	}
	if d.State != store.DecisionOpen {
		return d, ErrDecisionResolved
	}
	resolution := a.Resolution
	if m, ok := legacyAnswers[d.Kind][resolution]; ok {
		resolution = m
	} else if resolution == ResolutionSomethingWrong && !ValidSymptom(a.Symptom) {
		return d, fmt.Errorf("%w: something_wrong needs a symptom, one of %v", ErrBadRequest, Symptoms)
	}
	if !validResolution(d.Kind, resolution) {
		return d, fmt.Errorf("%w: a %s decision takes one of %v", ErrBadResolution, d.Kind, Resolutions[d.Kind])
	}
	if !by.Person() && (d.Kind != KindLossy || resolution != ResolutionApprove) {
		return d, ErrOwnerOnly
	}
	switch a.When {
	case "", ResolutionTonight, ResolutionNowWhenIdle:
	default:
		return d, fmt.Errorf("%w: when must be %s or %s", ErrBadRequest, ResolutionTonight, ResolutionNowWhenIdle)
	}
	if utf8.RuneCountInString(a.Note) > 500 {
		return d, fmt.Errorf("%w: a note is at most 500 characters", ErrBadRequest)
	}
	planHash, note := a.PlanHash, a.Note
	if planHash == "" && d.PlanID != "" && (d.Kind == KindPlan || d.Kind == KindLossy) {
		p, err := s.Get(d.PlanID)
		if err != nil {
			return d, err
		}
		planHash = p.PlanHash
	}
	if note != "" {
		s.notesMu.Lock()
		if s.notes == nil {
			s.notes = map[string]string{}
		}
		s.notes[d.ID] = note
		s.notesMu.Unlock()
		defer func() {
			s.notesMu.Lock()
			delete(s.notes, d.ID)
			s.notesMu.Unlock()
		}()
	}
	// Letting held films go approves them as surely as a plan's approve
	// does: the same server-version gate, before anything changes.
	switch d.Kind + "/" + resolution {
	case KindCanary + "/" + ResolutionReleaseUntested, KindRelease + "/" + ResolutionTonight,
		KindRelease + "/" + ResolutionNowWhenIdle:
		if err := s.approveGate(); err != nil {
			return d, err
		}
	}
	keepOpen := false
	switch d.Kind + "/" + resolution {
	case KindPlan + "/" + ResolutionApprove:
		_, err = s.Approve(d.PlanID, planHash, false, by, note)
	case KindPlan + "/" + ResolutionLosslessOnly:
		_, err = s.Approve(d.PlanID, planHash, true, by, note)
	case KindPlan + "/" + ResolutionReject:
		_, err = s.Reject(d.PlanID, by)
	case KindLossy + "/" + ResolutionApprove:
		_, err = s.ApproveLossy(d.PlanID, planHash, by, note)
	case KindLossy + "/" + ResolutionReject:
		s.mu.Lock()
		_, err = s.rejectLossy(d.PlanID, by)
		s.mu.Unlock()
	case KindWhenNow + "/" + ResolutionApprove, KindWhenNow + "/" + ResolutionReject:
		s.mu.Lock()
		_, err = s.runNow(d.PlanID, resolution == ResolutionApprove, by)
		s.mu.Unlock()
	case KindCanary + "/" + ResolutionPlayedRight:
		_, err = s.ConfirmCanary(d.FixID, by)
		var u *UnconfirmedError
		if errors.As(err, &u) {
			keepOpen, err = true, nil // kept on the decision with its reason
		}
	case KindCanary + "/" + ResolutionSomethingWrong:
		s.mu.Lock()
		_, _, err = s.rejectCanary(d.FixID, a.Symptom, "", by)
		s.mu.Unlock()
	case KindCanary + "/" + ResolutionDidntWatch:
		keepOpen, err = true, s.didntWatch(d, a.RemindOn)
	case KindCanary + "/" + ResolutionReleaseUntested:
		s.mu.Lock()
		err = s.releaseUntested(d.FixID, a, by)
		s.mu.Unlock()
	case KindRelease + "/" + ResolutionTonight, KindRelease + "/" + ResolutionNowWhenIdle:
		s.mu.Lock()
		// Read again under the lock: a problem reported meanwhile closes it.
		if cur, rerr := s.cfg.Store.Decision(d.ID); rerr == nil && cur.State != store.DecisionOpen {
			err = ErrDecisionResolved
		} else {
			err = s.releaseKind(d.PlanID, d.Recipe, resolution, a.LossyYes, by, note, "")
		}
		s.mu.Unlock()
	case KindRelease + "/" + ResolutionLater:
		keepOpen = true
		s.answered(d.ID, resolution, "Not now: the films of this kind keep waiting; they never lapse while they wait.")
	case KindWrong + "/" + ResolutionTestAnother:
		s.mu.Lock()
		err = s.testAnother(d, by)
		s.mu.Unlock()
	case KindWrong + "/" + ResolutionDontOffer:
		s.mu.Lock()
		err = s.dontOffer(d, by)
		s.mu.Unlock()
	case KindWrong + "/" + ResolutionHideCopy, KindWrong + "/" + ResolutionHideKind:
		s.mu.Lock()
		keepOpen, err = s.hide(d, resolution == ResolutionHideKind, by)
		s.mu.Unlock()
	case KindWrong + "/" + ResolutionDismiss:
		s.mu.Lock()
		err = s.dismissWrong(d)
		s.mu.Unlock()
	case KindRegression + "/" + ResolutionUndo:
		_, _, err = s.Undo(d.FixID, by)
	case KindError + "/" + ResolutionRetry:
		_, err = s.Retry(d.FixID, by)
	}
	if err != nil {
		return d, err
	}
	if keepOpen {
		return s.Decision(id)
	}
	// The action closed it, unless it had nothing left to do (dismiss, or an
	// approval with nothing waiting): then the answer closes it.
	s.closeDecisions(d.Kind, d.PlanID, d.FixID, resolution, by, note)
	return s.Decision(id)
}

// ConfirmCanary: a person says the test copy played right. A test of a kind
// passes only when the server saw the copy play directly on the plan's
// device: then the device remembers the kind as confirmed and a release
// decision opens for the kind's held films. Otherwise nothing is remembered,
// the test's question stays open with the reason, and the error is an
// *UnconfirmedError. An SRT sidecar's test passes on the person's yes: it has
// no copy of its own to be seen playing, so what the server saw of the film
// only supports the answer. A whole-plan plan's canary (the earlier rule, no
// kind to remember) passes on the answer alone, as before. The question is
// resolved "played_right".
func (s *Service) ConfirmCanary(fixID string, by Actor) (fixqueue.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.playedRight(fixID, by)
}

// maxEvidence is how many evidence lines one decision keeps (the newest).
const maxEvidence = 20

// CanaryEvidence adds a line to the open canary decision about a fix (the
// copy seen transcoding on the plan's device, say); a line it holds already
// is not added again, and only the newest maxEvidence are kept. Nothing else
// changes: playback never fails a canary, the person decides. No open
// decision: nothing to add to.
func (s *Service) CanaryEvidence(fixID, line string) error {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindCanary, FixID: fixID})
	if err != nil {
		return err
	}
	for _, r := range rows {
		_, err := s.cfg.Store.UpdateOpenDecision(r.ID, func(cur store.DecisionRow) (json.RawMessage, error) {
			var b decisionBody
			if err := json.Unmarshal(cur.Body, &b); err != nil && len(cur.Body) > 0 {
				return nil, err // a body this version cannot read is left as it is
			}
			for _, x := range b.Evidence {
				if x == line {
					return nil, nil
				}
			}
			b.Evidence = append(b.Evidence, line)
			if n := len(b.Evidence); n > maxEvidence {
				b.Evidence = b.Evidence[n-maxEvidence:]
			}
			return json.Marshal(b)
		})
		if err != nil && !errors.Is(err, store.ErrDecisionResolved) {
			return err
		}
	}
	return nil
}

// RejectCanary: a person says the test copy was not right, naming no
// symptom (the older "stop"). See rejectCanary.
func (s *Service) RejectCanary(fixID string, by Actor) (fixqueue.Record, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rejectCanary(fixID, "", "", by)
}

// rejectCanary: the test copy was not right. Only that canary fails and only
// its own batch is cancelled; the copy stays in the library. A test of a kind
// ends only its kind's batch: the kind holds on the device (its films in
// other plans too), a confirmed memory of it leaves confirmed, and a wrong
// decision asks what now, with advice for the symptom. A whole-plan plan's
// canary (the earlier rule) ends its plan and a regression decision offers
// to undo it. The complaint is kept on the fix before anything else
// (complain); when it cannot be, nothing changes. deviceID is the device when
// neither a plan nor the fix names one. It returns the canary and how many
// fixes were cancelled. The caller holds s.mu.
func (s *Service) rejectCanary(fixID, symptom, deviceID string, by Actor) (fixqueue.Record, int, error) {
	rec, ok := s.fixRecord(fixID)
	switch {
	case !ok:
		return rec, 0, fixqueue.ErrNotFound
	case !rec.AwaitsCanaryAnswer():
		return rec, 0, fixqueue.ErrNotCanary
	}
	if dev := s.DeviceOf(rec); dev != "" {
		deviceID = dev
	}
	if err := s.complain(rec, fixqueue.ComplaintFromTest, deviceID, symptom, by); err != nil {
		return rec, 0, err
	}
	rec, n, err := s.cfg.Fixes.Reject(fixID)
	if err != nil {
		return rec, n, err
	}
	s.closeDecisions(KindCanary, "", fixID, ResolutionSomethingWrong, by, "")
	if p, i, ok := s.kindTest(rec); ok {
		s.problem(p.DeviceID, fix.Recipe(p.Items[i].Recipe), rec, symptom, by)
		return rec, n, nil
	}
	b := decisionBody{Note: "The first copy did not play directly on the device. Undo this fix?"}
	if rec.Remedy == fixqueue.RemedySRTSidecar {
		// Its kind says every client speaks of removing subtitles, not of a copy.
		b.Note, b.Recipe = "The film was not right on the device with its new subtitles. Remove them?", string(fix.RecipeSRTSidecar)
	}
	s.openDecisionWith(KindRegression, rec.PlanID, rec.ID, rec.Title, b)
	s.endPlanOfCanary(rec, "the first copy did not play directly on the device")
	return rec, n, nil
}

// endPlanOfCanary ends the open plan of a canary that failed or was undone
// before it passed: its waiting and approved items are cancelled and its own
// decisions close, so nothing more of it can be approved or queued. A
// regression decision about the canary stays open. A test of a kind ends
// only its kind: the kind's films of the plan are cancelled, the rest of the
// plan goes on. The caller holds s.mu.
func (s *Service) endPlanOfCanary(rec fixqueue.Record, why string) {
	if rec.PlanID == "" {
		return
	}
	if p, i, ok := s.kindTest(rec); ok {
		s.endKind(p, p.Items[i].Recipe, why)
		return
	}
	p, err := s.load(rec.PlanID)
	if err != nil || !p.Open() {
		return
	}
	if err := s.end(&p, StateCancelled, string(fixqueue.StateCancelled), why); err != nil {
		s.cfg.Logf("plans: ending plan %s after its first copy: %v", p.ID, err)
		return
	}
	if _, err := s.advance(p, nil); err != nil {
		s.cfg.Logf("plans: saving plan %s after its first copy: %v", p.ID, err)
	}
}

// Undo takes one fix's copy out of the library. An agent's undo is limited
// to one per plan and one per 24 hours (ErrAgentUndoLimit); whether an agent
// may undo at all is the owner's switch, which the route checks. A
// regression decision about the fix is resolved "undo"; a canary decision
// about it is closed (an undone canary ends its batch).
func (s *Service) Undo(fixID string, by Actor) (fixqueue.Record, swap.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.undo(fixID, by)
}

// undo is Undo; the caller holds s.mu. A test of a kind undone after a
// person said it was not right (failed) ends nothing more: its wrong
// decision says what happens to the films that wait.
func (s *Service) undo(fixID string, by Actor) (fixqueue.Record, swap.Record, error) {
	return s.undoAs(fixID, by, false)
}

// undoAs is undo; keepKind (a hide from a wrong decision) leaves the films
// of a waiting test's kind held: the wrong decision says what becomes of
// them, so the hidden test only loses its question.
func (s *Service) undoAs(fixID string, by Actor, keepKind bool) (fixqueue.Record, swap.Record, error) {
	// The stdio bridge (client "mcp") is held to the agent limit whatever
	// token it carries: a label may only tighten, never widen.
	rec, u, err := s.cfg.Fixes.UndoAs(fixID, !by.Person())
	if err != nil {
		return rec, u, err
	}
	s.closeDecisions(KindRegression, "", fixID, ResolutionUndo, by, "")
	s.closeDecisions(KindCanary, "", fixID, ResolutionClosed, server, "the copy was undone")
	if st := rec.CanaryStatus(); rec.Canary && st != fixqueue.CanaryPassed {
		if _, _, ok := s.kindTest(rec); !ok || (st == fixqueue.CanaryWaiting && !keepKind) {
			s.endPlanOfCanary(rec, "its first copy was undone before it passed its check")
		}
	}
	return rec, u, nil
}

// Retry queues a failed fix again in its batch; the error decision about it
// is resolved "retry".
func (s *Service) Retry(fixID string, by Actor) (fixqueue.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var reopen *Plan
	if cur, ok := s.fixRecord(fixID); ok && cur.PlanID != "" {
		if p, err := s.load(cur.PlanID); err == nil {
			// A done plan's failed fix may run again, while its approval
			// lasts; a plan that was cancelled, rejected or expired runs
			// nothing more.
			if err := s.retryable(p, fixID); err != nil {
				return cur, err
			}
			if p, err = s.advance(p, nil); err == nil && !p.Open() {
				recs, _ := s.cfg.Fixes.Records()
				if exp := p.expiryWith(recs); p.State != StateDone || (!exp.IsZero() && !s.cfg.Now().Before(exp)) {
					return cur, fmt.Errorf("%w: it is %s", ErrPlanNotOpen, p.State)
				}
				reopen = &p
			}
		}
	}
	rec, err := s.cfg.Fixes.Requeue(fixID)
	if err != nil {
		return rec, err
	}
	if reopen != nil {
		// The plan runs again: it can be followed and cancelled as before.
		reopen.State = StateRunning
		if _, err := s.advance(*reopen, nil); err != nil {
			s.cfg.Logf("plans: reopening plan %s for a retry: %v", reopen.ID, err)
		}
	}
	s.closeDecisions(KindError, "", fixID, ResolutionRetry, by, "")
	return rec, nil
}

// retryable: a failed fix of a per-kind plan may run again only while its
// film still has a place in the plan — its kind's test, or a film queued
// with no first-copy check (a test swapped for another film has none) — and
// while the device does not remember its kind as does_not_work.
func (s *Service) retryable(p Plan, fixID string) error {
	if !p.perKind() {
		return nil
	}
	for _, it := range p.Items {
		if it.FixID != fixID {
			continue
		}
		if !it.Test && !it.NoCanary {
			return fmt.Errorf("%w: another film tests this kind now; this one waits for its kind's answer", ErrBadRequest)
		}
		st, err := s.KindStatus(p.DeviceID, fix.Recipe(it.Recipe))
		if err != nil {
			return err
		}
		if st.State == KindDoesNotWork {
			return fmt.Errorf("%w: this fix does not work on this device (the owner said not to offer it); clear it "+
				"under Devices to offer it again", ErrBadRequest)
		}
		return nil
	}
	return nil
}

// FixFinished is told about every stored done or failed fix
// (fixqueue.Config.OnFinish): a published canary opens its test question —
// at once, or with Config.ScanGated once the media server lists the copy
// (CopyListed) — and a failed fix an error decision. It takes no lock, so
// the worker may call it while it holds its own.
func (s *Service) FixFinished(rec fixqueue.Record) {
	switch {
	case rec.AwaitsCanaryAnswer():
		if !s.cfg.ScanGated {
			s.openTest(rec, ListedCopy{At: s.cfg.Now()})
		}
	case rec.State == fixqueue.StateFailed && rec.Error != fixqueue.StoppedByPerson:
		// A person's own Stop is not an error to answer.
		s.openDecisionWith(KindError, rec.PlanID, rec.ID, rec.Title,
			decisionBody{Note: "The fix failed: " + rec.Error, PlacementBegun: rec.PlacementBegun})
	}
}

// AutoPurgeStopped is told about an automatic purge run that removed a name,
// stopped at a conflict, or was refused or failed (fixqueue.Config.OnAutoPurge).
// A conflict opens a purge_conflict decision: the person looks at the file,
// and until they dismiss it no automatic purge runs (AutoPurgeHold). Other
// runs ask nothing.
func (s *Service) AutoPurgeStopped(run fixqueue.PurgeRun) {
	if !run.Conflict {
		return
	}
	var c fixqueue.JournaledConflict
	for _, a := range run.Acted {
		if a.Outcome == fixqueue.PurgeConflict {
			c = fixqueue.JournaledConflict{JobID: a.JobID, FixID: a.Item.FixID, Kind: a.Item.Kind, Name: a.Item.Name, Note: a.Note}
		}
	}
	c.By = run.AutoBy()
	s.openDecisionWith(KindPurgeConflict, "", c.FixID, "", decisionBody{Note: purgeConflictNote(c, ""), PurgeJob: c.JobID})
}

// purgeConflictNote is what a purge_conflict decision says of the conflict
// c; found, when set, says how it was found other than as the run stopped.
func purgeConflictNote(c fixqueue.JournaledConflict, found string) string {
	which := "The automatic purge (" + c.By + ")"
	if c.By == fixqueue.ReleasedBy {
		// A library without the consent: the run acted only on originals a
		// person asked to delete.
		which = "The automatic purge of an original a person asked to delete"
	}
	if strings.Contains(c.Note, swap.VisibleNotCopy) {
		return fmt.Sprintf("%s stopped: the film's visible file is not the verified copy any more (it is gone or holds "+
			"another file), so the %s under the hidden name %s was kept. Nothing was removed, and that name is never purged "+
			"by the service. %sNo automatic purge runs on any library until you dismiss this; look at the film's folder "+
			"first. A purge you start yourself still can.", which, fixqueue.PurgedWhat(c.Kind), c.Name, found)
	}
	if swap.CopyConflict(c.Note) {
		return fmt.Sprintf("%s stopped: the copy at the film's name could not be proven to be the verified copy (its "+
			"full SHA-256 differs from the one recorded when it was published, was never recorded, or could not be "+
			"read), so the %s under the hidden name %s was kept: it may be the film's only good file. Nothing was "+
			"removed, and that name is never purged by the service. %sNo automatic purge runs on any library until "+
			"you dismiss this; look at the copy at the film's name first. A purge you start yourself still can.",
			which, fixqueue.PurgedWhat(c.Kind), c.Name, found)
	}
	return fmt.Sprintf("%s stopped: the hidden name %s "+
		"no longer holds the %s this service recorded. Nothing was removed there, and that name is never purged by "+
		"the service. %sNo automatic purge runs on any library until you dismiss this; look at the file first. "+
		"A purge you start yourself still can.", which, c.Name, fixqueue.PurgedWhat(c.Kind), found)
}

// PurgeConflictsJournaled is fixqueue.Config.PurgeConflictsJournaled: every
// purge conflict an automatic run left in the journal gets the purge_conflict
// decision AutoPurgeStopped opens for it, once. The service may stop between
// the journal's write and the decision's; without this nothing would hold the
// later automatic runs. A conflict has its decision when a purge_conflict
// decision, open or answered, names its purge job, or — written by an older
// build, which named none — is about its fix. A dismissed decision is never
// opened again. It returns an error when the decisions cannot be read or a
// missing one cannot be opened; the worker then holds every automatic run.
func (s *Service) PurgeConflictsJournaled(cs []fixqueue.JournaledConflict) error {
	if len(cs) == 0 {
		return nil
	}
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{Kind: KindPurgeConflict})
	if err != nil {
		return fmt.Errorf("reading the purge conflict decisions: %w", err)
	}
	// oldFixes is when an older build's newest decision about each fix was
	// opened: it answers a conflict of that fix journaled no later.
	jobs, oldFixes := map[string]bool{}, map[string]time.Time{}
	for _, r := range rows {
		var b decisionBody
		if err := json.Unmarshal(r.Body, &b); err != nil {
			return fmt.Errorf("reading purge conflict decision %s: %w", r.ID, err)
		}
		switch {
		case b.PurgeJob != "":
			jobs[b.PurgeJob] = true
		case r.CreatedAt.After(oldFixes[r.FixID]):
			oldFixes[r.FixID] = r.CreatedAt
		}
	}
	for _, c := range cs {
		if at, ok := oldFixes[c.FixID]; jobs[c.JobID] || ok && !at.Before(c.At) {
			continue
		}
		s.cfg.Logf("decisions: purge job %s stopped at a conflict without a decision; opening it now", c.JobID)
		note := purgeConflictNote(c, "The service stopped before it asked; this was found in its journal later. ")
		if err := s.tryOpenDecision(KindPurgeConflict, "", c.FixID, "", decisionBody{Note: note, PurgeJob: c.JobID}); err != nil {
			return fmt.Errorf("opening the decision for purge job %s: %w", c.JobID, err)
		}
		jobs[c.JobID] = true
	}
	return nil
}

// AutoPurgeHold is fixqueue.Config.AutoPurgeHold: while a purge_conflict
// decision is open, or the decisions cannot be read, every automatic purge
// waits, and this says why.
func (s *Service) AutoPurgeHold() string {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindPurgeConflict, Limit: 1})
	switch {
	case err != nil:
		return "the open decisions could not be read (" + err.Error() + "); the automatic purge waits"
	case len(rows) > 0:
		return "an automatic purge stopped at a conflict; it waits until a person dismisses decision " + rows[0].ID
	}
	return ""
}

// RegressionSeen is told that the latest scan marks a finished fix's copy as
// playing worse than its original. It opens a regression decision once per
// fix: a dismissed one is not asked again.
func (s *Service) RegressionSeen(rec fixqueue.Record, reason string) {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{Kind: KindRegression, FixID: rec.ID, Limit: 1})
	if err != nil || len(rows) > 0 {
		return
	}
	s.openDecision(KindRegression, rec.PlanID, rec.ID, rec.Title, "The copy plays worse than its original: "+reason+". Undo this fix?")
}

// fixRecord reads one fix record. The caller holds s.mu.
func (s *Service) fixRecord(id string) (fixqueue.Record, bool) {
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return fixqueue.Record{}, false
	}
	for _, r := range recs {
		if r.ID == id {
			return r, true
		}
	}
	return fixqueue.Record{}, false
}
