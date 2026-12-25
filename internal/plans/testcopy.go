package plans

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// A test copy and its question (design user-flow-v1 §5–§7, decision F in
// docs/decisions/2026-12-07-canary-confirmation-v1.md). The question opens
// when the media server lists the copy, with the ready notice. Playback never
// answers it: the watcher only records what the server saw on the plan's
// device (Seen), asks once when the copy is first seen playing there, and the
// service reminds once on the reminder day. Only a person's answer passes a
// test.

// What the server saw of a test copy, strongest first.
const (
	SeenCopyDirect    = "copy_direct"     // the copy played directly on the device
	SeenCopyConverted = "copy_converted"  // the copy played there, not fully direct
	SeenOriginal      = "original_played" // only the original played there since the copy was listed
	SeenElsewhere     = "elsewhere"       // the copy played directly, but on another device; never a summary
	SeenNothing       = "nothing"         // no playback of this film there since the copy was listed
	// SeenCopyPlaying is a sighting of the copy on the device that is not yet
	// either of the above (the tightened rule has not seen enough): it only
	// prompts the question, and is never stored as what was seen.
	SeenCopyPlaying = "copy_playing"
)

// Why a waiting test asks again (Config.OnAsk).
const (
	AskPrompt   = "prompt"   // the copy was first seen playing on the device
	AskReminder = "reminder" // the reminder day came
)

// RemindAfter is the default reminder day of a test, counted from its ready
// notice; the owner may pick another (RemindTestOn).
const RemindAfter = 3 * 24 * time.Hour

// Sighting is one thing the server saw on the plan's device.
type Sighting struct {
	PlayerID string `json:"player_id"`
	Player   string `json:"player,omitempty"` // the app as the media server names it
	// Client is the app's client name as devices bind it: a confirmation is
	// remembered for this app.
	Client string    `json:"client,omitempty"`
	At     time.Time `json:"at"`
	// How says what the server did instead of playing directly (a converted
	// copy); "" otherwise.
	How string `json:"how,omitempty"`
}

// Seen is what the server saw of a test copy on the plan's device since its
// media server listed it, kept on the test's decision. It informs the
// person's answer; it never answers.
type Seen struct {
	// Summary is the strongest of the Seen* outcomes above, and Words says it
	// in plain words.
	Summary  string    `json:"summary"`
	Words    string    `json:"words"`
	ListedAt time.Time `json:"listed_at"`
	Device   string    `json:"device,omitempty"`
	Version  string    `json:"version,omitempty"`  // the version name of the copy, as the server shows it
	Separate bool      `json:"separate,omitempty"` // the server lists the copy as a title of its own
	// Sidecar: the test is of an SRT subtitle file beside the film, not of a
	// copy. The media server lists it as a subtitle of the original's own
	// source, so the film itself is what plays (Direct and Converted are the
	// original played after the publish); Version is the subtitle track to
	// turn on, and a person's answer alone passes it.
	Sidecar bool `json:"sidecar,omitempty"`
	// InPlace: the copy took the original's own name, so the film itself is
	// what to play. A sighting then supports the person's answer only: it is no
	// evidence for deleting the held original, which has a stricter sighting of
	// its own (CopiesSeenDirect).
	InPlace   bool      `json:"in_place,omitempty"`
	Direct    *Sighting `json:"direct,omitempty"`
	Converted *Sighting `json:"converted,omitempty"`
	Original  *Sighting `json:"original,omitempty"`
	// Elsewhere: the copy played directly on another device. It counts for
	// nothing and only says why a "played right" was not taken.
	Elsewhere *Sighting `json:"elsewhere,omitempty"`
	// Unbound keeps the direct sightings set aside because their player no
	// longer counts for the device (dropUnbound): kept for the record, they
	// count for nothing, and a sighting on one that counts now may take Direct.
	Unbound []Sighting `json:"unbound,omitempty"`
	// PromptedAt: when the question was asked again because the copy was
	// first seen playing; RemindAt the reminder day, RemindedAt when it was
	// sent. Each happens once.
	PromptedAt time.Time `json:"prompted_at,omitzero"`
	RemindAt   time.Time `json:"remind_at,omitzero"`
	RemindedAt time.Time `json:"reminded_at,omitzero"`
	// OldRuleAt is when the removed two-minute rule would have passed the
	// test on its own (the shadow tally); zero while it would not have.
	OldRuleAt time.Time `json:"old_rule_at,omitzero"`
}

// dropUnbound sets aside a direct sighting that no longer counts for the
// device (counts: testCounts) into Unbound, and says whether it did.
func (s *Seen) dropUnbound(counts func(Sighting) bool) bool {
	if s.Direct == nil || counts(*s.Direct) {
		return false
	}
	s.Unbound = append(s.Unbound, *s.Direct)
	s.Direct = nil
	return true
}

// testCounts says which direct sightings count now for the device of a test's
// plan: one on a player the device hears (Config.Hears), and one stored without
// its player on an app bound to the device. One stored without its app's name
// too (an older version's) counts: which app it came from is not known. ok is
// false when nothing is known (no plan, or reading it failed), and then no
// sighting is set aside (a service that knows no bindings sets none aside).
func (s *Service) testCounts(rec fixqueue.Record) (func(Sighting) bool, bool) {
	if rec.PlanID == "" || s.cfg.BoundClients == nil {
		return nil, false
	}
	p, err := s.load(rec.PlanID)
	if err != nil {
		return nil, false
	}
	bound, err := s.boundClients(p.DeviceID)
	if err != nil {
		s.cfg.Logf("plans: the apps bound to the device of test %s: %v", rec.ID, err)
		return nil, false
	}
	var hears func(string) bool
	if s.cfg.Hears != nil {
		if hears, err = s.cfg.Hears(p.DeviceID); err != nil {
			s.cfg.Logf("plans: the players of the device of test %s: %v", rec.ID, err)
			return nil, false
		}
	}
	return func(sg Sighting) bool {
		if hears != nil && sg.PlayerID != "" {
			return hears(sg.PlayerID)
		}
		return sg.Client == "" || bound[sg.Client]
	}, true
}

// decisionCounts is testCounts for a test question.
func (s *Service) decisionCounts(d Decision) (func(Sighting) bool, bool) {
	if d.Kind != KindCanary {
		return nil, false
	}
	return s.testCounts(fixqueue.Record{ID: d.FixID, PlanID: d.PlanID})
}

// setAsideUnbound shows a test question as the bindings stand now: a direct
// sighting on an app no longer bound to the device is shown set aside
// (dropUnbound) and the summary settled again. Nothing is written; the next
// answer or sighting stores it.
func (s *Service) setAsideUnbound(d Decision) Decision {
	if d.Seen == nil || d.Seen.Direct == nil {
		return d
	}
	counts, known := s.decisionCounts(d)
	if !known {
		return d
	}
	seen := *d.Seen
	seen.Unbound = slices.Clone(seen.Unbound)
	if seen.dropUnbound(counts) {
		seen.settle()
		d.Seen = &seen
	}
	return d
}

// settle sets Summary and Words from what was seen.
func (s *Seen) settle() {
	dev := s.Device
	if dev == "" {
		dev = "the device"
	}
	at := func(x *Sighting) string {
		who := x.Player
		if who == "" {
			who = dev
		}
		return who + " (" + x.At.UTC().Format("2006-01-02 15:04") + " UTC)"
	}
	if s.Sidecar {
		s.settleSidecar(dev, at)
		return
	}
	switch {
	case s.Direct != nil:
		s.Summary, s.Words = SeenCopyDirect, "The server saw the new copy playing directly on "+at(s.Direct)+"."
	case s.Converted != nil:
		s.Summary, s.Words = SeenCopyConverted, "The new copy played on "+at(s.Converted)+", but the server converted it."
		if s.Converted.How != "" {
			s.Words += " " + s.Converted.How
		}
	case s.Original != nil:
		s.Summary, s.Words = SeenOriginal, "The server saw the original play on "+at(s.Original)+
			" after the copy was listed, not the new copy."
	default:
		s.Summary, s.Words = SeenNothing, "The server has seen no playback of this film on "+dev+" since the copy was listed."
	}
}

// settleSidecar is settle for an SRT sidecar's test: what plays is the film
// itself, and whether its subtitles were on the server cannot see.
func (s *Seen) settleSidecar(dev string, at func(*Sighting) string) {
	switch {
	case s.Direct != nil:
		s.Summary, s.Words = SeenCopyDirect, "The server saw the film play directly on "+at(s.Direct)+
			" after the subtitles were listed (whether they were turned on, it cannot see)."
	case s.Converted != nil:
		s.Summary, s.Words = SeenCopyConverted, "The film played on "+at(s.Converted)+
			" after the subtitles were listed, but the server converted it."
		if s.Converted.How != "" {
			s.Words += " " + s.Converted.How
		}
	default:
		s.Summary, s.Words = SeenNothing, "The server has seen no playback of this film on "+dev+" since the subtitles were listed."
	}
}

// ListedCopy is how the server found a test copy listed by the media server:
// the plan's device by name, the version name to pick, and when.
type ListedCopy struct {
	Device  string
	Version string
	At      time.Time
	// Separate: the server lists the copy as a title of its own, not as a
	// version of the original's title.
	Separate bool
	// InPlace: the copy took the original's own name.
	InPlace bool
}

// CopyListed: the media server lists a test's copy now (the server checked
// the copy's own path and source id in its newest scan or the media
// server's own listing). The test's question
// opens with the ready notice, once per test: a test answered or open
// already, or a fix that is no waiting test, changes nothing.
//
// rec is the caller's snapshot: the fix record and its plan are read again
// under the plan lock, so a test answered between the caller's read and this
// call ("fix the rest untested" before its question opened) gets no question.
func (s *Service) CopyListed(rec fixqueue.Record, c ListedCopy) {
	if !rec.AwaitsCanaryAnswer() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.fixRecord(rec.ID)
	if !ok || !cur.AwaitsCanaryAnswer() {
		return
	}
	rec = cur
	if rec.PlanID != "" {
		p, err := s.load(rec.PlanID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			s.cfg.Logf("plans: reading the plan of test %s: %v", rec.ID, err)
			return
		}
		if err == nil && p.Mode == ModeTestFirst && p.noLongerTest(rec.ID) {
			return // no longer this plan's test of its kind
		}
	}
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{Kind: KindCanary, FixID: rec.ID, Limit: 1})
	if err != nil {
		s.cfg.Logf("decisions: reading the test question of %s: %v", rec.ID, err)
		return
	}
	if len(rows) > 0 {
		return
	}
	if c.At.IsZero() {
		c.At = s.cfg.Now()
	}
	s.openTest(rec, c)
}

// openTest opens a test's question with its ready notice.
func (s *Service) openTest(rec fixqueue.Record, c ListedCopy) {
	seen := &Seen{ListedAt: c.At, Device: c.Device, Version: c.Version, Separate: c.Separate, InPlace: c.InPlace,
		RemindAt: c.At.Add(RemindAfter)}
	var note string
	if rec.Remedy == fixqueue.RemedySRTSidecar {
		seen.Version, seen.Separate, seen.Sidecar = sidecarTrack(rec), false, true
		note = sidecarReadyNote(rec.Title, c.Device, seen.Version, s.waitingFor(rec))
	} else {
		note = readyNote(rec.Title, c, s.waitingFor(rec))
	}
	seen.settle()
	s.openDecisionWith(KindCanary, rec.PlanID, rec.ID, rec.Title, decisionBody{Note: note, Seen: seen})
}

// sidecarTrack is the subtitle track a published SRT sidecar adds, as a
// person finds it in a player's subtitle menu; "" when the record names no
// sidecar.
func sidecarTrack(rec fixqueue.Record) string {
	if rec.Result == nil {
		return ""
	}
	lang, forced, ok := fix.SRTSidecarTrack(rec.Result.Sibling)
	if !ok {
		return ""
	}
	if lang == "und" {
		lang = "no language"
	}
	if forced {
		lang += ", forced"
	}
	return "SRT, " + lang
}

// sidecarWords names the subtitles to turn on for a sidecar's test, by the
// track sidecarTrack gives ("" = not known).
func sidecarWords(track string) string {
	if track == "" {
		return "the new external SRT subtitles"
	}
	return "the new external subtitles “" + track + "”"
}

// SubtitlesToTurnOn names the subtitles a person turns on to test an SRT
// sidecar (Sidecar).
func (s Seen) SubtitlesToTurnOn() string { return sidecarWords(s.Version) }

// sidecarReadyNote is the ready notice of an SRT sidecar's test: the media
// server lists the subtitle file with the film itself, so the person opens
// the film, turns those subtitles on and says whether it plays with them
// shown and the video not converted. It names no path.
func sidecarReadyNote(title, device, track string, waiting int) string {
	film := strings.TrimSpace(title)
	if film == "" {
		film = "The test film"
	}
	if device == "" {
		device = "the device"
	}
	return film + " has new subtitles to test on " + device + ". Open the film there (the subtitles are a file beside it, " +
		"so there is no other version to pick) and turn on " + sidecarWords(track) + ". Two minutes and one jump ahead is enough. " +
		"Then answer here: did the film play with those subtitles shown and the video not converted? " + waitingWords(waiting)
}

// waitingWords says how many films of the kind wait for a test's answer.
func waitingWords(waiting int) string {
	switch waiting {
	case 0:
		return "No other film waits for it."
	case 1:
		return "1 more film of this kind waits for your answer."
	}
	return fmt.Sprintf("%d more films of this kind wait for your answer.", waiting)
}

// readyNote is the ready notice: the film, the device, which version to
// pick, how many films wait, and how little watching is enough. It names no
// path, so a notification may carry it.
func readyNote(title string, c ListedCopy, waiting int) string {
	film := strings.TrimSpace(title)
	if film == "" {
		film = "The test film"
	}
	dev := c.Device
	if dev == "" {
		dev = "the device"
	}
	pick := "pick the new copy's version, not the original"
	if c.Version != "" {
		pick = "pick the version “" + c.Version + "” (the new copy), not the original"
	}
	if c.Separate {
		pick = "open the new copy: the media server lists it as a title of its own, next to the original — not the original"
		if c.Version != "" {
			pick = "open the new copy “" + c.Version + "”: the media server lists it as a title of its own, next to the original — not the original"
		}
	}
	if c.InPlace {
		pick = "play it: the new copy has taken its name, so there is no version to pick. Start it from the beginning"
	}
	return film + " is ready to test on " + dev + ". Open it there and " + pick +
		". Two minutes and one jump ahead is enough. Then answer here: did the picture and sound play right? " + waitingWords(waiting)
}

// waitingFor counts the films of a test's plan that wait for its answer: the
// kind's other films (held, or not yet run), or, on a whole-plan plan, the
// rest of its batch.
func (s *Service) waitingFor(rec fixqueue.Record) int {
	if rec.PlanID == "" {
		return 0
	}
	p, err := s.load(rec.PlanID)
	if err != nil {
		return 0
	}
	var test *Item
	for i := range p.Items {
		if p.Items[i].FixID == rec.ID {
			test = &p.Items[i]
		}
	}
	if test == nil {
		return 0
	}
	n := 0
	for _, it := range p.Items {
		if it.FixID == rec.ID {
			continue
		}
		same := it.batchOf(p.ID) == test.batchOf(p.ID)
		if test.Recipe != "" {
			same = it.Recipe == test.Recipe
		}
		switch it.State {
		case ItemHeld, ItemPending, ItemApproved, string(fixqueue.StateQueued):
			if same {
				n++
			}
		}
	}
	return n
}

// TestSeen records what the playback watcher saw of a waiting test on its
// plan's device (what is one of the Seen* outcomes, or SeenCopyPlaying):
// the first sighting of each outcome is kept, a sighting from before the copy
// was listed is ignored, and the first sighting of the copy playing there
// asks the person once (AskPrompt). A test with no open question (not listed
// yet, or answered) changes nothing. It returns whether the sighting counts:
// false when there was no open question or it came before the listing, so
// the watcher may tell it again later.
func (s *Service) TestSeen(rec fixqueue.Record, what string, sg Sighting) bool {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindCanary, FixID: rec.ID})
	if err != nil {
		s.cfg.Logf("decisions: reading the test question of %s: %v", rec.ID, err)
		return false
	}
	if len(rows) == 0 {
		return false
	}
	// A direct sighting counts only from a player the device hears now: one
	// told after its app was unbound (a clean stop read late) is not kept, and
	// a stored one that no longer counts is set aside, so a sighting on a
	// player that does can take its place.
	counts, known := s.testCounts(rec)
	if known && what == SeenCopyDirect && !counts(sg) {
		return false
	}
	counted := false
	for _, r := range rows {
		prompt, early := false, false
		got, err := s.cfg.Store.UpdateOpenDecision(r.ID, func(cur store.DecisionRow) (json.RawMessage, error) {
			var b decisionBody
			if err := json.Unmarshal(cur.Body, &b); err != nil && len(cur.Body) > 0 {
				return nil, err // a body this version cannot read is left as it is
			}
			if b.Seen == nil {
				b.Seen = &Seen{ListedAt: cur.CreatedAt}
			}
			if sg.At.Before(b.Seen.ListedAt) {
				early = true
				return nil, nil
			}
			changed := known && b.Seen.dropUnbound(counts)
			keep := func(p **Sighting) {
				if *p == nil {
					x := sg
					*p, changed = &x, true
				}
			}
			switch what {
			case SeenCopyDirect:
				keep(&b.Seen.Direct)
			case SeenCopyConverted:
				keep(&b.Seen.Converted)
			case SeenOriginal:
				keep(&b.Seen.Original)
			case SeenElsewhere:
				keep(&b.Seen.Elsewhere)
			case SeenCopyPlaying:
			default:
				return nil, fmt.Errorf("%w: %q is not something seen", ErrBadRequest, what)
			}
			if what != SeenOriginal && what != SeenElsewhere && b.Seen.PromptedAt.IsZero() {
				b.Seen.PromptedAt, prompt, changed = s.cfg.Now(), true, true
			}
			if !changed {
				return nil, nil
			}
			b.Seen.settle()
			return json.Marshal(b)
		})
		if err != nil {
			if !errors.Is(err, store.ErrDecisionResolved) {
				s.cfg.Logf("decisions: recording what was seen of %s: %v", rec.ID, err)
			}
			continue
		}
		counted = counted || !early
		if prompt && s.cfg.OnAsk != nil {
			s.cfg.OnAsk(decisionOf(got), rec.Title, AskPrompt)
		}
	}
	return counted
}

// ShadowOldRule notes, for the shadow tally, that the removed two-minute
// rule would have passed a waiting test at this moment. Only the first time
// is kept; nothing else changes.
func (s *Service) ShadowOldRule(fixID string, at time.Time) {
	s.updateSeen(fixID, func(seen *Seen) bool {
		if !seen.OldRuleAt.IsZero() {
			return false
		}
		seen.OldRuleAt = at
		return true
	})
}

// RemindTestOn sets the day a waiting test reminds the person (the owner's
// choice; the default is RemindAfter from its ready notice). A reminder sent
// already may be sent once more on the new day: the owner asked for it.
func (s *Service) RemindTestOn(fixID string, day time.Time, by Actor) (Decision, error) {
	if !by.Person() {
		return Decision{}, ErrOwnerOnly
	}
	if day.IsZero() {
		return Decision{}, fmt.Errorf("%w: a reminder needs a day", ErrBadRequest)
	}
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindCanary, FixID: fixID})
	if err != nil {
		return Decision{}, err
	}
	if len(rows) == 0 {
		return Decision{}, ErrNotFound
	}
	s.updateSeen(fixID, func(seen *Seen) bool {
		seen.RemindAt, seen.RemindedAt = day.UTC(), time.Time{}
		return true
	})
	return s.Decision(rows[0].ID)
}

// Remind sends the one reminder of each waiting test whose reminder day has
// come (Config.OnAsk with AskReminder). The server calls it from time to
// time; a test reminded already is not reminded again.
func (s *Service) Remind() {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindCanary})
	if err != nil {
		s.cfg.Logf("decisions: reading waiting tests: %v", err)
		return
	}
	now := s.cfg.Now()
	for _, r := range rows {
		d := decisionOf(r)
		if d.Seen == nil || d.Seen.RemindAt.IsZero() || now.Before(d.Seen.RemindAt) || !d.Seen.RemindedAt.IsZero() {
			continue
		}
		sent := false
		got := s.updateSeen(d.FixID, func(seen *Seen) bool {
			if !seen.RemindedAt.IsZero() || seen.RemindAt.IsZero() || now.Before(seen.RemindAt) {
				return false
			}
			seen.RemindedAt, sent = now, true
			return true
		})
		if sent && s.cfg.OnAsk != nil {
			title := ""
			if rec, ok := s.fixRecord(d.FixID); ok {
				title = rec.Title
			}
			s.cfg.OnAsk(got, title, AskReminder)
		}
	}
}

// updateSeen changes the Seen of the open test question about a fix (change
// returns false to leave it); it returns the decision as it is after.
func (s *Service) updateSeen(fixID string, change func(*Seen) bool) Decision {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindCanary, FixID: fixID})
	if err != nil {
		s.cfg.Logf("decisions: reading the test question of %s: %v", fixID, err)
		return Decision{}
	}
	var out Decision
	for _, r := range rows {
		got, err := s.cfg.Store.UpdateOpenDecision(r.ID, func(cur store.DecisionRow) (json.RawMessage, error) {
			var b decisionBody
			if err := json.Unmarshal(cur.Body, &b); err != nil && len(cur.Body) > 0 {
				return nil, err
			}
			if b.Seen == nil {
				b.Seen = &Seen{ListedAt: cur.CreatedAt}
			}
			if !change(b.Seen) {
				return nil, nil
			}
			b.Seen.settle()
			return json.Marshal(b)
		})
		if err != nil && !errors.Is(err, store.ErrDecisionResolved) {
			s.cfg.Logf("decisions: updating the test question of %s: %v", fixID, err)
			continue
		}
		out = decisionOf(got)
	}
	return out
}

// shadowTally writes the audit row of a test whose question closed: what
// the removed two-minute rule would have decided, what the tightened rule
// saw, and the answer — so the rules can be measured against people's
// answers before any of them may pass a test again.
func (s *Service) shadowTally(d Decision) {
	if s.cfg.Audit == nil {
		return
	}
	old, tight := "would_not_pass", SeenNothing
	if d.Seen != nil {
		tight = d.Seen.Summary
		if !d.Seen.OldRuleAt.IsZero() {
			old = "would_pass " + d.Seen.OldRuleAt.UTC().Format(time.RFC3339)
		}
	}
	by := ""
	if d.ResolvedBy != nil {
		by = d.ResolvedBy.Role
	}
	row := store.AuditRow{At: s.cfg.Now(), TokenName: "playback watcher", Role: RoleServer, Method: "SERVER",
		Route: "test copy shadow tally", Target: d.FixID, Outcome: store.AuditOK, Status: 200, Code: "canary_shadow",
		Fields: "old_rule=" + old + "; tightened=" + tight + "; answer=" + d.Resolution + "; by=" + by}
	if _, err := s.cfg.Audit.AppendAudit(row); err != nil {
		s.cfg.Logf("decisions: the shadow tally of %s: %v", d.FixID, err)
	}
}
