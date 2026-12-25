package server

// What happens after a yes to "Replace the files your TV can't play?": the
// service goes on by itself (docs/decisions/2026-12-23-one-question-interface.md).
// It makes the report, reads the films whose fix depends on it, queues one test
// film for each kind of fix the device has not confirmed, and, once a kind is
// confirmed, queues new films of that kind as they appear. Every rule stays
// where it was: the queue's idle time, space and placement checks, the test
// before the rest of a kind. A fix that loses something is never queued here.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/work"
)

const (
	answerEvery     = 20 * time.Second // how often the runner looks
	answerReportAge = 24 * time.Hour   // an older report is made anew, so new films are found
	answerRetry     = 10 * time.Minute // after a report that could not be made
)

// Stages of the runner, for the page.
const (
	runOff      = "off"       // no yes, or fixes are off
	runNoDevice = "no_device" // no device is chosen
	runChecking = "checking"  // the library is being read
	runReading  = "reading"   // films are being read
	runBlocked  = "blocked"   // something keeps the next test film from starting: Code, Message
	runPaused   = "paused"    // a person pressed Stop; the next yes goes on
	runGoing    = "going"     // everything found so far is queued, waits for an answer or is done
)

// runUnread: the media server's library could not be read.
const runUnread = "library_unread"

// runFixFailed: the test films of a kind failed, answerTries of them.
const (
	runFixFailed = "fix_failed"
	runNotHere   = "files_not_found" // most films are not where the media server's paths lead; Message is one of its paths
	runOverLimit = "over_limit"      // a film is larger than the whole nightly limit
	answerTries  = 2
)

// AnswerRun is where the runner stands.
type AnswerRun struct {
	Stage   string    `json:"stage"`
	Code    string    `json:"code,omitempty"`
	Message string    `json:"message,omitempty"`
	Unread  int       `json:"unread,omitempty"` // films still to be read
	At      time.Time `json:"at,omitzero"`
}

type answerRunner struct {
	turn sync.Mutex // one look at a time
	mu   sync.Mutex
	at   AnswerRun
	wake chan struct{}
	// failed is when a report could last not be made.
	failed time.Time
	why    string    // why it could not
	asked  time.Time // when films were last asked to be read
}

func (a *answerRunner) channel() chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.wake == nil {
		a.wake = make(chan struct{}, 1)
	}
	return a.wake
}

func (s *Server) wakeAnswer() {
	select {
	case s.answer.channel() <- struct{}{}:
	default:
	}
}

// AnswerRunNow is the runner's last look.
func (s *Server) AnswerRunNow() AnswerRun {
	s.answer.mu.Lock()
	defer s.answer.mu.Unlock()
	if s.answer.at.Stage == "" {
		return AnswerRun{Stage: runOff}
	}
	return s.answer.at
}

// YesStands: the yes is in force, not stopped, and covers this device (the
// default one, which the yes works for), so what waits behind a test that passed
// follows by itself (plans.Config.YesStands). What cannot be read is no yes, and
// a film above the nightly limit is a person's to decide.
func (s *Server) YesStands(deviceID string, largest int64) bool {
	given, err := s.replaceAnswer()
	if err != nil || given.Answer != answerYes || given.Paused {
		return false
	}
	ws, _, err := s.WorkSettings()
	if err != nil || ws.NightlyLimitBytes > 0 && largest > ws.NightlyLimitBytes {
		return false
	}
	card, err := s.consentCard()
	if err != nil || card.accepted(ws) != acceptedByCard {
		return false
	}
	dev, found, err := s.defaultDevice()
	return err == nil && found && dev.ID == deviceID
}

func (s *Server) getAnswerRun(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.AnswerRunNow())
}

// resumeAnswer goes on after a person's Stop (POST /settings/replace/run). It
// changes no library's settings and keeps the time of the yes, so a film undone
// or failed since stays a person's to try again; what Stop ended goes on.
func (s *Server) resumeAnswer(w http.ResponseWriter, r *http.Request) {
	if !s.actor(r).Person() {
		writeErr(w, 403, "person_only", "a person stopped the fixes, so a person starts them again")
		return
	}
	s.prefsMu.Lock()
	a, err := s.replaceAnswer()
	if err == nil && a.Answer == answerYes && a.Paused {
		a.Paused = false
		err = s.saveDoc(settingReplaceAnswer, a)
	}
	s.prefsMu.Unlock()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	// The page reads the stage at once; the look that follows may take a while.
	s.answer.mu.Lock()
	if s.answer.at.Stage == runPaused {
		s.answer.at = AnswerRun{Stage: runChecking, At: s.now()}
	}
	s.answer.mu.Unlock()
	s.wakeAnswer()
	writeJSON(w, 200, map[string]any{"paused": false})
}

// RunAnswer looks until ctx ends.
func (s *Server) RunAnswer(ctx context.Context) {
	for ctx.Err() == nil {
		s.answerTurn(ctx)
		select {
		case <-ctx.Done():
		case <-s.answer.channel():
		case <-time.After(answerEvery):
		}
	}
}

func (s *Server) answerTurn(ctx context.Context) AnswerRun {
	s.answer.turn.Lock()
	defer s.answer.turn.Unlock()
	at, err := s.answerLook(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return at
		}
		s.logf("after the yes: %v", err)
		at = AnswerRun{Stage: runBlocked, Code: "error", Message: err.Error()}
	}
	at.At = s.now()
	s.answer.mu.Lock()
	s.answer.at = at
	s.answer.mu.Unlock()
	return at
}

func (s *Server) answerLook(ctx context.Context) (AnswerRun, error) {
	off := AnswerRun{Stage: runOff}
	if s.cfg.Plans == nil || s.cfg.Fixes == nil || s.cfg.Analysis == nil || !s.cfg.Fixes.Status().On {
		return off, nil
	}
	given, err := s.replaceAnswer()
	if err != nil {
		return off, err
	}
	ws, _, err := s.WorkSettings()
	if err != nil {
		return off, err
	}
	card, err := s.consentCard()
	if err != nil {
		return off, err
	}
	// The consent may be taken back elsewhere: then the yes starts nothing more.
	if given.Answer != answerYes || card.accepted(ws) != acceptedByCard {
		return off, nil
	}
	if given.Paused {
		return AnswerRun{Stage: runPaused}, nil
	}
	dev, found, err := s.defaultDevice()
	if err != nil {
		return off, err
	}
	if !found {
		return AnswerRun{Stage: runNoDevice}, nil
	}
	rep, err := s.answerReport(ctx, dev)
	switch {
	case err != nil:
		return off, err
	case rep == nil && s.answer.why != "":
		return AnswerRun{Stage: runBlocked, Code: runUnread, Message: "your media server's library could not be read: " + s.answer.why}, nil
	case rep == nil:
		return AnswerRun{Stage: runChecking}, nil
	}
	unread, lost := s.readForAnswer(rep, given.At)

	c, err := s.firstCard(ctx, dev.ID)
	if err != nil {
		return off, err
	}
	stuck, err := s.dropTried(c, given.At)
	if err != nil {
		return off, err
	}
	// The answer may change, or a person press Stop, while films are queued:
	// then none of them stays.
	still := func() error {
		if a, err := s.replaceAnswer(); err != nil || a.Answer != answerYes || a.Paused {
			return errors.Join(errors.New("the answer changed while films were queued"), err)
		}
		return nil
	}
	if err := s.queueConfirmed(ctx, dev, ws, c.confirmed, still); err != nil {
		return off, err
	}
	at := AnswerRun{Stage: runGoing, Unread: unread}
	if unread > 0 {
		at.Stage = runReading
	}
	if err := s.dropKindsInTest(c); err != nil {
		return off, err
	}
	batch := c.choose()
	if len(batch) == 0 {
		if stuck > 0 {
			return AnswerRun{Stage: runBlocked, Code: runFixFailed, Unread: unread,
				Message: "a test film could not be made; the reason is on its page in Activity"}, nil
		}
		if at.Stage == runGoing && lost != "" {
			return AnswerRun{Stage: runBlocked, Code: runNotHere, Message: lost}, nil
		}
		if at.Stage == runGoing && ws.NightlyLimitBytes > 0 {
			for _, f := range c.confirmed {
				if f.Size > ws.NightlyLimitBytes {
					return AnswerRun{Stage: runBlocked, Code: runOverLimit,
						Message: fmt.Sprintf("%s is larger than the nightly limit (%.0f GB)", f.Title, float64(ws.NightlyLimitBytes)/1e9)}, nil
				}
			}
		}
		return at, nil
	}
	if err := s.FixGate(ctx); err != nil {
		return AnswerRun{Stage: runBlocked, Code: RefuseServerVersionUntested, Message: err.Error(), Unread: unread}, nil
	}
	if u := c.space.unknown(batch); u != "" {
		return AnswerRun{Stage: runBlocked, Code: firstSpaceUnknown, Message: spaceUnknownWords(u), Unread: unread}, nil
	}
	if short := shortOf(c.space.of(batch)); short > 0 {
		return AnswerRun{Stage: runBlocked, Code: firstNoSpace, Message: noRoomWords(short), Unread: unread}, nil
	}
	ids := make([]string, len(batch))
	for i, f := range batch {
		ids[i] = f.SourceID
	}
	batch, sources, err := c.named(ids)
	if err != nil {
		return off, err
	}
	if err := still(); err != nil {
		return off, err
	}
	p, _, err := s.cfg.Plans.Propose(ctx, plans.ProposeRequest{
		BuildRequest: plans.BuildRequest{Device: dev.ID, ReportID: c.view.ReportID, SourceIDs: sources},
		Mode:         plans.ModeTestFirst, TestWhen: plans.WhenNow, By: plans.Actor{Role: plans.RoleOwner}, Tests: ids, Commit: still})
	var te *plans.TestRefusedError
	if errors.As(err, &te) { // its file changed, say: the next report settles it
		return AnswerRun{Stage: runBlocked, Code: te.Code, Message: te.Error(), Unread: unread}, nil
	}
	if err != nil {
		return off, err
	}
	s.logf("after the yes: %d test films queued (plan %s)", len(batch), p.ID)
	s.cfg.Fixes.Wake()
	return at, nil
}

// answerReport is the device's newest report, made anew when there is none or
// it is a day old, sooner while its files are not found here; nil while one could not be made and a retry is not due.
func (s *Server) answerReport(ctx context.Context, dev store.Device) (*Report, error) {
	rep, err := s.planReport(dev, "")
	if err != nil && !errors.Is(err, plans.ErrNotFound) {
		return nil, err
	}
	age := answerReportAge
	if s.AnswerRunNow().Code == runNotHere { // it names files that are not here: they may have moved
		age = answerRetry
	}
	if rep != nil && s.now().Sub(rep.CreatedAt) < age {
		return rep, nil
	}
	if s.now().Sub(s.answer.failed) < answerRetry {
		return rep, nil
	}
	i, ok := s.profile(dev.ProfileID)
	if !ok {
		return rep, errors.New("the device's profile is not in the catalogue")
	}
	fresh, err := s.makeReport(ctx, &s.cfg.Profiles[i], &dev)
	if err != nil {
		s.answer.failed, s.answer.why = s.now(), err.Error()
		s.logf("after the yes: the library could not be read: %v", err)
		return rep, nil
	}
	s.answer.failed, s.answer.why = time.Time{}, ""
	return &fresh, nil
}

// readForAnswer queues the films of rep whose fix waits for file analysis and
// says how many are still to be read. One that failed is not asked for again;
// one not found here, or changed since it was read, is from time to time. When
// most of them are not found here it returns the media server's path of one.
// A film fixed or undone since the yes gets no other fix from it: nothing to read.
func (s *Server) readForAnswer(rep *Report, since time.Time) (int, string) {
	if !s.cfg.Analysis.Status().On {
		return 0, ""
	}
	recs, err := s.cfg.Analysis.Records()
	if err != nil {
		s.logf("after the yes: the films read so far: %v", err)
		return 0, ""
	}
	last := map[string]analysis.Record{}
	for _, r := range recs {
		last[r.SourceID] = r
	}
	over := map[string]bool{}
	for _, r := range s.fixRecords() {
		if (r.State == fixqueue.StateDone || r.State == fixqueue.StateUndone) && !r.QueuedAt.Before(since) {
			over[r.SourceID] = true
		}
	}
	paths := map[string]string{} // the films whose fix depends on what is read
	for _, x := range rep.Results {
		if x.File.SourceID != "" && !over[x.File.SourceID] && diagnose.NeedsAnalysis(x) {
			paths[x.File.SourceID] = x.File.Path
		}
	}
	unread, lost, example := 0, 0, ""
	missing := func(id string) {
		if lost++; example == "" {
			example = paths[id]
		}
	}
	// A mount, a path map or the library itself may be right by now.
	retry := rep.CreatedAt.After(s.answer.asked) || s.now().Sub(s.answer.asked) >= answerRetry
	var ask []string
	for _, id := range s.awaitingAnalysis(rep, nil) {
		switch r := last[id]; {
		case over[id]:
		case r.State == "":
			ask = append(ask, id)
		case r.State == analysis.StateQueued || r.State == analysis.StateRunning:
			unread++
		case r.State == analysis.StateRefused && libpath.NotHere(r.Reason):
			if retry {
				ask = append(ask, id)
			} else {
				missing(id)
			}
		case r.State == analysis.StateDone && retry: // the file is not the one that was read
			ask = append(ask, id)
		}
	}
	if len(ask) > 0 {
		s.answer.asked = s.now()
		res, err := s.enqueueAnalyses(rep, ask)
		if err != nil {
			s.logf("after the yes: queueing films to read: %v", err)
		}
		for _, r := range res.Refused {
			if libpath.NotHere(r.Reason) {
				missing(r.SourceID)
			}
		}
		unread += res.Queued + res.AlreadyQueued
	}
	if lost*2 <= len(paths) {
		example = ""
	}
	return unread, example
}

// queueConfirmed plans the films of kinds the device has confirmed, as many as
// tonight's limit still takes: a plan above it would wait for a person. The
// rest is planned on a later look.
func (s *Server) queueConfirmed(ctx context.Context, dev store.Device, ws work.Settings, films []plans.Item, still func() error) error {
	left := int64(math.MaxInt64)
	if ws.NightlyLimitBytes > 0 {
		left = ws.NightlyLimitBytes - s.cfg.Fixes.Status().TonightBytes
		for _, r := range s.fixRecords() {
			if r.State == fixqueue.StateQueued {
				left -= fixqueue.NightlyBytes(r.Remedy, r.AnalysedSize)
			}
		}
	}
	var ids []string
	for _, f := range films {
		if f.Size <= left {
			left -= f.Size
			ids = append(ids, f.SourceID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if err := still(); err != nil {
		return err
	}
	p, _, err := s.cfg.Plans.Propose(ctx, plans.ProposeRequest{BuildRequest: plans.BuildRequest{Device: dev.ID, SourceIDs: ids},
		Mode: plans.ModeTestFirst, By: plans.Actor{Role: plans.RoleOwner}})
	if err != nil {
		return err
	}
	if err := still(); err != nil {
		if _, cerr := s.cfg.Plans.RollBack(p.ID); cerr != nil && !errors.Is(cerr, plans.ErrPlanNotOpen) {
			err = errors.Join(err, cerr)
		}
		return err
	}
	s.logf("after the yes: %d films of tested kinds planned (plan %s)", len(p.Items), p.ID)
	return nil
}

// dropKindsInTest leaves out of the card the kinds an open plan already has a
// test film or held films of: their new films wait for that answer.
func (s *Server) dropKindsInTest(c *firstCard) error {
	open, err := s.cfg.Plans.List("", 0, 0)
	if err != nil {
		return err
	}
	busy := map[string]bool{}
	for _, p := range open {
		if !p.Open() || p.DeviceID != c.view.DeviceID {
			continue
		}
		for _, it := range p.Items {
			if it.Test || it.State == plans.ItemHeld {
				busy[it.Recipe] = true
			}
		}
	}
	c.kinds = slices.DeleteFunc(c.kinds, func(k cardKind) bool { return busy[string(k.recipe)] })
	return nil
}

// notTheirs: a film ended for this reason was not turned down by a person: Stop
// ended it with everything else, or it was rolled back while being queued.
func notTheirs(reason string) bool {
	return reason == fixqueue.StoppedByPerson || reason == plans.RolledBack
}

// dropTried leaves out every film that had a fix since the yes, however it
// ended, and every film of a plan a person cancelled or rejected since: those
// are a person's to try again. What Stop ended is not among them: only going on
// starts this again. A kind whose films failed answerTries times
// stops altogether; it returns how many kinds did.
func (s *Server) dropTried(c *firstCard, since time.Time) (int, error) {
	tried, failed, stopped := map[string]bool{}, map[string]int{}, map[string]bool{}
	for _, r := range s.fixRecords() {
		if r.QueuedAt.Before(since) {
			continue
		}
		if r.State == fixqueue.StateFailed && r.Error == fixqueue.StoppedByPerson ||
			r.State == fixqueue.StateCancelled && notTheirs(r.Reason) {
			stopped[r.ID] = true
			continue
		}
		tried[r.SourceID] = true
		if r.State == fixqueue.StateFailed {
			failed[string(fixqueue.RecipeOf(r.Remedy))]++
		}
	}
	all, err := s.cfg.Plans.List("", 0, 0)
	if err != nil {
		return 0, err
	}
	for _, p := range all {
		if p.State != plans.StateCancelled && p.State != plans.StateRejected || p.DeviceID != c.view.DeviceID || p.UpdatedAt.Before(since) {
			continue
		}
		for _, it := range p.Items {
			if !notTheirs(it.Reason) && !stopped[it.FixID] {
				tried[it.SourceID] = true
			}
		}
	}
	stuck := map[string]bool{}
	c.confirmed = slices.DeleteFunc(c.confirmed, func(it plans.Item) bool {
		if tried[it.SourceID] {
			return true
		}
		if failed[it.Recipe] >= answerTries {
			stuck[it.Recipe] = true
			return true
		}
		return false
	})
	kinds := c.kinds[:0]
	for _, k := range c.kinds {
		had := len(k.films) > 0
		k.films = slices.DeleteFunc(k.films, func(f cardFilm) bool { return tried[f.SourceID] })
		k.recommended = testOf(k.films)
		if had && failed[string(k.recipe)] >= answerTries {
			stuck[string(k.recipe)] = true
			continue
		}
		kinds = append(kinds, k)
	}
	c.kinds = kinds
	return len(stuck), nil
}

// pauseAnswer stops what a yes does by itself after a person's Stop; resumeAnswer
// or the next yes goes on. Without a yes there is nothing to pause.
func (s *Server) pauseAnswer() error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	a, err := s.replaceAnswer()
	if err != nil || a.Answer != answerYes || a.Paused {
		return err
	}
	a.Paused = true
	return s.saveDoc(settingReplaceAnswer, a)
}
