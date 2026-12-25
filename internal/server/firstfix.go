package server

// The consent card (docs/decisions/2026-12-22-new-user-journey.md, screen 7).
// GET /first-fix shows the test films a test-first plan of the device's latest
// report would start with, one per kind of fix, against the free space; POST
// /first-fix is the owner's one click that gives the one-time lossless consent,
// accepts the card and queues exactly those films, all or nothing. The plan, its
// kinds and the choice of the test film are the plans service's; this file only
// weighs the space and keeps what the card allowed (consentcard.go).

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// Reasons the card cannot be accepted, and refusals of POST /first-fix beside
// plans.RefuseTestNotEligible and plans.RefuseTestNeedsApproval.
const (
	firstNoFilms       = "no_test_films"
	firstNoSpace       = "no_space"
	firstSpaceUnknown  = "space_unknown"
	firstOriginals     = "originals_unanswered"
	firstReportChanged = "report_changed"
)

// maxAlternatives bounds the other films listed for one kind.
const maxAlternatives = 50

type firstWhy struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type firstAlt struct {
	ItemID    string `json:"item_id"`
	Title     string `json:"title"`
	Root      string `json:"root"`
	SizeBytes int64  `json:"size_bytes"`
	NeedBytes int64  `json:"need_bytes"`
	Fits      bool   `json:"fits"`
}

type firstFilm struct {
	Kind      string `json:"kind"`
	KindLabel string `json:"kind_label"`
	firstAlt
	Loss          string     `json:"loss"`
	NeedsApproval bool       `json:"needs_approval"`
	Alternatives  []firstAlt `json:"alternatives"`
}

type firstSpace struct {
	Root       string   `json:"root"`
	Roots      []string `json:"roots"`
	Scratch    bool     `json:"scratch"`
	FreeBytes  int64    `json:"free_bytes"`
	FloorBytes int64    `json:"floor_bytes"`
	NeedBytes  int64    `json:"need_bytes"`
	ShortBytes int64    `json:"short_bytes"`
}

type firstOriginal struct {
	Root             string `json:"root"`
	Choice           string `json:"choice"`
	Answered         bool   `json:"answered"`
	KeepOriginalDays int    `json:"keep_original_days"`
	ReplaceWhen      string `json:"replace_when"`
	AutoPurge        bool   `json:"auto_purge"`
	DeleteWaits      bool   `json:"delete_waits"`
}

type firstFixView struct {
	Allowed            bool            `json:"allowed"`
	Accepted           string          `json:"accepted"`
	CanAllow           bool            `json:"can_allow"`
	WhyNot             []firstWhy      `json:"why_not"`
	ReportID           string          `json:"report_id"`
	DeviceID           string          `json:"device_id"`
	Films              []firstFilm     `json:"films"`
	NeedBytes          int64           `json:"need_bytes"`
	Space              []firstSpace    `json:"space"`
	StartsAt           *time.Time      `json:"starts_at"`
	StartsWhy          string          `json:"starts_why"`
	Originals          []firstOriginal `json:"originals"`
	WaitingFilms       int             `json:"waiting_films"`
	NeedsApprovalFilms int             `json:"needs_approval_films"`
	Waves              bool            `json:"waves"`
}

// cardFilm is one fixable film with the space its fix needs.
type cardFilm struct {
	plans.Item
	root string
	need fixqueue.SpaceNeed
}

// cardKind is one kind of fix the device has not confirmed: the films that may
// test it, and those whose fix loses something.
type cardKind struct {
	recipe      fix.Recipe
	films       []cardFilm // lose nothing
	lossy       []cardFilm
	recommended int // in films, -1 when it is empty
}

// firstCard is the view and what a POST needs of it.
type firstCard struct {
	view  firstFixView
	kinds []cardKind
	space *cardSpace
	// granted: the lossless consent is given now.
	granted bool
	// confirmed are the films whose kind needs no test on the device any more
	// and whose fix loses nothing.
	confirmed []plans.Item
}

// firstCard reads the card of a device; nothing is stored.
func (s *Server) firstCard(ctx context.Context, device string) (*firstCard, error) {
	dev, err := s.deviceByRef(device)
	if err != nil {
		return nil, err
	}
	rep, err := s.planReport(dev, "")
	if err != nil {
		return nil, err
	}
	p, _, err := s.cfg.Plans.Propose(ctx, plans.ProposeRequest{
		BuildRequest: plans.BuildRequest{Device: dev.ID, ReportID: rep.ID}, Mode: plans.ModeTestFirst,
		By: plans.Actor{Role: plans.RoleOwner}, DryRun: true})
	if err != nil {
		return nil, err
	}
	ws, _, err := s.WorkSettings()
	if err != nil {
		return nil, storeError{err}
	}
	card, err := s.consentCard()
	if err != nil {
		return nil, storeError{err}
	}
	c := &firstCard{granted: ws.LosslessConsent.Granted, view: firstFixView{ReportID: rep.ID, DeviceID: dev.ID,
		Accepted: card.accepted(ws), WhyNot: []firstWhy{}, Films: []firstFilm{}, Space: []firstSpace{}, Originals: []firstOriginal{}}}
	v := &c.view

	// The libraries that hold the films, each with its owner's choice.
	settings := map[string]placement.Settings{}
	var unanswered []string
	choiceOf := func(root string) error {
		if _, ok := settings[root]; ok {
			return nil
		}
		ps, saved, err := s.PlacementSettings(root)
		if err != nil {
			return storeError{err}
		}
		settings[root] = ps
		o := placement.OriginalsOf(ps)
		answered := saved && !ps.ReplaceUnconfirmed
		if !answered {
			unanswered = append(unanswered, root)
		}
		v.Originals = append(v.Originals, firstOriginal{Root: root, Choice: o.Choice, Answered: answered,
			KeepOriginalDays: o.KeepOriginalDays, ReplaceWhen: o.ReplaceWhen, AutoPurge: ps.AutoPurge, DeleteWaits: card.deleteWaits(ws, ps)})
		return nil
	}

	hist := fixqueue.LearnHistory(s.fixRecords())
	c.space = s.newCardSpace(ws)
	at := map[string]int{}
	heldBack := map[string]bool{} // unanswered libraries with a film to fix: they only report
	for _, it := range p.Items {
		root, ok := fixqueue.RootOf(s.localOf(it.ServerPath), s.libraryRoots())
		if !ok {
			continue
		}
		if err := choiceOf(root); err != nil {
			return nil, err
		}
		if slices.Contains(unanswered, root) {
			if !it.NoCanary {
				heldBack[root] = true
			}
			continue
		}
		placeable, err := s.cfg.Plans.Placeable(it)
		if err != nil {
			return nil, storeError{err}
		}
		if !placeable {
			continue // its library does not take this fix (report only, say)
		}
		if it.NoCanary { // the device confirmed this kind: it needs no test
			if !it.NeedsApproval() {
				c.confirmed = append(c.confirmed, it)
			}
			continue
		}
		i, ok := at[it.Recipe]
		if !ok {
			i = len(c.kinds)
			at[it.Recipe] = i
			c.kinds = append(c.kinds, cardKind{recipe: fix.Recipe(it.Recipe)})
		}
		f := cardFilm{Item: it, root: root, need: c.space.needOf(it, root, hist)}
		if it.NeedsApproval() {
			c.kinds[i].lossy = append(c.kinds[i].lossy, f)
		} else {
			c.kinds[i].films = append(c.kinds[i].films, f)
		}
	}
	for root, ps := range settings {
		c.space.floorAt(root, fixqueue.FloorOf(ws, ps))
	}
	// Accepting the card lets every library's purge consent act, so each one
	// that waits for it is shown, a film to test there or not.
	for _, root := range s.libraryRoots() {
		ps, _, err := s.PlacementSettings(root)
		if err != nil {
			return nil, storeError{err}
		}
		if card.deleteWaits(ws, ps) {
			if err := choiceOf(root); err != nil {
				return nil, err
			}
		}
	}
	for i := range c.kinds {
		c.kinds[i].recommended = testOf(c.kinds[i].films)
	}
	batch := c.choose()
	c.fill(batch)

	why := func(code, msg string) { v.WhyNot = append(v.WhyNot, firstWhy{code, msg}) }
	if st := s.cfg.Fixes.Status(); !st.On {
		why("fixes_off", "fixes are off: "+offWords(st))
	}
	if err := s.FixGate(ctx); err != nil {
		why(RefuseServerVersionUntested, err.Error())
	}
	if len(batch) == 0 && len(heldBack) > 0 {
		roots := slices.Sorted(maps.Keys(heldBack))
		why(firstOriginals, "choose first what happens to the originals in "+strings.Join(roots, ", "))
	} else if len(batch) == 0 {
		// Nothing left to test: the card can still be accepted for what it says
		// about the originals, by an owner who allowed fixes another way.
		if !c.granted || v.Accepted == acceptedByCard {
			why(firstNoFilms, "no film of this report can be a test now")
		}
	} else if u := c.space.unknown(batch); u != "" {
		why(firstSpaceUnknown, spaceUnknownWords(u))
	} else if short := shortOf(v.Space); short > 0 {
		why(firstNoSpace, noRoomWords(short))
	}
	v.CanAllow = len(v.WhyNot) == 0
	v.Allowed = v.Accepted != ""
	if v.Accepted == acceptedBefore {
		for _, root := range s.libraryRoots() {
			ps, _, err := s.PlacementSettings(root)
			if err != nil {
				return nil, storeError{err}
			}
			v.Allowed = v.Allowed && !card.deleteWaits(ws, ps)
		}
	}
	v.StartsAt, v.StartsWhy = startOf(s.now(), ws, batch)
	return c, nil
}

func offWords(st fixqueue.Status) string {
	var why []string
	for _, o := range st.Off {
		why = append(why, o.Reason)
	}
	return strings.Join(why, "; ")
}

func spaceUnknownWords(why string) string { return "the free space could not be read: " + why }

func noRoomWords(short int64) string {
	return fmt.Sprintf("there is not enough free space for the test films: %.1f GB more is needed", float64(short)/1e9)
}

// testOf is the plans' own choice of a test film among films, -1 for none.
func testOf(films []cardFilm) int {
	items := make([]plans.Item, len(films))
	for i, f := range films {
		items[i] = f.Item
	}
	return plans.TestFilm(items)
}

// startOf is the earliest start of the batch: the owner's tests do not wait for
// the fix hours, only for a quiet server and the end of a break.
func startOf(now time.Time, ws work.Settings, batch []cardFilm) (*time.Time, string) {
	if len(batch) == 0 {
		return nil, "there is nothing to start"
	}
	for _, f := range batch {
		if n := fixqueue.NightlyBytes(f.Remedy, f.AnalysedSize); ws.NightlyLimitBytes > 0 && n > ws.NightlyLimitBytes {
			return nil, fmt.Sprintf("%s is larger than the whole nightly limit (%.0f GB), so it waits until the limit is raised in Settings → Schedule & storage",
				f.Title, float64(ws.NightlyLimitBytes)/1e9)
		}
	}
	const quiet = "as soon as nothing is playing; test films do not wait for the fix hours"
	if black, _, end := work.InBlackout(now, ws); black {
		if end.IsZero() {
			return nil, "after the break set in Settings → Schedule & storage, " + quiet
		}
		return &end, "after the break set in Settings → Schedule & storage, " + quiet
	}
	return &now, quiet
}

// choose picks the batch: each kind's usual test film while they all fit
// together, else as few smaller films in their place as make the batch fit.
// When nothing fits it is the smallest film of each kind, to say what is short.
func (c *firstCard) choose() []cardFilm {
	var options [][]cardFilm // per kind: the usual one first
	disks := map[string]bool{}
	for _, k := range c.kinds {
		for _, f := range k.films {
			disks[c.space.diskOf(f.root)] = true
		}
	}
	tries := 1
	for _, k := range c.kinds {
		if k.recommended < 0 {
			continue
		}
		opts := []cardFilm{k.films[k.recommended]}
		least := map[string]cardFilm{} // the smallest film on each filesystem
		for _, f := range k.films {
			d := c.space.diskOf(f.root)
			if have, ok := least[d]; !ok || smaller(f, have) {
				least[d] = f
			}
		}
		rest := make([]cardFilm, 0, len(least))
		for _, f := range least {
			rest = append(rest, f)
		}
		sort.Slice(rest, func(i, j int) bool { return smaller(rest[i], rest[j]) })
		options = append(options, append(opts, rest...))
		tries *= len(opts) + len(rest)
	}
	if len(options) == 0 {
		return nil
	}
	if tries > 20000 { // many filesystems: only the usual and the smallest film
		for i := range options {
			options[i] = options[i][:min(2, len(options[i]))]
		}
	}
	var best []cardFilm
	bestSwaps, bestSize := 0, int64(0)
	pick := make([]cardFilm, len(options))
	var walk func(i, swaps int, size int64)
	walk = func(i, swaps int, size int64) {
		if best != nil && swaps > bestSwaps {
			return
		}
		if i == len(options) {
			if (best == nil || swaps < bestSwaps || size < bestSize) && c.space.fits(pick) {
				best, bestSwaps, bestSize = slices.Clone(pick), swaps, size
			}
			return
		}
		for n, f := range options[i] {
			pick[i] = f
			walk(i+1, swaps+min(n, 1), size+f.AnalysedSize)
		}
	}
	walk(0, 0, 0)
	if best != nil {
		return best
	}
	for i, o := range options {
		pick[i] = o[1]
	}
	return pick
}

// smaller orders films by size, then by id.
func smaller(a, b cardFilm) bool {
	if a.AnalysedSize != b.AnalysedSize {
		return a.AnalysedSize < b.AnalysedSize
	}
	return a.SourceID < b.SourceID
}

// fill writes the batch, its alternatives and its space into the view.
func (c *firstCard) fill(batch []cardFilm) {
	v := &c.view
	alt := func(f cardFilm, fits bool) firstAlt {
		return firstAlt{ItemID: f.SourceID, Title: f.Title, Root: f.root, SizeBytes: f.AnalysedSize,
			NeedBytes: c.space.filmNeed(f), Fits: fits}
	}
	all := slices.Clone(batch)
	n := 0 // the kind's place in batch
	for _, k := range c.kinds {
		film := firstFilm{Kind: string(k.recipe), KindLabel: fix.KindName(k.recipe), Alternatives: []firstAlt{}}
		v.NeedsApprovalFilms += len(k.lossy)
		if len(k.films) == 0 {
			f := k.lossy[testOf(k.lossy)]
			film.firstAlt, film.Loss, film.NeedsApproval = alt(f, c.space.fits([]cardFilm{f})), f.Loss, true
			v.Films = append(v.Films, film)
			continue
		}
		chosen := batch[n]
		film.firstAlt = alt(chosen, c.space.fits(batch))
		others := slices.Clone(k.films)
		sort.Slice(others, func(i, j int) bool { return smaller(others[i], others[j]) })
		with := slices.Clone(batch)
		for _, f := range others {
			if f.SourceID == chosen.SourceID {
				continue
			}
			v.WaitingFilms++
			all = append(all, f)
			if len(film.Alternatives) < maxAlternatives {
				with[n] = f
				film.Alternatives = append(film.Alternatives, alt(f, c.space.fits(with)))
			}
		}
		v.Films = append(v.Films, film)
		n++
	}
	v.Space = c.space.of(batch)
	for _, d := range v.Space {
		v.NeedBytes += d.NeedBytes
	}
	v.Waves = v.WaitingFilms > 0 && !c.space.fits(all)
}

func (s *Server) firstFixError(w http.ResponseWriter, err error) {
	var te *plans.TestRefusedError
	if errors.As(err, &te) {
		writeJSON(w, 409, map[string]any{"error": te.Code, "message": te.Error(), "item_id": te.SourceID})
		return
	}
	s.planError(w, err, "no such report")
}

func (s *Server) getFirstFix(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	dev := r.URL.Query().Get("device_id")
	if dev == "" {
		writeErr(w, 400, "bad_request", "device_id is required: a device id or name from GET /devices")
		return
	}
	c, err := s.firstCard(r.Context(), dev)
	if err != nil {
		s.firstFixError(w, err)
		return
	}
	writeJSON(w, 200, c.view)
}

func (s *Server) postFirstFix(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	if !s.actor(r).Person() {
		writeErr(w, 403, "person_only", "allowing fixes is the owner's choice in person: agents cannot accept this card; "+
			"a person does it from the web page or the API")
		return
	}
	var req struct {
		ReportID string   `json:"report_id"`
		DeviceID string   `json:"device_id"`
		Films    []string `json:"films"`
	}
	if !decodePlanBody(w, r, &req, false) {
		return
	}
	if req.ReportID == "" || req.DeviceID == "" || req.Films == nil {
		writeErr(w, 400, "bad_request", "report_id, device_id and films are required: the card's own (GET /first-fix)")
		return
	}
	c, err := s.firstCard(r.Context(), req.DeviceID)
	if err != nil {
		s.firstFixError(w, err)
		return
	}
	v := c.view
	if v.ReportID != req.ReportID {
		writeErr(w, 409, firstReportChanged, "there is a newer report for this device; look at the test films again. Nothing was allowed or queued")
		return
	}
	for _, y := range v.WhyNot {
		// The space is weighed below, for the films named here.
		if y.Code != firstNoSpace && y.Code != firstSpaceUnknown {
			writeErr(w, 409, y.Code, y.Message+". Nothing was allowed or queued")
			return
		}
	}
	batch, sources, err := c.named(req.Films)
	if err != nil {
		s.firstFixError(w, err)
		return
	}
	if u := c.space.unknown(batch); u != "" {
		writeErr(w, 409, firstSpaceUnknown, spaceUnknownWords(u)+". Nothing was allowed or queued")
		return
	}
	if space := c.space.of(batch); shortOf(space) > 0 {
		writeJSON(w, 409, map[string]any{"error": firstNoSpace, "message": noRoomWords(shortOf(space)) + ". Nothing was allowed or queued",
			"short_bytes": shortOf(space), "space": space})
		return
	}
	accept := func() error { return s.acceptCard(v.ReportID, v.DeviceID) }
	out := map[string]any{"fixes": []fixView{}}
	if len(batch) == 0 {
		if len(v.Films) > v.lossyKinds() || !c.granted {
			writeErr(w, 409, firstNoFilms, "name the test films to make. Nothing was allowed or queued")
			return
		}
		if err := accept(); err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
	} else {
		p, _, err := s.cfg.Plans.Propose(r.Context(), plans.ProposeRequest{
			BuildRequest: plans.BuildRequest{Device: v.DeviceID, ReportID: v.ReportID, SourceIDs: sources},
			Mode:         plans.ModeTestFirst, TestWhen: plans.WhenNow, By: s.actor(r), Tests: req.Films, Commit: accept})
		if err != nil {
			s.firstFixError(w, err)
			return
		}
		// The films were queued before the consent was saved: a queue that looked
		// in between waits for it, and would say so for up to a turn.
		s.cfg.Fixes.Wake()
		auditPlan(w, p.ID, p.PlanHash)
		recs := slices.DeleteFunc(s.fixRecords(), func(x fixqueue.Record) bool { return x.PlanID != p.ID })
		views, err := s.fixViews(recs)
		if err != nil {
			// The card is accepted and its films are queued: that is the answer.
			s.logf("first fix: reading the queued fixes of plan %s: %v", p.ID, err)
			views = []fixView{}
		}
		out["fixes"], out["plan_id"] = views, p.ID
	}
	if !c.granted {
		auditChanged(w, "lossless_consent")
	}
	auditChanged(w, "consent_card")
	writeJSON(w, 200, out)
}

func (v firstFixView) lossyKinds() int {
	n := 0
	for _, f := range v.Films {
		if f.NeedsApproval {
			n++
		}
	}
	return n
}

// named is the batch of the films a person named and the source ids of every
// film of their kinds that loses nothing (the plan's files).
func (c *firstCard) named(ids []string) (batch []cardFilm, sources []string, err error) {
	used := map[int]bool{}
	for _, id := range ids {
		found := false
		for i, k := range c.kinds {
			is := func(f cardFilm) bool { return f.SourceID == id }
			if n := slices.IndexFunc(k.lossy, is); n >= 0 {
				return nil, nil, &plans.TestRefusedError{SourceID: id, Title: k.lossy[n].Title, Code: plans.RefuseTestNeedsApproval,
					Reason: "its fix loses something, so it needs its own approval"}
			}
			n := slices.IndexFunc(k.films, is)
			if n < 0 {
				continue
			}
			if used[i] {
				return nil, nil, &plans.TestRefusedError{SourceID: id, Title: k.films[n].Title, Code: plans.RefuseTestNotEligible,
					Reason: "another film tests the same kind of fix"}
			}
			found, used[i] = true, true
			batch = append(batch, k.films[n])
			for _, f := range k.films {
				sources = append(sources, f.SourceID)
			}
		}
		if !found {
			return nil, nil, &plans.TestRefusedError{SourceID: id, Code: plans.RefuseTestNotEligible,
				Reason: "it is not offered for a test any more"}
		}
	}
	return batch, sources, nil
}
