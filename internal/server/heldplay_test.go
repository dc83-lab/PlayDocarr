package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// The two files' sizes: the copy that took the film's name, and the original.
const heldCopySize, heldOrigSize = 20, 30

// heldRig is a plan rig with replaced copies whose originals are held, the
// app "TV App" on tv-box bound to its device, and an untested plan.
type heldRig struct {
	*planRig
	untested string // the id of a plan queued without a test
	asked    *askLog
	films    int
	last     time.Time // when the last watcher pass was stamped
}

func newHeldRig(t *testing.T) *heldRig {
	t.Helper()
	return newHeldRigWith(t, func(*heldRig, *fixqueue.Config) {}, func(*heldRig, *plans.Config) {})
}

// newHeldRigWith is newHeldRig with a change to the fix worker's and the plans
// service's configuration.
func newHeldRigWith(t *testing.T, fixChange func(*heldRig, *fixqueue.Config), planChange func(*heldRig, *plans.Config)) *heldRig {
	t.Helper()
	h := &heldRig{asked: &askLog{}}
	h.planRig = newPlanRigWith(t, planRigSetup{analyse: true, journal: true, fixChange: func(fc *fixqueue.Config) { fixChange(h, fc) }},
		func(c *plans.Config) {
			c.ScanGated, c.OnAsk = true, h.asked.on
			planChange(h, c)
		})
	if _, err := h.db.UpdateDevice(h.devID, store.DeviceChange{PlayerIDs: &[]string{players.ID("tv-box", "TV App")}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	st, m := call(t, "POST", h.url+"/api/v1/agent/plans", h.bot, "mcp",
		fmt.Sprintf(`{"device":%q,"file_ids":["s-fel"],"mode":"untested"}`, h.devID))
	p, _ := m["plan"].(map[string]any)
	if st != 201 || p == nil {
		t.Fatalf("propose: %d %v", st, m)
	}
	h.untested = p["id"].(string)
	return h
}

// film puts a replaced copy and its held original on disk, in the journal and
// in the queue; its exchange is ahead of every earlier film's, so that its
// report is the newest. edit changes the fix before it is stored.
func (h *heldRig) film(t *testing.T, edit func(*fixqueue.Record)) (fixqueue.Record, time.Time) {
	t.Helper()
	h.films++
	id := fmt.Sprintf("held%d", h.films)
	ex := time.Now().UTC().Truncate(time.Second).Add(time.Duration(h.films) * 24 * time.Hour)
	path := filepath.Join(h.root, id+".mkv")
	held, _ := swap.Names(path, id+"-1")
	for p, n := range map[string]int{path: heldCopySize, held: heldOrigSize} {
		if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rec := fixqueue.Record{ID: id, Batch: h.untested, PlanID: h.untested, SourceID: "src-" + id, ItemID: "item-" + id,
		ServerPath: "/srv/media/" + id + ".mkv", LocalPath: path, Remedy: fixqueue.RemedyP7MELToP81,
		State: fixqueue.StateDone, Attempts: 1, QueuedAt: ex,
		Result: &fix.Result{Sibling: path, Replaced: true, HeldOriginal: held}}
	if edit != nil {
		edit(&rec)
	}
	if err := h.db.SaveFix(rec); err != nil {
		t.Fatal(err)
	}
	if err := h.db.Save(swap.Record{JobID: id + "-1", Op: swap.OpReplace, Path: path, Retention: held,
		Original: fsops.Identity{Device: 1, Inode: 3, Size: heldOrigSize},
		NewFile:  fsops.Identity{Device: 1, Inode: 4, Size: heldCopySize},
		State:    swap.StateDone, ExchangedAt: ex, UpdatedAt: ex}); err != nil {
		t.Fatal(err)
	}
	return h.fix(t, id), ex
}

// report stores a scan that lists the film at its path, under the source id
// its original had, with this size.
func (h *heldRig) report(t *testing.T, rec fixqueue.Record, at time.Time, size int64) {
	t.Helper()
	if err := h.api.cfg.Reports.SaveReport(Report{ID: fmt.Sprintf("r-%s-%d", rec.ID, at.UnixNano()), CreatedAt: at,
		Results: []diagnose.Result{{File: heldFile(rec, size)}}}); err != nil {
		t.Fatal(err)
	}
}

func heldFile(rec fixqueue.Record, size int64) diagnose.File {
	return diagnose.File{ItemID: rec.ItemID, SourceID: rec.SourceID, Path: rec.ServerPath, Size: size}
}

// play is one sighting of the film on the bound app, at at, pos into the
// file, with a check-in of its own.
func play(rec fixqueue.Record, at time.Time, pos time.Duration) diagnose.Observation {
	return diagnose.Observation{DeviceID: "tv-box", Device: "TV", Client: "TV App", ItemID: rec.ItemID, SourceID: rec.SourceID,
		Method: "DirectPlay", VideoDirect: true, AudioDirect: true, LastSeen: at, CheckIn: at, Position: pos}
}

// pass is one watcher pass, stamped at its first sighting's time, or for
// none 30 s after the pass before.
func (h *heldRig) pass(obs ...diagnose.Observation) {
	at := h.last.Add(30 * time.Second)
	if len(obs) > 0 {
		at = obs[0].LastSeen
	}
	h.passAt(at, obs...)
}

// passAt is one watcher pass stamped at.
func (h *heldRig) passAt(at time.Time, obs ...diagnose.Observation) {
	h.last = at
	h.api.playbackChecked(at, obs)
}

// runs counts the apps followed on held copies' films.
func (h *heldRig) runs() int {
	n := 0
	for _, f := range h.api.canaryPlay.held {
		n += len(f.runs)
	}
	return n
}

// told is what a held copy's sighting must not change: the decisions with
// their answers, the kinds, the audit and the prompts sent.
func (h *heldRig) told(t *testing.T) string {
	t.Helper()
	ds, err := h.db.Decisions(store.DecisionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	ks, err := h.db.FixKinds("")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := h.db.AuditRows(1000, 0)
	if err != nil {
		t.Fatal(err)
	}
	return mustString([]any{ds, ks, rows, h.asked.list()})
}

// What counts as a replaced copy's own direct play, and what does not.
func TestAHeldCopysOwnDirectPlay(t *testing.T) {
	h := newHeldRig(t)
	const min = time.Minute
	type sightings func(rec fixqueue.Record, ex time.Time) []diagnose.Observation
	// p0 is how far into the file a playback begun since the pass a minute
	// before its first sighting may be then.
	const p0 = 40 * time.Second
	// Two check-ins 40 s apart of a playback that began an hour after the
	// exchange, each changed by edit.
	two := func(edit func(*diagnose.Observation)) sightings {
		return func(rec fixqueue.Record, ex time.Time) []diagnose.Observation {
			a, b := play(rec, ex.Add(62*min), p0), play(rec, ex.Add(62*min+40*time.Second), p0+40*time.Second)
			if edit != nil {
				edit(&a)
				edit(&b)
			}
			return []diagnose.Observation{a, b}
		}
	}
	for _, c := range []struct {
		name   string
		edit   func(*fixqueue.Record)
		listed time.Duration // the listing's time, from the exchange; 0 = 10 min after it
		size   int64         // the size it gives; 0 = the copy's
		obs    sightings
		disk   int // the film's size on disk when it is played; 0 = the copy's
		want   bool
	}{
		{name: "two check-ins apart, untested plan", obs: two(nil), want: true},
		{name: "a direct copy with a device", edit: func(r *fixqueue.Record) { r.PlanID, r.DeviceID = "", h.devID }, obs: two(nil), want: true},
		{name: "no check-ins, the position moving", obs: two(func(o *diagnose.Observation) { o.CheckIn = time.Time{} }), want: true},
		{name: "a direct copy with no device", edit: func(r *fixqueue.Record) { r.PlanID = "" }, obs: two(nil)},
		{name: "a listing from before the exchange", listed: -min, obs: two(nil)},
		{name: "a listing of the original", size: heldOrigSize, obs: two(nil)},
		{name: "a listing of some other file", size: 77, obs: two(nil)},
		{name: "a file replaced since the listing", disk: 55, obs: two(nil)},
		{name: "another device", obs: two(func(o *diagnose.Observation) { o.DeviceID = "other-box" })},
		{name: "an app not bound", obs: two(func(o *diagnose.Observation) { o.Client = "Other App" })},
		{name: "another file", obs: two(func(o *diagnose.Observation) { o.SourceID = "s-plain" })},
		{name: "a transcode", obs: two(func(o *diagnose.Observation) { o.Method, o.VideoDirect = "Transcode", false })},
		{name: "a direct play with the audio converted", obs: two(func(o *diagnose.Observation) { o.AudioDirect = false })},
		{name: "a pause", obs: two(func(o *diagnose.Observation) { o.Paused = true })},
		{name: "a position never told", obs: two(func(o *diagnose.Observation) { o.Position = 0 })},
		{name: "a playback begun before the exchange", obs: two(func(o *diagnose.Observation) { o.Position += 2 * time.Hour })},
		{name: "one check-in and gone", obs: func(rec fixqueue.Record, ex time.Time) []diagnose.Observation {
			a, b := play(rec, ex.Add(62*min), p0), play(rec, ex.Add(63*min), p0+min)
			b.CheckIn = a.CheckIn // the server moved the position on by itself
			return []diagnose.Observation{a, b}
		}},
		{name: "check-ins too close", obs: func(rec fixqueue.Record, ex time.Time) []diagnose.Observation {
			return []diagnose.Observation{play(rec, ex.Add(62*min), p0), play(rec, ex.Add(62*min+20*time.Second), p0+20*time.Second)}
		}},
		{name: "a transcode between two check-ins", obs: func(rec fixqueue.Record, ex time.Time) []diagnose.Observation {
			a, b, c := play(rec, ex.Add(62*min), p0), play(rec, ex.Add(63*min), p0+min), play(rec, ex.Add(64*min), p0+2*min)
			b.Method, b.VideoDirect = "Transcode", false
			return []diagnose.Observation{a, b, c}
		}},
		// Opened before the exchange, paused over it and played on after: the
		// run's first sighting is 30 min into the file, so it never counts.
		{name: "a playback paused over the exchange", obs: func(rec fixqueue.Record, ex time.Time) []diagnose.Observation {
			a := play(rec, ex.Add(11*min), 30*min)
			a.Paused = true
			return []diagnose.Observation{a, play(rec, ex.Add(90*min), 31*min), play(rec, ex.Add(91*min), 32*min)}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, ex := h.film(t, c.edit)
			listed, size := c.listed, c.size
			if listed == 0 {
				listed = 10 * time.Minute
			}
			if size == 0 {
				size = heldCopySize
			}
			h.report(t, rec, ex.Add(listed), size)
			if c.disk != 0 {
				if err := os.WriteFile(rec.LocalPath, make([]byte, c.disk), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			obs := c.obs(rec, ex)
			h.passAt(obs[0].LastSeen.Add(-time.Minute)) // the app is not on the film yet
			for _, o := range obs {
				h.pass(o)
			}
			h.pass() // the app stops
			got := h.fix(t, rec.ID)
			if (got.SeenDirect != nil) != c.want {
				t.Fatalf("recorded %+v, want %v", got.SeenDirect, c.want)
			}
			if n := h.runs(); n != 0 {
				t.Errorf("%d runs left after the stop", n)
			}
			if !c.want {
				if !reflect.DeepEqual(got, rec) {
					t.Errorf("the fix changed:\n%+v\nwas\n%+v", got, rec)
				}
				return
			}
			want := fixqueue.CopySighting{DeviceID: h.devID, PlayerID: players.ID("tv-box", "TV App"), Client: "TV App",
				Player: "TV · TV App", SessionFrom: ex.Add(61 * time.Minute), At: ex.Add(62*time.Minute + 40*time.Second), ListedAt: ex.Add(listed)}
			if *got.SeenDirect != want {
				t.Errorf("the sighting:\n%+v\nwant\n%+v", *got.SeenDirect, want)
			}
		})
	}
}

// A sighting counts only for a playback seen from its beginning after the
// exchange: the app seen not playing the film on a pass after the exchange,
// and its first sighting since no further into the file than the time since
// that pass. A playback opened before the exchange and paused over it, one
// first seen mid-file, and one already open when the service started record
// nothing, however its later sightings look.
func TestAHeldCopysSightingNeedsItsStart(t *testing.T) {
	h := newHeldRig(t)
	const min, sec = time.Minute, time.Second
	for _, c := range []struct {
		name   string
		listed time.Duration // the listing's time from the exchange, stored first; 0 = during the run
		run    func(rec fixqueue.Record, ex time.Time)
		want   time.Duration // the pass the playback began after, from the exchange; 0 = nothing recorded
	}{
		{name: "begun from the start after a pass that saw it not playing", listed: 10 * sec, want: 59*min + 30*sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.passAt(ex.Add(59*min + 30*sec))
				h.pass(play(rec, ex.Add(60*min), 20*sec))
				h.pass(play(rec, ex.Add(60*min+40*sec), 60*sec))
			}},
		// Jellyfin drops a session quiet for two minutes, so the pause is not
		// seen: the app comes back five minutes into the file.
		{name: "resumed at 5 min after a pause over the exchange", listed: 10 * sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.passAt(ex.Add(30 * sec))
				h.passAt(ex.Add(59*min + 30*sec))
				h.pass(play(rec, ex.Add(60*min), 5*min))
				h.pass(play(rec, ex.Add(60*min+40*sec), 5*min+40*sec))
			}},
		// Opened before the exchange and paused 20 s in, as the first pass
		// after it shows, before any listing describes the copy; the
		// listing comes while it is paused, and it plays on. Followed only
		// from the listing on, the run would look begun since the pass
		// before.
		{name: "a listing that arrives after the pause",
			run: func(rec fixqueue.Record, ex time.Time) {
				paused := func(at time.Time) diagnose.Observation {
					o := play(rec, at, 20*sec)
					o.Paused = true
					return o
				}
				h.pass(paused(ex.Add(30 * sec)))
				h.pass(paused(ex.Add(60 * sec)))
				h.report(t, rec, ex.Add(80*sec), heldCopySize)
				h.pass(paused(ex.Add(90 * sec)))
				h.pass(play(rec, ex.Add(120*sec), 20*sec))
				h.pass(play(rec, ex.Add(160*sec), 60*sec))
			}},
		{name: "a service restart mid-run", listed: 10 * sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.passAt(ex.Add(59*min + 30*sec))
				h.pass(play(rec, ex.Add(60*min), 20*sec))
				h.api.canaryPlay.pending, h.api.canaryPlay.held = nil, nil // what a new process knows
				h.pass(play(rec, ex.Add(60*min+30*sec), 50*sec))
				h.pass(play(rec, ex.Add(61*min+10*sec), 90*sec))
			}},
		{name: "a pass that saw it not playing only before the exchange", listed: 10 * sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.passAt(ex.Add(-30 * sec))
				h.pass(play(rec, ex.Add(30*sec), 20*sec))
				h.pass(play(rec, ex.Add(70*sec), 60*sec))
			}},
		// Opened on the original and paused 20 s in, before the exchange: once
		// resumed, its position alone looks like a playback just begun.
		{name: "paused in its first seconds before the exchange", listed: 10 * sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.pass(play(rec, ex.Add(-5*min), 20*sec))
				h.passAt(ex.Add(59*min + 30*sec))
				h.pass(play(rec, ex.Add(60*min), 25*sec))
				h.pass(play(rec, ex.Add(60*min+40*sec), 65*sec))
			}},
		// The same playback paused once more after the exchange, still near its
		// start: its newer sighting does not hide that it began before.
		{name: "paused near its start before and after the exchange", listed: 10 * sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.pass(play(rec, ex.Add(-5*min), 10*sec))
				h.passAt(ex.Add(29*min + 30*sec))
				h.pass(play(rec, ex.Add(30*min), 15*sec))
				h.passAt(ex.Add(59*min + 30*sec))
				h.pass(play(rec, ex.Add(60*min), 20*sec))
				h.pass(play(rec, ex.Add(60*min+40*sec), 60*sec))
			}},
		// Seen past the start before the exchange, that playback would come
		// back there, so one at the start is new.
		{name: "the original watched further in before the exchange", listed: 10 * sec, want: 59*min + 30*sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.pass(play(rec, ex.Add(-20*min), 20*sec))
				h.pass(play(rec, ex.Add(-10*min), 10*min))
				h.passAt(ex.Add(59*min + 30*sec))
				h.pass(play(rec, ex.Add(60*min), 20*sec))
				h.pass(play(rec, ex.Add(60*min+40*sec), 60*sec))
			}},
		{name: "a gap since the pass that saw it not playing", listed: 10 * sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.passAt(ex.Add(30 * min))
				h.pass(play(rec, ex.Add(60*min), 2*min))
				h.pass(play(rec, ex.Add(60*min+40*sec), 2*min+40*sec))
			}},
		{name: "a first sighting with no position", listed: 10 * sec,
			run: func(rec fixqueue.Record, ex time.Time) {
				h.passAt(ex.Add(59*min + 30*sec))
				h.pass(play(rec, ex.Add(60*min), 0))
				h.pass(play(rec, ex.Add(60*min+40*sec), 40*sec))
				h.pass(play(rec, ex.Add(61*min+20*sec), 80*sec))
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec, ex := h.film(t, nil)
			if c.listed != 0 {
				h.report(t, rec, ex.Add(c.listed), heldCopySize)
			}
			c.run(rec, ex)
			h.pass() // the app stops
			got := h.fix(t, rec.ID).SeenDirect
			switch {
			case c.want == 0 && got != nil:
				t.Fatalf("recorded %+v", got)
			case c.want != 0 && (got == nil || !got.SessionFrom.Equal(ex.Add(c.want))):
				t.Fatalf("recorded %+v, want a playback begun after %v", got, ex.Add(c.want))
			}
		})
	}
}

// A recorded sighting is the fix's alone: no question, prompt, kind or answer
// comes of it, nothing else on the fix changes, and a copy already seen, or
// found superseded unseen, is not watched again.
func TestAHeldCopysSightingChangesNothingElse(t *testing.T) {
	h := newHeldRig(t)
	rec, _ := h.film(t, nil)
	other, otherEx := h.film(t, func(r *fixqueue.Record) { r.SupersededUnseenAt = time.Now().UTC() })
	if hs, err := h.api.watchedHeld(); err != nil || len(hs) != 1 || hs[0].Fix.ID != rec.ID || hs[0].deviceID != h.devID {
		t.Fatalf("watched: %+v, %v", hs, err)
	}
	before := h.told(t)

	h.report(t, other, otherEx.Add(time.Minute), heldCopySize)
	h.passAt(otherEx.Add(59 * time.Minute))
	h.pass(play(other, otherEx.Add(time.Hour), time.Minute))
	h.pass(play(other, otherEx.Add(time.Hour+time.Minute), 2*time.Minute))
	if got := h.fix(t, other.ID); got.SeenDirect != nil {
		t.Errorf("a copy superseded unseen was recorded: %+v", got.SeenDirect)
	}

	h.report(t, rec, otherEx.Add(time.Hour), heldCopySize) // the newest scan
	h.passAt(otherEx.Add(2*time.Hour - time.Minute))
	h.pass(play(rec, otherEx.Add(2*time.Hour), time.Minute))
	if n := h.runs(); n != 1 {
		t.Fatalf("%d runs", n)
	}
	h.pass(play(rec, otherEx.Add(2*time.Hour+time.Minute), 2*time.Minute))
	got := h.fix(t, rec.ID)
	if got.SeenDirect == nil {
		t.Fatal("not recorded")
	}
	first := *got.SeenDirect
	got.SeenDirect = nil
	if !reflect.DeepEqual(got, rec) {
		t.Errorf("the fix changed:\n%+v\nwas\n%+v", got, rec)
	}
	if after := h.told(t); after != before {
		t.Errorf("decisions, kinds, audit or prompts changed:\n%s\nwas\n%s", after, before)
	}

	if hs, err := h.api.watchedHeld(); err != nil || len(hs) != 0 {
		t.Errorf("still watched: %+v, %v", hs, err)
	}
	h.passAt(otherEx.Add(3*time.Hour - time.Minute))
	h.pass(play(rec, otherEx.Add(3*time.Hour), time.Minute))
	h.pass(play(rec, otherEx.Add(3*time.Hour+time.Minute), 2*time.Minute))
	if again := h.fix(t, rec.ID).SeenDirect; again == nil || *again != first || len(h.api.canaryPlay.held) != 0 {
		t.Errorf("watched again: %+v, films followed %+v", again, h.api.canaryPlay.held)
	}
}

// A held copy no stored scan describes is looked for in the media server's own
// listing, though no test waits; a newer listing that shows another file there
// overrules an older one that described the copy.
func TestAHeldCopyIsMatchedByTheMediaServersOwnListing(t *testing.T) {
	h := newHeldRig(t)
	rec, ex := h.film(t, nil)
	now := ex.Add(30 * time.Minute)
	h.api.cfg.Now = func() time.Time { return now }
	list := func(size int64) {
		t.Helper()
		h.api.cfg.Media.Set(fakeLib{[]diagnose.File{heldFile(rec, size)}}, "", "", "", SourceEnvironment)
		now = now.Add(LiveListingGap)
		h.api.testsListed(context.Background(), true)
	}
	twice := func(from time.Time) {
		h.passAt(from.Add(-time.Minute))
		h.pass(play(rec, from, time.Minute))
		h.pass(play(rec, from.Add(time.Minute), 2*time.Minute))
		h.pass()
	}
	h.passAt(ex.Add(time.Minute)) // playback is watched

	// The media server has not read the copy yet, then lists it.
	list(heldOrigSize)
	twice(ex.Add(time.Hour))
	if got := h.fix(t, rec.ID).SeenDirect; got != nil {
		t.Fatalf("matched by a listing of the original: %+v", got)
	}
	// An older scan described the copy; the live listing since shows another file.
	h.report(t, rec, ex.Add(time.Minute), heldCopySize)
	twice(ex.Add(2 * time.Hour))
	if got := h.fix(t, rec.ID).SeenDirect; got != nil {
		t.Fatalf("an older scan counted against a newer listing: %+v", got)
	}
	list(heldCopySize)
	listedAt := now
	twice(ex.Add(3 * time.Hour))
	if got := h.fix(t, rec.ID).SeenDirect; got == nil || !got.ListedAt.Equal(listedAt) {
		t.Fatalf("the live listing describes the copy: %+v, want listed at %v", got, listedAt)
	}
	if n := len(h.asked.list()); n != 0 {
		t.Errorf("%d prompts", n)
	}
}

// The media server's own listing is read for a held copy no listing describes
// only while playback is watched and a sighting could still be recorded for
// it: not when its direct play is on record on its test already, nor when the
// film at its path is not the copy any more.
func TestAHeldCopyIsLookedForOnlyWhileItsSightingCouldCount(t *testing.T) {
	h := newHeldRig(t)
	rec, ex := h.film(t, nil)
	h.api.cfg.Media.Set(fakeLib{[]diagnose.File{heldFile(rec, heldOrigSize)}}, "", "", "", SourceEnvironment)
	read := func() bool {
		t.Helper()
		h.api.listing.mu.Lock()
		h.api.listing.liveAt = time.Time{}
		h.api.listing.mu.Unlock()
		h.api.testsListed(context.Background(), true)
		h.api.listing.mu.Lock()
		defer h.api.listing.mu.Unlock()
		return !h.api.listing.liveAt.IsZero()
	}
	if read() {
		t.Fatal("read while playback is not watched")
	}
	h.passAt(ex.Add(time.Minute))
	if !read() {
		t.Fatal("not read for a held copy no listing describes")
	}

	// The film at the path is some other file now (upgraded since, say).
	if err := os.WriteFile(rec.LocalPath, make([]byte, 55), 0o644); err != nil {
		t.Fatal(err)
	}
	if read() {
		t.Error("read for a film that is not the copy any more")
	}
	if err := os.WriteFile(rec.LocalPath, make([]byte, heldCopySize), 0o644); err != nil {
		t.Fatal(err)
	}
	if !read() {
		t.Fatal("not read once the copy is back")
	}

	// The copy was seen playing directly on its test.
	body, err := json.Marshal(map[string]any{"seen": plans.Seen{Summary: plans.SeenCopyDirect,
		Direct: &plans.Sighting{PlayerID: players.ID("tv-box", "TV App"), At: ex.Add(-time.Hour)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.db.OpenDecision(store.DecisionRow{Kind: plans.KindCanary, PlanID: rec.PlanID, FixID: rec.ID,
		State: store.DecisionOpen, CreatedAt: ex.Add(-2 * time.Hour), Body: body}); err != nil {
		t.Fatal(err)
	}
	if read() {
		t.Error("read for a copy whose direct play is on record on its test")
	}
}

// A test whose copy took the original's name: the media server lists it under
// the original's own path and source id, so its question opens once a listing
// made after the exchange gives the copy's size, and a play of the film is a
// play of the copy. What is seen there is no evidence for deleting the held
// original, unless the stricter sighting on the fix is met as well.
func TestATestWhoseCopyTookTheOriginalsName(t *testing.T) {
	h := newHeldRig(t)
	rec, ex := h.film(t, func(r *fixqueue.Record) { r.Canary, r.CanaryState = true, fixqueue.CanaryWaiting })
	open := func() []store.DecisionRow {
		t.Helper()
		ds, err := h.db.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: plans.KindCanary, FixID: rec.ID})
		if err != nil {
			t.Fatal(err)
		}
		return ds
	}
	now := ex.Add(time.Hour)
	h.api.cfg.Now = func() time.Time { return now }
	for _, c := range []struct {
		name string
		at   time.Duration
		size int64
	}{
		{"a listing from before the exchange", -time.Minute, heldCopySize},
		{"a listing that still gives the original's size", time.Minute, heldOrigSize},
	} {
		h.report(t, rec, ex.Add(c.at), c.size)
		h.api.TestsListed()
		if ds := open(); len(ds) != 0 {
			t.Fatalf("%s opened the question: %s", c.name, ds[0].Body)
		}
	}
	h.report(t, rec, ex.Add(10*time.Minute), heldCopySize)
	h.api.TestsListed()
	ds := open()
	if len(ds) != 1 || !strings.Contains(string(ds[0].Body), `"in_place":true`) || !strings.Contains(string(ds[0].Body), "has taken its name") {
		t.Fatalf("the question of a replaced copy: %v", ds)
	}
	if strings.Contains(string(ds[0].Body), "not the original") {
		t.Errorf("the question still tells two versions apart: %s", ds[0].Body)
	}
	// Played from the middle: good enough for the person's answer, never for
	// the original's deletion.
	for i := range 3 {
		h.pass(play(rec, now.Add(time.Duration(i+1)*40*time.Second), 30*time.Minute+time.Duration(i)*40*time.Second))
	}
	if ds = open(); len(ds) != 1 || !strings.Contains(string(ds[0].Body), plans.SeenCopyDirect) ||
		strings.Contains(string(ds[0].Body), plans.SeenOriginal) {
		t.Fatalf("what was seen of the test: %v", ds)
	}
	seen, err := h.api.cfg.Plans.CopiesSeenDirect([]fixqueue.Record{h.fix(t, rec.ID)})
	if err != nil || seen[rec.ID] {
		t.Errorf("a play first seen mid-film counts for deleting the original: %v, %v", seen, err)
	}
}

// The held original is gone (a person or a cleaner deleted the hidden file):
// the test of the copy opens its question all the same.
func TestATestOpensWithoutItsHeldOriginal(t *testing.T) {
	h := newHeldRig(t)
	rec, ex := h.film(t, func(r *fixqueue.Record) { r.Canary, r.CanaryState = true, fixqueue.CanaryWaiting })
	jobs, err := h.db.Jobs(10, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if err := os.Remove(j.Retention); err != nil {
			t.Fatal(err)
		}
	}
	h.report(t, rec, ex.Add(10*time.Minute), heldCopySize)
	h.api.TestsListed()
	ds, err := h.db.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: plans.KindCanary, FixID: rec.ID})
	if err != nil || len(ds) != 1 {
		t.Fatalf("%d questions, %v", len(ds), err)
	}
}

// Two short plays, stopped and opened again between two passes, are not one:
// the count starts again where the position went back. A run that could not
// count, opened before the exchange say, does not count after going back
// to the start either.
func TestAHeldCopysRunStartsAgainWhenItsPositionGoesBack(t *testing.T) {
	const s = time.Second
	for name, c := range map[string]struct {
		idleFirst bool // a pass after the exchange without the app on the film
		pos       []time.Duration
		seen      bool
	}{
		"one play":                  {true, []time.Duration{20 * s, 50 * s}, true},
		"opened again":              {true, []time.Duration{20 * s, 5 * s}, false},
		"opened again, then played": {true, []time.Duration{20 * s, 5 * s, 35 * s}, true},
		"open before, sought back":  {false, []time.Duration{2000 * s, 5 * s, 35 * s, 65 * s}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHeldRig(t)
			rec, ex := h.film(t, nil)
			h.report(t, rec, ex.Add(time.Minute), heldCopySize)
			at := ex.Add(2 * time.Minute)
			if c.idleFirst {
				h.passAt(at)
			}
			for _, p := range c.pos {
				at = at.Add(30 * s)
				h.pass(play(rec, at, p))
			}
			if got := h.fix(t, rec.ID).SeenDirect != nil; got != c.seen {
				t.Errorf("seen = %v, want %v", got, c.seen)
			}
		})
	}
}

// While the pool does not serve the copy yet, no look at the media server's
// listing is spent on its test: the question opens on the first pass after
// the pool does, not a LiveListingGap later.
func TestATestIsLookedForAsSoonAsThePoolServesIt(t *testing.T) {
	h := newHeldRig(t)
	rec, ex := h.film(t, func(r *fixqueue.Record) { r.Canary, r.CanaryState = true, fixqueue.CanaryWaiting })
	now := ex.Add(time.Minute)
	h.api.cfg.Now = func() time.Time { return now }
	h.api.cfg.Media.Set(fakeLib{[]diagnose.File{heldFile(rec, heldCopySize)}}, "", "", "", SourceEnvironment)
	pool := func(v swap.Visibility, at time.Time) {
		t.Helper()
		held, _ := swap.Names(rec.LocalPath, rec.ID+"-1")
		if err := h.db.Save(swap.Record{JobID: rec.ID + "-1", Op: swap.OpReplace, Path: rec.LocalPath, Retention: held,
			Original: fsops.Identity{Device: 1, Inode: 3, Size: heldOrigSize},
			NewFile:  fsops.Identity{Device: 1, Inode: 4, Size: heldCopySize},
			State:    swap.StateDone, ExchangedAt: ex, UpdatedAt: ex,
			Member: &swap.MemberRoute{PoolDir: h.root, Branch: h.root, Visibility: v, PendingSince: ex, VisibleAt: at}}); err != nil {
			t.Fatal(err)
		}
	}
	asked := func() int {
		t.Helper()
		ds, err := h.db.Decisions(store.DecisionFilter{Kind: plans.KindCanary, FixID: rec.ID, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		return len(ds)
	}
	pool(swap.VisibilityPending, time.Time{})
	h.api.testsListed(context.Background(), true)
	if n := asked(); n != 0 {
		t.Fatalf("asked %d times before the pool served the copy", n)
	}
	pool(swap.VisibilityConfirmed, now)
	now = now.Add(time.Minute)
	h.api.testsListed(context.Background(), true)
	if n := asked(); n != 1 {
		t.Fatalf("asked %d times once the pool served the copy, want 1", n)
	}
}
