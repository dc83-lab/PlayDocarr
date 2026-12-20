package server

import (
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/players"
)

// Playback and a held original
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 6): a copy
// that took its original's name is watched, whatever its plan's mode (a release
// without a test included) and whatever its kind's state, until one direct play
// of its own is on record. The sighting goes to the fix alone
// (fixqueue.RecordCopySeen): no question, no notice, no line of evidence and no
// kind changes by it, because it says only that the copy was seen playing
// directly, never that it played right.
//
// The copy has the original's path and, on most media servers, its source id,
// so neither tells the two files apart. What counts is therefore narrower than
// for a test beside its original:
//
//   - the newest listing that has the path was made after the exchange and
//     gives it the copy's size, which is not the original's;
//   - the app is bound to the fix's device now, and meets the tightened rule
//     (directRun.met);
//   - the playback was seen from its beginning, after the exchange: the app
//     was seen not playing the film on a watcher pass after the exchange, and
//     its first sighting since is no further into the file than the time
//     since that pass plus HeldStartSlack (heldRun). A playback opened before
//     the exchange may go on reading the original it opened, and one paused
//     over the exchange drops out of the server's sessions; a run first seen
//     mid-file, or already open when the service started, counts for nothing.
//     Many real plays are missed so; their originals stay held;
//   - the app was not last seen near the film's beginning before the exchange
//     (startsSeen): a playback paused there and resumed after it would look
//     like a new one. Known limit: one this process never saw before the
//     exchange (shorter than the time between two passes, or before a restart
//     of the service) can still pass, and so can one seen further in before it
//     and taken back to its start after it (startsSeen forgets those);
//   - the file at the path still has the copy's size when the sighting is kept:
//     a listing does not know of an upgrade made since.
//
// Anything unknown records nothing, and the original stays held.

// heldWatch is a held copy to watch, with the device its sighting counts on.
type heldWatch struct {
	fixqueue.HeldCopy
	deviceID string
}

// watchedHeld are the held copies still without a direct play of their own
// that one could be recorded for: the device is known (the plan's, else the
// one the fix was asked from) and the two files' sizes tell them apart.
func (s *Server) watchedHeld() ([]heldWatch, error) {
	held, err := s.cfg.Fixes.HeldCopies()
	if err != nil {
		return nil, err
	}
	var out []heldWatch
	for _, h := range held {
		if h.Fix.SeenDirect != nil || !h.Fix.SupersededUnseenAt.IsZero() ||
			h.CopySize <= 0 || h.OriginalSize <= 0 || h.CopySize == h.OriginalSize {
			continue
		}
		dev := ""
		if h.Fix.PlanID != "" {
			if p, err := s.cfg.Plans.Get(h.Fix.PlanID); err == nil {
				dev = p.DeviceID
			}
		}
		if dev == "" {
			dev = h.Fix.DeviceID
		}
		if dev != "" {
			out = append(out, heldWatch{HeldCopy: h, deviceID: dev})
		}
	}
	return out, nil
}

// listsHeldCopy: the listing was made after the copy took the film's name and
// describes the copy there, by its size, not the original it replaced.
func (l listed) listsHeldCopy(h fixqueue.HeldCopy) bool {
	f := l.byPath[h.Fix.ServerPath]
	return f.sourceID != "" && l.at.After(h.ExchangedAt) &&
		f.size > 0 && f.size == h.CopySize && h.OriginalSize > 0 && f.size != h.OriginalSize
}

// heldListing is the listing that describes a held copy: the newer of the
// stored scan and the media server's own listing among those that have the
// film, as an older one may describe a file replaced since. False when that
// one does not describe the copy.
func (s *Server) heldListing(files listed, h fixqueue.HeldCopy) (listed, bool) {
	l := &s.listing
	l.mu.Lock()
	live := l.live // replaced as a whole, never changed in place
	l.mu.Unlock()
	newest := files
	if _, ok := live.byPath[h.Fix.ServerPath]; ok {
		if _, ok := files.byPath[h.Fix.ServerPath]; !ok || live.at.After(files.at) {
			newest = live
		}
	}
	return newest, newest.listsHeldCopy(h)
}

// HeldStartSlack is how much further into the file a held copy's first
// sighting may be than the time since the last pass on which its app was seen
// not playing the film: the media server's sessions are read a little before
// the pass is stamped.
const HeldStartSlack = 15 * time.Second

// HeldPassGap is the longest time between that pass and the run's first
// sighting. Not playing on a pass does not prove a playback began since: a
// paused one drops out of the server's sessions and comes back where it
// stopped. Only a position within the short time between two passes tells a
// fresh start, so after a longer gap (the media server unreachable, say)
// nothing counts.
const HeldPassGap = 90 * time.Second

// nearStart is the furthest a run's first sighting may be into the file and
// still look like a playback just begun (heldRun).
const nearStart = HeldPassGap + HeldStartSlack

// startsSeen holds, by player and film (an item or a source id), when a
// playback now last seen near its file's beginning was first seen there. It
// follows every film, as nobody knows before an exchange which one it will
// replace. A playback seen further in is forgotten: it comes back there, where
// no run counts, unless the viewer goes back to the start (a known limit, to
// settle before the purge of held originals is switched on; remembering it would
// cost every later play of a film once watched).
type startsSeen map[[2]string]time.Time

// note adds one watcher pass, stamped at.
func (s startsSeen) note(at time.Time, obs []diagnose.Observation) {
	for _, o := range obs {
		for _, film := range filmKeys(o) {
			k := [2]string{players.ID(o.DeviceID, o.Client), film}
			if o.Position > nearStart {
				delete(s, k)
			} else if _, ok := s[k]; !ok {
				s[k] = at
			}
		}
	}
}

// before: the app's playback of this film near its beginning was first seen
// no later than t, and has not been seen further in since.
func (s startsSeen) before(pid string, o diagnose.Observation, t time.Time) bool {
	for _, film := range filmKeys(o) {
		if at, ok := s[[2]string{pid, film}]; ok && !at.After(t) {
			return true
		}
	}
	return false
}

// filmKeys are the ids an observation names its film by, as filmIDs has them.
func filmKeys(o diagnose.Observation) []string {
	var out []string
	if o.SourceID != "" {
		out = append(out, o.SourceID)
	}
	if o.ItemID != "" {
		out = append(out, "item:"+o.ItemID)
	}
	return out
}

// heldFilm is what this process knows of one held copy's film: when a watcher
// pass was last checked against it, and the apps that have been on it on
// every checked pass since their run began.
type heldFilm struct {
	checkedAt time.Time
	runs      map[string]*directRun // by player id, bound or not
}

// heldFromPlayback checks one watcher pass, stamped at, against the held
// copies. The caller holds c.mu.
func (s *Server) heldFromPlayback(c *canaryPlay, at time.Time, obs []diagnose.Observation) {
	held, err := s.watchedHeld()
	if err != nil {
		s.logf("held copies from playback: reading fixes: %v", err)
		return // nothing known of this pass: what was known stays
	}
	var files listed
	if len(obs) > 0 && len(held) > 0 {
		if files, err = s.listedSources(); err != nil {
			s.logf("held copies from playback: reading the newest scan: %v", err)
			return
		}
	}
	watched := map[string]bool{}
	for _, h := range held {
		watched[h.Fix.ID] = true
		f := c.held[h.Fix.ID]
		if f == nil {
			f = &heldFilm{runs: map[string]*directRun{}}
			c.held[h.Fix.ID] = f
		}
		s.heldPlayed(f, h, at, files, obs, c.starts)
		f.checkedAt = at
	}
	for id := range c.held {
		if !watched[id] {
			delete(c.held, id) // seen already or not watched any more: forgotten
		}
	}
}

// heldPlayed checks one pass against one held copy: it follows every app on
// the film, whatever a listing says of it yet, and records the copy's direct
// play once a run seen from its beginning meets the rule.
func (s *Server) heldPlayed(f *heldFilm, h heldWatch, passAt time.Time, files listed, obs []diagnose.Observation, starts startsSeen) {
	film := s.filmIDs(files, h.HeldCopy)
	on := map[string]bool{}
	for _, o := range obs {
		if !film[o.SourceID] && (o.ItemID == "" || !film["item:"+o.ItemID]) {
			continue
		}
		pid := players.ID(o.DeviceID, o.Client)
		on[pid] = true
		if r := f.runs[pid]; r != nil && o.Position < r.heldPos {
			// Stopped and opened again between two passes, or sought back:
			// the count starts again, so that two short plays are never one.
			// Where the run began stays as it was: a run that could not count
			// must not become one that does by going back to the start.
			r.n = 0
		}
		if f.runs[pid] == nil {
			f.runs[pid] = heldRun(f, h, pid, o, passAt)
			if starts.before(pid, o, h.ExchangedAt) {
				f.runs[pid].sessionFrom = time.Time{} // it may be that playback, resumed
			}
		}
		f.runs[pid].heldPos = o.Position
	}
	for pid := range f.runs {
		if !on[pid] {
			delete(f.runs, pid) // stopped, or the server no longer lists its session
		}
	}
	if len(f.runs) == 0 {
		return
	}
	l, ok := s.heldListing(files, h.HeldCopy)
	if !ok {
		return // no listing describes the copy yet
	}
	src := l.byPath[h.Fix.ServerPath].sourceID
	var bound map[string]bool // read once, and only when the copy plays
	for _, o := range obs {
		if o.SourceID != src {
			continue
		}
		pid := players.ID(o.DeviceID, o.Client)
		r := f.runs[pid]
		if r == nil || r.sessionFrom.IsZero() {
			continue // not seen from its beginning: it never counts
		}
		if bound == nil {
			var err error
			if bound, err = s.devicePlayers(h.deviceID); err != nil {
				s.logf("held copies from playback: the device of fix %s: %v", h.Fix.ID, err)
				return
			}
		}
		if !bound[pid] {
			continue // another device, or an app not bound to this one now
		}
		if o.Paused {
			continue // paused or buffering: not evidence either way
		}
		if !playsDirect(o) {
			r.n = 0 // a converted stretch: the direct count starts again
			continue
		}
		at := o.LastSeen
		if at.IsZero() {
			at = passAt
		}
		if r.done || !r.count(o, at) || !r.met() || !r.sessionFrom.After(h.ExchangedAt) {
			continue
		}
		r.done = s.recordHeldSeen(h, r, l.at)
	}
}

// heldRun starts the run of an app first seen on a held copy's film on the
// pass stamped passAt. It can count only when it was seen from its beginning:
// the last pass checked before it was after the exchange and at most
// HeldPassGap ago (the app was not on the film then, or its run would go on),
// and this first sighting is no further into the file than the time since that
// pass allows. A playback paused that near its start before the exchange looks
// the same; startsSeen tells it apart. A run first seen mid-file may be a playback opened before the exchange and paused over it, and one
// already open at the first pass after a restart has no such pass: neither
// ever counts.
func heldRun(f *heldFilm, h heldWatch, pid string, o diagnose.Observation, passAt time.Time) *directRun {
	r := &directRun{rec: h.Fix, playerID: pid, player: observedName(o), client: o.Client}
	from := f.checkedAt
	since := passAt.Sub(from)
	if !from.IsZero() && from.After(h.ExchangedAt) && since <= HeldPassGap &&
		o.Position > 0 && o.Position <= since+HeldStartSlack {
		r.sessionFrom = from
	}
	return r
}

// filmIDs are the ids a playback of a held copy's film may carry: the source
// ids at its path in the stored scan and the media server's own listing,
// whatever file they describe, the original's, and the film's item ids (as
// "item:" + id). Wider is safer here: an app on any of them is on the film.
func (s *Server) filmIDs(files listed, h fixqueue.HeldCopy) map[string]bool {
	l := &s.listing
	l.mu.Lock()
	live := l.live // replaced as a whole, never changed in place
	l.mu.Unlock()
	ids := map[string]bool{}
	add := func(src, item string) {
		if src != "" {
			ids[src] = true
		}
		if item != "" {
			ids["item:"+item] = true
		}
	}
	add(h.Fix.SourceID, h.Fix.ItemID)
	for _, f := range []listedFile{files.byPath[h.Fix.ServerPath], live.byPath[h.Fix.ServerPath]} {
		add(f.sourceID, f.itemID)
	}
	return ids
}

// recordHeldSeen keeps a run as the copy's own direct play; false when it
// could not be settled and the run's next sighting should try again.
func (s *Server) recordHeldSeen(h heldWatch, r *directRun, listedAt time.Time) bool {
	size, _, err := s.cfg.Fixes.SourceState(h.Fix.ServerPath)
	if err != nil {
		s.logf("held copies from playback: the file of fix %s could not be read: %v", h.Fix.ID, err)
		return false
	}
	if size != h.CopySize {
		s.logf("held copies from playback: the film of fix %s is not its copy any more; its playback counts for nothing", h.Fix.ID)
		return true
	}
	_, err = s.cfg.Fixes.RecordCopySeen(h.Fix.ID, fixqueue.CopySighting{DeviceID: h.deviceID, PlayerID: r.playerID,
		Client: r.client, Player: r.player, SessionFrom: r.sessionFrom, At: r.last, ListedAt: listedAt})
	if err != nil {
		s.logf("held copies from playback: the direct play of fix %s was not stored: %v", h.Fix.ID, err)
		return false
	}
	return true // recorded, or refused for a reason the worker logged
}
