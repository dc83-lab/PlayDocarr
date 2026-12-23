package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/seeding"
)

const (
	torrentMark = "TORRENTMARK4x"
	stopMark    = "STOPMARK8v"
)

func qbitSeeds() *seeding.Answer {
	return &seeding.Answer{State: seeding.Seeding, Source: seeding.SourceQBittorrent, Torrent: torrentMark,
		Reason: "qBittorrent: still seeding as " + torrentMark}
}

func seedingNoticeOf(waiting, ended, noLonger int) fixqueue.SeedingNotice {
	var n fixqueue.SeedingNotice
	at := time.Date(2026, 3, 4, 1, 0, 0, 0, time.UTC)
	for i := range waiting {
		n.Waiting = append(n.Waiting, fixqueue.SeedingItem{FixID: fmt.Sprintf("w%d", i), Title: fmt.Sprintf("Waiting %d", i),
			Since: at, Seeding: qbitSeeds()})
	}
	for i := range ended {
		n.Ended = append(n.Ended, fixqueue.SeedingItem{FixID: fmt.Sprintf("e%d", i), Title: fmt.Sprintf("Ended %d", i),
			Since: at, EndedAt: at.Add(time.Hour), Replaced: i == 0})
	}
	for i := range noLonger {
		n.NoLongerWaiting = append(n.NoLongerWaiting, fixqueue.SeedingItem{FixID: fmt.Sprintf("n%d", i),
			Title: fmt.Sprintf("Stopped %d", i), Since: at})
	}
	return n
}

// One notice tells each section in words: titles and the signal, never a
// torrent name or a path unless paths are allowed, and never why a replace
// stopped; it links the home screen.
func TestSeedingNoticeText(t *testing.T) {
	nr := newNotifyRig(t, "")
	nr.put(`{"external_base_url":"https://dpd.example/"}`)
	e := nr.n.seedingEvent(seedingNoticeOf(3, 2, 1))
	if e.Kind != notify.KindSeeding || e.Title != "Seeding: 3 copies wait, 2 ended, 1 no longer waits" ||
		e.Link != "https://dpd.example/#/home" || len(e.Keyboard) != 0 {
		t.Fatalf("%+v", e)
	}
	for _, want := range []string{
		"Waiting for seeding to end — each copy plays now; its original stays until seeding ends, so the film takes twice its space",
		"- Waiting 0 — qBittorrent says it still seeds",
		"Seeding ended:\n- Ended 0 — replaced its original\n- Ended 1 — will replace it when nothing plays, or once its test is answered",
		"No longer waiting; see Activity:\n- Stopped 0 — the copy did not take the film's name; the replace left no file moved",
		"originals choice (Settings → Libraries)",
	} {
		if !strings.Contains(e.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, e.Text)
		}
	}
	if strings.Contains(e.Text, torrentMark) || strings.Contains(e.Text, "/") {
		t.Errorf("a torrent name or path without paths allowed:\n%s", e.Text)
	}
	e.ID = "x" // Emit gives the id
	if err := e.Validate(); err != nil {
		t.Errorf("invalid: %v", err)
	}

	// One kind only: the title says only it.
	if e := nr.n.seedingEvent(seedingNoticeOf(1, 0, 0)); e.Title != "Seeding: 1 copy waits" ||
		strings.Contains(e.Text, "Seeding ended") || strings.Contains(e.Text, "No longer waiting") {
		t.Errorf("one waiting: %q\n%s", e.Title, e.Text)
	}
	if e := nr.n.seedingEvent(seedingNoticeOf(0, 1, 2)); e.Title != "Seeding: 1 ended, 2 no longer wait" {
		t.Errorf("ended and stopped: %q", e.Title)
	}

	// Paths allowed: the torrent name is told; a stop reason never is (the
	// notice carries none).
	nr.put(`{"include_paths":true}`)
	if e := nr.n.seedingEvent(seedingNoticeOf(1, 0, 0)); !strings.Contains(e.Text, "(torrent: "+torrentMark+")") ||
		strings.Contains(e.Text, stopMark) {
		t.Errorf("with paths:\n%s", e.Text)
	}
}

// Each section shows at most digestMaxTitles titles, then how many more.
func TestSeedingNoticeCutsLongLists(t *testing.T) {
	nr := newNotifyRig(t, "")
	e := nr.n.seedingEvent(seedingNoticeOf(digestMaxTitles+3, digestMaxTitles+1, 0))
	if !strings.Contains(e.Text, "- Waiting 9 —") || strings.Contains(e.Text, "Waiting 10") ||
		!strings.Contains(e.Text, "…and 3 more.") || !strings.Contains(e.Text, "…and 1 more.") || strings.Contains(e.Text, "Ended 10") {
		t.Fatalf("%s", e.Text)
	}
}

// seeding is a switchable kind, ticked by default; a saved list without it
// sends nothing. The generic webhook body carries the kind.
func TestSeedingNoticeFollowsTheEventList(t *testing.T) {
	if !(NotifySettings{Events: EventKinds}).allows(notify.KindSeeding) || (NotifySettings{}).allows(notify.KindSeeding) {
		t.Fatal("allows")
	}
	nr := newNotifyRig(t, "")
	rc := newReceiver(t)
	nr.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["purge"]}`)
	nr.n.SeedingNotice(seedingNoticeOf(1, 0, 0))
	nr.n.SeedingNotice(fixqueue.SeedingNotice{}) // empty: never sent
	time.Sleep(30 * time.Millisecond)
	if got := rc.got(); len(got) != 0 {
		t.Fatalf("sent without the kind: %v", got)
	}
	nr.put(`{"events":["seeding"]}`)
	nr.n.SeedingNotice(seedingNoticeOf(2, 1, 0))
	eventuallyTrue(t, "the notice", func() bool { return len(rc.got()) == 1 })
	got := rc.got()[0]
	if got["kind"] != "seeding" || got["title"] != "Seeding: 2 copies wait, 1 ended" || got["version"] != 1.0 {
		t.Fatalf("%v", got)
	}
	if strings.Contains(fmt.Sprint(got), torrentMark) {
		t.Fatalf("torrent name sent: %v", got)
	}
}

// seedingRecords are fixes in every seeding state, as the fix worker stores
// them, around now.
func seedingRecords(now time.Time) []fixqueue.Record {
	waitSince := now.Add(-5 * time.Hour)
	lr := func(stopped string, a *seeding.Answer) *fixqueue.LaterReplace {
		note := ""
		if a != nil {
			note = a.Reason + "; the copy stays side by side"
		}
		return &fixqueue.LaterReplace{Links: 2, LastScan: now.Add(-time.Hour), Seeding: a, Note: note, Stopped: stopped}
	}
	done := fixqueue.StateDone
	return []fixqueue.Record{
		// Waiting: qBittorrent still seeds it.
		{ID: "wait", Title: "Waits", SourceID: "s1", State: done, LaterReplace: lr("", qbitSeeds()),
			SeedingWait: &fixqueue.SeedingWait{WaitSince: waitSince}},
		// Seeding ended; the replace waits for nothing playing.
		{ID: "due", Title: "Due", State: done, LaterReplace: lr("", nil),
			SeedingWait: &fixqueue.SeedingWait{WaitSince: waitSince, EndedAt: now.Add(-2 * time.Hour)}},
		// Ended and replaced.
		{ID: "repl", Title: "Replaced", State: done, Result: &fix.Result{Replaced: true},
			SeedingWait: &fixqueue.SeedingWait{WaitSince: waitSince, EndedAt: now.Add(-3 * time.Hour)}},
		// The replace stopped while it waited.
		{ID: "stop", Title: "Stopped", State: done, LaterReplace: lr(stopMark, qbitSeeds()),
			SeedingWait: &fixqueue.SeedingWait{WaitSince: waitSince}},
		// Stopped at the scan right after its wait began: listed at the stop.
		{ID: "stopnow", Title: "Stopped at once", State: done,
			LaterReplace: &fixqueue.LaterReplace{Links: 2, LastScan: waitSince, Stopped: stopMark, StoppedAt: now.Add(-30 * time.Minute)},
			SeedingWait:  &fixqueue.SeedingWait{WaitSince: waitSince}},
		// Ended eight days ago: no longer listed.
		{ID: "old", Title: "Old", State: done, Result: &fix.Result{Replaced: true},
			SeedingWait: &fixqueue.SeedingWait{WaitSince: now.Add(-9 * 24 * time.Hour), EndedAt: now.Add(-8 * 24 * time.Hour)}},
		// Quiet from the first scan: never waited.
		{ID: "quiet", Title: "Quiet", State: done, LaterReplace: lr("", nil)},
		// Undone: not a wait any more.
		{ID: "undone", Title: "Undone", State: fixqueue.StateUndone, LaterReplace: lr("", qbitSeeds()),
			SeedingWait: &fixqueue.SeedingWait{WaitSince: waitSince}},
	}
}

func seedingRig(t *testing.T) (*accessRig, time.Time) {
	t.Helper()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	st := &originalsStub{recs: seedingRecords(now)}
	return newAccessRig(t, "env-owner", func(c *Config) {
		c.Fixes = st
		c.Now = func() time.Time { return now }
	}), now
}

// GET /seeding lists the waits for the owner with the torrent's reason, and
// for a read token in words without the torrent name; the agent status
// counts them, nothing more.
func TestSeedingRoute(t *testing.T) {
	openGate(t)
	rig, now := seedingRig(t)
	code, m := call(t, "GET", rig.url+"/api/v1/seeding", "env-owner", "", "")
	waiting, _ := m["waiting"].([]any)
	ended, _ := m["ended"].([]any)
	if code != 200 || m["replace_enabled"] != true || len(waiting) != 1 || len(ended) != 4 {
		t.Fatalf("owner: %d %v", code, m)
	}
	w := waiting[0].(map[string]any)
	sd := sub(w, "seeding")
	if w["fix_id"] != "wait" || w["title"] != "Waits" || w["source_id"] != "s1" || w["links"] != 2.0 ||
		w["since"] != now.Add(-5*time.Hour).Format(time.RFC3339) || sd["state"] != "seeding" || sd["source"] != "qbittorrent" ||
		!strings.Contains(sd["reason"].(string), torrentMark) || !strings.Contains(w["note"].(string), torrentMark) {
		t.Fatalf("owner waiting: %v", w)
	}
	var ids []string
	for _, x := range ended {
		e := x.(map[string]any)
		ids = append(ids, fmt.Sprintf("%s:%v:%v", e["fix_id"], e["replaced"], e["stopped"]))
	}
	if strings.Join(ids, ",") != "stopnow:false:true,stop:false:true,due:false:false,repl:true:false" {
		t.Fatalf("ended, newest first: %v", ids)
	}
	if e := ended[0].(map[string]any); e["ended_at"] != now.Add(-30*time.Minute).Format(time.RFC3339) {
		t.Fatalf("stopped when the replace stopped: %v", e)
	}
	if e := ended[1].(map[string]any); e["ended_at"] != now.Add(-time.Hour).Format(time.RFC3339) {
		t.Fatalf("stopped before stopped_at was kept, at its last scan: %v", e)
	}
	if strings.Contains(fmt.Sprint(m), stopMark) {
		t.Fatalf("a stop reason is listed: %v", m)
	}

	code, m = call(t, "GET", rig.url+"/api/v1/seeding", rig.secrets["viewer"], "", "")
	if code != 200 || strings.Contains(fmt.Sprint(m), torrentMark) || strings.Contains(fmt.Sprint(m), stopMark) {
		t.Fatalf("read token: %d %v", code, m)
	}
	w = m["waiting"].([]any)[0].(map[string]any)
	if r := sub(w, "seeding")["reason"]; r != "qBittorrent says it still seeds" ||
		w["note"] != "qBittorrent says it still seeds; the copy stays side by side" {
		t.Fatalf("read token reason: %v", w)
	}
	if code, m := call(t, "GET", rig.url+"/api/v1/seeding", rig.secrets["bot"], "", ""); code != 403 {
		t.Fatalf("an agent reads it: %d %v", code, m)
	}

	code, m = call(t, "GET", rig.url+"/api/v1/agent/status", rig.secrets["bot"], "mcp", "")
	if sd := sub(m, "seeding"); code != 200 || sd["waiting"] != 1.0 || sd["ended_recent"] != 4.0 || sd["original_away"] != 0.0 || len(sd) != 3 {
		t.Fatalf("agent status: %d %v", code, m)
	}
}

// A stopped replace says only what is known of where the copy and its original
// are, never "side by side": one of them may be gone, or the copy may be under
// the film's name. The original's path is the owner's alone, an agent gets the
// count, and the fix list offers no undo for a copy under the film's name.
func TestSeedingSaysWhereAStoppedReplaceLeftTheFiles(t *testing.T) {
	openGate(t)
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	const held = "/media/films/.dpd-held-mark"
	rec := func(id string, res fix.Result, stopped string) fixqueue.Record {
		return fixqueue.Record{ID: id, Title: id, State: fixqueue.StateDone, Result: &res,
			LaterReplace: &fixqueue.LaterReplace{Links: 2, LastScan: now.Add(-time.Hour), Stopped: stopped},
			SeedingWait:  &fixqueue.SeedingWait{WaitSince: now.Add(-5 * time.Hour), EndedAt: now.Add(-2 * time.Hour)}}
	}
	recs := []fixqueue.Record{
		rec("beside", fix.Result{Sibling: "/media/films/a - copy.mkv"}, stopMark),
		rec("at", fix.Result{Sibling: "/media/films/b - copy.mkv", Replaced: true, OriginalAt: held}, stopMark),
		rec("maybe", fix.Result{Sibling: "/media/films/c - copy.mkv", Replaced: true, OriginalAt: held, OriginalUnsure: true}, ""),
		rec("lost", fix.Result{Sibling: "/media/films/d - copy.mkv", OriginalUnsure: true}, stopMark),
	}
	rig := newAccessRig(t, "env-owner", func(c *Config) {
		c.Fixes = &originalsStub{recs: recs}
		c.Now = func() time.Time { return now }
	})
	check := func(who, token string, want map[string]string) {
		t.Helper()
		code, m := call(t, "GET", rig.url+"/api/v1/seeding", token, "", "")
		ended, _ := m["ended"].([]any)
		if code != 200 || len(ended) != len(want) {
			t.Fatalf("%s: %d %v", who, code, m)
		}
		for _, x := range ended {
			e := x.(map[string]any)
			id := e["fix_id"].(string)
			if e["where"] != want[id] || e["original_away"] != (id != "beside") {
				t.Errorf("%s: %s: %v, want %q", who, id, e, want[id])
			}
		}
	}
	const lost = "the copy is under its own name; its original was not found, so where it is now is not known"
	check("owner", "env-owner", map[string]string{
		"beside": "the copy did not take the film's name; the replace left no file moved",
		"at":     "the copy has the film's name; its original is at " + held,
		"maybe":  "the copy has the film's name; its original may be at " + held,
		"lost":   lost,
	})
	check("read token", rig.secrets["viewer"], map[string]string{
		"beside": "the copy did not take the film's name; the replace left no file moved",
		"at":     "the copy has the film's name; its original is under another name",
		"maybe":  "the copy has the film's name; its original may be under another name",
		"lost":   lost,
	})
	_, m := call(t, "GET", rig.url+"/api/v1/agent/status", rig.secrets["bot"], "mcp", "")
	if sd := sub(m, "seeding"); sd["ended_recent"] != 4.0 || sd["original_away"] != 3.0 {
		t.Fatalf("agent status: %v", m)
	}
	_, m = call(t, "GET", rig.url+"/api/v1/fixes", "env-owner", "", "")
	fixes, _ := m["fixes"].([]any)
	if len(fixes) != len(recs) {
		t.Fatalf("fixes: %v", m)
	}
	for _, x := range fixes {
		f := x.(map[string]any)
		// The copy under the film's name, with no original held, has nothing to put back.
		if id := f["id"].(string); f["undoable"] != (id == "beside" || id == "lost") {
			t.Errorf("undoable of %s: %v", id, f["undoable"])
		}
	}
}

// The notice says the same; a path only with paths allowed.
func TestSeedingNoticeSaysWhereTheFilesAre(t *testing.T) {
	const held = "/media/films/.dpd-held-mark"
	n := fixqueue.SeedingNotice{
		Ended:           []fixqueue.SeedingItem{{FixID: "e", Title: "E", Replaced: true, OriginalAt: held, OriginalUnsure: true}},
		NoLongerWaiting: []fixqueue.SeedingItem{{FixID: "n", Title: "N", Replaced: true, OriginalAt: held}},
	}
	nr := newNotifyRig(t, "")
	for _, c := range []struct{ put, ended, stopped string }{
		{`{}`, "may be under another name", "is under another name"},
		{`{"include_paths":true}`, "may be at " + held, "is at " + held},
	} {
		nr.put(c.put)
		text := nr.n.seedingEvent(n).Text
		for _, want := range []string{
			"- E — the replace did not end cleanly: the copy has the film's name; its original " + c.ended + "; see Activity",
			"- N — the copy has the film's name; its original " + c.stopped,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: text lacks %q:\n%s", c.put, want, text)
			}
		}
		if strings.Contains(text, "side by side") || c.put == `{}` && strings.Contains(text, held) {
			t.Errorf("%s:\n%s", c.put, text)
		}
	}
}

// While the replace gate is shut no copy waits: the lists are empty, the
// counts 0, whatever the records say.
func TestSeedingRouteWhileTheGateIsShut(t *testing.T) {
	shutGate(t)
	rig, _ := seedingRig(t)
	code, m := call(t, "GET", rig.url+"/api/v1/seeding", "env-owner", "", "")
	if code != 200 || m["replace_enabled"] != false || len(m["waiting"].([]any)) != 0 || len(m["ended"].([]any)) != 0 {
		t.Fatalf("%d %v", code, m)
	}
	_, m = call(t, "GET", rig.url+"/api/v1/agent/status", rig.secrets["bot"], "mcp", "")
	if sd := sub(m, "seeding"); sd["waiting"] != 0.0 || sd["ended_recent"] != 0.0 {
		t.Fatalf("agent status: %v", m)
	}
}
