package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

const answerPath = "/settings/replace"

// One yes saves everything a replacing library needs, on a pool too, and one
// no takes all of it back.
func TestOneAnswerSavesEverything(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films", "/library/series")
	r.probe("/library/films", fullCaps)
	r.probe("/library/series", poolProbe(""))

	code, m := r.call("GET", answerPath, "")
	if code != 200 || m["answer"] != "" || m["undo_days"] != 14.0 || m["ask_torrents"] != true {
		t.Fatalf("before: %d %v", code, m)
	}
	code, m = r.call("PUT", answerPath, `{"answer":"yes"}`)
	if code != 409 || m["error"] != replaceAskTorrents {
		t.Fatalf("nothing tells about torrents: %d %v", code, m)
	}
	if _, m = r.call("GET", answerPath, ""); m["answer"] != "" {
		t.Fatalf("a refused answer was saved: %v", m)
	}
	code, m = r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false}`)
	if code != 200 || m["answer"] != answerYes {
		t.Fatalf("yes: %d %v", code, m)
	}
	for root, pool := range map[string]bool{"/library/films": false, "/library/series": true} {
		ps, _, err := r.api.PlacementSettings(root)
		if err != nil || ps.Preset != placement.WaitOneLink || !ps.AutoPurge || ps.RetentionDays != 14 || ps.MemberDiskReplace != pool {
			t.Errorf("%s: %+v, %v", root, ps, err)
		}
		if c := r.api.PurgeConsent(ps); !c.HeldOriginals {
			t.Errorf("%s: the yes does not cover its originals: %+v", root, c)
		}
	}
	if ws, _, _ := r.api.WorkSettings(); !ws.LosslessConsent.Granted {
		t.Error("no lossless consent")
	}

	if code, m = r.call("PUT", answerPath, `{"answer":"no"}`); code != 200 || m["answer"] != answerNo {
		t.Fatalf("no: %d %v", code, m)
	}
	for _, root := range []string{"/library/films", "/library/series"} {
		ps, _, _ := r.api.PlacementSettings(root)
		if ps.Preset != placement.ReportOnly || ps.AutoPurge || r.api.PurgeConsent(ps) != (fixqueue.PurgeConsent{}) {
			t.Errorf("%s after no: %+v", root, ps)
		}
	}
	if ws, _, _ := r.api.WorkSettings(); ws.LosslessConsent.Granted {
		t.Error("the lossless consent stays after no")
	}
	r.restart()
	if _, m = r.call("GET", answerPath, ""); m["answer"] != answerNo {
		t.Fatalf("after a restart: %v", m)
	}
}

// A library that cannot replace stays as it was and says why; when none can,
// nothing is saved.
func TestAnswerWhereALibraryCannotReplace(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films", "/library/old")
	r.probe("/library/films", fullCaps)
	r.probe("/library/old", linkOnly)
	code, m := r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false}`)
	if code != 200 || m["answer"] != answerYes {
		t.Fatalf("%d %v", code, m)
	}
	old := m["libraries"].([]any)[1].(map[string]any)
	if old["blocked"] != blockedFilesystem || old["why"] == "" || old["choice"] != placement.NotFixing {
		t.Errorf("the other library: %v", old)
	}

	r = newPrefsRig(t, "/library/old")
	r.probe("/library/old", linkOnly)
	code, m = r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false}`)
	if code != 409 || m["error"] != replaceNowhere || strings.Contains(m["message"].(string), "_") {
		t.Fatalf("%d %v", code, m)
	}
	if ws, saved, _ := r.api.WorkSettings(); saved || ws.LosslessConsent.Granted {
		t.Error("a refused yes left a consent")
	}
}

// Settings made one library at a time in an earlier version keep their meaning.
func TestAnswerReadsEarlierSettings(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/a", "/library/b")
	r.probe("/library/a", fullCaps)
	r.probe("/library/b", fullCaps)
	r.call("PUT", "/settings/originals/"+LibraryID("/library/a"), `{"choice":"replace","keep_original_days":3,"shared_path":false}`)
	// Without the lossless consent nothing runs, so it is no yes: the question is asked.
	if _, m := r.call("GET", answerPath, ""); m["answer"] != "" {
		t.Fatalf("a choice without the consent: %v", m)
	}
	r.call("PUT", "/settings/work", `{"lossless_consent":{"granted":true}}`)
	if err := r.api.saveDoc(settingConsentCard, consentCard{Since: time.Now().Add(time.Hour), BeforeCard: true}); err != nil { // given in that version
		t.Fatal(err)
	}
	if _, m := r.call("GET", answerPath, ""); m["answer"] != answerCustom {
		t.Fatalf("one of two replaces: %v", m)
	}
	r.call("PUT", "/settings/originals/"+LibraryID("/library/b"), `{"choice":"replace","keep_original_days":3,"shared_path":false}`)
	_, m := r.call("GET", answerPath, "")
	if m["answer"] != answerYes || m["undo_days"] != 3.0 {
		t.Fatalf("both replace: %v", m)
	}
	// It was never asked the one question, so nothing starts by itself.
	if a, _ := r.api.replaceAnswer(); a.Answer != "" {
		t.Fatalf("an answer nobody gave: %+v", a)
	}
}

// After the yes the service queues the usual test films by itself, once, never
// the lossy one, and a no in between starts nothing.
func TestAYesStartsTheTestFilmsByItself(t *testing.T) {
	c := newCardRig(t)
	ctx := context.Background()
	if at := c.api.answerTurn(ctx); at.Stage != runOff {
		t.Fatalf("before any answer: %+v", at)
	}
	c.sayYes(t)
	if at := c.api.answerTurn(ctx); at.Stage != runGoing {
		t.Fatalf("after the yes: %+v", at)
	}
	want := []string{"m1", "t1"}
	if got := c.queued(t); !slices.Equal(got, want) {
		t.Fatalf("queued %v, want %v", got, want)
	}
	c.api.answerTurn(ctx)
	if got := c.queued(t); !slices.Equal(got, want) {
		t.Fatalf("a second look queued more: %v", got)
	}
	open, _ := c.api.cfg.Plans.List("", 0, 0)
	for _, p := range open {
		for _, it := range p.Items {
			if it.SourceID == "f1" {
				t.Error("the lossy film is in a plan")
			}
		}
	}
}

func TestAYesWaitsForRoom(t *testing.T) {
	c := newCardRig(t)
	c.free = 1e9
	c.sayYes(t)
	if at := c.api.answerTurn(context.Background()); at.Stage != runBlocked || at.Code != firstNoSpace || at.Message == "" {
		t.Fatalf("%+v", at)
	}
	if got := c.queued(t); len(got) != 0 {
		t.Fatalf("queued %v", got)
	}
}

// sayYes is the stored outcome of a yes in a library the rig keeps on "keep
// both": what the runner does next does not depend on the placement.
func (c *cardRig) sayYes(t *testing.T) {
	t.Helper()
	if err := c.api.acceptCard("", ""); err != nil {
		t.Fatal(err)
	}
	if err := c.api.saveDoc(settingReplaceAnswer, replaceAnswer{Answer: answerYes, At: c.api.now().UTC()}); err != nil {
		t.Fatal(err)
	}
}

func (c *cardRig) queued(t *testing.T) []string {
	t.Helper()
	recs, err := c.fixes.Records()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		out = append(out, r.SourceID)
	}
	slices.Sort(out)
	return out
}

// expiredFixer has held originals from before whose undo time is over.
type expiredFixer struct{ Fixer }

func (expiredFixer) PurgePlan() ([]purge.Candidate, error) {
	return []purge.Candidate{
		{Kind: swap.PurgeHeldOriginal, State: purge.Eligible, Size: 40e9},
		{Kind: swap.PurgeHeldOriginal, State: purge.Eligible, Size: 10e9},
		{Kind: swap.PurgeHeldOriginal, State: purge.Waiting, Size: 5e9},
		{Kind: swap.PurgeUndoneCopy, State: purge.Eligible, Size: 5e9},
	}, nil
}
func (expiredFixer) Wake() {}

// A renewed yes that would let old originals go at once is saved only by
// someone who was told how many.
func TestARenewedYesTellsWhatGoesAtOnce(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films")
	r.probe("/library/films", fullCaps)
	r.api.cfg.Fixes = expiredFixer{}
	_, m := r.call("GET", answerPath, "")
	if e := sub(m, "expired"); e["count"] != 2.0 || e["bytes"] != 50e9 {
		t.Fatalf("shown: %v", m)
	}
	code, m := r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false}`)
	if code != 409 || m["error"] != replaceExpired || sub(m, "expired")["count"] != 2.0 {
		t.Fatalf("not told: %d %v", code, m)
	}
	if ps, _, _ := r.api.PlacementSettings("/library/films"); ps.AutoPurge {
		t.Fatal("the refused yes gave the consent to delete")
	}
	if code, m = r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false,"expired_shown":2}`); code != 200 {
		t.Fatalf("told: %d %v", code, m)
	}
}

// A film whose fix failed is not taken again by itself, and after two failures
// of a kind the service stops and says so.
func TestAYesDoesNotRetryAFailedFilm(t *testing.T) {
	c := newCardRig(t, "m1", "m2", "m3")
	c.sayYes(t)
	card, err := c.api.firstCard(context.Background(), c.devID)
	if err != nil || len(card.kinds) != 1 {
		t.Fatalf("%v %+v", err, card)
	}
	since := c.api.now().UTC()
	remedy := card.kinds[0].films[0].Remedy
	rec := func(id string) fixqueue.Record {
		return fixqueue.Record{ID: "x" + id, SourceID: id, Remedy: remedy, State: fixqueue.StateFailed, QueuedAt: since.Add(time.Second)}
	}
	c.api.cfg.Fixes = triedFixer{c.api.cfg.Fixes, []fixqueue.Record{rec("m1")}}
	if n, err := c.api.dropTried(card, since); err != nil || n != 0 || len(card.kinds) != 1 || len(card.kinds[0].films) != 2 {
		t.Fatalf("after one failure: stuck %d, %+v", n, card.kinds)
	}
	c.api.cfg.Fixes = triedFixer{c.api.cfg.Fixes, []fixqueue.Record{rec("m1"), rec("m2")}}
	if n, err := c.api.dropTried(card, since); err != nil || n != 1 || len(card.kinds) != 0 {
		t.Fatalf("after two: stuck %d, %+v", n, card.kinds)
	}
}

type triedFixer struct {
	Fixer
	recs []fixqueue.Record
}

func (f triedFixer) Records() ([]fixqueue.Record, error) { return f.recs, nil }

// After a person's Stop the service queues nothing by itself until the next yes.
func TestStopPausesTheYes(t *testing.T) {
	c := newCardRig(t)
	ctx := context.Background()
	if c.api.YesStands(c.devID, 1) {
		t.Fatal("a yes stands before any answer")
	}
	c.sayYes(t)
	c.api.answerTurn(ctx)
	if !c.api.YesStands(c.devID, 1) || c.api.YesStands("another", 1) {
		t.Fatal("the yes covers the default device and no other")
	}
	if ws, _, _ := c.api.WorkSettings(); ws.NightlyLimitBytes <= 0 || c.api.YesStands(c.devID, ws.NightlyLimitBytes+1) {
		t.Fatal("a film above the nightly limit follows unasked")
	}
	if st, m := call(t, "DELETE", c.url+"/api/v1/fixes/queue", "", "web", ""); st != 200 {
		t.Fatalf("stop: %d %v", st, m)
	}
	before := c.queued(t)
	if at := c.api.answerTurn(ctx); at.Stage != runPaused {
		t.Fatalf("after Stop: %+v", at)
	}
	if c.api.YesStands(c.devID, 1) {
		t.Fatal("the yes stands after Stop")
	}
	if got := c.queued(t); !slices.Equal(got, before) {
		t.Fatalf("queued after Stop: %v, before %v", got, before)
	}
	if st, m := call(t, "POST", c.url+"/api/v1/settings/replace/run", "", "mcp", ""); st != 403 || m["error"] != "person_only" {
		t.Fatalf("an agent goes on: %d %v", st, m)
	}
	root := c.api.libraryRoots()[0]
	was, _, _ := c.api.PlacementSettings(root)
	if st, m := call(t, "POST", c.url+"/api/v1/settings/replace/run", "", "web", ""); st != 200 {
		t.Fatalf("go on: %d %v", st, m)
	}
	if at := c.api.AnswerRunNow(); at.Stage == runPaused {
		t.Fatalf("the page still reads %+v", at)
	}
	if now, _, _ := c.api.PlacementSettings(root); !reflect.DeepEqual(now, was) {
		t.Fatalf("going on changed the library: %+v, was %+v", now, was)
	}
	if at := c.api.answerTurn(ctx); at.Stage == runPaused || at.Stage == runOff || len(c.queued(t)) <= len(before) {
		t.Fatalf("after going on: %+v, queued %v", at, c.queued(t))
	}
}

// The films of a plan a person cancelled are theirs to start again.
func TestACancelledPlanIsNotMadeAgain(t *testing.T) {
	c := newCardRig(t, "m1", "m2", "m3")
	ctx := context.Background()
	c.sayYes(t)
	c.api.answerTurn(ctx)
	open, err := c.api.cfg.Plans.List("", 0, 0)
	if err != nil || len(open) != 1 {
		t.Fatalf("%v %+v", err, open)
	}
	if _, err := c.api.cfg.Plans.Cancel(open[0].ID, plans.Actor{Role: plans.RoleOwner}); err != nil {
		t.Fatal(err)
	}
	c.api.answerTurn(ctx)
	if all, _ := c.api.cfg.Plans.List("", 0, 0); len(all) != 1 {
		t.Fatalf("%d plans after the cancelled one", len(all)-1)
	}
}

// Films of a kind the device confirmed are planned only where the library takes
// them, and only as many as tonight's limit still takes, so that no plan waits
// for a person.
func TestConfirmedFilmsFollowByThemselves(t *testing.T) {
	c := newCardRig(t, "m1", "m2", "m3", "u1")
	ctx := context.Background()
	c.sayYes(t)
	card, err := c.api.firstCard(ctx, c.devID)
	if err != nil || len(card.kinds) != 1 {
		t.Fatalf("%v %+v", err, card)
	}
	c.bound = []string{"TV App"}
	if _, err := c.api.cfg.Plans.SetKind(plans.Actor{Role: plans.RoleOwner}, plans.KindChange{DeviceID: c.devID, Recipe: card.kinds[0].recipe,
		State: plans.KindConfirmed, How: plans.HowSeenDirect}); err != nil {
		t.Fatal(err)
	}
	if card, err = c.api.firstCard(ctx, c.devID); err != nil {
		t.Fatal(err)
	}
	var ids []string
	var bytes int64
	for _, it := range card.confirmed {
		ids, bytes = append(ids, it.SourceID), bytes+it.Size
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"m1", "m2", "m3"}) {
		t.Fatalf("confirmed %v: the library nobody answered for must stay out", ids)
	}
	ws, _, _ := c.api.WorkSettings()
	ws.NightlyLimitBytes = bytes - 1
	still := func() error { return nil }
	dev, _, _ := c.api.defaultDevice()
	if err := c.api.queueConfirmed(ctx, dev, ws, card.confirmed, still); err != nil {
		t.Fatal(err)
	}
	all, _ := c.api.cfg.Plans.List("", 0, 0)
	if len(all) != 1 || len(all[0].Items) != 2 || all[0].State == plans.StateProposed {
		t.Fatalf("%+v", all)
	}
	// A yes taken back while they were being queued leaves nothing.
	if err := c.api.queueConfirmed(ctx, dev, work.Settings{}, card.confirmed, func() error { return errors.New("changed") }); err == nil {
		t.Fatal("no error")
	}
	if left, _ := c.api.cfg.Plans.List("", 0, 0); len(left) != 1 {
		t.Fatalf("%d plans: a no before queueing makes none", len(left))
	}
}

// A film whose queueing was rolled back stays the service's to try; one whose
// plan a person cancelled does not.
func TestARolledBackFilmIsTriedAgain(t *testing.T) {
	c := newCardRig(t, "m1", "m2")
	c.sayYes(t)
	card, err := c.api.firstCard(context.Background(), c.devID)
	if err != nil {
		t.Fatal(err)
	}
	films, now := card.kinds[0].films, c.api.now().UTC().Add(time.Second)
	free := films[0].SourceID
	var recs []fixqueue.Record
	for i, why := range []string{plans.RolledBack, "its plan was cancelled"} {
		recs = append(recs, fixqueue.Record{ID: "x" + films[i].SourceID, SourceID: films[i].SourceID, Remedy: films[i].Remedy,
			State: fixqueue.StateCancelled, Reason: why, QueuedAt: now})
	}
	c.api.cfg.Fixes = triedFixer{c.api.cfg.Fixes, recs}
	if _, err := c.api.dropTried(card, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if left := card.kinds[0].films; len(left) != 1 || left[0].SourceID != free {
		t.Fatalf("left %+v, want only %s", left, free)
	}
}

// A film of a confirmed kind in a library nobody answered for needs no test, so
// it does not hold the card back.
func TestAConfirmedFilmDoesNotHoldTheCard(t *testing.T) {
	c := newCardRig(t, "u1")
	if codes := whyCodes(c.card(t)); !slices.Contains(codes, firstOriginals) {
		t.Fatalf("before: %v", codes)
	}
	c.bound = []string{"TV App"}
	if _, err := c.api.cfg.Plans.SetKind(plans.Actor{Role: plans.RoleOwner}, plans.KindChange{DeviceID: c.devID, Recipe: fix.RecipeP7ToP81,
		State: plans.KindConfirmed, How: plans.HowSeenDirect}); err != nil {
		t.Fatal(err)
	}
	if codes := whyCodes(c.card(t)); slices.Contains(codes, firstOriginals) {
		t.Fatalf("after: %v", codes)
	}
}

// Two failures stop a confirmed kind too.
func TestTwoFailuresStopAConfirmedKind(t *testing.T) {
	c := newCardRig(t, "m1", "m2", "m3")
	c.sayYes(t)
	card, err := c.api.firstCard(context.Background(), c.devID)
	if err != nil {
		t.Fatal(err)
	}
	films := card.kinds[0].films
	card.kinds, card.confirmed = nil, []plans.Item{films[0].Item, films[1].Item, films[2].Item}
	since := c.api.now().UTC()
	var recs []fixqueue.Record
	for _, f := range films[:2] {
		recs = append(recs, fixqueue.Record{ID: "x" + f.SourceID, SourceID: f.SourceID, Remedy: f.Remedy, State: fixqueue.StateFailed, QueuedAt: since})
	}
	c.api.cfg.Fixes = triedFixer{c.api.cfg.Fixes, recs}
	if n, err := c.api.dropTried(card, since); err != nil || n != 1 || len(card.confirmed) != 0 {
		t.Fatalf("stuck %d, left %+v, %v", n, card.confirmed, err)
	}
}

// The undo time shown is the shortest one a yes would act by.
func TestTheShortestUndoTimeIsShown(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films", "/library/series")
	r.probe("/library/films", fullCaps)
	r.probe("/library/series", fullCaps)
	if code, m := r.call("PUT", "/settings/placement/"+LibraryID("/library/films"), `{"retention_days":3}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	if _, m := r.call("GET", answerPath, ""); m["undo_days"] != 3.0 {
		t.Fatalf("shown: %v", m)
	}
	if code, m := r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false}`); code != 200 || m["undo_days"] != 3.0 {
		t.Fatalf("after the yes: %d %v", code, m)
	}
}

// The torrent question is left out only when every film shows where it came from.
func TestTorrentsAreAskedUnlessEveryFilmShowsItsOrigin(t *testing.T) {
	openGate(t)
	root, downloads := t.TempDir(), t.TempDir()
	write := func(p string) {
		t.Helper()
		if err := os.WriteFile(p, []byte("film"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(downloads, "a.mkv"))
	if err := os.Link(filepath.Join(downloads, "a.mkv"), filepath.Join(root, "a.mkv")); err != nil {
		t.Skip(err)
	}
	r := newPrefsRig(t, root)
	if !r.api.torrentsElsewhere(root, Connections{}, true) {
		t.Error("a library of linked files is asked about")
	}
	write(filepath.Join(root, "notes.txt"))
	if !r.api.torrentsElsewhere(root, Connections{}, true) {
		t.Error("a text file counts as a film")
	}
	write(filepath.Join(root, "b.mkv"))
	if !r.api.torrentsElsewhere(root, Connections{}, false) {
		t.Error("the page looks through the library every time")
	}
	if r.api.torrentsElsewhere(root, Connections{}, true) {
		t.Error("one linked file clears a film that may seed from here")
	}
	q := &QBitConnection{URL: "http://qbit", HoldWhileSeeding: true}
	if !r.api.torrentsElsewhere(root, Connections{QBittorrent: q}, true) {
		t.Error("a qBittorrent that is asked film by film")
	}
	q.HoldWhileSeeding = false
	if r.api.torrentsElsewhere(root, Connections{QBittorrent: q}, true) {
		t.Error("a qBittorrent that is not asked says nothing")
	}
	if r.api.torrentsElsewhere(t.TempDir(), Connections{}, true) {
		t.Error("an empty library shows nothing")
	}
}

// Without library folders the service only reports: a no is kept.
func TestANoWithoutLibraryFolders(t *testing.T) {
	r := newPrefsRig(t)
	if code, m := r.call("PUT", answerPath, `{"answer":"no"}`); code != 200 || m["answer"] != answerNo {
		t.Fatalf("%d %v", code, m)
	}
}

// A yes that gives a library the consent to delete anew tells what goes at
// once, also where the libraries replace already.
func TestAYesOverReplacingLibrariesStillTells(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films")
	r.probe("/library/films", fullCaps)
	if code, m := r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	r.api.cfg.Fixes = expiredFixer{}
	if _, m := r.call("GET", answerPath, ""); sub(m, "expired")["count"] != 0.0 {
		t.Fatalf("it may delete already: %v", m)
	}
	r.call("PUT", "/settings/placement/"+LibraryID("/library/films"), `{"auto_purge":false}`)
	if _, m := r.call("GET", answerPath, ""); sub(m, "expired")["count"] != 2.0 {
		t.Fatalf("shown: %v", m)
	}
}

// OriginalsPaused holds after a no, not where a library was told to replace since.
func TestOriginalsArePausedAfterANo(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films")
	only, rep := placement.Defaults(), placement.Settings{Preset: placement.WaitOneLink}
	if r.api.OriginalsPaused(only) {
		t.Error("paused before any answer")
	}
	r.call("PUT", answerPath, `{"answer":"no"}`)
	if !r.api.OriginalsPaused(only) || r.api.OriginalsPaused(rep) {
		t.Error("after a no")
	}
}

// Going on after Stop starts what Stop ended, and nothing a person undid or
// that failed by itself since the yes.
func TestGoingOnLeavesUndoneAndFailedFilms(t *testing.T) {
	c := newCardRig(t, "m1", "m2", "m3")
	c.sayYes(t)
	card, err := c.api.firstCard(context.Background(), c.devID)
	if err != nil {
		t.Fatal(err)
	}
	films, now := card.kinds[0].films, c.api.now().UTC().Add(time.Second)
	rec := func(i int, state fixqueue.State, why string) fixqueue.Record {
		return fixqueue.Record{ID: "x" + films[i].SourceID, SourceID: films[i].SourceID, Remedy: films[i].Remedy, State: state, Error: why, QueuedAt: now}
	}
	stopped := films[2].SourceID
	c.api.cfg.Fixes = triedFixer{c.api.cfg.Fixes, []fixqueue.Record{rec(0, fixqueue.StateUndone, ""), rec(1, fixqueue.StateFailed, "broken"),
		rec(2, fixqueue.StateFailed, fixqueue.StoppedByPerson)}}
	if err := c.api.pauseAnswer(); err != nil {
		t.Fatal(err)
	}
	if st, m := call(t, "POST", c.url+"/api/v1/settings/replace/run", "", "web", ""); st != 200 {
		t.Fatalf("%d %v", st, m)
	}
	given, _ := c.api.replaceAnswer()
	if _, err := c.api.dropTried(card, given.At); err != nil {
		t.Fatal(err)
	}
	if left := card.kinds[0].films; given.Paused || len(left) != 1 || left[0].SourceID != stopped {
		t.Fatalf("paused %v, left %+v, want only %s", given.Paused, left, stopped)
	}
}

// A film larger than the whole nightly limit is named, not passed over.
func TestAConfirmedFilmOverTheLimitIsNamed(t *testing.T) {
	c := newCardRig(t, "m1")
	ctx := context.Background()
	c.sayYes(t)
	card, err := c.api.firstCard(ctx, c.devID)
	if err != nil {
		t.Fatal(err)
	}
	c.bound = []string{"TV App"}
	if _, err := c.api.cfg.Plans.SetKind(plans.Actor{Role: plans.RoleOwner}, plans.KindChange{DeviceID: c.devID, Recipe: card.kinds[0].recipe,
		State: plans.KindConfirmed, How: plans.HowSeenDirect}); err != nil {
		t.Fatal(err)
	}
	ws, _, _ := c.api.WorkSettings()
	ws.NightlyLimitBytes = card.kinds[0].films[0].Size - 1
	if err := c.api.saveDoc(SettingWork, ws); err != nil {
		t.Fatal(err)
	}
	if at := c.api.answerTurn(ctx); at.Stage != runBlocked || at.Code != runOverLimit || !strings.Contains(at.Message, "nightly limit") {
		t.Fatalf("%+v", at)
	}
}

// The person's word that torrents download here wins over what a look finds.
func TestATorrentAnswerIsNeverDropped(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films")
	r.probe("/library/films", fullCaps)
	if err := r.api.saveDoc(SettingConnections, Connections{QBittorrent: &QBitConnection{URL: "http://qbit", HoldWhileSeeding: true}}); err != nil {
		t.Fatal(err)
	}
	if _, m := r.call("GET", answerPath, ""); m["ask_torrents"] != false {
		t.Fatalf("asked: %v", m)
	}
	if code, m := r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":true}`); code != 409 || m["error"] != replaceNowhere {
		t.Fatalf("%d %v", code, m)
	}
}

// A library that replaces only because qBittorrent is asked goes back to "not
// known", and to the question, when qBittorrent is gone.
func TestWithoutQBittorrentTheQuestionOpensAgain(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films")
	r.probe("/library/films", fullCaps)
	film := seeding.File{Path: "/library/films/A/A.mkv", Size: 1, Links: 1}
	conn := func(q *QBitConnection) {
		t.Helper()
		if err := r.api.saveDoc(SettingConnections, Connections{QBittorrent: q}); err != nil {
			t.Fatal(err)
		}
	}
	conn(&QBitConnection{URL: "http://qbit", HoldWhileSeeding: true})
	if code, m := r.call("PUT", answerPath, `{"answer":"yes"}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	conn(nil)
	if a, fact := seeding.Decide(r.api.SeedingOf(context.Background(), film), 1); a.State != seeding.NotKnown || fact.Quiet(1) {
		t.Fatalf("%+v", a)
	}
	if _, m := r.call("GET", answerPath, ""); m["ask_torrents"] != true {
		t.Fatalf("not asked again: %v", m)
	}
	if code, m := r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false}`); code != 200 || m["ask_torrents"] != false {
		t.Fatalf("%d %v", code, m)
	}
	if a, fact := seeding.Decide(r.api.SeedingOf(context.Background(), film), 1); a.State != seeding.NotSeeding || !fact.Quiet(1) {
		t.Fatalf("after the person's word: %+v", a)
	}
}

// A consent from before the card never covered originals, so a yes over it
// tells what it lets go.
func TestAYesOverAnEarlierConsentTells(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films")
	r.probe("/library/films", fullCaps)
	if code, m := r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":false}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	if err := r.api.saveDoc(settingConsentCard, consentCard{Since: r.api.now().Add(time.Hour).UTC(), BeforeCard: true}); err != nil {
		t.Fatal(err)
	}
	r.api.cfg.Fixes = expiredFixer{}
	if _, m := r.call("GET", answerPath, ""); m["answer"] != answerYes || sub(m, "expired")["count"] != 2.0 {
		t.Fatalf("shown: %v", m)
	}
}

// The same word counts where the library was saved on qBittorrent's word and the
// look now finds a second name for every film; a linked path is that library too.
func TestATorrentAnswerWinsOverQBittorrentsWord(t *testing.T) {
	openGate(t)
	dir := t.TempDir()
	real, root, downloads := filepath.Join(dir, "real"), filepath.Join(dir, "films"), filepath.Join(dir, "a.mkv")
	if err := errors.Join(os.Mkdir(real, 0o755), os.Symlink(real, root), os.WriteFile(downloads, []byte("film"), 0o644),
		os.Link(downloads, filepath.Join(real, "a.mkv"))); err != nil {
		t.Skip(err)
	}
	r := newPrefsRig(t, root)
	r.probe(root, fullCaps)
	conn := func(q *QBitConnection) {
		t.Helper()
		if err := r.api.saveDoc(SettingConnections, Connections{QBittorrent: q}); err != nil {
			t.Fatal(err)
		}
	}
	conn(&QBitConnection{URL: "http://qbit", HoldWhileSeeding: true})
	if code, m := r.call("PUT", answerPath, `{"answer":"yes"}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	conn(nil)
	resolved, err := filepath.EvalSymlinks(filepath.Join(real, "a.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	if a := r.api.SeedingOf(context.Background(), seeding.File{Path: resolved, Links: 1}); a.State != seeding.NotKnown {
		t.Fatalf("a path with its links resolved: %+v", a)
	}
	if code, m := r.call("PUT", answerPath, `{"answer":"yes","torrents_in_library":true}`); code != 409 || m["error"] != replaceNowhere {
		t.Fatalf("torrents download here: %d %v", code, m)
	}
}

// Films that are not where the media server says are named on Home, never passed
// off as nothing to fix, and are asked for again once they are there.
func TestFilmsNotFoundHereAreNamed(t *testing.T) {
	c := newCardRig(t, "m1", "m2", "m3")
	ctx := context.Background()
	c.sayYes(t)
	root := c.api.libraryRoots()[0]
	away := func(ids []string, from, to string) {
		t.Helper()
		for _, id := range ids {
			if err := os.Rename(filepath.Join(root, id+from), filepath.Join(root, id+to)); err != nil {
				t.Fatal(err)
			}
		}
	}
	all := []string{"m1", "m2", "m3"}
	away(all, ".mkv", ".gone")
	at := c.api.answerTurn(ctx)
	if at.Stage != runBlocked || at.Code != runNotHere || !strings.HasPrefix(at.Message, "/srv/media/m") {
		t.Fatalf("%+v", at)
	}
	if got := c.queued(t); len(got) != 0 {
		t.Fatalf("queued %v", got)
	}
	away(all, ".gone", ".mkv")
	if at := c.api.answerTurn(ctx); at.Code != runNotHere {
		t.Fatalf("asked again at every look: %+v", at)
	}
	c.api.answer.asked = time.Time{} // later
	if at := c.api.answerTurn(ctx); at.Stage != runReading || at.Unread != 3 {
		t.Fatalf("here again: %+v", at)
	}
	waitDone(t, c.url, 3)
	if at := c.api.answerTurn(ctx); at.Stage != runGoing || len(c.queued(t)) == 0 {
		t.Fatalf("they are here again: %+v, queued %v", at, c.queued(t))
	}
}

// A film fixed or undone since the yes gets no other fix from it, so its file
// is not read again: a read of a large film takes minutes.
func TestAnUndoneFilmIsNotReadAgain(t *testing.T) {
	c := newCardRig(t, "m1", "m2", "m3")
	c.sayYes(t)
	if err := c.db.SaveFix(fixqueue.Record{ID: "undone", SourceID: "m1", ItemID: "m1", Remedy: fixqueue.RemedyP7MELToP81,
		State: fixqueue.StateUndone, QueuedAt: time.Now().Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"m1", "m2", "m3"} { // none is the file that was read
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(filepath.Join(c.api.libraryRoots()[0], id+".mkv"), later, later); err != nil {
			t.Fatal(err)
		}
	}
	if at := c.api.answerTurn(context.Background()); at.Stage != runReading || at.Unread != 2 {
		t.Fatalf("%+v, want the two other films read", at)
	}
}
