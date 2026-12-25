package plans

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/words"
)

// A person's answers to a test, the release of a kind's held films, and
// "something was wrong" (design user-flow-v1 §6–§11 with the owner's
// amendments; decision F in docs/decisions/2026-12-07-canary-confirmation-v1.md).
// Only a person's answer changes what a device remembers, and only the owner
// answers: an agent may propose, never confirm, release or undo in bulk.

// Why a "played right" did not confirm a test.
const (
	UnconfirmedNotSeen   = "not_seen"        // the server saw no playback of the copy on the device
	UnconfirmedOriginal  = "original_played" // only the original played there
	UnconfirmedConverted = "copy_converted"  // the copy played there, but converted
)

// unconfirmedWords says each reason to the person.
var unconfirmedWords = map[string]string{
	UnconfirmedNotSeen:   "Not seen playing on your device yet. Play it there for two minutes, then answer.",
	UnconfirmedOriginal:  "Your TV played the original, not the new copy, so this doesn't count as a test.",
	UnconfirmedConverted: "The copy played, but the server converted it.",
}

// ErrNotConfirmed: a person said a test played right, but the server did not
// see the copy play directly on the device; nothing was remembered and the
// test stays open (*UnconfirmedError says why).
var ErrNotConfirmed = errors.New("plans: the test is not confirmed")

// UnconfirmedError is ErrNotConfirmed with its reason and plain words.
type UnconfirmedError struct {
	Reason string
	Words  string
}

func (e *UnconfirmedError) Error() string { return ErrNotConfirmed.Error() + ": " + e.Words }
func (e *UnconfirmedError) Unwrap() error { return ErrNotConfirmed }

// unconfirmedReason is why what was seen does not support a "played right";
// "" when the copy was seen playing directly on the device.
func unconfirmedReason(seen *Seen) string {
	if seen == nil {
		return UnconfirmedNotSeen
	}
	switch {
	case seen.Direct != nil:
		return ""
	case seen.Converted != nil:
		return UnconfirmedConverted
	case seen.Original != nil:
		return UnconfirmedOriginal
	}
	return UnconfirmedNotSeen
}

// kindTest finds the per-kind plan and item a fix tests; ok is false for a
// whole-plan plan's canary, a fix of no plan, or a fix that is no test.
func (s *Service) kindTest(rec fixqueue.Record) (Plan, int, bool) {
	if rec.PlanID == "" {
		return Plan{}, -1, false
	}
	p, err := s.load(rec.PlanID)
	if err != nil || !p.perKind() {
		return Plan{}, -1, false
	}
	for i, it := range p.Items {
		if it.FixID == rec.ID && it.Test && it.Recipe != "" {
			return p, i, true
		}
	}
	return Plan{}, -1, false
}

// playedRight is ConfirmCanary; the caller holds s.mu.
func (s *Service) playedRight(fixID string, by Actor) (fixqueue.Record, error) {
	rec, ok := s.fixRecord(fixID)
	if !ok {
		return rec, fixqueue.ErrNotFound
	}
	p, i, perKind := s.kindTest(rec)
	if !perKind {
		rec, err := s.cfg.Fixes.ConfirmBy(fixID, fixqueue.CanaryByOwner)
		if err != nil {
			return rec, err
		}
		s.closeDecisions(KindCanary, "", fixID, ResolutionPlayedRight, by, "")
		return rec, nil
	}
	if !rec.AwaitsCanaryAnswer() {
		return rec, fixqueue.ErrNotCanary
	}
	var seen *Seen
	q, open := s.openOf(KindCanary, fixID)
	if open {
		seen = q.Seen
	}
	// A direct sighting on a player that no longer counts for the device does
	// not back the answer: it is set aside (kept in the question's record), and what
	// else was seen decides.
	if seen != nil && seen.Direct != nil {
		if counts, known := s.testCounts(rec); known && seen.dropUnbound(counts) {
			s.updateBody(q.ID, func(b *decisionBody) bool {
				return b.Seen != nil && b.Seen.dropUnbound(counts)
			})
		}
	}
	// An SRT sidecar has no copy of its own to be seen playing: the media
	// server lists it with the original's source, so the person's answer
	// alone passes it (a direct play of the film seen since only supports it).
	sidecar := rec.Remedy == fixqueue.RemedySRTSidecar
	if reason := unconfirmedReason(seen); reason != "" && !sidecar {
		words := unconfirmedWords[reason]
		if reason == UnconfirmedNotSeen && seen != nil && seen.Elsewhere != nil && seen.Elsewhere.Player != "" && seen.Device != "" {
			words = "It played on " + seen.Elsewhere.Player + ", not on " + seen.Device + ". Play it there, then answer."
		}
		if open {
			s.updateBody(q.ID, func(b *decisionBody) bool {
				b.UnconfirmedReason, b.UnconfirmedWords = reason, words
				b.Answered, b.AnsweredAt = ResolutionPlayedRight, s.cfg.Now()
				b.AnswerWords = "You said it played right. " + words + " Nothing was remembered: watch the copy again, " +
					"say something was wrong, or fix the rest anyway, untested."
				return true
			})
		}
		return rec, &UnconfirmedError{Reason: reason, Words: words}
	}
	// Bound first: when it cannot be, nothing passes and the test stays open.
	if seen != nil && seen.Direct != nil && seen.Direct.PlayerID != "" && s.cfg.BindSeen != nil {
		if err := s.cfg.BindSeen(p.DeviceID, seen.Direct.PlayerID); err != nil {
			return rec, fmt.Errorf("binding the player the test was seen on: %w", err)
		}
	}
	rec, err := s.cfg.Fixes.ConfirmBy(fixID, fixqueue.CanaryByOwner)
	if err != nil {
		return rec, err
	}
	recipe := fix.Recipe(p.Items[i].Recipe)
	// The owner's "don't offer" stays until the owner clears it: an answer to
	// a test that was published before it settles this copy only — nothing is
	// remembered and nothing of the kind is released.
	if st, err := s.KindStatus(p.DeviceID, recipe); err == nil && st.State == KindDoesNotWork {
		stays := "This copy played right; it stays."
		if sidecar {
			stays = "These subtitles showed; they stay."
		}
		s.closeDecisions(KindCanary, "", fixID, ResolutionPlayedRight, by,
			stays+" You said not to offer this fix on this device, and that stands: "+
				"clear it under Devices to offer the fix again.")
		return rec, nil
	}
	var clients []string
	how := HowPersonSaid // a sidecar's test the server did not see played: every bound app
	if seen != nil && seen.Direct != nil {
		how = HowSeenDirect
		if c := seen.Direct.Client; c != "" {
			clients = []string{c} // remembered for the app it was seen on
		}
	}
	if _, err := s.SetKind(by, KindChange{DeviceID: p.DeviceID, Clients: clients, Recipe: recipe, State: KindConfirmed,
		How: how, TestFixID: rec.ID, TestTitle: rec.Title}); err != nil {
		s.cfg.Logf("plans: remembering the test of %s: %v", rec.ID, err)
	}
	if open && q.UnconfirmedReason != "" {
		// An earlier "played right" the server did not back is answered now.
		s.updateBody(q.ID, func(b *decisionBody) bool {
			b.UnconfirmedReason, b.UnconfirmedWords = "", ""
			b.Answered, b.AnsweredAt, b.AnswerWords = "", time.Time{}, ""
			return true
		})
	}
	s.closeDecisions(KindCanary, "", fixID, ResolutionPlayedRight, by, "")
	dev := "the device"
	if seen != nil && seen.Device != "" {
		dev = seen.Device
	}
	lead := "The test copy played right on " + dev + " and the server saw it play directly. "
	if sidecar {
		lead = "You said the film played on " + dev + " with the new subtitles shown and the video not converted. "
		if how == HowSeenDirect {
			lead = "You said the film played on " + dev + " with the new subtitles shown, and the server saw it play directly. "
		}
	}
	s.openRelease(p.ID, recipe, rec, lead)
	s.releaseElsewhere(p, recipe, rec, lead)
	return rec, nil
}

// releaseElsewhere: a kind the device now confirms needs no other test on
// it. In the device's other open plans, a test of the kind that has not
// started waits with the kind's other films (its queued fix cancelled), and
// each plan that holds films of the kind gets its own release decision. The
// caller holds s.mu.
func (s *Service) releaseElsewhere(p Plan, recipe fix.Recipe, rec fixqueue.Record, lead string) {
	var ids []string
	s.kindPlans(p.DeviceID, func(o *Plan) bool {
		if o.ID == p.ID {
			return false
		}
		ids = append(ids, o.ID)
		return s.unstartKind(o, string(recipe), "the kind was confirmed by another test", Item.unstartedTest, func(it *Item) {
			toHeld(it)
			it.Test = false
		})
	})
	for _, id := range ids {
		s.openRelease(id, recipe, rec, lead+"This kind is confirmed on the device now. ")
	}
}

// OpenWrong is, by fix id, the fixes among recs whose kind has an open
// "something was wrong" on the device of their plan, or that have an open
// regression decision of their own (the copy plays worse than its original,
// or its test was answered wrong without a per-kind test): until a person
// answers it, the original of such a copy is not deleted. A fix queued
// directly counts on the device of its report; one stored before that was
// kept, only when the open decision is about the fix itself.
func (s *Service) OpenWrong(recs []fixqueue.Record) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindWrong})
	if err != nil {
		return out, err
	}
	regressions, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindRegression})
	if err != nil {
		return out, err
	}
	if len(rows) == 0 && len(regressions) == 0 {
		return out, nil
	}
	held, about := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		d := decisionOf(r)
		held[d.DeviceID+"\x00"+d.Recipe] = true
		about[d.FixID] = true
	}
	for _, r := range regressions {
		if d := decisionOf(r); d.FixID != "" {
			about[d.FixID] = true
		}
	}
	devices := map[string]string{}
	for _, rec := range recs {
		if about[rec.ID] {
			out[rec.ID] = true
			continue
		}
		if rec.PlanID == "" {
			if rec.DeviceID != "" && held[rec.DeviceID+"\x00"+string(fixqueue.RecipeOf(rec.Remedy))] {
				out[rec.ID] = true
			}
			continue
		}
		dev, ok := devices[rec.PlanID]
		if !ok {
			p, err := s.load(rec.PlanID)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return nil, err
			}
			dev, devices[rec.PlanID] = p.DeviceID, p.DeviceID
		}
		if dev != "" && held[dev+"\x00"+string(fixqueue.RecipeOf(rec.Remedy))] {
			out[rec.ID] = true
		}
	}
	return out, nil
}

// openOf is the open decision of a kind about a fix.
func (s *Service) openOf(kind, fixID string) (Decision, bool) {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: kind, FixID: fixID, Limit: 1})
	if err != nil || len(rows) == 0 {
		return Decision{}, false
	}
	return decisionOf(rows[0]), true
}

// updateBody changes the body of an open decision (change returns false to
// leave it); a store failure is logged.
func (s *Service) updateBody(id string, change func(*decisionBody) bool) {
	_, err := s.cfg.Store.UpdateOpenDecision(id, func(cur store.DecisionRow) (json.RawMessage, error) {
		var b decisionBody
		if err := json.Unmarshal(cur.Body, &b); err != nil && len(cur.Body) > 0 {
			return nil, err // a body this version cannot read is left as it is
		}
		if !change(&b) {
			return nil, nil
		}
		if b.Seen != nil {
			b.Seen.settle()
		}
		return json.Marshal(b)
	})
	if err != nil && !errors.Is(err, store.ErrDecisionResolved) {
		s.cfg.Logf("decisions: updating %s: %v", id, err)
	}
}

// answered keeps on an open decision an answer that left it open.
func (s *Service) answered(id, resolution, words string) {
	s.updateBody(id, func(b *decisionBody) bool {
		b.Answered, b.AnsweredAt, b.AnswerWords = resolution, s.cfg.Now(), words
		return true
	})
}

// didntWatch: the person has not watched the test yet. It keeps waiting,
// with one reminder on the day they picked (RemindAfter from now by
// default); a reminder sent already may be sent once more on that day.
func (s *Service) didntWatch(d Decision, day time.Time) error {
	if day.IsZero() {
		day = s.cfg.Now().Add(RemindAfter)
	}
	day = day.UTC()
	s.updateBody(d.ID, func(b *decisionBody) bool {
		if b.Seen == nil {
			b.Seen = &Seen{ListedAt: d.CreatedAt}
		}
		b.Seen.RemindAt, b.Seen.RemindedAt = day, time.Time{}
		b.Answered, b.AnsweredAt = ResolutionDidntWatch, s.cfg.Now()
		b.AnswerWords = "Not watched yet: the test keeps waiting, with one reminder on " + day.Format("2 January 2006") + "."
		return true
	})
	return nil
}

// releaseUntested: "fix the remaining films anyway, untested". The test's
// batch is no longer held, the device remembers the kind as not tested
// ("rest fixed without a test, <date>"), and the kind's held films are
// released by this click (tonight, or now when the server is idle). A
// whole-plan plan's canary only lets its batch go on. The caller holds s.mu.
//
// The held films are released before the test's answer is stored: a crash
// (or a failed write) between the two leaves the films on their way and the
// test still asking — never the test answered while its films stay held with
// no question left to release them. The release goes in a batch of its own
// naming the test (untestedBatch), so that the service finishes such an interrupted answer
// itself on its next start (FinishUntestedReleases), whether the plan is still
// open or its released films finished meanwhile. A release that fails stores
// nothing, so the same answer can be given again; so can one whose release was
// stored but whose answer was not (untestedReleased), open plan or done: it
// skips the release and stores the answer.
func (s *Service) releaseUntested(fixID string, a Answer, by Actor) error {
	rec, ok := s.fixRecord(fixID)
	if !ok {
		return fixqueue.ErrNotFound
	}
	p, i, kind := s.kindTest(rec)
	if !kind {
		_, err := s.cfg.Fixes.ConfirmBy(fixID, fixqueue.CanaryByUntested)
		return err
	}
	if !rec.AwaitsCanaryAnswer() {
		return fixqueue.ErrNotCanary
	}
	recipe := p.Items[i].Recipe
	// Nothing changes unless there is something to release.
	cur, err := s.advance(p, nil)
	if err != nil {
		return err
	}
	switch {
	case cur.Open() && heldOf(cur, recipe) > 0:
		if err := s.releaseKind(p.ID, recipe, untestedWhen(a.When), a.LossyYes, by, a.Note, fixID); err != nil {
			return err
		}
	case !untestedReleased(cur, recipe, fixID):
		return fmt.Errorf("%w: no film of this kind waits for this test; answer the test itself", ErrBadRequest)
	}
	// else: the films were released already by this answer and the answer was
	// not stored (the server stopped between the two): only the answer is
	// stored now.
	return s.answerUntested(cur, rec, recipe, by)
}

// answerUntested stores the answer of a test whose kind's films an untested
// release let go: the test's batch is no longer held, the plan is brought up
// to date, and the device remembers the kind as not tested unless it knows it
// better already. The caller holds s.mu.
func (s *Service) answerUntested(p Plan, rec fixqueue.Record, recipe string, by Actor) error {
	if _, err := s.cfg.Fixes.ConfirmBy(rec.ID, fixqueue.CanaryByUntested); err != nil {
		return err
	}
	// The plan was saved while its test still asked: bring it up to date.
	if cur, err := s.load(p.ID); err == nil {
		if _, err := s.advance(cur, nil); err != nil {
			s.cfg.Logf("plans: saving plan %s: %v", p.ID, err)
		}
	}
	// What the device knows already stays: a kind another test confirmed (or
	// the owner ruled out) is not made "not tested" by this plan's release.
	if st, err := s.KindStatus(p.DeviceID, fix.Recipe(recipe)); err == nil &&
		(st.State == KindConfirmed || st.State == KindDoesNotWork) {
		return nil
	}
	_, err := s.SetKind(by, KindChange{DeviceID: p.DeviceID, Recipe: fix.Recipe(recipe), State: KindNotTested,
		How: HowUntested, TestFixID: rec.ID, TestTitle: rec.Title,
		Note: "rest fixed without a test, " + s.cfg.Now().UTC().Format("2006-01-02")})
	if err != nil && !errors.Is(err, ErrNoBoundClient) {
		s.cfg.Logf("plans: remembering the untested release of %s: %v", rec.ID, err)
	}
	return nil
}

// FinishUntestedReleases finishes the untested releases a stop interrupted:
// a test still awaiting its answer whose kind's films an untested release of
// its plan let go (untestedReleased) is answered as that release said —
// whether the plan is still open or its released films have all finished
// since. A person never has to give the answer again. An ordinary release (a
// passed test's) never answers a test. The server calls it at start and from
// time to time after.
func (s *Service) FinishUntestedReleases() {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		s.cfg.Logf("plans: reading fixes: %v", err)
		return
	}
	for _, rec := range recs {
		if rec.PlanID == "" || !rec.AwaitsCanaryAnswer() {
			continue
		}
		p, i, kind := s.kindTest(rec)
		if !kind {
			continue
		}
		recipe := p.Items[i].Recipe
		if !untestedReleased(p, recipe, rec.ID) {
			continue
		}
		if err := s.answerUntested(p, rec, recipe, server); err != nil {
			s.cfg.Logf("plans: finishing the untested release of %s: %v", rec.ID, err)
			continue
		}
		s.closeDecisions(KindCanary, "", rec.ID, ResolutionReleaseUntested, server,
			"finished by the service: the untested release was stored but its answer was not")
		s.cfg.Logf("plans: finished the untested release of %s (plan %s): its answer had not been stored", rec.ID, p.ID)
	}
}

// ReleaseUntested is "fix the remaining films of this kind anyway, untested"
// asked of a plan's kind rather than of its test's question. It is offered
// from the moment the kind's test copy is made, also while the media server
// has not listed the copy yet and its question has not opened (design
// user-flow-v1 condition 7: every waiting card keeps a way forward). The
// effect is the test question's release_untested answer — the held films of
// the kind are queued, lossy ones not named in a.LossyYes wait for their own
// yes — and an open question about the test closes with it. Refused: an
// agent (ErrOwnerOnly); a kind whose test copy is not made yet, or whose test
// was answered already (a second release), or with no film waiting and none
// released (ErrBadRequest); a plan that ended (ErrPlanNotOpen). Asked again
// after an untested release whose answer was not stored, it only stores the
// answer — also when the plan ended meanwhile (its released films finished).
func (s *Service) ReleaseUntested(planID, recipe string, a Answer, by Actor) (Plan, error) {
	if !by.Person() {
		return Plan{}, ErrOwnerOnly
	}
	switch a.When {
	case "", ResolutionTonight, ResolutionNowWhenIdle:
	default:
		return Plan{}, fmt.Errorf("%w: when must be %s or %s", ErrBadRequest, ResolutionTonight, ResolutionNowWhenIdle)
	}
	if utf8.RuneCountInString(a.Note) > 500 {
		return Plan{}, fmt.Errorf("%w: a note is at most 500 characters", ErrBadRequest)
	}
	if err := s.approveGate(); err != nil {
		return Plan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.load(planID)
	if err != nil {
		return Plan{}, err
	}
	if p, err = s.advance(p, nil); err != nil {
		return p, err
	}
	if !p.Open() && !kindReleasedUntested(p, recipe) {
		return p, fmt.Errorf("%w: it is %s", ErrPlanNotOpen, p.State)
	}
	if !p.perKind() {
		return p, fmt.Errorf("%w: only a plan by kind of fix has tests to release", ErrBadRequest)
	}
	fixID, known, making := "", false, false
	for _, it := range p.Items {
		if it.Recipe != recipe {
			continue
		}
		known = true
		if !it.Test || it.FixID == "" {
			continue
		}
		rec, ok := s.fixRecord(it.FixID)
		switch {
		case !ok:
		case rec.AwaitsCanaryAnswer():
			fixID = rec.ID
		case rec.State == fixqueue.StateQueued || rec.State == fixqueue.StateRunning:
			making = true
		}
	}
	switch {
	case !known:
		return p, fmt.Errorf("%w: no film of kind %q in this plan", ErrNotFound, recipe)
	case fixID == "" && making:
		return p, fmt.Errorf("%w: the test copy of this kind is not made yet; this is offered once it is", ErrBadRequest)
	case fixID == "":
		return p, fmt.Errorf("%w: no test of this kind waits for an answer (it was answered already, or it made no copy)", ErrBadRequest)
	}
	if err := s.releaseUntested(fixID, a, by); err != nil {
		return p, err
	}
	s.closeDecisions(KindCanary, "", fixID, ResolutionReleaseUntested, by, a.Note)
	return s.load(planID)
}

// untestedWhen is when a release without a test runs: tonight unless said.
func untestedWhen(when string) string {
	if when == "" {
		return ResolutionTonight
	}
	return when
}

// releaseKind approves the plan's held films of a kind with this click and
// queues them in a fresh batch with no first-copy check: tonight, or now when
// the server is idle (outside the work window: the owner's own choice). Each
// film that loses nothing is approved (an added audio track only once its
// library is approved for it); a lossy one only when it is named in lossyYes —
// the others wait for their own yes under the plan's lossy decision. A film
// whose file changed since file analysis read it goes stale. The approval
// lapses seven days after this click, only until the first released film
// starts. A release made by the untested answer of test untestedFor (a fix
// id; "" for any other release) gets a batch of its own naming that test
// (untestedBatch), so that it can be told from a passed test's release, or
// from another test's untested release, after a stop. advance queues the
// films first and saves the plan last: a stop between the two leaves the
// plan showing them held, so the test still asks and the same answer
// releases them again — the queue skips a film whose fix is already queued,
// running or done, so none is fixed twice. The caller holds s.mu.
func (s *Service) releaseKind(planID, recipe, when string, lossyYes []string, by Actor, note string, untestedFor string) error {
	p, err := s.load(planID)
	if err != nil {
		return err
	}
	if p, err = s.advance(p, nil); err != nil {
		return err
	}
	if !p.Open() {
		return fmt.Errorf("%w: it is %s", ErrPlanNotOpen, p.State)
	}
	if heldOf(p, recipe) == 0 {
		return fmt.Errorf("%w: no film of this kind waits in this plan", ErrBadRequest)
	}
	yes := map[string]bool{}
	for _, id := range lossyYes {
		yes[id] = true
	}
	base := KindBatch(p.ID, fix.Recipe(recipe)) + releaseSuffix
	if untestedFor != "" {
		base = untestedBatch(p.ID, recipe, untestedFor)
	}
	batch := s.freshBatch(p, base)
	now := s.cfg.Now()
	for i := range p.Items {
		it := &p.Items[i]
		if it.State != ItemHeld || it.Recipe != recipe {
			continue
		}
		size, mod, err := s.cfg.Fixes.SourceState(it.ServerPath)
		switch {
		case err != nil:
			it.State, it.Reason = ItemStale, "the file cannot be read now: "+err.Error()
			continue
		case size != it.AnalysedSize || !mod.Equal(it.AnalysedModTime):
			it.State, it.Reason = ItemStale, "the file changed since file analysis read it; analyse it again and propose a new plan"
			continue
		}
		it.Batch, it.NoCanary, it.Test, it.Reason = batch, true, false, ""
		if it.needsApproval() && !yes[it.SourceID] {
			it.State = ItemPending // its own yes, under the lossy decision
			continue
		}
		if s.waitsForLibrary(it) {
			continue // the release is its approval once the library is
		}
		it.State, it.ApprovedAt, it.ApprovedBy = ItemApproved, now, by.Role
		if it.needsApproval() {
			it.Approval = &fixqueue.Approval{At: now, Loss: it.Loss, Client: by.Client, Note: note}
		}
	}
	if when == ResolutionNowWhenIdle {
		p.NowBatches = append(p.NowBatches, batch)
	}
	if p.ApprovedAt.IsZero() {
		p.ApprovedAt = now
	}
	_, err = s.advance(p, closeAs{KindRelease: {when, by}})
	return err
}

// freshBatch is base, or base-2, base-3, … — the first no item or fix of the
// plan uses yet.
func (s *Service) freshBatch(p Plan, base string) string {
	used := map[string]bool{}
	for _, it := range p.Items {
		used[it.Batch] = true
	}
	if recs, err := s.cfg.Fixes.Records(); err == nil {
		for _, r := range recs {
			if r.PlanID == p.ID {
				used[r.Batch] = true
			}
		}
	}
	if !used[base] {
		return base
	}
	for n := 2; ; n++ {
		if b := fmt.Sprintf("%s-%d", base, n); !used[b] {
			return b
		}
	}
}

// untestedSuffix marks the batch of a kind's films an untested answer let go
// (KindBatch + untestedSuffix + "/" + the test's fix id, or its -2, -3, …;
// untestedBatch). It begins with releaseSuffix:
// the batch is a release (releasedBatch) like any other.
const untestedSuffix = releaseSuffix + "/untested"

// untestedBatch is the base batch of the untested release test testFixID's
// answer made: the test is named, so one test's release never answers
// another.
func untestedBatch(planID, recipe, testFixID string) string {
	return KindBatch(planID, fix.Recipe(recipe)) + untestedSuffix + "/" + testFixID
}

// untestedReleased: no film of the kind waits in p and some went in a batch
// of p an untested answer released (untestedBatch, or its -2, -3, …). Asked
// while the kind's test still awaits its answer, that answer's release was
// stored and the answer itself was not (the service stopped between the
// two): the answer now only settles the test. A release that followed a
// passed test (KindBatch + releaseSuffix) never counts.
func untestedReleased(p Plan, recipe, testFixID string) bool {
	if heldOf(p, recipe) > 0 || testFixID == "" {
		return false
	}
	base := untestedBatch(p.ID, recipe, testFixID)
	for _, it := range p.Items {
		if it.Recipe == recipe && !it.Test && (it.Batch == base || strings.HasPrefix(it.Batch, base+"-")) {
			return true
		}
	}
	return false
}

// kindReleasedUntested: untestedReleased for one of the kind's tests in p.
func kindReleasedUntested(p Plan, recipe string) bool {
	for _, it := range p.Items {
		if it.Recipe == recipe && it.Test && it.FixID != "" && untestedReleased(p, recipe, it.FixID) {
			return true
		}
	}
	return false
}

// heldOf counts the plan's films of a kind that wait (held).
func heldOf(p Plan, recipe string) int {
	n := 0
	for _, it := range p.Items {
		if it.State == ItemHeld && it.Recipe == recipe {
			n++
		}
	}
	return n
}

// openRelease lets go the plan's held films of a kind whose test passed: by
// itself in the fix hours under a standing yes (Config.YesStands), with a
// release decision otherwise. lead says what happened.
func (s *Service) openRelease(planID string, recipe fix.Recipe, rec fixqueue.Record, lead string) {
	p, err := s.load(planID)
	if err != nil {
		return
	}
	held := heldOf(p, string(recipe))
	if held == 0 {
		return
	}
	var largest int64
	for _, it := range p.Items {
		if it.State == ItemHeld && it.Recipe == string(recipe) {
			largest = max(largest, it.Size)
		}
	}
	if s.cfg.YesStands != nil && s.cfg.YesStands(p.DeviceID, largest) {
		err := s.approveGate()
		if err == nil {
			err = s.releaseKind(p.ID, string(recipe), ResolutionTonight, nil, Actor{Role: RoleOwner}, "", "")
		}
		if err == nil {
			s.cfg.Logf("plans: %d films of %s follow their test by the standing yes (plan %s)", held, recipe, p.ID)
			return
		}
		s.cfg.Logf("plans: releasing %s in plan %s by the standing yes: %v", recipe, p.ID, err) // a person is asked instead
	}
	// One release per plan and kind: another confirmed test of the kind finds
	// the plan's release open already (it shows the remainder fresh).
	if rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindRelease, PlanID: p.ID}); err == nil {
		for _, r := range rows {
			if decisionOf(r).Recipe == string(recipe) {
				return
			}
		}
	}
	note := lead + fmt.Sprintf("Fix the remaining %s of this kind (%s): tonight, or now when the server is idle?",
		words.Count(held, "film", ""), fix.KindName(recipe))
	s.openDecisionWith(KindRelease, p.ID, rec.ID, rec.Title, decisionBody{Note: note, Card: Card{DeviceID: p.DeviceID,
		Recipe: string(recipe), KindName: fix.KindName(recipe), Remainder: s.remainder(p, string(recipe))}})
}

// remainder is what is left of a kind in a plan to release now.
func (s *Service) remainder(p Plan, recipe string) *Remainder {
	r := &Remainder{}
	var nightly int64 // what the films count toward the nightly limit
	for _, it := range p.Items {
		if it.State != ItemHeld || it.Recipe != recipe {
			continue
		}
		r.Films++
		r.Bytes += it.Size
		nightly += fixqueue.NightlyBytes(it.Remedy, it.Size)
		switch {
		case it.lossy():
			r.Lossy++
		case it.ActionClass == ClassAdditive:
			r.Additive++
		}
	}
	if r.Films == 0 {
		return r
	}
	r.Nights = 1
	if s.cfg.Work != nil {
		if ws, err := s.cfg.Work(); err == nil && ws.NightlyLimitBytes > 0 {
			r.Nights = int((nightly + ws.NightlyLimitBytes - 1) / ws.NightlyLimitBytes)
			r.Nights = max(r.Nights, 1)
		}
	}
	return r
}

// fresh brings what an open release, wrong or test decision shows up to
// date: the remainder of its kind, the films held and the copies made, and a
// test's direct sighting on an app no longer bound set aside.
func (s *Service) fresh(d Decision) Decision {
	if d.State != store.DecisionOpen {
		return d
	}
	switch d.Kind {
	case KindCanary:
		d = s.setAsideUnbound(d)
	case KindRelease:
		if p, err := s.load(d.PlanID); err == nil {
			d.Remainder = s.remainder(p, d.Recipe)
		}
	case KindWrong:
		d.Held = s.heldOn(d.DeviceID, d.Recipe)
		// An unreadable fix queue leaves the counts the card was opened with.
		if recs, _, err := s.kindCopies(d.DeviceID, fix.Recipe(d.Recipe), d.FixID); err == nil {
			d.Copies, d.CopyBytes = len(recs), kindBytes(recs)
			d.CopyNames = copyNames(recs)
		}
	}
	return d
}

// kindPlans calls each with every open per-kind plan of a device, newest
// first, its items brought up to date with their fixes (a stored row may lag:
// a fix interrupted back to queued, or queued again by a retry, does not save
// its plan); each returns whether it changed the plan, which is then saved.
// The caller holds s.mu.
func (s *Service) kindPlans(deviceID string, each func(p *Plan) bool) {
	rows, err := s.cfg.Store.Plans("", 0, 0)
	if err != nil {
		s.cfg.Logf("plans: reading plans: %v", err)
		return
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		s.cfg.Logf("plans: reading fixes: %v", err)
		return
	}
	for _, r := range rows {
		p, err := fromRow(r)
		if err != nil || !p.Open() || !p.perKind() || p.DeviceID != deviceID {
			continue
		}
		s.syncItems(&p, recs)
		if each(&p) {
			if _, err := s.advance(p, nil); err != nil {
				s.cfg.Logf("plans: saving plan %s: %v", p.ID, err)
			}
		}
	}
}

// heldOn counts the films of a kind that wait on a device, in every open
// plan.
func (s *Service) heldOn(deviceID, recipe string) int {
	n := 0
	rows, err := s.cfg.Store.Plans("", 0, 0)
	if err != nil {
		return 0
	}
	for _, r := range rows {
		if p, err := fromRow(r); err == nil && p.Open() && p.DeviceID == deviceID {
			n += heldOf(p, recipe)
		}
	}
	return n
}

// toHeld puts an unstarted item back to waiting for its kind.
func toHeld(it *Item) {
	it.State, it.FixID, it.Reason, it.Batch, it.NoCanary, it.CanaryState = ItemHeld, "", "", "", false, ""
	it.ApprovedAt, it.ApprovedBy, it.Approval = time.Time{}, "", nil
}

// copiesOf counts the published copies of a kind made for a device, and
// their size; reported is the copy a report was made on (kindCopies). A fix
// queue that cannot be read is the error, never a count of none.
func (s *Service) copiesOf(deviceID string, recipe fix.Recipe, reported string) (int, int64, error) {
	recs, _, err := s.kindCopies(deviceID, recipe, reported)
	if err != nil {
		return 0, 0, err
	}
	return len(recs), kindBytes(recs), nil
}

// kindBytes is about how much disk the copies take (copySize).
func kindBytes(recs []fixqueue.Record) int64 {
	var bytes int64
	for _, r := range recs {
		bytes += copySize(r)
	}
	return bytes
}

// maxCopyNames is how many file names an open wrong decision lists; the page
// says how many more there are.
const maxCopyNames = 10

// copyNames are the published files' names without their folders, sorted,
// the first maxCopyNames of them. A record without a published name gives
// none (it is still counted in Copies).
func copyNames(recs []fixqueue.Record) []string {
	var out []string
	for _, r := range recs {
		if r.Result == nil || r.Result.Sibling == "" {
			continue
		}
		out = append(out, path.Base(filepath.ToSlash(r.Result.Sibling)))
	}
	slices.Sort(out)
	return out[:min(len(out), maxCopyNames)]
}

// kindCopies are the published copies of a kind made for a device: by its
// plans, or queued directly from a report for it. reported (when not empty)
// is the copy a problem was reported on for this device: it counts whatever
// device it names — a direct copy that names none (or one no longer kept) was
// put on this device by the server's only-device fallback, and "every copy of
// this kind" never leaves out the very copy that was reported.
//
// Any other direct copy counts on the device the server reports it on
// (directCopyDevice): the device it names while that device is kept, else
// the only device the server keeps. unknown counts the direct copies of the
// kind for which no device can be told that way — stored before copies named
// their device, with more than one device kept — and which therefore count
// on no device.
//
// A fix queue or device list that cannot be read is the error: "none of this
// kind" is said only of a queue that was read.
func (s *Service) kindCopies(deviceID string, recipe fix.Recipe, reported string) (out []fixqueue.Record, unknown int, err error) {
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return nil, 0, fmt.Errorf("reading the fix queue: %w", err)
	}
	kept, err := s.cfg.Store.Devices()
	if err != nil {
		return nil, 0, fmt.Errorf("reading the devices: %w", err)
	}
	device := map[string]string{}
	for _, r := range recs {
		if r.State != fixqueue.StateDone || fixqueue.RecipeOf(r.Remedy) != recipe {
			continue
		}
		var dev string
		if r.PlanID == "" {
			dev = directDevice(r.DeviceID, kept)
		} else {
			var ok bool
			if dev, ok = device[r.PlanID]; !ok {
				if p, err := s.load(r.PlanID); err == nil {
					dev = p.DeviceID
				}
				device[r.PlanID] = dev
			}
		}
		switch {
		case (dev != "" && dev == deviceID) || (reported != "" && r.ID == reported):
			out = append(out, r)
		case dev == "" && r.PlanID == "":
			unknown++
		}
	}
	return out, unknown, nil
}

// directDevice is the device a copy no plan made counts on, as the server
// reports it (server.directCopyDevice): the device it names while that device
// is kept, else the only device kept. A named device that is no longer kept,
// with no single device to fall back on, stays named; "" means none can be
// told (it names none and the server keeps no device or several).
func directDevice(named string, kept []store.Device) string {
	for _, d := range kept {
		if named != "" && d.ID == named {
			return named
		}
	}
	if len(kept) == 1 {
		return kept[0].ID
	}
	return named
}

// copySize is about how much disk a copy takes: its size, or its
// original's. A subtitle sidecar takes its own measured size (CopyBytes),
// never its film's: one whose attempt measured none counts nothing.
func copySize(r fixqueue.Record) int64 {
	if fixqueue.RecipeOf(r.Remedy) == fix.RecipeSRTSidecar {
		return max(r.CopyBytes, 0)
	}
	if r.Size > 0 {
		return r.Size
	}
	return r.AnalysedSize
}

func aboutGB(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/1e9) }

// ReportProblem: a person says a published copy is not right on its plan's
// device, naming the symptom ("Something was wrong" in Library). A test
// waiting for its answer is answered something_wrong. Otherwise the kind
// holds on that device — its unstarted films in every open plan wait, a
// queued one's fix is cancelled back to held, other kinds go on — a
// confirmed memory of the kind leaves confirmed, and a wrong decision asks
// what now. Owner only. It returns the wrong decision (or, for a whole-plan
// plan's canary, the regression decision its stop opens).
func (s *Service) ReportProblem(fixID, symptom string, by Actor) (Decision, error) {
	return s.ReportProblemOn(fixID, symptom, "", by)
}

// ReportProblemOn is ReportProblem where deviceID names the device of a copy
// no plan made (queued directly): the server works it out — the device of
// the report the copy was asked from, or the only device it keeps. A copy of
// a plan always holds its kind on the plan's device; a direct copy with no
// device given holds it on the device it names (Record.DeviceID), and one
// that names none is refused. The complaint is kept on the fix before
// anything else (complain); when it cannot be, the report fails and nothing
// changes.
func (s *Service) ReportProblemOn(fixID, symptom, deviceID string, by Actor) (Decision, error) {
	if !by.Person() {
		return Decision{}, ErrOwnerOnly
	}
	if !ValidSymptom(symptom) {
		return Decision{}, fmt.Errorf("%w: symptom must be one of %v", ErrBadRequest, Symptoms)
	}
	s.mu.Lock()
	rec, ok := s.fixRecord(fixID)
	if !ok {
		s.mu.Unlock()
		return Decision{}, fixqueue.ErrNotFound
	}
	if deviceID == "" {
		deviceID = rec.DeviceID // a direct copy names its report's device
	}
	var err error
	switch {
	case rec.AwaitsCanaryAnswer():
		_, _, err = s.rejectCanary(fixID, symptom, deviceID, by)
	case rec.State != fixqueue.StateDone:
		err = fmt.Errorf("%w: only a published copy can be reported; this fix is %s", ErrBadRequest, rec.State)
	case rec.PlanID == "" && deviceID == "":
		err = fmt.Errorf("%w: this copy was not made by a plan, so no device is known for it", ErrBadRequest)
	default:
		if rec.PlanID != "" {
			var p Plan
			p, err = s.load(rec.PlanID)
			deviceID = p.DeviceID
		}
		if err == nil {
			err = s.complain(rec, fixqueue.ComplaintFromReport, deviceID, symptom, by)
		}
		if err == nil {
			s.problem(deviceID, fixqueue.RecipeOf(rec.Remedy), rec, symptom, by)
		}
	}
	s.mu.Unlock()
	if err != nil {
		return Decision{}, err
	}
	for _, kind := range []string{KindWrong, KindRegression} {
		if d, ok := s.openOf(kind, fixID); ok {
			return s.fresh(d), nil
		}
	}
	return Decision{}, ErrNotFound
}

// complain keeps on rec's fix that its copy was not right on deviceID, with
// the apps bound there now. It stays open, and keeps the copy's held original,
// until a person dismisses it: answering the question the report opens does
// not (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 2a).
func (s *Service) complain(rec fixqueue.Record, from, deviceID, symptom string, by Actor) error {
	var apps []string
	if deviceID != "" {
		bound, err := s.boundClients(deviceID)
		if err != nil {
			s.cfg.Logf("plans: the apps bound to the device of a complaint about fix %s: %v", rec.ID, err)
		}
		apps = slices.Sorted(maps.Keys(bound))
	}
	_, err := s.cfg.Fixes.AddComplaint(rec.ID, fixqueue.Complaint{DeviceID: deviceID, Apps: apps, Symptom: symptom,
		From: from, At: s.cfg.Now(), By: by.who()})
	return err
}

// DeviceOf is the device a fix was made for: its plan's, else the one its
// record names; "" when neither is known.
func (s *Service) DeviceOf(rec fixqueue.Record) string {
	if rec.PlanID != "" {
		if p, err := s.load(rec.PlanID); err == nil && p.DeviceID != "" {
			return p.DeviceID
		}
	}
	return rec.DeviceID
}

// problem: a copy of a kind was not right on a device. The kind holds there,
// a confirmed memory of it leaves confirmed, and a wrong decision asks what
// now. It returns how many films of the kind wait on the device. The caller
// holds s.mu.
func (s *Service) problem(deviceID string, recipe fix.Recipe, rec fixqueue.Record, symptom string, by Actor) int {
	sidecar := recipe == fix.RecipeSRTSidecar // subtitles beside the film: there is no copy to speak of
	why := "a copy of this kind was not right on the device"
	if sidecar {
		why = "subtitles of this kind were not right on the device"
	}
	held := s.holdKind(deviceID, string(recipe), why)
	s.closeReleases(deviceID, string(recipe), "a problem was reported with this kind on this device")
	s.demote(deviceID, recipe, by)
	copies, bytes, cerr := s.copiesOf(deviceID, recipe, rec.ID)
	if cerr != nil {
		s.cfg.Logf("plans: counting the %s files on %s: %v", recipe, deviceID, cerr)
	}
	film := rec.Title
	switch {
	case film == "" && sidecar:
		film = "The film"
	case film == "":
		film = "The copy"
	}
	was := symptomWordsFor(symptom, recipe)
	note := fmt.Sprintf("%s was not right on the device: %s. %s of this kind %s; %s of it %s made "+
		"(about %s). What may help is below, cheapest first.", film, was,
		words.Count(held, "film", ""), words.Noun(held, "waits", "wait"),
		words.Count(copies, "copy", "copies"), words.Noun(copies, "was", "were"), aboutGB(bytes))
	track := ""
	if sidecar {
		track = sidecarTrack(rec)
		note = fmt.Sprintf("%s was not right on the device with its new subtitles: %s. %s of this kind %s; %s of it %s made. "+
			"What may help is below, cheapest first.", film, was,
			words.Count(held, "film", ""), words.Noun(held, "waits", "wait"),
			words.Count(copies, "subtitle file", "subtitle files"), words.Noun(copies, "was", "were"))
	}
	if cerr != nil {
		// The fix queue did not answer: no count is told, least of all none.
		where, made := "on the device", "copies"
		if sidecar {
			where, made = "on the device with its new subtitles", "subtitle files"
		}
		note = fmt.Sprintf("%s was not right %s: %s. %s of this kind %s; how many %s of it were made could not be read "+
			"(the fix queue did not answer). What may help is below, cheapest first.",
			film, where, was, words.Count(held, "film", ""), words.Noun(held, "waits", "wait"), made)
	}
	s.openDecisionWith(KindWrong, rec.PlanID, rec.ID, rec.Title, decisionBody{Note: note, Card: Card{DeviceID: deviceID,
		Recipe: string(recipe), KindName: fix.KindName(recipe), Symptom: symptom, SymptomWords: was,
		Advice: adviceOn(symptom, recipe, s.playerSettings(deviceID), track), Held: held, Copies: copies, CopyBytes: bytes}})
	return held
}

// playerSettings are the player app's own settings of a device, as its
// profile names them; the zero value when none are known.
func (s *Service) playerSettings(deviceID string) diagnose.PlayerSettings {
	if s.cfg.PlayerSettings == nil || deviceID == "" {
		return diagnose.PlayerSettings{}
	}
	return s.cfg.PlayerSettings(deviceID)
}

// holdKind holds a kind on a device at once: in every open per-kind plan
// of the device, its films that have not started — an unstarted test of
// another plan too, which stops being a test — wait again, and a queued
// one's fix is cancelled back to held. It returns how many films of the kind
// wait on the device. The caller holds s.mu.
func (s *Service) holdKind(deviceID, recipe, why string) int {
	s.kindPlans(deviceID, func(p *Plan) bool {
		return s.unstartKind(p, recipe, why, anyItem, func(it *Item) {
			toHeld(it)
			it.Test = false
		})
	})
	s.stopWholePlans(deviceID, recipe, string(fixqueue.StateCancelled),
		"not fixed: a problem was reported with this kind on this device; propose it again to test it", false)
	return s.heldOn(deviceID, recipe)
}

// stopWholePlans stops the films of a kind in the open whole-plan plans of a
// device (plans stored before per-kind plans, which hold nothing): an item
// not started gets state and why, a queued fix is cancelled, and with
// running a running fix may finish but is not queued again if interrupted.
func (s *Service) stopWholePlans(deviceID, recipe, state, why string, running bool) {
	rows, err := s.cfg.Store.Plans("", 0, 0)
	if err != nil {
		s.cfg.Logf("plans: reading plans: %v", err)
		return
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		s.cfg.Logf("plans: reading fixes: %v", err)
		return
	}
	for _, r := range rows {
		p, err := fromRow(r)
		if err != nil || !p.Open() || p.Mode != ModeWholePlan || p.DeviceID != deviceID {
			continue
		}
		s.syncItems(&p, recs)
		var cancel []string
		changed := false
		for i := range p.Items {
			it := &p.Items[i]
			if string(fixqueue.RecipeOf(it.Remedy)) != recipe {
				continue
			}
			switch it.State {
			case ItemPending, ItemApproved:
				it.State, it.Reason = state, why
				changed = true
			case string(fixqueue.StateQueued):
				cancel = append(cancel, it.FixID)
			case string(fixqueue.StateRunning):
				if running {
					cancel = append(cancel, it.FixID)
				}
			}
		}
		if _, err := s.cfg.Fixes.CancelFixesFor(cancel, why); err != nil {
			s.cfg.Logf("plans: stopping %s in plan %s: %v", recipe, p.ID, err)
		}
		if changed || len(cancel) > 0 {
			if _, err := s.advance(p, nil); err != nil {
				s.cfg.Logf("plans: saving plan %s: %v", p.ID, err)
			}
		}
	}
}

func anyItem(Item) bool { return true }

// unstartKind changes every film of a kind in a plan that has not started
// and which selects: a waiting, approved or held one at once, a queued one once its fix is
// cancelled (a fix that started meanwhile runs to its end). It returns
// whether the plan changed. The caller holds s.mu.
func (s *Service) unstartKind(p *Plan, recipe, why string, which func(Item) bool, change func(*Item)) bool {
	changed := false
	var cancel []string
	for i := range p.Items {
		it := &p.Items[i]
		if it.Recipe != recipe || !which(*it) {
			continue
		}
		switch it.State {
		case ItemPending, ItemApproved, ItemHeld:
			change(it)
			changed = true
		case string(fixqueue.StateQueued):
			cancel = append(cancel, it.FixID)
		}
	}
	if len(cancel) == 0 {
		return changed
	}
	if _, err := s.cfg.Fixes.CancelFixesFor(cancel, why); err != nil {
		s.cfg.Logf("plans: holding %s in plan %s: %v", recipe, p.ID, err)
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return changed
	}
	state := map[string]fixqueue.State{}
	for _, r := range recs {
		state[r.ID] = r.State
	}
	for i := range p.Items {
		it := &p.Items[i]
		if it.Recipe == recipe && which(*it) && it.FixID != "" && state[it.FixID] == fixqueue.StateCancelled &&
			it.State == string(fixqueue.StateQueued) {
			change(it)
			changed = true
		}
	}
	return changed
}

// demote: a kind a device confirmed leaves confirmed (→ not tested) for
// every app that had it confirmed.
func (s *Service) demote(deviceID string, recipe fix.Recipe, by Actor) {
	recs, err := s.cfg.Store.FixKinds(deviceID)
	if err != nil {
		s.cfg.Logf("plans: reading what %s remembers: %v", deviceID, err)
		return
	}
	rev := fix.RecipeRevision(recipe)
	for _, k := range recs {
		if k.Recipe != string(recipe) || k.Revision != rev || k.State != KindConfirmed {
			continue
		}
		if _, err := s.SetKind(by, KindChange{DeviceID: deviceID, Clients: []string{k.Client}, Recipe: recipe,
			State: KindNotTested, How: HowProblem, TestFixID: k.TestFixID, TestTitle: k.TestTitle,
			Note: "a problem was reported, " + s.cfg.Now().UTC().Format("2006-01-02")}); err != nil {
			s.cfg.Logf("plans: demoting %s on %s: %v", recipe, deviceID, err)
		}
	}
}

// closeReleases closes the open release decisions of a kind on a device:
// its films are held again, and only a new answer releases them.
func (s *Service) closeReleases(deviceID, recipe, why string) {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindRelease})
	if err != nil {
		s.cfg.Logf("decisions: reading open release decisions: %v", err)
		return
	}
	for _, r := range rows {
		if d := decisionOf(r); d.DeviceID == deviceID && d.Recipe == recipe {
			s.closeDecisions(KindRelease, d.PlanID, d.FixID, ResolutionClosed, server, why)
		}
	}
}

// eachHeld changes the held films of a kind on a device, in every open
// per-kind plan. The caller holds s.mu.
func (s *Service) eachHeld(deviceID, recipe string, change func(*Item)) {
	s.kindPlans(deviceID, func(p *Plan) bool {
		changed := false
		for i := range p.Items {
			if it := &p.Items[i]; it.State == ItemHeld && it.Recipe == recipe {
				change(it)
				changed = true
			}
		}
		return changed
	})
}

// testAnother: another held film of the kind becomes its test, in a new
// batch — in the decision's own plan, else the newest open plan of the
// device that holds films of the kind. It is approved by this click (a lossy
// one waits for its own yes). The caller holds s.mu.
func (s *Service) testAnother(d Decision, by Actor) error {
	var target *Plan
	if p, err := s.load(d.PlanID); err == nil && p.Open() && p.perKind() && heldOf(p, d.Recipe) > 0 {
		target = &p
	} else {
		s.kindPlans(d.DeviceID, func(p *Plan) bool {
			if target == nil && heldOf(*p, d.Recipe) > 0 {
				x := *p
				target = &x
			}
			return false
		})
	}
	if target == nil {
		return fmt.Errorf("%w: no film of this kind waits on this device; propose a new plan to test another", ErrBadRequest)
	}
	p := *target
	var idx []int
	for i, it := range p.Items {
		if it.State == ItemHeld && it.Recipe == d.Recipe {
			idx = append(idx, i)
		}
	}
	nw := &p.Items[testItem(p.Items, idx)]
	size, mod, err := s.cfg.Fixes.SourceState(nw.ServerPath)
	switch {
	case err != nil:
		nw.State, nw.Reason = ItemStale, "the file cannot be read now: "+err.Error()
	case size != nw.AnalysedSize || !mod.Equal(nw.AnalysedModTime):
		nw.State, nw.Reason = ItemStale, "the file changed since file analysis read it; analyse it again and propose a new plan"
	}
	if nw.State == ItemStale {
		stale := *nw
		p, err := s.advance(p, nil)
		if err != nil {
			return err
		}
		return &ChangedError{Plan: p, Stale: []Item{stale}}
	}
	nw.Test, nw.Batch, nw.NoCanary, nw.Reason = true, s.freshBatch(p, KindBatch(p.ID, fix.Recipe(d.Recipe))), false, ""
	nw.State = ItemPending
	if !nw.needsApproval() && !s.waitsForLibrary(nw) {
		nw.State, nw.ApprovedAt, nw.ApprovedBy = ItemApproved, s.cfg.Now(), by.Role
	}
	_, err = s.advance(p, nil)
	return err
}

// dontOffer: the device remembers that this kind does not work there (for
// every app bound to it), and its films that have not started, in every open
// plan of the device, are refused (a queued one's fix is cancelled; a test of
// another plan that has not started too). Clearable under Devices. The
// caller holds s.mu.
func (s *Service) dontOffer(d Decision, by Actor) error {
	note := "after: " + symptomWordsFor(d.Symptom, fix.Recipe(d.Recipe)) + ", " + s.cfg.Now().UTC().Format("2006-01-02")
	rec, _ := s.fixRecord(d.FixID)
	if _, err := s.SetKind(by, KindChange{DeviceID: d.DeviceID, Recipe: fix.Recipe(d.Recipe), State: KindDoesNotWork,
		How: HowDontOffer, TestFixID: d.FixID, TestTitle: rec.Title, Note: note}); err != nil {
		return err
	}
	why := "this fix does not work on this device (the owner said not to offer it); clear it under Devices to offer it again"
	var running []string
	s.kindPlans(d.DeviceID, func(p *Plan) bool {
		for _, it := range p.Items {
			if it.Recipe == d.Recipe && it.State == string(fixqueue.StateRunning) && it.FixID != "" {
				running = append(running, it.FixID)
			}
		}
		return s.unstartKind(p, d.Recipe, why, anyItem, func(it *Item) {
			toHeld(it)
			it.Test, it.State, it.Reason = false, string(fixqueue.StateRefused), why
		})
	})
	s.stopWholePlans(d.DeviceID, d.Recipe, string(fixqueue.StateRefused), why, true)
	// A copy of the kind being made may finish, but an interruption
	// (playback, the window closing) does not queue it again.
	if _, err := s.cfg.Fixes.CancelFixesFor(running, why); err != nil {
		s.cfg.Logf("plans: refusing the running fixes of %s: %v", d.Recipe, err)
	}
	return nil
}

// hide undoes the decision's copy, or every published copy of its kind on
// its device (all). It returns whether the decision stays open: films of the
// kind still wait for an answer (test another, don't offer, dismiss). A copy
// that cannot be undone is the error, after the others were. The caller
// holds s.mu.
func (s *Service) hide(d Decision, all bool, by Actor) (bool, error) {
	ids := []string{d.FixID}
	res := ResolutionHideCopy
	sidecar := fix.Recipe(d.Recipe) == fix.RecipeSRTSidecar
	unknown := 0
	if all {
		res, ids = ResolutionHideKind, nil
		recs, n, err := s.kindCopies(d.DeviceID, fix.Recipe(d.Recipe), d.FixID)
		if err != nil {
			// Nothing was removed, and nothing is said of the library: the
			// decision stays open for the same answer again.
			return true, err
		}
		for _, r := range recs {
			ids = append(ids, r.ID)
		}
		unknown = n
		if len(ids) == 0 && unknown > 0 {
			// Copies of the kind are in the library, but none can be told to
			// be this device's: hiding "every copy" here would hide none.
			return true, fmt.Errorf("%w: %s", ErrBadRequest, unknownCopiesWords(unknown, sidecar)+
				" Nothing was hidden: "+unknownCopiesAction(sidecar))
		}
	}
	n, bytes := 0, int64(0)
	var first error
	for _, id := range ids {
		rec, _, err := s.undoAs(id, by, true)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		n++
		bytes += copySize(rec)
	}
	if n == 0 && first != nil {
		return true, first
	}
	note := fmt.Sprintf("Hid %s; about %s stay on disk, hidden, until a retention purge deletes them: "+
		"one you start, or the automatic purge on a library you gave that consent.", words.Count(n, "copy", "copies"), aboutGB(bytes))
	if sidecar {
		// Subtitle files, counted with no size: a few kilobytes each (copySize
		// of one is its own measured size), which "about 0.0 GB" would only blur.
		note = fmt.Sprintf("Removed %s from the library; %s on disk, hidden, until a retention purge deletes %s: "+
			"one you start, or the automatic purge on a library you gave that consent.", words.Count(n, "subtitle file", ""),
			words.Noun(n, "it stays", "they stay"), words.Noun(n, "it", "them"))
	}
	if n == 0 {
		// Nothing of the kind was published (or all was undone already): never
		// say that anything left the library.
		note = "No copy of this kind was in the library to hide; nothing changed."
		if sidecar {
			note = "No subtitle file of this kind was in the library to remove; nothing changed."
		}
	}
	if unknown > 0 {
		note += " " + unknownCopiesWords(unknown, sidecar) + " They stay: " + unknownCopiesAction(sidecar)
	}
	held := s.heldOn(d.DeviceID, d.Recipe)
	if held > 0 {
		note += " " + words.Count(held, "film", "") + " of this kind still " + words.Noun(held, "waits", "wait") +
			": test another, don't offer this fix here, or dismiss."
	}
	s.answered(d.ID, res, note)
	return held > 0 || first != nil, first
}

// unknownCopiesWords says that n direct copies of a kind (subtitle files, for
// a sidecar) name no device the server can tell, so no "every copy of this
// kind on this device" counts them.
func unknownCopiesWords(n int, sidecar bool) string {
	what := words.Count(n, "copy", "copies")
	if sidecar {
		what = words.Count(n, "subtitle file", "")
	}
	return what + " of this kind " + words.Noun(n, "was", "were") + " not made by a plan and " +
		words.Noun(n, "names", "name") + " no device the server can tell (it keeps more than one device)."
}

// unknownCopiesAction is what a person does with such copies: one at a time,
// under Library.
func unknownCopiesAction(sidecar bool) string {
	if sidecar {
		return "remove each one under Library (Remove these subtitles) if it was for this device."
	}
	return "undo each one under Library (Undo this fix) if it was for this device."
}

// dismissWrong: nothing more of this report. Films of the kind held on the
// device are not fixed (cancelled; a new plan offers a test again). The
// caller holds s.mu.
func (s *Service) dismissWrong(d Decision) error {
	s.eachHeld(d.DeviceID, d.Recipe, func(it *Item) {
		it.State, it.Reason = string(fixqueue.StateCancelled), "not fixed: a problem was reported with this kind on "+
			"this device; propose it again to test it"
	})
	return nil
}

// endKind ends one kind of a per-kind plan whose test copy was undone before
// it was answered: its films that have not started are cancelled, the rest
// of the plan goes on. The caller holds s.mu.
func (s *Service) endKind(p Plan, recipe, why string) {
	if !p.Open() {
		return
	}
	var cancel []string
	for i := range p.Items {
		it := &p.Items[i]
		if it.Recipe != recipe {
			continue
		}
		switch it.State {
		case ItemHeld, ItemPending, ItemApproved:
			it.State, it.Reason = string(fixqueue.StateCancelled), why
		case string(fixqueue.StateQueued):
			cancel = append(cancel, it.FixID)
		}
	}
	if _, err := s.cfg.Fixes.CancelFixesFor(cancel, why); err != nil {
		s.cfg.Logf("plans: ending %s of plan %s: %v", recipe, p.ID, err)
	}
	if _, err := s.advance(p, nil); err != nil {
		s.cfg.Logf("plans: saving plan %s: %v", p.ID, err)
	}
}
