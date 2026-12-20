package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// A decision that opens sends one event: its id is the decision's id, its
// kind follows the decision's kind, its title names the file but never its
// path, and its link opens the decision's page. Told again or read again,
// nothing more is sent. Without an external base URL a webhook gets nothing
// (Telegram still does, with buttons: telegrambuttons_test.go), and the
// event-kind switches do not silence a decision.
func TestANewDecisionIsAnnouncedOnceWithItsLink(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	// Every switchable kind off and paths allowed: decisions still go out,
	// and still without a path.
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":[],"include_paths":true}`)
	svc := plans.New(plans.Config{Store: r.db, Logf: t.Logf, OnOpen: r.n.DecisionOpened})
	canary := func(id string) fixqueue.Record {
		return fixqueue.Record{ID: id, PlanID: "plan1", Title: "Film " + id, ServerPath: "/media/Film " + id + ".mkv",
			State: fixqueue.StateDone, Canary: true, CanaryState: fixqueue.CanaryWaiting}
	}

	// No base URL: the decision opens, but no message would open it.
	svc.FixFinished(canary("fix1"))
	ds, err := svc.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: plans.KindCanary})
	if err != nil || len(ds) != 1 {
		t.Fatalf("decisions: %+v %v", ds, err)
	}
	time.Sleep(20 * time.Millisecond)
	if got := rc.got(); len(got) != 0 {
		t.Fatalf("sent without a base URL: %v", got)
	}

	// With a base URL, a new decision is sent once.
	r.put(`{"external_base_url":"https://dpd.example/"}`)
	svc.FixFinished(canary("fix2"))
	eventuallyTrue(t, "the decision event", func() bool { return len(rc.got()) == 1 })
	ds, _ = svc.Decisions(store.DecisionFilter{State: store.DecisionOpen, FixID: "fix2"})
	if len(ds) != 1 {
		t.Fatalf("decisions: %+v", ds)
	}
	e := rc.got()[0]
	if e["id"] != ds[0].ID || e["kind"] != string(notify.KindDecisionCanary) ||
		e["link"] != "https://dpd.example/#/decisions/"+ds[0].ID {
		t.Fatalf("event: %v (decision %s)", e, ds[0].ID)
	}
	if title := e["title"].(string); title != "Ready to test: Film fix2" {
		t.Fatalf("title %q", title)
	}
	// A test's text is its ready notice: the film, how little is enough.
	if text := e["text"].(string); !strings.Contains(text, "Film fix2 is ready to test on the device") ||
		!strings.Contains(text, "Two minutes and one jump ahead is enough") {
		t.Fatalf("text %q", text)
	}
	for _, f := range []string{"title", "text"} {
		if s, _ := e[f].(string); strings.Contains(s, "/media/") {
			t.Fatalf("%s carries a path: %q", f, s)
		}
	}

	// Told again while it is open, and read again: nothing more.
	svc.FixFinished(canary("fix2"))
	if _, err := svc.Decision(ds[0].ID); err != nil {
		t.Fatal(err)
	}
	svc.Decisions(store.DecisionFilter{})
	// A failed fix is a new decision of its own kind; its error is not sent.
	svc.FixFinished(fixqueue.Record{ID: "fix3", PlanID: "plan1", Title: "Film fix3", State: fixqueue.StateFailed,
		Error: "open /local/secret/place: denied"})
	eventuallyTrue(t, "the error decision", func() bool { return len(rc.got()) >= 2 })
	time.Sleep(20 * time.Millisecond)
	got := rc.got()
	if len(got) != 2 || got[1]["kind"] != string(notify.KindDecisionError) || got[1]["title"] != "A fix failed: Film fix3" {
		t.Fatalf("after the repeat and the failure: %v", got)
	}
	if text := got[1]["text"].(string); strings.Contains(text, "/local/") {
		t.Fatalf("the error was sent: %q", text)
	}
}

// A failed fix is told as "the original is unchanged" only when it never
// reached the library. One that failed once its placement had begun (its
// published copy was lost, say) points to the reason and the files' places, in
// the failure notice and in the decision's, on a webhook and in Telegram alike
// (one text), and names no path itself.
func TestAFailureThatReachedTheLibraryPromisesNothing(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["job_failed"],"external_base_url":"https://dpd.example"}`)
	svc := plans.New(plans.Config{Store: r.db, Logf: t.Logf, OnOpen: r.n.DecisionOpened})
	for _, begun := range []bool{false, true} {
		before := len(rc.got())
		rec := fixqueue.Record{ID: map[bool]string{false: "plain", true: "lost"}[begun], Title: "Film", State: fixqueue.StateFailed,
			Error: "the original is at /local/secret/place", PlacementBegun: begun}
		r.n.FixFinished(rec)
		svc.FixFinished(rec)
		eventuallyTrue(t, "a notice and a decision", func() bool { return len(rc.got()) == before+2 })
		kinds := map[string]bool{}
		for _, e := range rc.got()[before:] {
			text := e["text"].(string)
			kinds[e["kind"].(string)] = true
			if promises := strings.Contains(text, "original is unchanged") || strings.Contains(text, "no copy was published"); promises == begun {
				t.Errorf("placement begun %v, %v: %q", begun, e["kind"], text)
			}
			if begun && !strings.Contains(text, "where the files are, is on the Activity screen, under History") {
				t.Errorf("%v does not say where to look: %q", e["kind"], text)
			}
			if strings.Contains(text, "/local/") {
				t.Errorf("%v carries a path: %q", e["kind"], text)
			}
		}
		if !kinds[string(notify.KindJobFailed)] || !kinds[string(notify.KindDecisionError)] {
			t.Errorf("kinds %v", kinds)
		}
	}
}

// The API says the same of a conflict as the service does: nothing was
// overwritten only where that is known.
func TestOpenAPISaysWhatAnUncleanReplaceLeaves(t *testing.T) {
	s := srv("")
	defer s.Close()
	spec := strings.Join(strings.Fields(get(t, s.URL, "/api/v1/openapi.yaml")), " ")
	mustContain(t, "openapi.yaml", spec, "The exception is a replace that did not end cleanly", "carries result.held_original when the original was found",
		"placement_begun is true on a fix that failed once putting its copy in the library had begun", "placement_begun: {type: boolean",
		"overwritten only when that is known (an exchange that did not end cleanly says so instead)")
	if strings.Contains(spec, "a different file — nothing was overwritten") {
		t.Error("openapi.yaml still promises it of every conflict")
	}
}

// A waiting test asks again twice at most, each its own event: once when its
// copy is first seen playing, once on the reminder day. Other kinds, unknown
// asks and a missing base URL send nothing.
func TestAWaitingTestAsksAgainOnceEach(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":[],"external_base_url":"https://dpd.example"}`)
	d := plans.Decision{ID: "d1", Kind: plans.KindCanary, Seen: &plans.Seen{Device: "Living room TV"}}
	r.n.DecisionAsked(d, "Film a", plans.AskPrompt)
	r.n.DecisionAsked(d, "Film a", plans.AskReminder)
	r.n.DecisionAsked(d, "Film a", "nonsense")
	r.n.DecisionAsked(plans.Decision{ID: "d2", Kind: plans.KindLossy}, "", plans.AskPrompt)
	// "I didn't watch" picked a new day: that reminder is an event of its own.
	later := d
	later.Seen = &plans.Seen{Device: "Living room TV", RemindAt: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)}
	r.n.DecisionAsked(later, "Film a", plans.AskReminder)
	// A second "I didn't watch" on the same UTC date is an event of its own too.
	again := d
	again.Seen = &plans.Seen{Device: "Living room TV", RemindAt: time.Date(2026, 12, 14, 21, 0, 0, 0, time.UTC)}
	r.n.DecisionAsked(again, "Film a", plans.AskReminder)
	eventuallyTrue(t, "four events", func() bool { return len(rc.got()) == 4 })
	time.Sleep(20 * time.Millisecond)
	got := rc.got()
	if len(got) != 4 || got[3]["id"] != "d1-reminder-20261214T210000Z" || got[0]["id"] != "d1-prompt" || got[1]["id"] != "d1-reminder" || got[2]["id"] != "d1-reminder-20261214T090000Z" ||
		got[0]["title"] != "Did it play right?: Film a" || got[1]["title"] != "A test still waits for you: Film a" ||
		!strings.Contains(got[0]["text"].(string), "Living room TV") || got[0]["link"] != "https://dpd.example/#/decisions/d1" {
		t.Fatalf("%v", got)
	}
}

// The test of an SRT file beside a film speaks of the film itself and of the
// subtitles to turn on, never of a new copy; and the release after it says
// what its own note says, never that the server saw a copy play.
func TestASidecarTestIsAskedAboutItsSubtitles(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":[],"external_base_url":"https://dpd.example"}`)
	d := plans.Decision{ID: "d1", Kind: plans.KindCanary, Seen: &plans.Seen{Device: "Living room TV", Sidecar: true, Version: "SRT, eng"}}
	r.n.DecisionAsked(d, "Film a", plans.AskPrompt)
	r.n.DecisionAsked(d, "Film a", plans.AskReminder)
	release := plans.Decision{ID: "d2", Kind: plans.KindRelease, Note: "You said the film played. Fix the rest?"}
	release.Recipe = string(fix.RecipeSRTSidecar)
	r.n.DecisionOpened(release, "Film a")
	release.ID, release.Note = "d3", ""
	r.n.DecisionOpened(release, "Film a")
	// A copy's release keeps its text.
	release.ID, release.Recipe = "d4", string(fix.RecipeRemuxToMKV)
	r.n.DecisionOpened(release, "Film a")
	// Something was wrong: the subtitles, or the copy.
	wrong := plans.Decision{ID: "d5", Kind: plans.KindWrong}
	wrong.Recipe = string(fix.RecipeSRTSidecar)
	r.n.DecisionOpened(wrong, "Film a")
	// With its card: the symptom and the advice the page shows, for the subtitles only.
	wrong.Note = "Film a was not right on the device with its new subtitles: the subtitles did not show. What may help is below, cheapest first."
	wrong.Advice = []string{"Open the film itself, then the player's subtitle menu, and turn on the external subtitles named “SRT, eng”.", "Second step."}
	wrong.ID = "d7"
	r.n.DecisionOpened(wrong, "Film a")
	wrong.ID, wrong.Recipe = "d6", string(fix.RecipeRemuxToMKV)
	r.n.DecisionOpened(wrong, "Film a")
	// Its test was not right: remove the subtitles or keep them, with its note
	// when it has one; a copy's regression keeps its words.
	reg := plans.Decision{ID: "d8", Kind: plans.KindRegression, Note: "The film was not right on the device with its new subtitles. Remove them?"}
	reg.Recipe = string(fix.RecipeSRTSidecar)
	r.n.DecisionOpened(reg, "Film a")
	reg.ID, reg.Note = "d9", ""
	r.n.DecisionOpened(reg, "Film a")
	reg.ID, reg.Recipe = "d10", string(fix.RecipeRemuxToMKV)
	r.n.DecisionOpened(reg, "Film a")
	eventuallyTrue(t, "eleven events", func() bool { return len(rc.got()) == 11 })
	text := map[string]string{}
	for _, e := range rc.got() {
		text[e["id"].(string)] = e["title"].(string) + " | " + e["text"].(string)
	}
	mustContain(t, "the prompt", text["d1-prompt"], "Did the subtitles show?: Film a", "The film itself", "seen playing on Living room TV",
		"Turn on the new external subtitles “SRT, eng”", "did they show, with the video not converted?")
	mustContain(t, "the reminder", text["d1-reminder"], "A test still waits for you: Film a", "Open the film itself", "on Living room TV",
		"turn on the new external subtitles “SRT, eng”", "did they show, with the video not converted?")
	for _, id := range []string{"d1-prompt", "d1-reminder"} {
		if strings.Contains(text[id], "The new copy") || strings.Contains(text[id], "picture and sound") {
			t.Errorf("%s speaks of a copy: %s", id, text[id])
		}
	}
	mustContain(t, "the release", text["d2"], "You said the film played. Fix the rest?")
	mustContain(t, "the release without a note", text["d3"], sidecarReleaseText)
	for _, id := range []string{"d2", "d3"} {
		if strings.Contains(text[id], "the server saw it") {
			t.Errorf("%s claims the server saw it: %s", id, text[id])
		}
	}
	mustContain(t, "a copy's release", text["d4"], decisionTexts[notify.KindDecisionRelease])
	mustContain(t, "the wrong card without its advice", text["d5"], "The new subtitles were not right: Film a", decisionTexts[notify.KindDecisionWrong])
	if want := "The new subtitles were not right: Film a | " + wrong.Note + "\n1. " + wrong.Advice[0] + "\n2. Second step.\n" +
		"Nothing is hidden or deleted on its own."; text["d7"] != want {
		t.Errorf("the wrong card: %q, want %q", text["d7"], want)
	}
	if want := "A copy was not right: Film a | " + decisionTexts[notify.KindDecisionWrong]; text["d6"] != want {
		t.Errorf("a copy's wrong card: %q, want %q", text["d6"], want)
	}
	for id, want := range map[string]string{
		"d8":  "The new subtitles were not right: Film a | The film was not right on the device with its new subtitles. Remove them?",
		"d9":  "The new subtitles were not right: Film a | " + sidecarRegressionText,
		"d10": "A copy plays worse than its original: Film a | " + decisionTexts[notify.KindDecisionRegression],
	} {
		if text[id] != want {
			t.Errorf("regression card %s: %q, want %q", id, text[id], want)
		}
	}
}

// Every decision kind has an event kind, a title and a text; an unknown one
// is not sent.
func TestEveryDecisionKindHasAnEvent(t *testing.T) {
	for kind := range plans.Resolutions {
		k := notify.DecisionKind(kind)
		if !k.IsDecision() || decisionTitles[k] == "" || decisionTexts[k] == "" {
			t.Errorf("decision kind %q: event kind %q, title %q, text %q", kind, k, decisionTitles[k], decisionTexts[k])
		}
	}
	if len(plans.Resolutions) != len(notify.DecisionKinds) {
		t.Errorf("%d decision kinds, %d event kinds", len(plans.Resolutions), len(notify.DecisionKinds))
	}
	if notify.DecisionKind("nonsense") != "" {
		t.Error("an unknown decision kind has an event kind")
	}

	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"external_base_url":"https://dpd.example"}`)
	r.n.DecisionOpened(plans.Decision{ID: "d1", Kind: "nonsense"}, "x")
	r.n.DecisionOpened(plans.Decision{ID: "d2", Kind: plans.KindLossy}, "")
	eventuallyTrue(t, "the lossy event", func() bool { return len(rc.got()) == 1 })
	time.Sleep(20 * time.Millisecond)
	if got := rc.got(); len(got) != 1 || got[0]["id"] != "d2" || got[0]["title"] != decisionTitles[notify.KindDecisionLossy] {
		t.Fatalf("%v", got)
	}
}
