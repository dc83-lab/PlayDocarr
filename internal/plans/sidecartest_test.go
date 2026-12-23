package plans

import (
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// sidecarPlan proposes a test-first plan of three SRT sidecars ("a" the
// test, "b" and "c" held) on dev1, with questions opened only once the
// server says the media server lists the test, and publishes the test's SRT.
func sidecarPlan(t *testing.T) (*rig, Plan, fixqueue.Record) {
	r := testRig(t)
	r.svc.cfg.ScanGated = true
	for _, id := range []string{"a", "b", "c"} {
		r.fileAs(id, map[string]int64{"a": 10, "b": 20, "c": 30}[id], fixqueue.RemedySRTSidecar)
	}
	p := r.proposeAs("", agent, "a", "b", "c")
	// The styling loss of the test's SRT needs the owner's approval.
	p, err := r.svc.ApproveLossy(p.ID, p.PlanHash, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	if a := item(p, "a"); !a.Test || a.Recipe != string(fix.RecipeSRTSidecar) || item(p, "b").State != ItemHeld ||
		item(p, "c").State != ItemHeld {
		t.Fatalf("setup: %+v", p.Items)
	}
	rec := r.fixes.set(r.recOf(p, "a").ID, func(x *fixqueue.Record) {
		x.State, x.StartedAt, x.FinishedAt = fixqueue.StateDone, r.clock(), r.clock()
		x.Canary, x.CanaryState = true, fixqueue.CanaryWaiting
		x.Result = &fix.Result{Sibling: "/media/a.eng.srt"}
	})
	r.svc.FixFinished(rec)
	return r, p, rec
}

// The track a sidecar is for is on the plan's item, under its hash, and
// reaches the fix.
func TestASidecarsTrackGoesFromThePlanToTheFix(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedySRTSidecar)
	c := r.cands["a"]
	c.Target.SubtitleTrack = &diagnose.SubtitleTrack{Index: 3, Language: "eng"}
	r.cands["a"] = c
	p := r.proposeAs("", agent, "a")
	it := item(p, "a")
	if !diagnose.SameTrack(it.SubtitleTrack, c.Target.SubtitleTrack) || it.ItemHash != ItemHash(it) {
		t.Fatalf("item: %+v", it)
	}
	p, err := r.svc.ApproveLossy(p.ID, p.PlanHash, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := r.recOf(p, "a"); !diagnose.SameTrack(rec.SubtitleTrack, c.Target.SubtitleTrack) {
		t.Fatalf("fix: %+v", rec)
	}
}

// An SRT sidecar's test (decision G2, release-plan E4): the media server
// lists the subtitle file with the original's own source, so the question
// opens once the server says it lists the film again after the publish
// (CopyListed), asks whether the film plays with those subtitles shown and
// the video not converted, and the person's "played right" alone passes it —
// no copy can be seen playing. The kind is remembered for every bound app,
// and the release of the two held films follows as for a copy.
func TestASidecarTestPassesOnThePersonsAnswer(t *testing.T) {
	r, p, rec := sidecarPlan(t)
	if ds := r.open(KindCanary, "", rec.ID); len(ds) != 0 {
		t.Fatalf("a question before the listing: %+v", ds)
	}
	r.svc.CopyListed(rec, ListedCopy{Device: "Living room TV", Version: "a - ignored", At: r.clock(), Separate: true})
	q := r.question(rec.ID)
	if q.Seen == nil || !q.Seen.Sidecar || q.Seen.Separate || q.Seen.Version != "SRT, eng" || q.Seen.Summary != SeenNothing ||
		!strings.Contains(q.Seen.Words, "since the subtitles were listed") {
		t.Fatalf("seen: %+v", q.Seen)
	}
	for _, want := range []string{"Film a has new subtitles to test on Living room TV",
		"turn on the new external subtitles “SRT, eng”", "with those subtitles shown and the video not converted",
		"2 more films of this kind wait"} {
		if !strings.Contains(q.Note, want) {
			t.Fatalf("the ready note lacks %q: %s", want, q.Note)
		}
	}
	if strings.Contains(q.Note, "pick the version") {
		t.Fatalf("a sidecar's note asks for a version: %s", q.Note)
	}

	d := r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	if d.State != store.DecisionResolved || d.Resolution != ResolutionPlayedRight || d.UnconfirmedReason != "" {
		t.Fatalf("the answer: %+v", d)
	}
	if got := r.recOf(p, "a"); got.CanaryStatus() != fixqueue.CanaryPassed || got.CanaryBy != fixqueue.CanaryByOwner {
		t.Fatalf("the test's fix: %+v", got)
	}
	st := r.status("dev1", fix.RecipeSRTSidecar)
	if st.State != KindConfirmed || st.Record.How != HowPersonSaid || st.Record.Client != "App" || st.Record.TestFixID != rec.ID {
		t.Fatalf("memory: %+v %+v", st, st.Record)
	}
	rel := r.open(KindRelease, p.ID, "")
	if len(rel) != 1 || rel[0].Remainder == nil || rel[0].Remainder.Films != 2 ||
		!strings.Contains(rel[0].Note, "with the new subtitles shown and the video not converted") {
		t.Fatalf("release: %+v", rel)
	}
	// Each held SRT's styling loss is approved with the same click.
	r.answer(rel[0].ID, Answer{Resolution: ResolutionTonight, LossyYes: []string{"b", "c"}})
	p, _ = r.svc.Get(p.ID)
	for _, src := range []string{"b", "c"} {
		if it := item(p, src); it.State != string(fixqueue.StateQueued) {
			t.Fatalf("%s after the release: %+v", src, it)
		}
	}
}

// The film seen playing directly after the listing supports a sidecar's
// "played right": the kind is remembered for the app it was seen on.
func TestASidecarTestSeenPlayingIsRememberedForThatApp(t *testing.T) {
	r, _, rec := sidecarPlan(t)
	r.svc.CopyListed(rec, ListedCopy{Device: "Living room TV", At: r.clock()})
	r.seenDirect(rec)
	q := r.question(rec.ID)
	if q.Seen.Summary != SeenCopyDirect || !strings.Contains(q.Seen.Words, "saw the film play directly") ||
		!strings.Contains(q.Seen.Words, "after the subtitles were listed") {
		t.Fatalf("seen: %+v", q.Seen)
	}
	r.answer(q.ID, Answer{Resolution: ResolutionPlayedRight})
	if st := r.status("dev1", fix.RecipeSRTSidecar); st.State != KindConfirmed || st.Record.How != HowSeenDirect {
		t.Fatalf("memory: %+v", st.Record)
	}
}

// "Something was wrong" with a sidecar's test stops the kind: the two held
// films stay held, nothing is released, and the wrong decision offers the
// undo of the published SRT (hide this copy).
func TestASidecarTestAnsweredWrongStopsTheRestAndOffersUndo(t *testing.T) {
	r, p, rec := sidecarPlan(t)
	r.svc.CopyListed(rec, ListedCopy{Device: "Living room TV", At: r.clock()})
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: SymptomStutter})
	p, _ = r.svc.Get(p.ID)
	if item(p, "b").State != ItemHeld || item(p, "c").State != ItemHeld || r.recOf(p, "a").CanaryStatus() != fixqueue.CanaryFailed {
		t.Fatalf("after something wrong: %+v", p.Items)
	}
	if rel := r.open(KindRelease, p.ID, ""); len(rel) != 0 {
		t.Fatalf("a release after something wrong: %+v", rel)
	}
	ws := r.open(KindWrong, p.ID, rec.ID)
	if len(ws) != 1 || ws[0].Recipe != string(fix.RecipeSRTSidecar) || ws[0].Held != 2 || ws[0].Copies != 1 {
		t.Fatalf("wrong decision: %+v", ws)
	}
	// The card speaks of the film and its subtitles, not of a copy.
	if !strings.HasPrefix(ws[0].Note, "Film a was not right on the device with its new subtitles: stutter. 2 films of this kind wait; "+
		"1 subtitle file of it was made.") || ws[0].Advice[0] != sidecarSteps(SymptomStutter, "")[0] {
		t.Fatalf("the card: %s %v", ws[0].Note, ws[0].Advice)
	}
	w := r.answer(ws[0].ID, Answer{Resolution: ResolutionHideCopy})
	if got := r.recOf(p, "a"); got.State != fixqueue.StateUndone || w.Answered != ResolutionHideCopy {
		t.Fatalf("the SRT was not undone: %+v %+v", got, w)
	}
	// The recorded answer counts subtitle files; the only size known is the film's, so none is given.
	if !strings.HasPrefix(w.AnswerWords, "Removed 1 subtitle file from the library; it stays on disk, hidden, until a retention purge deletes it: ") ||
		strings.Contains(w.AnswerWords, "GB") || strings.Contains(w.AnswerWords, "copy") ||
		!strings.Contains(w.AnswerWords, "2 films of this kind still wait: ") {
		t.Fatalf("the recorded answer: %s", w.AnswerWords)
	}
	p, _ = r.svc.Get(p.ID)
	if item(p, "b").State != ItemHeld || item(p, "c").State != ItemHeld {
		t.Fatalf("the undo released the held films: %+v", p.Items)
	}
}

// Removing the subtitles of every film of the kind counts subtitle files too.
func TestHidingAKindOfSidecarsCountsSubtitleFiles(t *testing.T) {
	r := testRig(t)
	for _, id := range []string{"a", "b"} {
		r.fileAs(id, 10, fixqueue.RemedySRTSidecar)
	}
	p := r.proposeAs(ModeUntested, owner, "a", "b")
	p, err := r.svc.ApproveLossy(p.ID, p.PlanHash, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := r.publish(p, "a")
	r.publish(p, "b")
	w, err := r.svc.ReportProblem(rec.ID, SymptomCantFindCopy, owner)
	if err != nil {
		t.Fatal(err)
	}
	d := r.answer(w.ID, Answer{Resolution: ResolutionHideKind})
	if !strings.HasPrefix(d.AnswerWords, "Removed 2 subtitle files from the library; they stay on disk, hidden, until a retention purge deletes them: ") ||
		strings.Contains(d.AnswerWords, "GB") || strings.Contains(d.AnswerWords, "cop") {
		t.Fatalf("the recorded answer: %s", d.AnswerWords)
	}
	for _, id := range []string{"a", "b"} {
		if got := r.recOf(p, id); got.State != fixqueue.StateUndone {
			t.Fatalf("%s was not undone: %+v", id, got)
		}
	}
}

// The size a wrong decision gives for a kind of sidecars (copy_bytes, what
// hide_kind keeps on disk) is the subtitle files' own measured size, never
// their films': one with no measured size counts nothing.
func TestASidecarKindsSizeIsItsSubtitleFiles(t *testing.T) {
	r := testRig(t)
	for _, id := range []string{"a", "b", "c"} {
		r.fileAs(id, 8_000_000_000, fixqueue.RemedySRTSidecar)
	}
	p := r.proposeAs(ModeUntested, owner, "a", "b", "c")
	p, err := r.svc.ApproveLossy(p.ID, p.PlanHash, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	measured := map[string]int64{"a": 41_000, "b": 52_000, "c": 0} // c: stored before sizes were kept
	var rec fixqueue.Record
	for _, id := range []string{"a", "b", "c"} {
		pub := r.publish(p, id)
		if pub.Size <= measured["a"] {
			t.Fatalf("setup: the film's size %d is not larger than a subtitle file's", pub.Size)
		}
		got := r.fixes.set(pub.ID, func(x *fixqueue.Record) { x.CopyBytes = measured[id] })
		if id == "a" {
			rec = got
		}
	}
	w, err := r.svc.ReportProblem(rec.ID, SymptomCantFindCopy, owner)
	if err != nil {
		t.Fatal(err)
	}
	if w.Copies != 3 || w.CopyBytes != 93_000 {
		t.Fatalf("the wrong decision: %d subtitle files of %d bytes; want 3 of 93000", w.Copies, w.CopyBytes)
	}
	if ws := r.open(KindWrong, "", rec.ID); len(ws) != 1 || ws[0].CopyBytes != 93_000 {
		t.Fatalf("read fresh: %+v", ws)
	}
}

// A copy's size is still its own (its original's when none is kept): only a
// sidecar is counted by its measured size.
func TestCopySizeOfASidecarIsNeverItsFilms(t *testing.T) {
	film := int64(30_000_000_000)
	for _, c := range []struct {
		rec  fixqueue.Record
		want int64
	}{
		{fixqueue.Record{Remedy: fixqueue.RemedySRTSidecar, Size: film, AnalysedSize: film, CopyBytes: 48_000}, 48_000},
		{fixqueue.Record{Remedy: fixqueue.RemedySRTSidecar, Size: film, AnalysedSize: film}, 0},
		{fixqueue.Record{Remedy: fixqueue.RemedyRemuxToMKV, Size: film, CopyBytes: 29_000_000_000}, film},
		{fixqueue.Record{Remedy: fixqueue.RemedyRemuxToMKV, AnalysedSize: film}, film},
	} {
		if got := copySize(c.rec); got != c.want {
			t.Fatalf("copySize(%s, size %d, copy %d) = %d; want %d", c.rec.Remedy, c.rec.Size, c.rec.CopyBytes, got, c.want)
		}
	}
}

// "Couldn't find the copy" about a sidecar is its subtitles not showing: the
// card says so and which subtitles to turn on; about a copy it keeps its words.
func TestASidecarsSubtitlesThatDidNotShow(t *testing.T) {
	r, p, rec := sidecarPlan(t)
	r.svc.CopyListed(rec, ListedCopy{Device: "Living room TV", At: r.clock()})
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: SymptomCantFindCopy})
	ws := r.open(KindWrong, p.ID, rec.ID)
	if len(ws) != 1 || ws[0].Symptom != SymptomCantFindCopy || ws[0].SymptomWords != "the subtitles did not show" ||
		!strings.Contains(ws[0].Note, "the subtitles did not show") ||
		!strings.Contains(ws[0].Advice[0], "turn on the external subtitles named “SRT, eng”") {
		t.Fatalf("the card: %+v", ws)
	}
	if strings.Contains(strings.ToLower(ws[0].Note), "copy") {
		t.Fatalf("the card speaks of a copy: %s", ws[0].Note)
	}
	// The device remembers it in the same words.
	r.answer(ws[0].ID, Answer{Resolution: ResolutionDontOffer})
	if st := r.status("dev1", fix.RecipeSRTSidecar); st.State != KindDoesNotWork ||
		!strings.Contains(st.Record.Note, "the subtitles did not show") {
		t.Fatalf("memory: %+v", st.Record)
	}

	if got := symptomWordsFor(SymptomCantFindCopy, fix.RecipeRemuxToMKV); got != "could not find the copy" {
		t.Fatalf("a copy's words: %q", got)
	}
	got := Advice(SymptomCantFindCopy, fix.RecipeRemuxToMKV, diagnose.PlayerSettings{})
	if got[0] != adviceTable[SymptomCantFindCopy][0] ||
		got[len(got)-1] != "The original was never changed: play it instead where it sits next to the copy; where the copy took its place, "+
			"undo the fix to get it back, as long as it is still kept." {
		t.Fatalf("a copy's advice: %v", got)
	}
}

// No advice about a sidecar speaks of a copy or a version, whatever the
// symptom, and the player app's own settings still come first.
func TestASidecarsAdviceNamesNoCopy(t *testing.T) {
	for _, s := range append(append([]string{}, Symptoms...), "") {
		for _, ps := range []diagnose.PlayerSettings{noSettings, testSettings} {
			a := adviceOn(s, fix.RecipeSRTSidecar, ps, "SRT, eng")
			all := strings.ToLower(strings.Join(a, "\n"))
			all = strings.ReplaceAll(all, "none in this version", "") // this service's version, not the film's
			if len(a) < 3 || strings.Contains(all, "copy") || strings.Contains(all, "version") {
				t.Errorf("%q: %v", s, a)
			}
		}
	}
	for _, s := range []string{SymptomStutter, SymptomServerConverted} {
		generic, got := Advice(s, fix.RecipeSRTSidecar, noSettings), Advice(s, fix.RecipeSRTSidecar, testSettings)
		if len(got) != len(generic) || got[0] != Advice(s, fix.RecipeP7ToP81, testSettings)[0] {
			t.Errorf("%q with the app's settings: %v", s, got)
		}
	}
}

var noSettings diagnose.PlayerSettings
