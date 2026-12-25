package server

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// Playback and a test copy (decision F,
// docs/decisions/2026-12-07-canary-confirmation-v1.md): only a person passes
// a test. Playback is watched only to tell the person what the server saw on
// the plan's device since the media server listed the copy, and to ask once
// when the copy is first seen playing there:
//
//   - seen playing directly: the copy's own source id (as the newest scan
//     or the media server's own listing the watcher read last lists it,
//     never the original's), a player the plan's device hears (TestHears),
//     DirectPlay with video and audio untouched, not paused, on at least two
//     of the app's own check-ins CheckInSpan apart (Jellyfin and Emby
//     LastPlaybackCheckIn: between them the server moves the position on by
//     itself; a session gone after one check-in is no clean stop, and a
//     sighting on a player it no longer hears counts for nothing); Plex reports no
//     check-ins, so two watcher sightings CheckInSpan apart with the position
//     moving on stand in for them;
//   - seen converted: the copy played there, not fully direct (a line of
//     evidence on the question too; a transcode flip, retries or an error
//     never fail a test);
//   - original played: the original's source id played there after the copy
//     was listed.
//
// An SRT sidecar has its own route (sidecarTest): the media server lists the
// subtitle file with the original's own source, so its question opens once a
// listing shows this very SRT among the original's subtitles (listsSidecar;
// another SRT beside the film never opens it), and the original seen playing
// there (directly or converted) is the test playing.
//
// A copy that replaced its original is watched too while that original is held
// and the copy has no direct play of its own on record: heldplay.go.
//
// The rule that passed a test by itself after two minutes is gone; what it
// would have decided is still worked out (OldRulePlayFor) for the shadow
// tally only.

// CheckInSpan is how far apart the first and the last direct check-in of a
// copy must be before it counts as seen playing directly.
const CheckInSpan = 30 * time.Second

// OldRulePlayFor is how long the removed automatic pass wanted the copy seen
// playing directly, on watcher passes from the first to the last. It decides
// nothing now: it feeds the shadow tally.
const OldRulePlayFor = 2 * time.Minute

// canarySighting is the first pass on which a test's copy was seen playing
// directly, while it has been seen so on every pass since (the old rule).
type canarySighting struct {
	first, last   time.Time
	firstPos, pos time.Duration // how far into the file, first and last seen
}

// directRun is the tightened rule's count for one copy on one app.
type directRun struct {
	rec              fixqueue.Record
	playerID, player string
	client           string // the app's client name, as devices bind it
	checkIns         bool   // the server reports the app's check-ins
	n                int    // distinct direct check-ins (or, without them, sightings)
	first, last      time.Time
	lastPos          time.Duration
	done             bool // told already
	// sessionFrom is, for a held copy only, the last watcher pass before the
	// run on which the app was seen not playing the film, after the exchange,
	// when the run's first sighting shows the playback began since (heldRun);
	// zero: not seen from its beginning, so it never counts.
	sessionFrom time.Time
	// heldPos is, for a held copy only, the position on the last pass, paused
	// or not.
	heldPos time.Duration
}

// canaryPlay holds the counts in memory, by fix id (old rule) and by fix id
// and player (tightened rule): a restart starts them again, which can only
// make a sighting later. For a held copy it also forgets which apps were seen
// not playing the film, so a run already open at the first pass after it
// never counts.
type canaryPlay struct {
	mu      sync.Mutex
	pending map[string]canarySighting
	runs    map[string]*directRun
	held    map[string]*heldFilm // by fix id: replaced copies whose original is held
	starts  startsSeen           // playbacks last seen near their file's beginning (heldplay.go)
	told    map[string]bool      // fix id + what: told to plans already
	watched bool                 // a watcher pass reached the check in this process

	once sync.Once
	seen chan playbackPass
}

// playbackPass is one watcher pass and when it was handed over.
type playbackPass struct {
	at  time.Time
	obs []diagnose.Observation
}

// PlaybackSeen hands one watcher pass (what is playing now) to the test
// check and returns at once: the watcher is never slowed by it. While a pass
// is still being checked a newer one waits in its place; older ones are
// dropped.
func (s *Server) PlaybackSeen(obs []diagnose.Observation) {
	c := &s.canaryPlay
	c.once.Do(func() {
		c.seen = make(chan playbackPass, 1)
		go func() {
			for p := range c.seen {
				s.TestsListed()
				s.playbackChecked(p.at, p.obs)
			}
		}()
	})
	p := playbackPass{at: s.now(), obs: obs}
	for {
		select {
		case c.seen <- p:
			return
		default:
		}
		select { // the waiting pass is older: this one replaces it
		case <-c.seen:
		default:
		}
	}
}

// WatchTests opens the questions of test copies the media server lists now
// and sends the reminders that are due, every so often until ctx ends; first
// it finishes an untested release a stop interrupted (its test is answered
// as the release said) and lets go the added audio tracks whose library is
// approved by now. It
// runs whether or not playback is watched. A copy the newest stored report
// does not list is looked for in the media server's own listing, at most
// every LiveListingGap: its library scan, not a report a person makes, is
// what lists the copy.
func (s *Server) WatchTests(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if s.cfg.Plans != nil {
			s.cfg.Plans.FinishUntestedReleases()
			s.cfg.Plans.AdmitAddedTracks()
		}
		s.testsListed(ctx, true)
		if s.cfg.Plans != nil {
			s.cfg.Plans.Remind()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// waitingTests are the published test copies nobody has answered: a plan's
// tests and the first copies of the direct queue's batches alike.
func (s *Server) waitingTests() ([]fixqueue.Record, error) {
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return nil, err
	}
	var out []fixqueue.Record
	for _, r := range recs {
		if r.AwaitsCanaryAnswer() && copyPath(r) != "" {
			out = append(out, r)
		}
	}
	return out, nil
}

// LiveListingGap is the least time between two looks at the media server's
// own listing for test copies the newest stored report does not list, and
// for held copies no listing describes yet (testsListed).
const LiveListingGap = 10 * time.Minute

// TestsListed opens the question of each waiting test whose copy the newest
// stored scan, or the media server's own listing the watcher read last,
// lists under its own source id, with the ready notice (once per test; plans
// keeps that). Errors are only logged.
func (s *Server) TestsListed() { s.testsListed(context.Background(), false) }

// testsListed is TestsListed; live also looks for the copies the stored scan
// does not list in the media server's own listing (at most every
// LiveListingGap), and, while playback is watched, for the held copies no
// listing describes yet that a sighting could still be recorded for
// (heldToList): playback of those is matched by that listing (heldplay.go),
// and nothing is asked.
func (s *Server) testsListed(ctx context.Context, live bool) {
	if s.cfg.Plans == nil || s.cfg.Fixes == nil {
		return
	}
	waiting, err := s.waitingTests()
	if err != nil {
		s.logf("test copies: reading fixes: %v", err)
		return
	}
	var held []heldWatch
	if live && s.playbackWatched() {
		if held, err = s.watchedHeld(); err != nil {
			s.logf("held copies: reading fixes: %v", err) // the tests go on without them
		}
		held = s.heldToList(held)
	}
	if len(waiting) == 0 && len(held) == 0 {
		return
	}
	files, err := s.listedSources()
	if err != nil {
		s.logf("test copies: reading the newest scan: %v", err)
		return
	}
	waiting = s.rescanned(waiting, files)
	var unlisted []fixqueue.Record
	for _, rec := range waiting {
		if s.copySource(files, rec) == "" {
			// A look before the pool serves the replaced file cannot find it, and would only put the next one off.
			if _, served := s.replacedCopyOf(rec); served || !replacedTest(rec) {
				unlisted = append(unlisted, rec)
			}
			continue // neither the stored scan nor the server's own listing has the copy yet
		}
		s.copyListed(rec, files)
	}
	undescribed := slices.ContainsFunc(held, func(h heldWatch) bool {
		_, ok := s.heldListing(files, h.HeldCopy)
		return !ok
	})
	if !live || (len(unlisted) == 0 && !undescribed) {
		return
	}
	now, ok := s.liveListing(ctx)
	if !ok {
		return
	}
	for _, rec := range unlisted {
		if s.listsTest(now, rec) {
			s.copyListed(rec, now)
		}
	}
}

// heldToList are the held copies worth a look at the media server's own
// listing: not seen playing directly already, on a test of the copy either
// (Plans.CopiesSeenDirect), and still the file at the film's path. Without
// that a copy no listing can describe (upgraded or renamed since, say) would
// have the whole library read every LiveListingGap for as long as its
// original is held. Anything that cannot be read leaves the copy out.
func (s *Server) heldToList(held []heldWatch) []heldWatch {
	if len(held) == 0 {
		return nil
	}
	recs := make([]fixqueue.Record, len(held))
	for i, h := range held {
		recs[i] = h.Fix
	}
	seen, err := s.cfg.Plans.CopiesSeenDirect(recs)
	if err != nil {
		s.logf("held copies: reading the test decisions: %v", err)
		return nil
	}
	var out []heldWatch
	for _, h := range held {
		if seen[h.Fix.ID] {
			continue
		}
		if size, _, err := s.cfg.Fixes.SourceState(h.Fix.ServerPath); err != nil || size != h.CopySize {
			continue // not the copy any more, or not known to be
		}
		out = append(out, h)
	}
	return out
}

// copySource is the source id the media server lists a test's copy under:
// from the newest stored scan, else from its own listing the test watcher
// read last; "" while neither lists it. For an SRT sidecar it is the
// original's own source, once a listing shows that SRT with it.
//
// A copy that took the original's name has, on most media servers, the source
// id the original had.
func (s *Server) copySource(files listed, rec fixqueue.Record) string {
	return s.copyListing(files, rec).byPath[testPath(rec)].sourceID
}

// copyListing is the listing that has a test's copy: the newest stored scan,
// else the media server's own listing the watcher read last; empty when
// neither lists it.
func (s *Server) copyListing(files listed, rec fixqueue.Record) listed {
	if replacedTest(rec) {
		if h, ok := s.replacedCopyOf(rec); ok {
			if l, ok := s.heldListing(files, h); ok {
				return l
			}
		}
		return listed{}
	}
	if s.listsTest(files, rec) {
		return files
	}
	l := &s.listing
	l.mu.Lock()
	live := l.live // replaced as a whole, never changed in place
	l.mu.Unlock()
	if s.listsTest(live, rec) {
		return live
	}
	return listed{}
}

// sidecarTest: a test of an SRT subtitle file beside the film. The media
// server lists the file as an external subtitle stream of the original's own
// source, never as a source of its own, so its test has its own route: it
// opens once a listing shows this very SRT with the original (listsSidecar),
// and what plays is the original.
func sidecarTest(rec fixqueue.Record) bool { return rec.Remedy == fixqueue.RemedySRTSidecar }

// replacedTest: a test of a copy that took the original's own name. The media
// server may list it under the original's source id, so only the size a listing
// made after the exchange gives tells that the copy is listed (listsHeldCopy).
func replacedTest(rec fixqueue.Record) bool {
	return rec.Result != nil && rec.Result.Replaced && !sidecarTest(rec)
}

// replacedCopyOf is a replaced copy with what the journal says of its
// exchange; false when there is none or the journal cannot be read.
func (s *Server) replacedCopyOf(rec fixqueue.Record) (fixqueue.HeldCopy, bool) {
	h, ok, err := s.cfg.Fixes.ReplacedCopy(rec)
	if err != nil {
		s.logf("test copies: reading the exchange of fix %s: %v", rec.ID, err)
	}
	return h, ok
}

// testPath is the path whose listing a test's question waits for: the
// copy's, or for an SRT sidecar the original's own.
func testPath(rec fixqueue.Record) string {
	if sidecarTest(rec) {
		return rec.ServerPath
	}
	return copyPath(rec)
}

// listsTest: the listing has what a test waits for — a copy under a source id
// of its own, or for an SRT sidecar the original with that SRT among its
// subtitles, or for a copy that took the original's name that copy there.
func (s *Server) listsTest(l listed, rec fixqueue.Record) bool {
	if replacedTest(rec) {
		h, ok := s.replacedCopyOf(rec)
		return ok && l.listsHeldCopy(h)
	}
	if sidecarTest(rec) {
		return s.listsSidecar(l, rec)
	}
	return l.listsCopy(rec)
}

// copyListed tells plans that the media server lists a test's copy, and
// whether as a title of its own (Jellyfin does that, for example, when the
// original's name carries brackets) rather than a version of the original.
func (s *Server) copyListed(rec fixqueue.Record, files listed) {
	dev := ""
	if rec.PlanID != "" {
		dev = s.planDeviceName(rec.PlanID)
	}
	if sidecarTest(rec) {
		// No copy, no version: plans names the subtitle track to turn on.
		s.cfg.Plans.CopyListed(rec, plans.ListedCopy{Device: dev, At: s.now()})
		return
	}
	if replacedTest(rec) {
		// It has the film's own name: no version to pick, no title of its own.
		s.cfg.Plans.CopyListed(rec, plans.ListedCopy{Device: dev, At: s.now(), InPlace: true})
		return
	}
	l := s.copyListing(files, rec)
	item := rec.ItemID
	if o, ok := l.byPath[rec.ServerPath]; ok && o.itemID != "" {
		item = o.itemID
	}
	c := l.byPath[copyPath(rec)].itemID
	s.cfg.Plans.CopyListed(rec, plans.ListedCopy{Device: dev, Version: copyVersion(rec), At: s.now(),
		Separate: item != "" && c != "" && c != item})
}

// listsCopy: the listing has a finished fix's copy under a source id of its
// own (not the original's).
func (l listed) listsCopy(rec fixqueue.Record) bool {
	src := l.byPath[copyPath(rec)].sourceID
	return src != "" && src != rec.SourceID
}

// liveListing is the media server's listing now, by path; false when it was
// looked at less than LiveListingGap ago, or cannot be read (logged).
func (s *Server) liveListing(ctx context.Context) (listed, bool) {
	l := &s.listing
	l.mu.Lock()
	if !l.liveAt.IsZero() && s.now().Sub(l.liveAt) < LiveListingGap {
		l.mu.Unlock()
		return listed{}, false
	}
	l.liveAt = s.now()
	l.mu.Unlock()
	c, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	fs, err := s.cfg.Media.Files(c)
	if err != nil {
		if !errors.Is(err, ErrNoMediaServer) {
			s.logf("test copies: reading the media server's listing: %v", err)
		}
		return listed{}, false
	}
	m := listed{byPath: map[string]listedFile{}, at: s.now()}
	for _, f := range fs {
		if f.Path != "" && f.SourceID != "" {
			m.byPath[f.Path] = listedFile{itemID: f.ItemID, sourceID: f.SourceID, order: f.SourceOrder, size: f.Size,
				srts: externalSRTs(f.Subtitles)}
		}
	}
	l.mu.Lock()
	l.live = m // playback of a copy only this listing has is matched by it
	l.mu.Unlock()
	return m, true
}

// planDeviceName is the name of a plan's device, "" when it is not known.
func (s *Server) planDeviceName(planID string) string {
	if s.cfg.Devices == nil {
		return ""
	}
	p, err := s.cfg.Plans.Get(planID)
	if err != nil {
		return ""
	}
	d, err := s.cfg.Devices.Device(p.DeviceID)
	if err != nil {
		return ""
	}
	return d.Name
}

// copyVersion is the version name a media server shows for a copy: what its
// file name carries after " - " (fix.SiblingPath), "" when it carries none.
func copyVersion(rec fixqueue.Record) string {
	if rec.Result == nil || rec.Result.Sibling == "" {
		return ""
	}
	base := rec.Result.Sibling[strings.LastIndexAny(rec.Result.Sibling, `/\`)+1:]
	base = strings.TrimSuffix(base, filepath.Ext(base))
	i := strings.LastIndex(base, " - ")
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(base[i+3:])
}

// canariesFromPlayback checks one watcher pass against every waiting test:
// it records the copy seen directly, the copy seen converted and the
// original seen played on the plan's device, prompts once, and works out
// the old rule for the shadow tally. Then it checks the pass against the held
// copies (heldFromPlayback). Errors are only logged. The pass is stamped now.
func (s *Server) canariesFromPlayback(obs []diagnose.Observation) { s.playbackChecked(s.now(), obs) }

// playbackChecked is canariesFromPlayback for a pass handed over at at.
func (s *Server) playbackChecked(at time.Time, obs []diagnose.Observation) {
	if s.cfg.Plans == nil || s.cfg.Fixes == nil || s.cfg.Devices == nil {
		return
	}
	c := &s.canaryPlay
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending, c.runs, c.told = map[string]canarySighting{}, map[string]*directRun{}, map[string]bool{}
		c.held = map[string]*heldFilm{}
	}
	if c.starts == nil {
		c.starts = startsSeen{}
	}
	c.watched = true
	c.starts.note(at, obs)
	s.testsFromPlayback(c, obs)
	s.heldFromPlayback(c, at, obs)
}

// playbackWatched: a watcher pass has reached the test check in this process.
func (s *Server) playbackWatched() bool {
	c := &s.canaryPlay
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.watched
}

// testsFromPlayback is canariesFromPlayback for the waiting tests.
func (s *Server) testsFromPlayback(c *canaryPlay, obs []diagnose.Observation) {
	direct := map[string]bool{}  // tests seen playing directly on this pass (old rule)
	present := map[string]bool{} // runs whose app still plays the copy
	checked := false             // the pass was checked against the tests: a run not present has stopped
	defer func() {
		if !checked {
			return // nothing known of this pass: the counts stay as they are
		}
		// A copy no longer seen playing directly starts the old count again.
		for id := range c.pending {
			if !direct[id] {
				delete(c.pending, id)
			}
		}
		// An app that stopped playing the copy: a clean stop counts as seen
		// directly only once the full rule held (met: its telling may have
		// waited for the question to open); one check-in and gone is not
		// enough. Any other run starts again.
		for k, r := range c.runs {
			if present[k] {
				continue
			}
			if r.checkIns && r.met() && !r.done {
				s.tellOnce(r.rec, plans.SeenCopyDirect, plans.Sighting{PlayerID: r.playerID, Player: r.player, Client: r.client, At: r.last})
			}
			delete(c.runs, k)
		}
	}()
	waiting, err := s.waitingTests()
	if err != nil {
		s.logf("test copies from playback: reading fixes: %v", err)
		return
	}
	// What was told of a test nobody waits on any more is forgotten.
	ids := map[string]bool{}
	for _, r := range waiting {
		ids[r.ID] = true
	}
	for k := range c.told {
		if !ids[k[:strings.IndexByte(k, '|')]] {
			delete(c.told, k)
		}
	}
	for k, r := range c.runs {
		if !ids[r.rec.ID] {
			delete(c.runs, k)
		}
	}
	if len(waiting) == 0 || len(obs) == 0 {
		checked = true
		return
	}
	files, err := s.listedSources()
	if err != nil {
		s.logf("test copies from playback: reading the newest scan: %v", err)
		return
	}
	checked = true
	now := s.now()
	for _, rec := range s.rescanned(waiting, files) {
		if rec.PlanID == "" {
			continue // a direct-queue copy: no device, so no sighting counts
		}
		copySource := s.copySource(files, rec)
		if copySource == "" {
			continue // the media server does not list the copy yet
		}
		var mine []diagnose.Observation
		for _, o := range obs {
			// Where the copy took the original's name, a source id the original
			// had and the copy has not names no file any more.
			if o.SourceID == copySource || (o.SourceID == rec.SourceID && !replacedTest(rec)) {
				mine = append(mine, o)
			}
		}
		if len(mine) == 0 {
			continue
		}
		counts, err := s.planHears(rec.PlanID)
		if err != nil {
			s.logf("test copies from playback: the device of plan %s: %v", rec.PlanID, err)
			continue
		}
		var oldSeen *canarySighting
		var oldAt time.Time
		other := false
		for _, o := range mine {
			pid := players.ID(o.DeviceID, o.Client)
			at := o.LastSeen
			if at.IsZero() {
				at = now
			}
			sg := plans.Sighting{PlayerID: pid, Player: observedName(o), Client: o.Client, At: at}
			if !counts(o) {
				// Another device passes nothing; an answer that finds no play on
				// the plan's own says where the film was seen instead.
				if playsDirect(o) && (o.SourceID != rec.SourceID || replacedTest(rec)) {
					s.tellOnce(rec, plans.SeenElsewhere, sg)
				}
				continue
			}
			key := rec.ID + "|" + pid
			// An SRT sidecar's film is the original itself: its play after
			// the listing is the test playing (support, never a pass).
			if o.SourceID == rec.SourceID && !sidecarTest(rec) && !replacedTest(rec) {
				if !o.Paused {
					s.tellOnce(rec, plans.SeenOriginal, sg)
				}
				continue
			}
			present[key] = true
			if o.Paused {
				continue // paused or buffering: not evidence either way
			}
			if !playsDirect(o) {
				other = true
				delete(c.runs, key) // a converted stretch: the direct count starts again
				line := evidenceLine(o, now)
				if err := s.cfg.Plans.CanaryEvidence(rec.ID, line); err != nil {
					s.logf("test copies from playback: evidence for %s: %v", rec.ID, err)
				}
				sg.How = line
				s.tellOnce(rec, plans.SeenCopyConverted, sg)
				continue
			}
			s.tellOnce(rec, plans.SeenCopyPlaying, sg)
			c.directSighting(s, rec, key, sg, o)
			if oldSeen == nil || at.After(oldAt) {
				oldSeen, oldAt = &canarySighting{pos: o.Position}, at
			}
		}
		if oldSeen == nil || other {
			continue // a transcode on this pass: the old count starts again
		}
		direct[rec.ID] = true
		s.oldRule(c, rec, *oldSeen, oldAt)
	}
}

// directSighting counts one direct, unpaused sighting of a test's copy on
// one app by the tightened rule, and tells plans when it is met.
func (c *canaryPlay) directSighting(s *Server, rec fixqueue.Record, key string, sg plans.Sighting, o diagnose.Observation) {
	r := c.runs[key]
	if r == nil {
		r = &directRun{rec: rec, playerID: sg.PlayerID, player: sg.Player, client: sg.Client}
		c.runs[key] = r
	}
	if r.done {
		return
	}
	if r.count(o, sg.At) && r.met() {
		sg.At = r.last
		r.done = s.tellOnce(rec, plans.SeenCopyDirect, sg)
	}
}

// count adds one direct, unpaused sighting made at at, by the tightened rule;
// false when it says nothing new.
func (r *directRun) count(o diagnose.Observation, at time.Time) bool {
	switch {
	case !o.CheckIn.IsZero():
		// The app's own reports: each new check-in counts once.
		r.checkIns = true
		if r.n > 0 && !o.CheckIn.After(r.last) {
			return false
		}
		if r.n == 0 {
			r.first = o.CheckIn
		}
		r.n, r.last = r.n+1, o.CheckIn
	case r.n > 0 && at.After(r.last) && o.Position > r.lastPos:
		// No check-ins (Plex): a later sighting with the file moved on.
		r.n, r.last, r.lastPos = r.n+1, at, o.Position
	case r.n > 0 && !at.After(r.last):
		return false // the same moment seen again
	default:
		// The first sighting, or the file stood still or went back: the
		// count starts here.
		r.checkIns, r.n, r.first, r.last, r.lastPos = false, 1, at, at, o.Position
	}
	return true
}

// met: the tightened rule held — at least two direct check-ins (or, without
// them, sightings) CheckInSpan apart.
func (r *directRun) met() bool { return r.n >= 2 && r.last.Sub(r.first) >= CheckInSpan }

// oldRule works out the removed two-minute rule on one pass, for the shadow
// tally: the copy kept playing directly on every pass for OldRulePlayFor
// while its position moved on with the clock.
func (s *Server) oldRule(c *canaryPlay, rec fixqueue.Record, seen canarySighting, at time.Time) {
	p, ok := c.pending[rec.ID]
	restart := !ok
	if ok {
		dt := at.Sub(p.last)
		if dt <= 0 {
			return // the same moment seen again: nothing new
		}
		step := seen.pos - p.pos
		restart = step <= 0 || step > dt*3/2+5*time.Second
	}
	if restart {
		seen.first, seen.firstPos, seen.last = at, seen.pos, at
		c.pending[rec.ID] = seen
		return
	}
	p.pos, p.last = seen.pos, at
	c.pending[rec.ID] = p
	played := at.Sub(p.first)
	if played < OldRulePlayFor {
		return
	}
	if moved := seen.pos - p.firstPos; moved < played*3/4 {
		seen.first, seen.firstPos, seen.last = at, seen.pos, at
		c.pending[rec.ID] = seen
		return
	}
	if !c.told[rec.ID+"|old"] {
		c.told[rec.ID+"|old"] = true
		s.cfg.Plans.ShadowOldRule(rec.ID, at)
	}
	delete(c.pending, rec.ID)
}

// tellOnce tells plans what was seen of a test, once per test and outcome
// while the service runs (plans keeps the first of each anyway). A direct
// sighting is the exception: it is told once per run of an app (directRun.done),
// never cached per test, because which app's sighting counts follows the
// device's bound apps — after the owner binds another app, its direct play
// must reach plans, which sets the unbound one aside and keeps the first
// bound one (TestSeen writes nothing when nothing changed).
func (s *Server) tellOnce(rec fixqueue.Record, what string, sg plans.Sighting) bool {
	c := &s.canaryPlay
	cache := what != plans.SeenCopyDirect
	if cache && c.told[rec.ID+"|"+what] {
		return true
	}
	// Kept as told only once plans counted it: a sighting before the copy's
	// question opened (or before its listing) is told again when seen again.
	if !s.cfg.Plans.TestSeen(rec, what, sg) {
		return false
	}
	if cache {
		c.told[rec.ID+"|"+what] = true
	}
	return true
}

// planHears is TestHears for the device of a plan, by observation.
func (s *Server) planHears(planID string) (func(diagnose.Observation) bool, error) {
	p, err := s.cfg.Plans.Get(planID)
	if err != nil {
		return nil, err
	}
	d, err := s.cfg.Devices.Device(p.DeviceID)
	if err != nil {
		return nil, err
	}
	return s.testHears(d)
}

// testHears says whose playback counts for a test on d: its bound players. A
// device chosen by its TV profile has none, and its test could never pass;
// there the rule of a report holds (reportHears): the profile's app, except a
// player bound to another device or marked not mine. The person's "played right"
// then binds the player it was seen on (BindSeenPlayer).
func (s *Server) testHears(d store.Device) (func(diagnose.Observation) bool, error) {
	if len(d.PlayerIDs) > 0 {
		return func(o diagnose.Observation) bool {
			return slices.Contains(d.PlayerIDs, players.ID(o.DeviceID, o.Client))
		}, nil
	}
	i, ok := s.profile(d.ProfileID)
	if !ok {
		return func(diagnose.Observation) bool { return false }, nil
	}
	hears, err := s.reportHears(s.cfg.Profiles[i], &d)
	if err != nil {
		return nil, err
	}
	ps, err := s.playerList()
	if err != nil {
		return nil, err
	}
	notMine := map[string]bool{}
	for _, p := range ps {
		notMine[p.ID] = p.State == players.StateNotMine
	}
	return func(o diagnose.Observation) bool { return !notMine[players.ID(o.DeviceID, o.Client)] && hears(o) }, nil
}

// TestHears is testHears by player id, as things stand now: a stored sighting is
// judged by it again when it is answered.
func (s *Server) TestHears(deviceID string) (func(playerID string) bool, error) {
	d, err := s.cfg.Devices.Device(deviceID)
	if err != nil {
		return nil, err
	}
	hears, err := s.testHears(d)
	if err != nil {
		return nil, err
	}
	ps, err := s.playerList()
	if err != nil {
		return nil, err
	}
	heard, err := s.playersHeard(&d)
	if err != nil {
		return nil, err
	}
	known := map[string]players.Player{}
	for _, p := range ps {
		known[p.ID] = p
	}
	return func(id string) bool {
		p, ok := known[id]
		if len(d.PlayerIDs) > 0 || !ok { // of a player no longer listed only its binding is known
			return heard(id)
		}
		return hears(diagnose.Observation{DeviceID: p.DeviceID, Client: p.Client})
	}, nil
}

// BindSeenPlayer binds the player a test was seen on to a device that has none
// bound: the person has just said the film played right on that device. A device
// with a player bound, and a player bound elsewhere, stay as they are.
func (s *Server) BindSeenPlayer(deviceID, playerID string) error {
	d, err := s.cfg.Devices.Device(deviceID)
	if err != nil || len(d.PlayerIDs) > 0 {
		return err
	}
	_, err = s.cfg.Devices.UpdateDevice(deviceID, store.DeviceChange{PlayerIDs: &[]string{playerID}}, s.now())
	return err
}

// devicePlayers is the set of players bound to a device now.
func (s *Server) devicePlayers(deviceID string) (map[string]bool, error) {
	d, err := s.cfg.Devices.Device(deviceID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(d.PlayerIDs))
	for _, id := range d.PlayerIDs {
		out[id] = true
	}
	return out, nil
}

// playsDirect: the media server played the file directly, video and audio
// untouched.
func playsDirect(o diagnose.Observation) bool {
	return strings.EqualFold(o.Method, "DirectPlay") && o.VideoDirect && o.AudioDirect && !o.Paused
}

// observedName is the app as the media server names it.
func observedName(o diagnose.Observation) string {
	n := strings.TrimSpace(strings.Trim(strings.TrimSpace(o.Device)+" · "+strings.TrimSpace(o.Client), " ·"))
	if n == "" {
		return "an app"
	}
	return n
}

// evidenceLine says how the copy was seen playing other than directly.
func evidenceLine(o diagnose.Observation, now time.Time) string {
	how := "playing"
	switch {
	case strings.EqualFold(o.Method, "Transcode"):
		how = "transcoding"
	case strings.EqualFold(o.Method, "DirectStream"):
		how = "direct streaming"
	case strings.EqualFold(o.Method, "DirectPlay"):
		how = "playing directly with a stream converted"
	}
	day := o.LastSeen
	if day.IsZero() {
		day = now
	}
	var why []string
	switch {
	case !o.VideoDirect && !o.AudioDirect:
		why = append(why, "video and audio converted")
	case !o.VideoDirect:
		why = append(why, "video converted")
	case !o.AudioDirect:
		why = append(why, "audio converted")
	default:
		why = append(why, "video and audio untouched, only repackaged")
	}
	why = append(why, o.Reasons...)
	return "Seen " + how + " on " + observedName(o) + " (" + day.UTC().Format("2006-01-02") + "): " + strings.Join(why, ", ")
}
