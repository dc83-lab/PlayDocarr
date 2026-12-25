package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

func (pr *planRig) fix(t *testing.T, id string) fixqueue.Record {
	t.Helper()
	recs, err := pr.fixes.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no fix %s", id)
	return fixqueue.Record{}
}

// testOf proposes a plan of one file for the rig's device and returns its
// test copy once it is published and waits for an answer.
func (pr *planRig) testOf(t *testing.T, src, key string, approve bool) fixqueue.Record {
	t.Helper()
	st, ans := call(t, "POST", pr.url+"/api/v1/agent/plans", pr.bot, "mcp",
		fmt.Sprintf(`{"device":%q,"file_ids":[%q],"idempotency_key":%q}`, pr.devID, src, key))
	p, _ := ans["plan"].(map[string]any)
	if st != 201 || p == nil {
		t.Fatalf("propose %s: %d %v", src, st, ans)
	}
	if approve {
		if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+p["id"].(string)+"/approve", "", "web",
			`{"plan_hash":"`+p["plan_hash"].(string)+`"}`); st != 200 {
			t.Fatalf("approve: %d %v", st, m)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		recs, _ := pr.fixes.Records()
		for _, r := range recs {
			if r.PlanID == p["id"] && r.AwaitsCanaryAnswer() {
				return r
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no published test for %s: %+v", src, recs)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// question is the canary decision of a plan as the API shows it, nil when
// there is none.
func (pr *planRig) question(t *testing.T, planID string) map[string]any {
	t.Helper()
	_, m := do(t, "GET", pr.url+"/api/v1/decisions?kind=canary&plan_id="+planID, "", "")
	ds, _ := m["decisions"].([]any)
	if len(ds) > 1 {
		t.Fatalf("questions: %v", ds)
	}
	if len(ds) == 0 {
		return nil
	}
	_, d := do(t, "GET", pr.url+"/api/v1/decisions/"+ds[0].(map[string]any)["id"].(string), "", "")
	return d
}

// seenOf is what the server saw of a plan's test, as the API shows it.
func (pr *planRig) seenOf(t *testing.T, planID string) map[string]any {
	t.Helper()
	d := pr.question(t, planID)
	s, _ := d["seen"].(map[string]any)
	if s == nil {
		t.Fatalf("no seen on %v", d)
	}
	return s
}

// askLog records the questions asked again.
type askLog struct {
	mu  sync.Mutex
	got []string
}

func (a *askLog) on(d plans.Decision, title, ask string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got = append(a.got, ask+" "+d.FixID)
}

func (a *askLog) list() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.got...)
}

// Decision F: a test's question opens only once the newest scan lists its
// copy, with the ready notice. Playback then only records what the server saw
// on the plan's device and prompts once: the original played after the
// listing, the copy converted (with a line of evidence), the copy playing
// directly — on two of the app's own check-ins 30 s apart (a session gone
// after one is no clean stop), or (no check-ins, as Plex) two sightings 30 s
// apart with the position moving. Another device changes nothing. Nothing ever passes the
// test; the old two-minute rule is only noted for the shadow tally, which is
// written when the person answers.
func TestPlaybackRecordsWhatWasSeenAndNeverPasses(t *testing.T) {
	asked := &askLog{}
	pr := newPlanRig(t, func(c *plans.Config) { c.ScanGated, c.OnAsk = true, asked.on })
	mine, theirs := players.ID("tv-box", "TV App"), players.ID("other-box", "TV App")
	if _, err := pr.db.UpdateDevice(pr.devID, store.DeviceChange{PlayerIDs: &[]string{mine}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := pr.db.CreateDevice(store.Device{Name: "Bedroom TV", ProfileID: "p", PlayerIDs: []string{theirs}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	mel := pr.testOf(t, "s-mel", "a", false)
	fel := pr.testOf(t, "s-fel", "b", true)

	t0 := time.Now().UTC().Add(time.Hour).Truncate(time.Second) // after the listing
	seen := func(box, src, method string, at time.Duration, direct bool, reasons ...string) diagnose.Observation {
		return diagnose.Observation{DeviceID: box, Device: "TV", Client: "TV App", ClientVersion: "1", ItemID: "i", SourceID: src,
			Method: method, VideoDirect: direct, AudioDirect: direct, Reasons: reasons, LastSeen: t0.Add(at),
			Position: at} // the file moves on with the clock
	}
	pos := func(o diagnose.Observation, p time.Duration) diagnose.Observation { o.Position = p; return o }
	checkIn := func(o diagnose.Observation, c time.Duration) diagnose.Observation { o.CheckIn = t0.Add(c); return o }
	pass := func(obs ...diagnose.Observation) { pr.api.canariesFromPlayback(obs) }
	waiting := func(why string) {
		t.Helper()
		for _, id := range []string{mel.ID, fel.ID} {
			if r := pr.fix(t, id); r.CanaryStatus() != fixqueue.CanaryWaiting {
				t.Fatalf("%s: a test passed: %+v", why, r)
			}
		}
	}

	// Published, but the scan does not list the copies: no question, and
	// playback records nothing.
	pr.api.TestsListed()
	pass(seen("tv-box", "s-copy", "DirectPlay", 0, true))
	if q := pr.question(t, mel.PlanID); q != nil {
		t.Fatalf("a question before the listing: %v", q)
	}

	// The newest scan lists both copies under their own source ids: the MEL
	// copy as a version of its original's title, the FEL copy as a title of
	// its own (as Jellyfin does when the original's name carries brackets).
	listing := Report{ID: "after-scan", CreatedAt: time.Now().Add(time.Hour)}
	for _, x := range []struct {
		rec        fixqueue.Record
		src, title string
	}{{mel, "s-copy", "i" + mel.SourceID}, {fel, "s-copy-fel", "i-own-title"}} {
		listing.Results = append(listing.Results,
			diagnose.Result{File: diagnose.File{ItemID: "i" + x.rec.SourceID, SourceID: x.rec.SourceID, Path: x.rec.ServerPath}},
			diagnose.Result{File: diagnose.File{ItemID: x.title, SourceID: x.src, Path: copyPath(x.rec)}})
	}
	if err := pr.api.cfg.Reports.SaveReport(listing); err != nil {
		t.Fatal(err)
	}
	pr.api.TestsListed()
	pr.api.TestsListed()
	q := pr.question(t, mel.PlanID)
	if q == nil || q["state"] != "open" || !strings.Contains(q["note"].(string), "is ready to test on Living room TV") ||
		!strings.Contains(q["note"].(string), "pick the version “direct play”") {
		t.Fatalf("the ready question: %v", q)
	}
	if s := pr.seenOf(t, mel.PlanID); s["summary"] != plans.SeenNothing || s["remind_at"] == nil || s["separate"] != nil {
		t.Fatalf("seen at the listing: %v", s)
	}
	if q := pr.question(t, fel.PlanID); !strings.Contains(q["note"].(string), "lists it as a title of its own") ||
		strings.Contains(q["note"].(string), "pick the version") || pr.seenOf(t, fel.PlanID)["separate"] != true {
		t.Fatalf("a copy listed as its own title: %v", q)
	}

	// Another device: nothing. The original on the plan's device: noted.
	pass(seen("other-box", "s-copy", "DirectPlay", 0, true))
	pass(seen("tv-box", "s-mel", "DirectPlay", time.Minute, true))
	if s := pr.seenOf(t, mel.PlanID); s["summary"] != plans.SeenOriginal || len(asked.list()) != 0 {
		t.Fatalf("after the original: %v %v", s, asked.list())
	}
	// No check-ins (as Plex): a position that stands still is not direct play.
	pass(pos(seen("tv-box", "s-copy", "DirectPlay", 2*time.Minute, true), 10*time.Second))
	pass(pos(seen("tv-box", "s-copy", "DirectPlay", 3*time.Minute, true), 10*time.Second))
	if s := pr.seenOf(t, mel.PlanID); s["summary"] != plans.SeenOriginal {
		t.Fatalf("a standing position counted: %v", s)
	}
	if got := asked.list(); len(got) != 1 || got[0] != "prompt "+mel.ID {
		t.Fatalf("the prompt: %v", got)
	}
	// A transcode of the copy: converted, with a line of evidence.
	pass(seen("tv-box", "s-copy", "Transcode", 4*time.Minute, false, "VideoRangeTypeNotSupported"))
	s := pr.seenOf(t, mel.PlanID)
	if s["summary"] != plans.SeenCopyConverted || !strings.Contains(s["words"].(string), "VideoRangeTypeNotSupported") {
		t.Fatalf("converted: %v", s)
	}
	if ev, _ := pr.question(t, mel.PlanID)["evidence"].([]any); len(ev) != 1 || !strings.Contains(ev[0].(string), "Seen transcoding on TV · TV App") {
		t.Fatalf("evidence: %v", ev)
	}
	// Then two sightings 30 s apart with the position moving on: direct.
	pass(seen("tv-box", "s-copy", "DirectPlay", 5*time.Minute, true))
	pass(seen("tv-box", "s-copy", "DirectPlay", 5*time.Minute+20*time.Second, true))
	if s := pr.seenOf(t, mel.PlanID); s["summary"] != plans.SeenCopyConverted {
		t.Fatalf("direct after 20 s: %v", s)
	}
	pass(seen("tv-box", "s-copy", "DirectPlay", 5*time.Minute+30*time.Second, true))
	s = pr.seenOf(t, mel.PlanID)
	if s["summary"] != plans.SeenCopyDirect || !strings.Contains(s["words"].(string), "playing directly on TV · TV App") {
		t.Fatalf("direct: %v", s)
	}
	// Played directly on and on: the old rule would have passed it after
	// two minutes; it is only noted.
	for _, at := range []time.Duration{6, 7, 8} {
		pass(seen("tv-box", "s-copy", "DirectPlay", at*time.Minute, true))
	}
	waiting("the copy played directly for minutes")
	if s := pr.seenOf(t, mel.PlanID); s["old_rule_at"] == nil {
		t.Fatalf("the old rule was not noted: %v", s)
	}

	// With check-ins: the server moving the position between them is not the
	// app speaking; one check-in and then gone is no clean stop, and the
	// count starts again.
	key := fel.ID + "|" + mine
	pass(checkIn(seen("tv-box", "s-copy-fel", "DirectPlay", 0, true), 0))
	pass(checkIn(seen("tv-box", "s-copy-fel", "DirectPlay", 40*time.Second, true), 0))
	if s := pr.seenOf(t, fel.PlanID); s["summary"] != plans.SeenNothing {
		t.Fatalf("one check-in counted while playing: %v", s)
	}
	pass()
	if s := pr.seenOf(t, fel.PlanID); s["summary"] != plans.SeenNothing {
		t.Fatalf("one check-in then gone was read as a clean stop: %v", s)
	}
	if r := pr.api.canaryPlay.runs[key]; r != nil {
		t.Fatalf("the run outlived its stop: %+v", r)
	}
	// Two check-ins 30 s apart count; 20 s apart do not yet.
	pass(checkIn(seen("tv-box", "s-copy-fel", "DirectPlay", 2*time.Minute, true), 2*time.Minute))
	pass(checkIn(seen("tv-box", "s-copy-fel", "DirectPlay", 2*time.Minute+20*time.Second, true), 2*time.Minute+20*time.Second))
	if r := pr.api.canaryPlay.runs[key]; r == nil || r.done || r.n != 2 {
		t.Fatalf("20 s of check-ins: %+v", r)
	}
	pass(checkIn(seen("tv-box", "s-copy-fel", "DirectPlay", 2*time.Minute+40*time.Second, true), 2*time.Minute+35*time.Second))
	if r := pr.api.canaryPlay.runs[key]; r == nil || !r.done {
		t.Fatalf("35 s of check-ins: %+v", r)
	}
	waiting("both copies seen playing directly")

	// Only the person passes it; the shadow tally is written then.
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+mel.ID+"/confirm", "", "web", ""); st != 200 {
		t.Fatalf("confirm: %d %v", st, m)
	}
	if r := pr.fix(t, mel.ID); r.CanaryStatus() != fixqueue.CanaryPassed || r.CanaryBy != fixqueue.CanaryByOwner {
		t.Fatalf("after the answer: %+v", r)
	}
	rows := auditOf(t, pr.url, "test copy shadow tally")
	if len(rows) != 1 || rows[0]["target"] != mel.ID || !strings.Contains(rows[0]["fields"].(string), "old_rule=would_pass") ||
		!strings.Contains(rows[0]["fields"].(string), "tightened=copy_direct; answer=played_right; by=owner") {
		t.Fatalf("shadow tally: %v", rows)
	}
	if rows := auditOf(t, pr.url, "canary passed from playback"); len(rows) != 0 {
		t.Fatalf("a pass from playback: %v", rows)
	}
}

// A clean stop counts once the full rule held: two direct check-ins 30 s
// apart seen before the copy's question opened are told when the app stops,
// once the question is open; one check-in and gone tells nothing.
func TestACleanStopCountsOnlyAfterTheFullRule(t *testing.T) {
	pr := newPlanRig(t, func(c *plans.Config) { c.ScanGated = true })
	mine := players.ID("tv-box", "TV App")
	if _, err := pr.db.UpdateDevice(pr.devID, store.DeviceChange{PlayerIDs: &[]string{mine}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	mel := pr.testOf(t, "s-mel", "a", false)
	listing := Report{ID: "after-scan", CreatedAt: time.Now().Add(time.Hour), Results: []diagnose.Result{
		{File: diagnose.File{ItemID: "i" + mel.SourceID, SourceID: mel.SourceID, Path: mel.ServerPath}},
		{File: diagnose.File{ItemID: "i" + mel.SourceID, SourceID: "s-copy", Path: copyPath(mel)}},
	}}
	if err := pr.api.cfg.Reports.SaveReport(listing); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	at := func(c time.Duration) diagnose.Observation {
		return diagnose.Observation{DeviceID: "tv-box", Device: "TV", Client: "TV App", ItemID: "i", SourceID: "s-copy",
			Method: "DirectPlay", VideoDirect: true, AudioDirect: true, LastSeen: t0.Add(c), Position: c, CheckIn: t0.Add(c)}
	}
	pass := func(obs ...diagnose.Observation) { pr.api.canariesFromPlayback(obs) }
	key := mel.ID + "|" + mine

	// The rule is met while the question is not open yet: nothing is kept.
	pass(at(0))
	pass(at(40 * time.Second))
	if r := pr.api.canaryPlay.runs[key]; r == nil || !r.met() || r.done {
		t.Fatalf("the run: %+v", r)
	}
	if q := pr.question(t, mel.PlanID); q != nil {
		t.Fatalf("a question before TestsListed: %v", q)
	}
	pr.api.TestsListed()
	if s := pr.seenOf(t, mel.PlanID); s["summary"] != plans.SeenNothing {
		t.Fatalf("at the listing: %v", s)
	}
	// The app stops: the clean stop after the full rule is told now.
	pass()
	if s := pr.seenOf(t, mel.PlanID); s["summary"] != plans.SeenCopyDirect {
		t.Fatalf("a clean stop after the full rule: %v", s)
	}
}

// A direct sighting is not cached per test: after the owner unbinds the app
// that already played the copy directly and binds another, the new app's
// direct play reaches the test without a restart, and the first one is set
// aside as unbound.
func TestANewlyBoundAppsDirectSightingReachesTheTest(t *testing.T) {
	var mu sync.Mutex
	client := "App A"
	pr := newPlanRig(t, func(c *plans.Config) {
		c.ScanGated = true
		c.BoundClients = func(string) ([]string, error) {
			mu.Lock()
			defer mu.Unlock()
			return []string{client}, nil
		}
	})
	a, b := players.ID("tv-box", "App A"), players.ID("tv-box", "App B")
	bind := func(id, name string) {
		t.Helper()
		if _, err := pr.db.UpdateDevice(pr.devID, store.DeviceChange{PlayerIDs: &[]string{id}}, time.Now()); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		client = name
		mu.Unlock()
	}
	bind(a, "App A")
	mel := pr.testOf(t, "s-mel", "a", false)
	listing := Report{ID: "after-scan", CreatedAt: time.Now().Add(time.Hour), Results: []diagnose.Result{
		{File: diagnose.File{ItemID: "i" + mel.SourceID, SourceID: mel.SourceID, Path: mel.ServerPath}},
		{File: diagnose.File{ItemID: "i" + mel.SourceID, SourceID: "s-copy", Path: copyPath(mel)}},
	}}
	if err := pr.api.cfg.Reports.SaveReport(listing); err != nil {
		t.Fatal(err)
	}
	pr.api.TestsListed()
	t0 := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	on := func(app string, c time.Duration) diagnose.Observation {
		return diagnose.Observation{DeviceID: "tv-box", Device: "TV", Client: app, ItemID: "i", SourceID: "s-copy",
			Method: "DirectPlay", VideoDirect: true, AudioDirect: true, LastSeen: t0.Add(c), Position: c, CheckIn: t0.Add(c)}
	}
	pass := func(obs ...diagnose.Observation) { pr.api.canariesFromPlayback(obs) }
	direct := func(s map[string]any) string {
		d, _ := s["direct"].(map[string]any)
		c, _ := d["client"].(string)
		return c
	}

	// App A plays the copy directly: its sighting is kept.
	pass(on("App A", 0))
	pass(on("App A", 40*time.Second))
	pass()
	if s := pr.seenOf(t, mel.PlanID); s["summary"] != plans.SeenCopyDirect || direct(s) != "App A" {
		t.Fatalf("App A's direct play: %v", s)
	}

	// The owner binds App B instead; App B plays the copy directly, no restart.
	bind(b, "App B")
	pass(on("App B", 2*time.Minute))
	pass(on("App B", 2*time.Minute+40*time.Second))
	s := pr.seenOf(t, mel.PlanID)
	if s["summary"] != plans.SeenCopyDirect || direct(s) != "App B" {
		t.Fatalf("App B's direct play did not reach the test: %v", s)
	}
	if u, _ := s["unbound"].([]any); len(u) != 1 || u[0].(map[string]any)["client"] != "App A" {
		t.Fatalf("App A's sighting was not set aside: %v", s)
	}
	if r := pr.api.canaryPlay.runs[mel.ID+"|"+b]; r == nil || !r.done {
		t.Fatalf("App B's run: %+v", r)
	}
}

// The version name a media server shows for a copy is what its name carries
// after " - ".
func TestCopyVersion(t *testing.T) {
	for in, want := range map[string]string{
		"/lib/Film (2020)/Film (2020) - DV P8.mkv": "DV P8",
		`C:\lib\Show\S01E01 - a - Direct Play.mkv`: "Direct Play",
		"/lib/Film/Film.mkv":                       "",
	} {
		rec := fixqueue.Record{Result: &fix.Result{Sibling: in}}
		if got := copyVersion(rec); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	if copyVersion(fixqueue.Record{}) != "" {
		t.Error("a fix with no copy has a version")
	}
}

// The media server's own scan lists a test copy, not a report a person makes:
// the watcher looks at the media server's listing (at most every
// LiveListingGap) for copies the newest stored report does not list. A first
// copy of the direct queue (no plan) gets its question the same way, so the
// Activity screen has its answers.
func TestTestQuestionsOpenFromTheMediaServersOwnListing(t *testing.T) {
	pr := newPlanRig(t, func(c *plans.Config) { c.ScanGated = true })
	test := pr.testOf(t, "s-mel", "a", false)
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes", "", "web", `{"source_ids":["s-fel"],"approve_lossy":true}`); st != 202 && st != 200 && st != 201 {
		t.Fatalf("direct queue: %d %v", st, m)
	}
	var direct fixqueue.Record
	deadline := time.Now().Add(5 * time.Second)
	for direct.ID == "" {
		recs, _ := pr.fixes.Records()
		for _, r := range recs {
			if r.PlanID == "" && r.AwaitsCanaryAnswer() {
				direct = r
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no published direct canary: %+v", recs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	open := func(fixID string) bool {
		_, m := do(t, "GET", pr.url+"/api/v1/decisions?kind=canary&state=open", "", "")
		ds, _ := m["decisions"].([]any)
		for _, d := range ds {
			if d.(map[string]any)["fix_id"] == fixID {
				return true
			}
		}
		return false
	}

	// Nothing lists the copies yet: no question, from the report or the server.
	pr.api.testsListed(context.Background(), true)
	if open(test.ID) || open(direct.ID) {
		t.Fatal("a question before the media server lists the copy")
	}
	// The media server's scan lists both copies; no new report was made.
	files, _ := pr.api.cfg.Media.Files(context.Background())
	for _, r := range []fixqueue.Record{test, direct} {
		files = append(files, diagnose.File{ItemID: "i" + r.SourceID, SourceID: "copy-" + r.SourceID, Path: copyPath(r)})
	}
	pr.api.cfg.Media.Set(fakeLib{files}, "", "", "", SourceEnvironment)
	pr.api.testsListed(context.Background(), true)
	if open(test.ID) || open(direct.ID) {
		t.Fatal("the live listing was read again within its gap")
	}
	pr.api.listing.mu.Lock()
	pr.api.listing.liveAt = time.Time{}
	pr.api.listing.mu.Unlock()
	pr.api.TestsListed() // the stored report alone still does not list them
	if open(test.ID) {
		t.Fatal("the stored report listed a copy it does not have")
	}
	pr.api.testsListed(context.Background(), true)
	if !open(test.ID) || !open(direct.ID) {
		t.Fatalf("the media server lists both copies, yet: plan test %v, direct %v", open(test.ID), open(direct.ID))
	}
	// Playback of a copy only the media server's own listing has is matched
	// by that listing: the copy seen playing directly on the plan's device.
	mine := players.ID("tv-box", "TV App")
	if _, err := pr.db.UpdateDevice(pr.devID, store.DeviceChange{PlayerIDs: &[]string{mine}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().Add(time.Minute)
	direct1 := func(c time.Duration) diagnose.Observation {
		return diagnose.Observation{DeviceID: "tv-box", Device: "TV", Client: "TV App", ClientVersion: "1", ItemID: "i",
			SourceID: "copy-" + test.SourceID, Method: "DirectPlay", VideoDirect: true, AudioDirect: true,
			LastSeen: t0.Add(c), CheckIn: t0.Add(c), Position: c}
	}
	pr.api.canariesFromPlayback([]diagnose.Observation{direct1(0)})
	pr.api.canariesFromPlayback([]diagnose.Observation{direct1(time.Minute)})
	if s := pr.seenOf(t, test.PlanID); s["summary"] != plans.SeenCopyDirect {
		t.Fatalf("the copy played directly, known only from the live listing: %v", s)
	}
}

// A sighting plans did not count — dated before the copy was listed, as a
// watcher pass polled before the listing is — is not kept as told: the same
// outcome seen again later is recorded.
func TestASightingBeforeTheListingIsToldAgainLater(t *testing.T) {
	pr := newPlanRig(t, func(c *plans.Config) { c.ScanGated = true })
	mine := players.ID("tv-box", "TV App")
	if _, err := pr.db.UpdateDevice(pr.devID, store.DeviceChange{PlayerIDs: &[]string{mine}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := pr.testOf(t, "s-mel", "a", false)
	listing := Report{ID: "after-scan", CreatedAt: time.Now().Add(time.Hour), Results: []diagnose.Result{
		{File: diagnose.File{ItemID: "i", SourceID: rec.SourceID, Path: rec.ServerPath}},
		{File: diagnose.File{ItemID: "i", SourceID: "s-copy", Path: copyPath(rec)}}}}
	if err := pr.api.cfg.Reports.SaveReport(listing); err != nil {
		t.Fatal(err)
	}
	pr.api.TestsListed()
	converted := func(at time.Time) diagnose.Observation {
		return diagnose.Observation{DeviceID: "tv-box", Device: "TV", Client: "TV App", ClientVersion: "1", ItemID: "i",
			SourceID: "s-copy", Method: "Transcode", Reasons: []string{"VideoRangeTypeNotSupported"}, LastSeen: at}
	}
	pr.api.canariesFromPlayback([]diagnose.Observation{converted(time.Now().Add(-time.Hour))})
	if s := pr.seenOf(t, rec.PlanID); s["summary"] != plans.SeenNothing {
		t.Fatalf("a sighting from before the listing counted: %v", s)
	}
	pr.api.canariesFromPlayback([]diagnose.Observation{converted(time.Now().Add(time.Minute))})
	if s := pr.seenOf(t, rec.PlanID); s["summary"] != plans.SeenCopyConverted {
		t.Fatalf("the converted copy seen after the listing was not recorded: %v", s)
	}
}

// An SRT sidecar's test has its own route: the media server lists the .srt as
// an external subtitle of the original's own source, never as a source of its
// own. Its question opens once a listing shows that SRT with the original: a
// Spanish SRT that was beside the film already never opens it, nor does a
// report made after the publish while the media server has not scanned the
// film again. The original played directly on the plan's device after that is
// the test playing (support, not "the original played"); and the person's
// "played right" passes it.
func TestASidecarTestOpensOnTheNextListingOfTheFilm(t *testing.T) {
	pr := newPlanRig(t, func(c *plans.Config) { c.ScanGated, c.DefaultMode = true, "" })
	mine := players.ID("tv-box", "TV App")
	if _, err := pr.db.UpdateDevice(pr.devID, store.DeviceChange{PlayerIDs: &[]string{mine}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := pr.testOf(t, "s-mel", "a", false)
	// The test made an SRT beside the film instead of a copy.
	res := *rec.Result
	res.Sibling = rec.Result.Sibling[:strings.LastIndexAny(rec.Result.Sibling, `/\`)+1] + "Film.eng.srt"
	rec.Remedy, rec.Result, rec.FinishedAt = fixqueue.RemedySRTSidecar, &res, time.Now()
	if err := pr.db.SaveFix(rec); err != nil {
		t.Fatal(err)
	}
	report := func(id string, at time.Time, subs ...diagnose.Subtitle) {
		t.Helper()
		if err := pr.api.cfg.Reports.SaveReport(Report{ID: id, CreatedAt: at, Results: []diagnose.Result{
			{File: diagnose.File{ItemID: "i", SourceID: rec.SourceID, Path: rec.ServerPath, Subtitles: subs}}}}); err != nil {
			t.Fatal(err)
		}
	}
	ass := diagnose.Subtitle{Index: 2, Codec: "ass", Language: "eng"}
	spa := diagnose.Subtitle{Index: 4, Codec: "subrip", Language: "spa", External: true}
	srt := diagnose.Subtitle{Index: 5, Codec: "subrip", Language: "eng", External: true}

	// The Spanish SRT alone, before the publish and after it: no question.
	report("before", rec.FinishedAt.Add(-time.Minute), ass, spa)
	pr.api.TestsListed()
	report("not-scanned", time.Now().Add(time.Hour), ass, spa)
	pr.api.TestsListed()
	if q := pr.question(t, rec.PlanID); q != nil {
		t.Fatalf("a question before the film was listed with its SRT: %v", q)
	}
	report("after", time.Now().Add(2*time.Hour), ass, spa, srt)
	pr.api.TestsListed()
	q := pr.question(t, rec.PlanID)
	if q == nil || !strings.Contains(q["note"].(string), "has new subtitles to test on Living room TV") ||
		!strings.Contains(q["note"].(string), "“SRT, eng”") {
		t.Fatalf("the ready question: %v", q)
	}
	if s := pr.seenOf(t, rec.PlanID); s["sidecar"] != true || s["summary"] != plans.SeenNothing {
		t.Fatalf("seen at the listing: %v", s)
	}

	// The original plays directly on the plan's device: the test playing.
	t0 := time.Now().Add(3 * time.Hour)
	direct := func(c time.Duration) diagnose.Observation {
		return diagnose.Observation{DeviceID: "tv-box", Device: "TV", Client: "TV App", ClientVersion: "1", ItemID: "i",
			SourceID: rec.SourceID, Method: "DirectPlay", VideoDirect: true, AudioDirect: true,
			LastSeen: t0.Add(c), CheckIn: t0.Add(c), Position: c}
	}
	pr.api.canariesFromPlayback([]diagnose.Observation{direct(0)})
	pr.api.canariesFromPlayback([]diagnose.Observation{direct(time.Minute)})
	if s := pr.seenOf(t, rec.PlanID); s["summary"] != plans.SeenCopyDirect || s["original"] != nil ||
		!strings.Contains(s["words"].(string), "saw the film play directly") {
		t.Fatalf("the film played directly after the listing: %v", s)
	}
	if r := pr.fix(t, rec.ID); r.CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("playback passed a test: %+v", r)
	}
	if st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+rec.ID+"/confirm", "", "web", ""); st != 200 {
		t.Fatalf("confirm: %d %v", st, m)
	}
	if r := pr.fix(t, rec.ID); r.CanaryStatus() != fixqueue.CanaryPassed {
		t.Fatalf("after the answer: %+v", r)
	}
}

// The reject route on a test of a kind answers with the wrong decision it
// opened (the kind holds on the device), not a regression decision.
func TestRejectingAKindTestAnswersItsWrongDecision(t *testing.T) {
	pr := newPlanRig(t, func(c *plans.Config) { c.DefaultMode = "" })
	rec := pr.testOf(t, "s-mel", "a", false)
	st, m := call(t, "POST", pr.url+"/api/v1/fixes/"+rec.ID+"/reject", "", "web", "")
	if st != 200 || m["wrong_decision"] == nil || m["regression_decision"] != nil {
		t.Fatalf("reject: %d %v", st, m)
	}
	_, d := do(t, "GET", pr.url+"/api/v1/decisions/"+m["wrong_decision"].(string), "", "")
	if d["kind"] != plans.KindWrong || d["state"] != "open" {
		t.Fatalf("the wrong decision: %v", d)
	}
}

// A device chosen by its TV profile has no player bound: a direct play on the
// profile's app reaches the test, one on another app is only noted as seen
// elsewhere, and binding the player seen makes it the device's own.
func TestADeviceWithNoPlayerHearsItsProfilesApp(t *testing.T) {
	pr := newPlanRig(t, func(c *plans.Config) { c.ScanGated = true })
	for i := range pr.api.cfg.Profiles {
		pr.api.cfg.Profiles[i].MatchClients = []string{"TV App"}
	}
	mel := pr.testOf(t, "s-mel", "a", false)
	if err := pr.api.cfg.Reports.SaveReport(Report{ID: "after-scan", CreatedAt: time.Now().Add(time.Hour), Results: []diagnose.Result{
		{File: diagnose.File{ItemID: "i", SourceID: "s-copy", Path: copyPath(mel)}},
	}}); err != nil {
		t.Fatal(err)
	}
	pr.api.TestsListed()
	t0 := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	play := func(app string) {
		for _, at := range []time.Duration{0, 40 * time.Second} {
			pr.api.canariesFromPlayback([]diagnose.Observation{{DeviceID: "tv-box", Device: "TV", Client: app, ItemID: "i", SourceID: "s-copy",
				Method: "DirectPlay", VideoDirect: true, AudioDirect: true, LastSeen: t0.Add(at), Position: at, CheckIn: t0.Add(at)}})
		}
		pr.api.canariesFromPlayback(nil)
	}
	play("Phone app")
	s := pr.seenOf(t, mel.PlanID)
	if e, _ := s["elsewhere"].(map[string]any); s["direct"] != nil || e["player"] != "TV · Phone app" {
		t.Fatalf("another app: %v", s)
	}
	play("TV App")
	id := players.ID("tv-box", "TV App")
	s = pr.seenOf(t, mel.PlanID)
	if d, _ := s["direct"].(map[string]any); d["player_id"] != id {
		t.Fatalf("the profile's app did not reach the test: %v", s)
	}
	if err := pr.db.SaveClientProfile(players.ClientProfile{DeviceID: "tv-box", Device: "TV", Client: "TV App", Hash: "h", Profile: []byte("{}"),
		FirstSeen: t0, LastSeen: t0, Origin: players.OriginSession}); err != nil {
		t.Fatal(err)
	}
	pr.api.cfg.Players = pr.db
	counts := func() bool {
		h, err := pr.api.TestHears(pr.devID)
		if err != nil {
			t.Fatal(err)
		}
		return h(id)
	}
	if !counts() {
		t.Fatal("the player seen does not count")
	}
	other, err := pr.db.CreateDevice(store.Device{Name: "Other TV", ProfileID: pr.api.cfg.Profiles[0].ID, PlayerIDs: []string{id}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if counts() {
		t.Fatal("a player bound to another device counts")
	}
	if err := pr.db.DeleteDevice(other.ID); err != nil {
		t.Fatal(err)
	}
	mark := func(state string) {
		if err := pr.db.SaveConfirmation(players.Confirmation{ID: id, DeviceID: "tv-box", Client: "TV App", State: state, UpdatedAt: t0}); err != nil {
			t.Fatal(err)
		}
	}
	mark(players.StateNotMine)
	if counts() {
		t.Fatal("a player that is not the owner's counts")
	}
	mark(players.StateMine)
	for _, p := range []string{id, "another"} { // the second changes nothing
		if err := pr.api.BindSeenPlayer(pr.devID, p); err != nil {
			t.Fatal(err)
		}
	}
	if d, _ := pr.db.Device(pr.devID); len(d.PlayerIDs) != 1 || d.PlayerIDs[0] != id {
		t.Fatalf("bound %v", d.PlayerIDs)
	}
}
