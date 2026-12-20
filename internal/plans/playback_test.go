package plans

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// waitingCanary proposes a plan of one file and publishes its canary.
func (r *rig) waitingCanary(id string) (Plan, string) {
	r.t.Helper()
	r.file(id, 10, false)
	p := r.propose(id)
	fid := item(p, id).FixID
	r.svc.FixFinished(r.fixes.set(fid, func(x *fixqueue.Record) {
		x.State, x.Canary, x.CanaryState = fixqueue.StateDone, true, fixqueue.CanaryWaiting
	}))
	if len(r.open(KindCanary, "", fid)) != 1 {
		r.t.Fatal("no canary decision")
	}
	return p, fid
}

// asks records what Config.OnAsk was told.
type asks struct {
	mu  sync.Mutex
	got []string // "<fix id> <ask> <title>"
}

func (a *asks) on(d Decision, title, ask string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got = append(a.got, d.FixID+" "+ask+" "+title)
}

func (a *asks) list() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.got...)
}

// Scan-gated, a published test opens no question; the media server listing
// its copy opens it once, with the ready notice (film, device, version, how
// many wait, how little is enough) and an empty Seen whose reminder is three
// days on. A listed copy told again, or a fix that is no waiting test,
// changes nothing.
func TestATestAsksOnlyOnceItsCopyIsListed(t *testing.T) {
	r := newRig(t)
	r.svc.cfg.ScanGated = true
	for _, id := range []string{"a", "b", "c"} {
		r.file(id, 10, false)
	}
	p := r.propose("a", "b", "c")
	fid := item(p, "a").FixID
	rec := r.fixes.set(fid, func(x *fixqueue.Record) {
		x.State, x.Canary, x.CanaryState = fixqueue.StateDone, true, fixqueue.CanaryWaiting
	})
	r.svc.FixFinished(rec)
	if ds := r.all(KindCanary, "", fid); len(ds) != 0 {
		t.Fatalf("a question before the copy is listed: %+v", ds)
	}
	listed := ListedCopy{Device: "Living room TV", Version: "Direct Play", At: r.now}
	r.svc.CopyListed(rec, listed)
	r.svc.CopyListed(rec, listed)
	ds := r.all(KindCanary, "", fid)
	if len(ds) != 1 || ds[0].State != store.DecisionOpen || ds[0].PlanID != p.ID {
		t.Fatalf("questions: %+v", ds)
	}
	d := ds[0]
	for _, want := range []string{"Film a is ready to test on Living room TV", "pick the version “Direct Play”",
		"Two minutes and one jump ahead is enough", "2 more films of this kind wait"} {
		if !strings.Contains(d.Note, want) {
			t.Fatalf("ready notice %q lacks %q", d.Note, want)
		}
	}
	if d.Seen == nil || d.Seen.Summary != SeenNothing || !d.Seen.ListedAt.Equal(r.now) ||
		!d.Seen.RemindAt.Equal(r.now.Add(RemindAfter)) || d.Seen.Device != "Living room TV" ||
		!strings.Contains(d.Seen.Words, "no playback of this film on Living room TV") {
		t.Fatalf("seen: %+v", d.Seen)
	}
	// Answered, a listing does not ask again.
	if _, err := r.svc.ConfirmCanary(fid, owner); err != nil {
		t.Fatal(err)
	}
	r.svc.CopyListed(r.fixes.set(fid, func(*fixqueue.Record) {}), listed)
	if ds := r.all(KindCanary, "", fid); len(ds) != 1 || ds[0].State != store.DecisionResolved {
		t.Fatalf("asked again after the answer: %+v", ds)
	}
	// A fix that is no test asks nothing.
	r.svc.CopyListed(fixqueue.Record{ID: "other", PlanID: p.ID, State: fixqueue.StateDone}, listed)
	if ds := r.all(KindCanary, "", "other"); len(ds) != 0 {
		t.Fatalf("a question about no test: %+v", ds)
	}
}

// What the server saw is kept on the question, the first of each outcome,
// strongest first in the summary; the first sighting of the copy prompts
// once, the original never does; a sighting from before the listing is
// ignored. Nothing of it answers the question or passes the test.
func TestWhatTheServerSawIsKeptAndPromptsOnce(t *testing.T) {
	r := newRig(t)
	a := &asks{}
	r.svc.cfg.OnAsk = a.on
	_, fid := r.waitingCanary("a")
	rec := r.fixes.set(fid, func(*fixqueue.Record) {})
	seen := func() *Seen {
		t.Helper()
		ds := r.open(KindCanary, "", fid)
		if len(ds) != 1 || ds[0].Seen == nil {
			t.Fatalf("question: %+v", ds)
		}
		return ds[0].Seen
	}
	at := func(d time.Duration) Sighting {
		return Sighting{PlayerID: "p1", Player: "TV · App", At: r.now.Add(d)}
	}

	r.svc.TestSeen(rec, SeenOriginal, at(-time.Hour)) // before the listing
	if s := seen(); s.Original != nil || s.Summary != SeenNothing {
		t.Fatalf("a sighting before the listing counted: %+v", s)
	}
	r.svc.TestSeen(rec, SeenOriginal, at(time.Minute))
	if s := seen(); s.Summary != SeenOriginal || !strings.Contains(s.Words, "original play on TV · App") || len(a.list()) != 0 {
		t.Fatalf("original: %+v %v", s, a.list())
	}
	r.svc.TestSeen(rec, SeenCopyPlaying, at(2*time.Minute))
	r.svc.TestSeen(rec, SeenCopyConverted, Sighting{PlayerID: "p1", Player: "TV · App", At: r.now.Add(3 * time.Minute),
		How: "Seen transcoding on TV · App (2026-12-07): video converted"})
	if s := seen(); s.Summary != SeenCopyConverted || !strings.Contains(s.Words, "converted it") ||
		!strings.Contains(s.Words, "video converted") || s.PromptedAt.IsZero() {
		t.Fatalf("converted: %+v", s)
	}
	r.svc.TestSeen(rec, SeenCopyDirect, at(4*time.Minute))
	r.svc.TestSeen(rec, SeenCopyDirect, at(9*time.Minute)) // the first is kept
	s := seen()
	if s.Summary != SeenCopyDirect || !s.Direct.At.Equal(r.now.Add(4*time.Minute)) || s.Converted == nil || s.Original == nil {
		t.Fatalf("direct: %+v", s)
	}
	if got := a.list(); len(got) != 1 || got[0] != fid+" prompt Film a" {
		t.Fatalf("asked: %v", got)
	}
	if recs, _ := r.fixes.Records(); recs[0].CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("what was seen passed the test: %+v", recs[0])
	}
	// Nothing open: nothing to record, nothing asked.
	r.svc.TestSeen(fixqueue.Record{ID: "nope"}, SeenCopyDirect, at(time.Minute))
	if len(a.list()) != 1 {
		t.Fatalf("asked about nothing: %v", a.list())
	}
}

// The reminder goes once, on its day: the default three days after the
// listing, or the day the owner picks (only the owner picks it).
func TestAWaitingTestIsRemindedOnceOnItsDay(t *testing.T) {
	r := newRig(t)
	a := &asks{}
	r.svc.cfg.OnAsk = a.on
	_, fid := r.waitingCanary("a")
	r.advanceClock(RemindAfter - time.Minute)
	r.svc.Remind()
	if len(a.list()) != 0 {
		t.Fatalf("reminded early: %v", a.list())
	}
	r.advanceClock(time.Minute)
	r.svc.Remind()
	r.svc.Remind()
	if got := a.list(); len(got) != 1 || got[0] != fid+" reminder Film a" {
		t.Fatalf("reminders: %v", got)
	}
	if s := r.open(KindCanary, "", fid)[0].Seen; s.RemindedAt.IsZero() {
		t.Fatalf("not marked: %+v", s)
	}
	// "I didn't watch": the owner picks another day, and it reminds once more then.
	if _, err := r.svc.RemindTestOn(fid, r.now.Add(48*time.Hour), agent); err != ErrOwnerOnly {
		t.Fatalf("an agent picked the day: %v", err)
	}
	d, err := r.svc.RemindTestOn(fid, r.now.Add(48*time.Hour), owner)
	if err != nil || !d.Seen.RemindAt.Equal(r.now.Add(48*time.Hour)) || !d.Seen.RemindedAt.IsZero() {
		t.Fatalf("remind on: %+v %v", d.Seen, err)
	}
	r.svc.Remind()
	r.advanceClock(48 * time.Hour)
	r.svc.Remind()
	if got := a.list(); len(got) != 2 {
		t.Fatalf("reminders: %v", got)
	}
	if _, err := r.svc.RemindTestOn("nope", r.now, owner); err != ErrNotFound {
		t.Fatalf("an unknown test: %v", err)
	}
}

// Each test whose question closes writes one shadow-tally row: what the
// removed two-minute rule would have decided, what the tightened rule saw,
// and the answer.
func TestTheShadowTallyIsWrittenPerTestCopy(t *testing.T) {
	r := newRig(t)
	r.svc.cfg.Audit = r.db
	_, fa := r.waitingCanary("a")
	recA := r.fixes.set(fa, func(*fixqueue.Record) {})
	r.svc.TestSeen(recA, SeenCopyDirect, Sighting{PlayerID: "p1", At: r.now.Add(time.Minute)})
	r.svc.ShadowOldRule(fa, r.now.Add(2*time.Minute))
	r.svc.ShadowOldRule(fa, r.now.Add(5*time.Minute)) // the first is kept
	if _, err := r.svc.ConfirmCanary(fa, owner); err != nil {
		t.Fatal(err)
	}
	_, fb := r.waitingCanary("b")
	if _, _, err := r.svc.RejectCanary(fb, owner); err != nil {
		t.Fatal(err)
	}
	rows, err := r.db.AuditRows(10, 0)
	if err != nil {
		t.Fatal(err)
	}
	var tally []store.AuditRow
	for _, x := range rows {
		if x.Code == "canary_shadow" {
			tally = append(tally, x)
		}
	}
	byFix := map[string]string{}
	for _, x := range tally {
		byFix[x.Target] = x.Fields
	}
	wantA := fmt.Sprintf("old_rule=would_pass %s; tightened=copy_direct; answer=played_right; by=owner",
		r.now.Add(2*time.Minute).Format(time.RFC3339))
	if len(tally) != 2 || byFix[fa] != wantA ||
		byFix[fb] != "old_rule=would_not_pass; tightened=nothing; answer=something_wrong; by=owner" {
		t.Fatalf("tally: %+v", tally)
	}
}

// Evidence goes to the open canary decision once per line and leaves the
// canary waiting; the newest lines are kept.
func TestCanaryEvidence(t *testing.T) {
	r := newRig(t)
	_, fid := r.waitingCanary("a")
	line := "Seen transcoding on Bedroom TV (2026-12-07): VideoCodecNotSupported"
	for range 2 {
		if err := r.svc.CanaryEvidence(fid, line); err != nil {
			t.Fatal(err)
		}
	}
	ds := r.open(KindCanary, "", fid)
	if len(ds) != 1 || len(ds[0].Evidence) != 1 || ds[0].Evidence[0] != line || ds[0].Note == "" {
		t.Fatalf("evidence: %+v", ds)
	}
	if recs, _ := r.fixes.Records(); recs[0].CanaryStatus() != fixqueue.CanaryWaiting {
		t.Fatalf("evidence changed the canary: %+v", recs[0])
	}
	for i := range maxEvidence + 3 {
		if err := r.svc.CanaryEvidence(fid, fmt.Sprintf("line %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	ev := r.open(KindCanary, "", fid)[0].Evidence
	if len(ev) != maxEvidence || ev[len(ev)-1] != fmt.Sprintf("line %d", maxEvidence+2) {
		t.Fatalf("kept: %d %q", len(ev), ev[len(ev)-1])
	}
	// No open decision: nothing to add to, and no error.
	if err := r.svc.CanaryEvidence("nope", line); err != nil {
		t.Fatal(err)
	}
}
