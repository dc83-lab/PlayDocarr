package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// cardPrefs fails the save of the settings while broken.
type cardPrefs struct {
	PrefsStore
	broken bool
}

func (p *cardPrefs) SetSettings(kv map[string]string) error {
	if p.broken {
		return errors.New("disk I/O error")
	}
	return p.PrefsStore.SetSettings(kv)
}

type cardRig struct {
	bound []string // the apps bound to the device, when a test names them
	*planRig
	free  int64
	prefs *cardPrefs
	off   bool
	woken []bool // each Wake of the queue: whether the consent was saved by then
}

// wakeSpy is the queue that says when it is woken.
type wakeSpy struct {
	Fixer
	c *cardRig
}

func (w wakeSpy) Wake() {
	v, _ := w.c.prefs.Setting(SettingWork)
	w.c.woken = append(w.c.woken, strings.Contains(v, `"granted":true`))
	w.Fixer.Wake()
}

// cardFilms are the rig's films: three that one lossless fix helps, two that
// another does, and one of the first kind whose fix loses the enhancement layer.
// u1, had only when named, is in a second library that nobody answered for.
var cardFilms = map[string]int64{"m1": 1e9, "m2": 2e9, "m3": 3e9, "t1": 4e9, "t2": 5e9, "f1": 1e9, "u1": 1e9}

// newCardRig is an installation before its consent card: files analysed, the
// originals answered (keep both), no lossless consent. The films are sparse
// files of their sizes; free is what every filesystem has. only names the
// films to have (all of cardFilms).
func newCardRig(t *testing.T, only ...string) *cardRig {
	t.Helper()
	c := &cardRig{free: 1e12, prefs: &cardPrefs{PrefsStore: &memPrefs{m: map[string]string{}}}}
	c.planRig = newPlanRigWith(t, planRigSetup{change: func(cfg *Config, _ *store.Store) {
		cfg.Prefs = c.prefs
		cfg.Fixes = wakeSpy{cfg.Fixes, c}
		cfg.Disk = func(string) (fix.Disk, error) { return fix.Disk{Dev: 1, Free: c.free}, nil }
		var files []diagnose.File
		root := cfg.LibraryRoots[0]
		if slices.Contains(only, "u1") {
			more := filepath.Join(root, "more")
			if err := os.Mkdir(more, 0o755); err != nil {
				t.Fatal(err)
			}
			cfg.LibraryRoots = append(cfg.LibraryRoots, more)
		}
		for id, size := range cardFilms {
			if len(only) > 0 && !slices.Contains(only, id) || id == "u1" && !slices.Contains(only, id) {
				continue
			}
			f := diagnose.File{ItemID: "i" + id, SourceID: id, Title: "Film " + id, Size: size, Path: "/srv/media/" + id + ".mkv", Container: "mkv",
				Video: &diagnose.Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true}, Audio: []diagnose.Audio{{Codec: "ac3"}}}
			switch id[0] {
			case 'u':
				f.Path = "/srv/media/more/" + id + ".mkv"
			case 'f':
				f.Path = "/srv/media/fel " + id + ".mkv"
			case 't':
				f.Path, f.Container, f.Video = "/srv/media/"+id+".ts", "ts", &diagnose.Video{Codec: "hevc"}
			}
			local := filepath.Join(root, strings.TrimPrefix(f.Path, "/srv/media/"))
			if err := os.WriteFile(local, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(local, size); err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		cfg.Library = fakeLib{files}
	}}, func(pc *plans.Config) {
		pc.DefaultMode = ""
		clients := pc.BoundClients
		pc.BoundClients = func(id string) ([]string, error) {
			if len(c.bound) > 0 || clients == nil {
				return c.bound, nil
			}
			return clients(id)
		}
	})
	do(t, "POST", c.url+"/api/v1/analyses", "", `{"report_id":"`+c.repID+`"}`)
	n := len(cardFilms) - 1
	if len(only) > 0 {
		n = len(only)
	}
	waitDone(t, c.url, n)
	c.consent(t, false)
	return c
}

func (c *cardRig) consent(t *testing.T, on bool) {
	t.Helper()
	if st, m := call(t, "PUT", c.url+"/api/v1/settings/work", "", "web", fmt.Sprintf(`{"lossless_consent":{"granted":%v}}`, on)); st != 200 {
		t.Fatalf("consent %v: %d %v", on, st, m)
	}
}

func (c *cardRig) card(t *testing.T) map[string]any {
	t.Helper()
	st, m := call(t, "GET", c.url+"/api/v1/first-fix?device_id="+c.devID, c.viewer, "web", "")
	if st != 200 {
		t.Fatalf("the card: %d %v", st, m)
	}
	return m
}

func (c *cardRig) allow(t *testing.T, films ...string) (int, map[string]any) {
	t.Helper()
	return call(t, "POST", c.url+"/api/v1/first-fix", "", "web",
		string(mustJSON(map[string]any{"report_id": c.repID, "device_id": c.devID, "films": append([]string{}, films...)})))
}

// nothingAllowed fails if a refused card left anything behind.
func (c *cardRig) nothingAllowed(t *testing.T) {
	t.Helper()
	ws, _, err := c.api.WorkSettings()
	card, cerr := c.api.consentCard()
	if err != nil || cerr != nil || ws.LosslessConsent.Granted || card.AcceptedAt != nil {
		t.Errorf("consent %+v, card %+v, %v %v", ws.LosslessConsent, card, err, cerr)
	}
	recs, err := c.fixes.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.State != fixqueue.StateCancelled {
			t.Errorf("%s stays %s", r.SourceID, r.State)
		}
	}
}

func whyCodes(m map[string]any) []string {
	out := []string{}
	for _, x := range m["why_not"].([]any) {
		out = append(out, x.(map[string]any)["code"].(string))
	}
	return out
}

// cardFilmsOf is the card's film of each kind by the first letter of its id.
func cardFilmsOf(m map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, x := range m["films"].([]any) {
		f := x.(map[string]any)
		out[f["item_id"].(string)[:1]] = f
	}
	return out
}

// The card shows one film per kind and changes nothing; accepting it gives the
// consent and queues exactly the named films, once.
func TestFirstFixCardAllowsExactlyItsTests(t *testing.T) {
	c := newCardRig(t)
	m := c.card(t)
	films := cardFilmsOf(m)
	if m["allowed"] != false || m["accepted"] != "" || m["can_allow"] != true || len(whyCodes(m)) != 0 || m["report_id"] != c.repID ||
		len(films) != 2 || m["waiting_films"] != float64(3) || m["needs_approval_films"] != float64(1) || m["waves"] != false || m["starts_at"] == nil {
		t.Fatalf("the card: %v", m)
	}
	if films["m"]["item_id"] != "m1" || films["t"]["item_id"] != "t1" || films["m"]["needs_approval"] != false || films["m"]["loss"] != "" ||
		len(films["m"]["alternatives"].([]any)) != 2 {
		t.Errorf("the usual test films: %v", films)
	}
	if o := m["originals"].([]any); len(o) != 1 || o[0].(map[string]any)["choice"] != "keep_both" || o[0].(map[string]any)["answered"] != true {
		t.Errorf("originals: %v", o)
	}
	if ps, err := c.api.cfg.Plans.List("", 10, 0); err != nil || len(ps) != 0 {
		t.Fatalf("looking made a plan: %v %v", ps, err)
	}
	c.nothingAllowed(t)

	// Another film of a kind than the usual one.
	st, ans := c.allow(t, "m2", "t1")
	fixes, _ := ans["fixes"].([]any)
	if st != 200 || len(fixes) != 2 || ans["plan_id"] == nil {
		t.Fatalf("allow: %d %v", st, ans)
	}
	recs, _ := c.fixes.Records()
	var got []string
	for _, r := range recs {
		got = append(got, r.SourceID)
		if r.NoCanary || !r.OutsideWindow {
			t.Errorf("%s is not a test that may start now: %+v", r.SourceID, r)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"m2", "t1"}) {
		t.Errorf("queued %v", got)
	}
	p, err := c.api.cfg.Plans.Get(ans["plan_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	held := 0
	for _, it := range p.Items {
		if it.SourceID == "f1" {
			t.Error("the lossy film is in the plan")
		}
		if it.State == plans.ItemHeld {
			held++
		}
	}
	if held != 3 {
		t.Errorf("%d films wait for their test: %+v", held, p.Items)
	}
	ws, _, _ := c.api.WorkSettings()
	if !ws.LosslessConsent.Granted {
		t.Error("no consent was given")
	}
	if m := c.card(t); m["allowed"] != true || m["accepted"] != acceptedByCard {
		t.Errorf("after it: %v", m)
	}
	rows := auditOf(t, c.url, "POST /api/v1/first-fix")
	if len(rows) != 1 || !strings.Contains(fmt.Sprint(rows[0]), "lossless_consent") || !strings.Contains(fmt.Sprint(rows[0]), p.ID) {
		t.Errorf("audit: %v", rows)
	}
	if st, ans := c.allow(t, "m2", "t1"); st != 409 {
		t.Errorf("the same click again: %d %v", st, ans)
	}
	if recs, _ := c.fixes.Records(); len(recs) != 2 {
		t.Errorf("queued again: %d", len(recs))
	}
}

// The queue may look at the films between their queueing and the saved consent
// and then waits for it, so the accepted card wakes it, after the save.
func TestFirstFixWakesTheQueueOnceTheConsentIsSaved(t *testing.T) {
	c := newCardRig(t, "m1")
	if st, m := c.allow(t, "m1"); st != 200 {
		t.Fatalf("%d %v", st, m)
	}
	if !slices.Equal(c.woken, []bool{true}) {
		t.Fatalf("woken %v, want once with the consent saved", c.woken)
	}
}

// Every refusal has its code and leaves no consent and no queued film.
func TestFirstFixRefusalsLeaveNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(*testing.T, *cardRig)
		films  []string
		code   string
	}{
		"a lossy film":       {nil, []string{"m1", "f1"}, plans.RefuseTestNeedsApproval},
		"an unknown film":    {nil, []string{"m1", "nope"}, plans.RefuseTestNotEligible},
		"two of one kind":    {nil, []string{"m1", "m2"}, plans.RefuseTestNotEligible},
		"no film":            {nil, nil, firstNoFilms},
		"changed on the way": {func(t *testing.T, c *cardRig) { os.Truncate(filepath.Join(c.root, "t1.ts"), 7) }, []string{"m1", "t1"}, plans.RefuseTestNotEligible},
		"a newer report": {func(t *testing.T, c *cardRig) {
			do(t, "POST", c.url+"/api/v1/reports", "", `{"device_id":"`+c.devID+`"}`)
		}, []string{"m1"}, firstReportChanged},
		"no space": {func(t *testing.T, c *cardRig) { c.free = 52e9 }, []string{"m3", "t2"}, firstNoSpace},
		"originals not answered": {func(t *testing.T, c *cardRig) {
			c.prefs.PrefsStore.SetSettings(map[string]string{settingPlacementPrefix + c.root: ""})
		}, []string{"m1"}, firstOriginals},
		"the store fails": {func(t *testing.T, c *cardRig) { c.prefs.broken = true }, []string{"m1", "t1"}, "store_error"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCardRig(t)
			if tc.before != nil {
				tc.before(t, c)
			}
			st, m := c.allow(t, tc.films...)
			want := 409
			if tc.code == "store_error" {
				want = 500
			}
			if st != want || m["error"] != tc.code || m["message"] == "" {
				t.Errorf("got %d %v, want %d %s", st, m, want, tc.code)
			}
			if tc.code == firstNoSpace && (m["short_bytes"] == nil || m["short_bytes"].(float64) <= 0) {
				t.Errorf("no shortfall: %v", m)
			}
			c.nothingAllowed(t)
			if tc.code == "store_error" {
				// Nothing of the failed click is in the way of the next.
				c.prefs.broken = false
				if st, m := c.allow(t, "m1", "t1"); st != 200 {
					t.Errorf("again: %d %v", st, m)
				}
			}
		})
	}
	t.Run("not in person", func(t *testing.T) {
		c := newCardRig(t)
		body := fmt.Sprintf(`{"report_id":%q,"device_id":%q,"films":["m1"]}`, c.repID, c.devID)
		if st, m := call(t, "POST", c.url+"/api/v1/first-fix", "", "mcp", body); st != 403 || m["error"] != "person_only" {
			t.Errorf("mcp: %d %v", st, m)
		}
		for _, tok := range []string{c.bot, c.viewer} {
			if st, _ := call(t, "POST", c.url+"/api/v1/first-fix", tok, "web", body); st != 403 {
				t.Errorf("another token: %d", st)
			}
		}
		c.nothingAllowed(t)
	})
}

// A kind whose every fix loses something is shown, and is no part of the batch.
func TestFirstFixCardShowsALossyKindOnly(t *testing.T) {
	c := newCardRig(t, "f1", "t1")
	m := c.card(t)
	f := cardFilmsOf(m)["f"]
	if f == nil || f["needs_approval"] != true || f["loss"] == "" || m["needs_approval_films"] != float64(1) || m["need_bytes"] != float64(7e9) {
		t.Errorf("the card: %v", m)
	}
	c = newCardRig(t, "f1")
	if m := c.card(t); m["can_allow"] != false || !slices.Equal(whyCodes(m), []string{firstNoFilms}) {
		t.Errorf("only loss: %v", m)
	}
}

// Without room for the usual films the card takes smaller ones, and says what
// is short when none fits.
func TestFirstFixCardFitsTheFreeSpace(t *testing.T) {
	c := newCardRig(t)
	c.free = 40e9 // under the floor of 50 GB
	m := c.card(t)
	sp := m["space"].([]any)
	if m["can_allow"] != false || !slices.Equal(whyCodes(m), []string{firstNoSpace}) || len(sp) != 1 {
		t.Fatalf("under the floor: %v", m)
	}
	d := sp[0].(map[string]any)
	if d["short_bytes"].(float64) != d["need_bytes"].(float64)+10e9 || d["floor_bytes"] != float64(50e9) {
		t.Errorf("the shortfall: %v", d)
	}
	c.free = 60e9
	if m := c.card(t); m["can_allow"] != true || m["waves"] != true {
		t.Errorf("room for the tests alone: %v", m)
	}
}

// space of a batch on made-up filesystems.
func testSpace(ws work.Settings, floor int64, scratch string, disks map[string]fix.Disk) *cardSpace {
	s := &Server{cfg: Config{ScratchDir: scratch, Disk: func(p string) (fix.Disk, error) {
		d, ok := disks[p]
		if !ok {
			return d, errors.New("not mounted")
		}
		return d, nil
	}}}
	for p := range disks {
		if p != scratch {
			s.cfg.LibraryRoots = append(s.cfg.LibraryRoots, p)
		}
	}
	slices.Sort(s.cfg.LibraryRoots)
	c := s.newCardSpace(ws)
	for _, r := range s.cfg.LibraryRoots {
		c.floorAt(r, floor)
	}
	return c
}

// The choice of the batch by sizes: the usual films while they fit together,
// smaller ones in place of as few as needed, the smallest when nothing fits.
func TestFirstFixChoosesTheBatchBySpace(t *testing.T) {
	const gb = int64(1e9)
	ws := work.Defaults()
	ws.ScratchReserve = 2
	one := map[string]fix.Disk{"/a": {Dev: 1, Free: 100 * gb}, "/s": {Dev: 1, Free: 100 * gb}}
	type film struct {
		id   string
		root string
		gb   int64
	}
	for name, tc := range map[string]struct {
		disks map[string]fix.Disk
		floor int64
		kinds [][]film // the first is the usual one
		want  string
		short int64
		need  int64
		n     int // filesystems
	}{
		// One film: twice its size while it runs.
		"the usual fits": {one, 50 * gb, [][]film{{{"x", "/a", 25}, {"y", "/a", 5}}}, "x", 0, 50 * gb, 1},
		"a smaller one":  {one, 50 * gb, [][]film{{{"x", "/a", 26}, {"z", "/a", 9}, {"y", "/a", 5}}}, "y", 0, 10 * gb, 1},
		"none fits":      {one, 95 * gb, [][]film{{{"x", "/a", 26}, {"y", "/a", 5}}}, "y", 5 * gb, 10 * gb, 1},
		// The batch counts together: 15 + 15 copies + 15 working space.
		"each fits, both do not": {one, 60 * gb, [][]film{{{"x", "/a", 15}, {"y", "/a", 5}}, {{"v", "/a", 15}, {"w", "/a", 6}}}, "y v", 0, 35 * gb, 1},
		// Two libraries on one filesystem share its free space.
		"one filesystem": {map[string]fix.Disk{"/a": {Dev: 1, Free: 100 * gb}, "/b": {Dev: 1, Free: 100 * gb}, "/s": {Dev: 1, Free: 100 * gb}}, 50 * gb,
			[][]film{{{"x", "/a", 20}}, {{"v", "/b", 20}}}, "x v", 10 * gb, 60 * gb, 1},
		"two datasets of a pool": {map[string]fix.Disk{"/a": {Dev: 1, Free: 100 * gb}, "/b": {Dev: 2, Free: 100 * gb}, "/s": {Dev: 1, Free: 100 * gb}}, 50 * gb,
			[][]film{{{"x", "/a", 20}}, {{"v", "/b", 20}}}, "x v", 10 * gb, 60 * gb, 1},
		"two filesystems": {map[string]fix.Disk{"/a": {Dev: 1, Free: 100 * gb}, "/b": {Dev: 2, Free: 90 * gb}, "/s": {Dev: 1, Free: 100 * gb}}, 50 * gb,
			[][]film{{{"x", "/a", 20}}, {{"v", "/b", 20}}}, "x v", 0, 60 * gb, 2},
		"a small scratch disk": {map[string]fix.Disk{"/a": {Dev: 1, Free: 900 * gb}, "/s": {Dev: 3, Free: 8 * gb}}, 50 * gb,
			[][]film{{{"x", "/a", 20}, {"y", "/a", 9}}}, "y", 0, 9*gb + 7650*gb/1000, 2},
	} {
		t.Run(name, func(t *testing.T) {
			c := &firstCard{space: testSpace(ws, tc.floor, "/s", tc.disks)}
			for i, k := range tc.kinds {
				ck := cardKind{recipe: fix.Recipe(fmt.Sprint(i))}
				for _, f := range k {
					it := plans.Item{SourceID: f.id, Remedy: fixqueue.RemedyP7MELToP81, AnalysedSize: f.gb * gb}
					ck.films = append(ck.films, cardFilm{Item: it, root: f.root, need: c.space.needOf(it, f.root, fixqueue.History{})})
				}
				c.kinds = append(c.kinds, ck)
			}
			var ids []string
			batch := c.choose()
			for _, f := range batch {
				ids = append(ids, f.SourceID)
			}
			sp := c.space.of(batch)
			var need int64
			for _, d := range sp {
				need += d.NeedBytes
			}
			if got := strings.Join(ids, " "); got != tc.want || shortOf(sp) != tc.short || need != tc.need || len(sp) != tc.n {
				t.Errorf("chose %q, short %d, need %d on %d filesystems; want %q %d %d %d", got, shortOf(sp), need, len(sp), tc.want, tc.short, tc.need, tc.n)
			}
		})
	}
}

// What a purge consent covers, by when it and the lossless consent were given
// and whether the card is accepted. No combination covers more than its owner
// saw.
func TestPurgeConsentByTheCard(t *testing.T) {
	first := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) // the first start with the card
	old, later, last := first.Add(-48*time.Hour), first.Add(time.Hour), first.Add(2*time.Hour)
	for name, tc := range map[string]struct {
		lossless, purge, card *time.Time
		replace               bool
		undone, held, waits   bool
		since                 time.Time
	}{
		"nothing given":                             {nil, nil, nil, true, false, false, false, time.Time{}},
		"before: lossless only":                     {&old, nil, nil, true, false, false, false, time.Time{}},
		"before: purge only":                        {nil, &old, nil, false, false, false, true, time.Time{}},
		"before: both, keep both":                   {&old, &old, nil, false, true, false, false, old},
		"before: both, then replace chosen":         {&old, &old, nil, true, true, false, true, old},
		"before: lossless, purge given in 1.1":      {&old, &later, nil, true, false, false, true, time.Time{}},
		"before: purge, lossless in Settings":       {&later, &old, nil, false, false, false, true, time.Time{}},
		"new: originals answered, no card":          {nil, &later, nil, true, false, false, true, time.Time{}},
		"new: lossless in Settings, no card":        {&later, &later, nil, true, false, false, true, time.Time{}},
		"new: the card":                             {&last, &later, &last, true, true, true, false, last},
		"before: both, then the card":               {&old, &old, &later, true, true, true, false, later},
		"the card, purge later":                     {&later, &last, &later, true, true, true, false, last},
		"the card, consent withdrawn":               {nil, &later, &last, true, false, false, true, time.Time{}},
		"the card, consent given again in Settings": {&last, &later, &later, true, false, false, true, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			c := consentCard{Since: first, BeforeCard: strings.HasPrefix(name, "before:") && tc.lossless != nil && !tc.lossless.After(first), AcceptedAt: tc.card}
			ws, ps := work.Defaults(), placement.Defaults()
			ws.LosslessConsent = work.Consent{Granted: tc.lossless != nil, At: tc.lossless}
			ps.AutoPurge, ps.AutoPurgeSince, ps.Preset = tc.purge != nil, tc.purge, placement.SideBySide
			if tc.replace {
				ps.Preset = placement.WaitOneLink
			}
			got := c.purgeConsent(ws, ps)
			if got.UndoneCopies != tc.undone || got.HeldOriginals != tc.held || !got.Since.Equal(tc.since) || c.deleteWaits(ws, ps) != tc.waits {
				t.Errorf("got %+v, waits %v; want %+v", got, c.deleteWaits(ws, ps), tc)
			}
		})
	}
}

// The first start with the card records once whether the consent was there.
func TestTheFirstStartRecordsAnEarlierConsent(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ws := work.Defaults()
	ws.LosslessConsent = work.Consent{Granted: true, At: &at}
	p := &memPrefs{m: map[string]string{SettingWork: string(mustJSON(ws))}}
	s := New(Config{Prefs: p})
	c, err := s.consentCard()
	if err != nil || !c.BeforeCard || c.accepted(ws) != acceptedBefore {
		t.Fatalf("an old installation: %+v %v", c, err)
	}
	fresh := &memPrefs{m: map[string]string{}}
	New(Config{Prefs: fresh})
	fresh.SetSettings(map[string]string{SettingWork: string(mustJSON(ws))})
	s = New(Config{Prefs: fresh}) // restarted after a consent given in Settings
	if c, err := s.consentCard(); err != nil || c.BeforeCard || c.accepted(ws) != "" {
		t.Errorf("a new installation: %+v %v", c, err)
	}
	broken := New(Config{Prefs: &cardPrefs{PrefsStore: &memPrefs{m: map[string]string{SettingWork: string(mustJSON(ws))}}, broken: true}})
	ps := placement.Defaults()
	ps.AutoPurge, ps.AutoPurgeSince = true, &at
	if got := broken.PurgeConsent(ps); got.UndoneCopies || got.HeldOriginals {
		t.Errorf("not recorded, yet it deletes: %+v", got)
	}
}

// With the lossless consent given earlier and no film left to test, the card
// can still be accepted for what it says about the originals.
func TestFirstFixCardWithNothingToTest(t *testing.T) {
	c := newCardRig(t)
	c.consent(t, true)
	if st, m := c.allow(t); st != 409 || m["error"] != firstNoFilms {
		t.Fatalf("test films are left: %d %v", st, m)
	}
	if _, _, err := c.api.cfg.Plans.Propose(context.Background(), plans.ProposeRequest{
		BuildRequest: plans.BuildRequest{Device: c.devID, ReportID: c.repID}, Mode: plans.ModeTestFirst, By: plans.Actor{Role: plans.RoleOwner}}); err != nil {
		t.Fatal(err)
	}
	m := c.card(t)
	if m["can_allow"] != true || m["starts_at"] != nil || m["accepted"] != "" {
		t.Fatalf("every film is in a plan: %v", m)
	}
	if st, m := c.allow(t); st != 200 || len(m["fixes"].([]any)) != 0 {
		t.Fatalf("accept: %d %v", st, m)
	}
	if m := c.card(t); m["accepted"] != acceptedByCard || m["allowed"] != true || m["can_allow"] != false {
		t.Errorf("after it: %v", m)
	}
}

// A library nobody answered for only reports: its films are left out, and the
// answered library's tests go on. Alone, it is what the card asks about.
func TestFirstFixCardLeavesOutAnUnansweredLibrary(t *testing.T) {
	c := newCardRig(t, "t1", "u1")
	m := c.card(t)
	if m["can_allow"] != true || len(cardFilmsOf(m)) != 1 || cardFilmsOf(m)["t"] == nil || len(m["originals"].([]any)) != 2 {
		t.Fatalf("the card: %v", m)
	}
	if st, m := c.allow(t, "u1"); st != 409 {
		t.Fatalf("a film of the unanswered library: %d %v", st, m)
	}
	c.nothingAllowed(t)
	if st, m := c.allow(t, "t1"); st != 200 {
		t.Fatalf("the answered library's film: %d %v", st, m)
	}

	c = newCardRig(t, "u1")
	if m := c.card(t); m["can_allow"] != false || !slices.Equal(whyCodes(m), []string{firstOriginals}) {
		t.Errorf("only an unanswered library: %v", m)
	}
}

// Accepting the card lets every library's purge consent act, so a library that
// waits for it is on the card with no film to test there.
func TestFirstFixCardShowsEveryLibraryThatWaits(t *testing.T) {
	c := newCardRig(t, "t1")
	other := t.TempDir()
	c.api.cfg.LibraryRoots = append(slices.Clone(c.api.cfg.LibraryRoots), other)
	if m := c.card(t); len(m["originals"].([]any)) != 1 {
		t.Fatalf("a library that waits for nothing: %v", m["originals"])
	}
	if st, m := call(t, "PUT", c.url+"/api/v1/settings/placement/"+LibraryID(other), "", "web", `{"preset":"side_by_side","auto_purge":true}`); st != 200 || m["delete_waits"] != true || m["undone_copies_purge"] != false {
		t.Fatalf("save: %d %v", st, m)
	}
	os := c.card(t)["originals"].([]any)
	if len(os) != 2 || os[1].(map[string]any)["root"] != other || os[1].(map[string]any)["delete_waits"] != true || os[1].(map[string]any)["auto_purge"] != true {
		t.Errorf("the waiting library is not shown: %v", os)
	}
}

// A library that cannot be read stops only the films that are in it.
func TestCardSpaceAsksOnlyAboutTheBatch(t *testing.T) {
	c := testSpace(work.Defaults(), 0, "/s", map[string]fix.Disk{"/a": {Dev: 1, Free: 1e12}, "/s": {Dev: 1, Free: 1e12}})
	c.unread["/b"] = "/b: not mounted"
	a, b := []cardFilm{{root: "/a"}}, []cardFilm{{root: "/a"}, {root: "/b"}}
	if c.unknown(a) != "" || !c.fits(a) || c.unknown(b) == "" || c.fits(b) {
		t.Errorf("a %q %v, with b %q %v", c.unknown(a), c.fits(a), c.unknown(b), c.fits(b))
	}
	c.unread["/s"] = "/s: not mounted"
	if c.unknown(a) == "" {
		t.Error("the unreadable scratch folder is not said")
	}
}

// Only films whose copy would take the original's name are counted for a
// replace: a remux's copy always stays beside its original.
func TestOriginalsSeedingLeavesOutKeepBothFixes(t *testing.T) {
	c := newCardRig(t, "m1", "t1")
	if st, m := call(t, "GET", c.url+"/api/v1/settings/originals/"+LibraryID(c.root)+"/seeding", "", "web", ""); st != 200 || m["films"] != 1.0 {
		t.Errorf("%d %v", st, m)
	}
}
