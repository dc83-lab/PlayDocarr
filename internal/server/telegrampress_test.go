package server

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// pressPlans answers decisions as plans.Service.ResolveWith would, keeping
// every answer it was given: it resolves the decision in the store and tells
// the notifier, like plans.Config.OnResolve.
type pressPlans struct {
	fakePlans
	db *store.Store
	n  *Notifier

	mu      sync.Mutex
	ds      map[string]plans.Decision
	answers []pressedAnswer
	err     error  // the next answer fails with it
	keep    string // non-empty: the next answer leaves the decision open with these words
	after   func() // run by an answer that resolves (a release moving films on, say)
}

type pressedAnswer struct {
	ID string
	A  plans.Answer
	By plans.Actor
}

func (f *pressPlans) Decision(id string) (plans.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.ds[id]
	if !ok {
		return plans.Decision{}, plans.ErrNotFound
	}
	return d, nil
}

func (f *pressPlans) ResolveWith(id string, a plans.Answer, by plans.Actor) (plans.Decision, error) {
	f.mu.Lock()
	f.answers = append(f.answers, pressedAnswer{id, a, by})
	err, keep := f.err, f.keep
	f.err, f.keep = nil, ""
	d, ok := f.ds[id]
	f.mu.Unlock()
	switch {
	case !ok:
		return plans.Decision{}, plans.ErrNotFound
	case err != nil:
		return d, err
	case d.State != store.DecisionOpen:
		return d, plans.ErrDecisionResolved
	case keep != "":
		d.AnswerWords = keep
		f.mu.Lock()
		f.ds[id] = d
		f.mu.Unlock()
		return d, nil
	}
	if f.after != nil {
		f.after()
	}
	return f.resolve(id, a.Resolution, by), nil
}

// resolve resolves a decision as any route would, and tells the notifier.
func (f *pressPlans) resolve(id, resolution string, by plans.Actor) plans.Decision {
	if _, err := f.db.ResolveDecision(id, time.Now(), func(store.DecisionRow) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}); err != nil {
		panic(err)
	}
	f.mu.Lock()
	d := f.ds[id]
	who := by
	d.State, d.Resolution, d.ResolvedBy = store.DecisionResolved, resolution, &who
	f.ds[id] = d
	f.mu.Unlock()
	f.n.DecisionResolved(d)
	return d
}

func (f *pressPlans) given() []pressedAnswer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pressedAnswer(nil), f.answers...)
}

// pressRig is a button rig whose plans answer decisions.
func pressRig(t *testing.T, ps fakePlans) (*notifyRig, *pressPlans) {
	t.Helper()
	r := buttonRig(t, nil)
	pp := &pressPlans{fakePlans: ps, db: r.db, n: r.n, ds: map[string]plans.Decision{}}
	r.n.UsePlans(pp)
	return r, pp
}

// notice opens a decision, has it sent, and returns its message and buttons.
func (r *notifyRig) notice(pp *pressPlans, id, kind, planID string) (map[string]any, []sentButton) {
	r.t.Helper()
	// One open decision per kind, plan and fix: each its own fix id.
	if _, created, err := r.db.OpenDecision(store.DecisionRow{ID: id, Kind: kind, PlanID: planID, FixID: id,
		CreatedAt: r.clock.Now()}); err != nil || !created {
		r.t.Fatalf("decision %s: %v %v", id, created, err)
	}
	d := plans.Decision{ID: id, Kind: kind, PlanID: planID, FixID: id, State: store.DecisionOpen, CreatedAt: r.clock.Now()}
	pp.mu.Lock()
	pp.ds[id] = d
	pp.mu.Unlock()
	before := len(r.messages())
	r.n.DecisionOpened(d, "Film "+id)
	eventuallyTrue(r.t, kind+" notice", func() bool { return len(r.messages()) > before })
	m := r.messages()[before]
	return m, r.keyboardOfMessage(m)
}

func msgID(m map[string]any) int64 { return int64(m["message_id"].(float64)) }

func button(t *testing.T, bs []sentButton, label string) sentButton {
	t.Helper()
	for _, b := range bs {
		if b.Label == label {
			return b
		}
	}
	t.Fatalf("no button %q in %v", label, bs)
	return sentButton{}
}

// press pushes one press of data from user in chat on message m to the bot
// and returns what the bot answered it.
func (r *notifyRig) press(m map[string]any, data string, user, chat int64) string {
	r.t.Helper()
	r.lastUpdate++
	id := r.lastUpdate
	cq := "cq" + strconv.FormatInt(id, 10)
	text, _ := m["text"].(string)
	r.api.push(notify.Update{UpdateID: id, CallbackQuery: &notify.CallbackQuery{ID: cq, From: notify.User{ID: user},
		Data: data, Message: &notify.Message{MessageID: msgID(m), Chat: notify.Chat{ID: chat, Type: "private"}, Text: text}}})
	var answer string
	eventuallyTrue(r.t, "the answer to "+cq, func() bool {
		for _, e := range r.calls("answerCallbackQuery") {
			if e["callback_query_id"] == cq {
				answer, _ = e["text"].(string)
				return true
			}
		}
		return false
	})
	return answer
}

// calls are the parameters of every call of a method other than sendMessage.
func (r *notifyRig) calls(method string) []map[string]any {
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	var out []map[string]any
	for _, e := range r.api.edits {
		if e["method"] == method {
			out = append(out, e)
		}
	}
	return out
}

// lastEdit waits for the n-th edit (text or keyboard) of message id and
// returns it.
func (r *notifyRig) edit(id int64, n int) map[string]any {
	r.t.Helper()
	var got map[string]any
	eventuallyTrue(r.t, "edit "+strconv.Itoa(n)+" of message "+strconv.FormatInt(id, 10), func() bool {
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		k := 0
		for _, e := range r.api.edits {
			if (e["method"] == "editMessageText" || e["method"] == "editMessageReplyMarkup") && e["message_id"] == float64(id) {
				k++
				if k == n {
					got = e
					return true
				}
			}
		}
		return false
	})
	return got
}

// rowsOf is the keyboard an edit leaves, as label rows.
func rowsOf(e map[string]any) [][]string {
	mk, _ := e["reply_markup"].(map[string]any)
	rows, _ := mk["inline_keyboard"].([]any)
	out := [][]string{}
	for _, row := range rows {
		var labels []string
		for _, b := range row.([]any) {
			labels = append(labels, b.(map[string]any)["text"].(string))
		}
		out = append(out, labels)
	}
	return out
}

// auditRows are the audit rows of Telegram answers, oldest first.
func (r *notifyRig) auditRows() []store.AuditRow {
	r.t.Helper()
	rows, err := r.db.AuditRows(200, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []store.AuditRow
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Route == telegramRoute {
			out = append(out, rows[i])
		}
	}
	return out
}

// pressPlan is a fresh plan "p1": one lossless and two lossy films waiting;
// and "p2": one lossless film only.
func pressPlan() fakePlans {
	return fakePlans{"p1": {ID: "p1", State: plans.StateProposed, PlanHash: "hash-1", Items: []plans.Item{
		{SourceID: "s1", Title: "Film One", ActionClass: plans.ClassLossless, State: plans.ItemPending, Size: 4e9},
		{SourceID: "s2", Title: "Film Two", ActionClass: plans.ClassLossy, State: plans.ItemPending, Size: 2.5e9,
			Loss: "the Dolby Vision layer"},
		{SourceID: "s3", Title: "Film <b>Three</b>", ActionClass: plans.ClassLossy, State: plans.ItemPending, Size: 1.2e9},
	}}, "p2": {ID: "p2", State: plans.StateProposed, PlanHash: "hash-2", Items: []plans.Item{
		{SourceID: "s4", Title: "Film Four", ActionClass: plans.ClassLossless, State: plans.ItemPending, Size: 3e9},
	}}}
}

// Each kind's button answers its decision through the resolve code as the
// owner in person via Telegram: the stored answer, the plan hash on an
// approval, no lossy film on a release, the default day on "didn't watch".
// The press is answered with the real state, the message gets one outcome
// line and loses its keyboard, and one audit row is written.
func TestATelegramPressAnswersEachKind(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	cases := []struct {
		kind, planID, label, resolution, hash, answer string
	}{
		{plans.KindPlan, "p2", "Approve the plan", plans.ResolutionApprove, "hash-2", "Approved"},
		{plans.KindPlan, "p1", "Approve the fixes that lose nothing", plans.ResolutionLosslessOnly, "hash-1", "Approved: the fixes that lose nothing"},
		{plans.KindPlan, "p1", "Reject the plan", plans.ResolutionReject, "", "Rejected"},
		{plans.KindWhenNow, "p1", "Run it now", plans.ResolutionApprove, "", "Approved"},
		{plans.KindWhenNow, "p1", "Wait for my fix hours", plans.ResolutionReject, "", "Rejected"},
		{plans.KindCanary, "p1", "It played right", plans.ResolutionPlayedRight, "", "Recorded: it played right"},
		{plans.KindRelease, "p1", "Fix them tonight", plans.ResolutionTonight, "", "Scheduled for tonight"},
		{plans.KindRelease, "p1", "Fix them now, when the server is idle", plans.ResolutionNowWhenIdle, "", "Scheduled for when the server is idle"},
		{plans.KindWrong, "p1", "Test another film of this kind", plans.ResolutionTestAnother, "", "Another film of this kind will be tested"},
		{plans.KindWrong, "p1", "Don't offer this fix for this device", plans.ResolutionDontOffer, "", "This fix is no longer offered for this device"},
		{plans.KindWrong, "p1", "Hide this copy", plans.ResolutionHideCopy, "", "The copy is hidden"},
		{plans.KindRegression, "", "Undo this fix", plans.ResolutionUndo, "", "Undone"},
		{plans.KindRegression, "", "Keep the copy", plans.ResolutionDismiss, "", "Dismissed"},
		{plans.KindError, "", "Try again", plans.ResolutionRetry, "", "Queued again"},
		{plans.KindError, "", "Dismiss", plans.ResolutionDismiss, "", "Dismissed"},
	}
	for i, c := range cases {
		id := "d" + strconv.Itoa(i)
		m, bs := r.notice(pp, id, c.kind, c.planID)
		b := button(t, bs, c.label)
		if got := r.press(m, b.Data, buttonChat, buttonChat); got != c.answer {
			t.Fatalf("%s %q: answered %q, want %q", c.kind, c.label, got, c.answer)
		}
		given := pp.given()
		a := given[len(given)-1]
		if len(given) != i+1 || a.ID != id || a.A.Resolution != c.resolution || a.A.PlanHash != c.hash ||
			a.A.Symptom != "" || a.A.LossyYes != nil || !a.A.RemindOn.IsZero() || a.A.When != "" || a.A.Note != "" {
			t.Fatalf("%s %q: answer %+v", c.kind, c.label, a)
		}
		if a.By != telegramActor || !a.By.Person() {
			t.Fatalf("answered as %+v", a.By)
		}
		e := r.edit(msgID(m), 1)
		if e["method"] != "editMessageText" || e["text"] != m["text"].(string)+"\n\nAnswered from Telegram: "+c.label+"." ||
			len(rowsOf(e)) != 0 {
			t.Fatalf("%s %q: edit %v", c.kind, c.label, e)
		}
		// Every button of the decision is used.
		for _, x := range bs {
			if st, _ := r.db.TelegramButton(x.Stored.ID); st.UsedAt.IsZero() {
				t.Fatalf("%q still live after the answer", x.Label)
			}
		}
		rows := r.auditRows()
		row := rows[len(rows)-1]
		target := c.planID
		if target == "" {
			target = id
		}
		if len(rows) != i+1 || row.TokenName != "telegram" || row.Role != store.RoleOwner ||
			row.Client != "telegram chat 42" || row.Method != "TELEGRAM" || row.Target != target ||
			row.Outcome != store.AuditOK || row.Status != 200 || row.Code != "" || row.Fields != "resolution" ||
			row.PlanHash != c.hash {
			t.Fatalf("%s %q: audit %+v", c.kind, c.label, row)
		}
	}
}

// An answer that leaves the question open ("I didn't watch it yet", "Later",
// a "played right" the server cannot confirm) is answered so, says why on
// the message, and keeps the buttons working.
func TestATelegramAnswerThatKeepsTheQuestionOpen(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	m, bs := r.notice(pp, "d-test", plans.KindCanary, "p1")
	pp.mu.Lock()
	pp.keep = "You will be reminded on Friday."
	pp.mu.Unlock()
	if got := r.press(m, button(t, bs, "I didn't watch it yet").Data, buttonChat, buttonChat); got != replyStillOpen {
		t.Fatalf("answered %q", got)
	}
	e := r.edit(msgID(m), 1)
	if !strings.HasSuffix(e["text"].(string), "Answered from Telegram: I didn't watch it yet. You will be reminded on Friday.") {
		t.Fatalf("text %q", e["text"])
	}
	if rows := rowsOf(e); len(rows) != 3 || rows[0][0] != "It played right" {
		t.Fatalf("keyboard %v", rows)
	}
	if a := pp.given()[0]; a.A.Resolution != plans.ResolutionDidntWatch || !a.A.RemindOn.IsZero() {
		t.Fatalf("answer %+v", a)
	}
	// The same message answers again.
	if got := r.press(m, button(t, bs, "It played right").Data, buttonChat, buttonChat); got != "Recorded: it played right" {
		t.Fatalf("answered %q", got)
	}
	if n := len(r.auditRows()); n != 2 {
		t.Fatalf("%d audit rows", n)
	}
}

// Every refusal is answered with the real state and changes nothing it
// should not: a changed plan, a decision answered in the page, an expired
// button, another chat's button, a sender not on the allowlist, a second
// press, forged data, a refusal of the fix worker.
func TestATelegramPressRefusals(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	if err := r.db.AddTelegramChat(store.TelegramChat{ChatID: 43, UserID: 43, PairedAt: r.clock.Now()}); err != nil {
		t.Fatal(err)
	}

	t.Run("stale plan hash", func(t *testing.T) {
		m, bs := r.notice(pp, "d-stale", plans.KindPlan, "p1")
		pp.mu.Lock()
		pp.err = &plans.ChangedError{}
		pp.mu.Unlock()
		if got := r.press(m, button(t, bs, "Approve the fixes that lose nothing").Data, buttonChat, buttonChat); got != replyPlanChanged {
			t.Fatalf("answered %q", got)
		}
		e := r.edit(msgID(m), 1)
		if !strings.HasSuffix(e["text"].(string), notePlanChanged) || len(rowsOf(e)) != 0 {
			t.Fatalf("edit %v", e)
		}
		for _, x := range bs {
			if st, _ := r.db.TelegramButton(x.Stored.ID); st.RevokedAt.IsZero() || !st.UsedAt.IsZero() {
				t.Fatalf("%q after a changed plan: %+v", x.Label, st)
			}
		}
		if got := r.press(m, button(t, bs, "Reject the plan").Data, buttonChat, buttonChat); got != replyBadButton {
			t.Fatalf("a revoked button answered %q", got)
		}
		if n := len(pp.given()); n != 1 {
			t.Fatalf("%d answers", n)
		}
		rows := r.auditRows()
		if row := rows[0]; row.Outcome != store.AuditRefused || row.Code != "plan_changed" || row.Status != 409 ||
			row.PlanHash != "hash-1" || row.Target != "p1" {
			t.Fatalf("audit %+v", row)
		}
	})

	t.Run("answered in the page", func(t *testing.T) {
		m, bs := r.notice(pp, "d-page", plans.KindError, "")
		pp.resolve("d-page", plans.ResolutionDismiss, plans.Actor{TokenName: "owner", Role: plans.RoleOwner, Client: "web"})
		// The keyboard goes as soon as the page answers.
		if e := r.edit(msgID(m), 1); len(rowsOf(e)) != 0 {
			t.Fatalf("edit %v", e)
		}
		if got := r.press(m, button(t, bs, "Try again").Data, buttonChat, buttonChat); got != replyAnsweredPage {
			t.Fatalf("answered %q", got)
		}
		if e := r.edit(msgID(m), 2); e["text"] != m["text"].(string)+"\n\n"+replyAnsweredPage+"." {
			t.Fatalf("edit %v", e)
		}
	})

	t.Run("double press", func(t *testing.T) {
		m, bs := r.notice(pp, "d-twice", plans.KindError, "")
		before := len(pp.given())
		if got := r.press(m, button(t, bs, "Try again").Data, buttonChat, buttonChat); got != "Queued again" {
			t.Fatalf("answered %q", got)
		}
		for _, label := range []string{"Try again", "Dismiss"} {
			if got := r.press(m, button(t, bs, label).Data, buttonChat, buttonChat); got != replyAnsweredHere {
				t.Fatalf("%q again: %q", label, got)
			}
		}
		if n := len(pp.given()) - before; n != 1 {
			t.Fatalf("answered %d times", n)
		}
	})

	t.Run("expired", func(t *testing.T) {
		m, bs := r.notice(pp, "d-old", plans.KindRegression, "")
		r.clock.Advance(store.MaxTelegramButtonLife + time.Minute)
		if got := r.press(m, button(t, bs, "Undo this fix").Data, buttonChat, buttonChat); got != replyExpired {
			t.Fatalf("answered %q", got)
		}
		if e := r.edit(msgID(m), 1); !strings.HasSuffix(e["text"].(string), noteButtonsExpired) {
			t.Fatalf("edit %v", e)
		}
		if d, _ := pp.Decision("d-old"); d.State != store.DecisionOpen {
			t.Fatal("an expired button answered")
		}
	})

	t.Run("another chat, a stranger, forged data", func(t *testing.T) {
		m, bs := r.notice(pp, "d-forged", plans.KindError, "")
		retry := button(t, bs, "Try again")
		before := len(pp.given())
		// Chat 43 is paired, but the button was sent to chat 42.
		if got := r.press(m, retry.Data, 43, 43); got != replyBadButton {
			t.Fatalf("another chat: %q", got)
		}
		// The id pressed with a verb it was not sent with.
		if got := r.press(m, "v1:m:"+retry.Stored.ID, buttonChat, buttonChat); got != replyBadButton {
			t.Fatalf("another verb: %q", got)
		}
		id, _ := notify.NewOpaqueID()
		if got := r.press(m, "v1:a:"+id, buttonChat, buttonChat); got != replyBadButton {
			t.Fatalf("an unknown id: %q", got)
		}
		if got := r.press(m, "v1:a:../../media/film.mkv", buttonChat, buttonChat); got != replyBadButton {
			t.Fatalf("a path: %q", got)
		}
		// A sender not on the allowlist gets no answer at all; the store
		// refuses them too.
		r.lastUpdate++
		r.api.push(notify.Update{UpdateID: r.lastUpdate, CallbackQuery: &notify.CallbackQuery{ID: "stranger",
			From: notify.User{ID: 99}, Data: retry.Data, Message: &notify.Message{MessageID: msgID(m),
				Chat: notify.Chat{ID: buttonChat, Type: "private"}}}})
		rep, err := r.n.Press(context.Background(), notify.Press{Verb: notify.VerbAnswer, ID: retry.Stored.ID,
			UserID: 99, ChatID: buttonChat, MessageID: msgID(m)})
		if err != nil || rep.Answer != replyBadButton || !rep.Leave {
			t.Fatalf("a stranger: %+v %v", rep, err)
		}
		if got := r.press(m, retry.Data, buttonChat, buttonChat); got != "Queued again" {
			t.Fatalf("the right press after them: %q", got)
		}
		for _, e := range r.calls("answerCallbackQuery") {
			if e["callback_query_id"] == "stranger" {
				t.Fatal("a stranger was answered")
			}
		}
		if n := len(pp.given()) - before; n != 1 {
			t.Fatalf("answered %d times", n)
		}
		codes := map[string]int{}
		for _, row := range r.auditRows() {
			codes[row.Code]++
		}
		// Only answers are audited: the other verb and the path never reach
		// the store as an answer.
		if codes["wrong_chat"] != 1 || codes["unknown_button"] != 1 || codes["not_paired"] != 1 {
			t.Fatalf("audit codes %v", codes)
		}
	})

	t.Run("busy", func(t *testing.T) {
		m, bs := r.notice(pp, "d-busy", plans.KindRegression, "")
		pp.mu.Lock()
		pp.err = fixqueue.ErrBusy
		pp.mu.Unlock()
		if got := r.press(m, button(t, bs, "Undo this fix").Data, buttonChat, buttonChat); !strings.HasPrefix(got, "Not done: ") {
			t.Fatalf("answered %q", got)
		}
		// The buttons stay and work.
		if got := r.press(m, button(t, bs, "Undo this fix").Data, buttonChat, buttonChat); got != "Undone" {
			t.Fatalf("again: %q", got)
		}
	})
}

// "Something was wrong" puts the symptoms and Back under the same message;
// Back shows the first keyboard again; a symptom answers something_wrong with
// it.
func TestTheSymptomKeyboard(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	m, bs := r.notice(pp, "d-wrong", plans.KindCanary, "p1")
	more := button(t, bs, "Something was wrong")
	if got := r.press(m, more.Data, buttonChat, buttonChat); got != replyWhatWasWrong {
		t.Fatalf("answered %q", got)
	}
	e := r.edit(msgID(m), 1)
	rows := rowsOf(e)
	if e["method"] != "editMessageReplyMarkup" || len(rows) != len(plans.Symptoms)+1 || rows[0][0] != "No picture" ||
		rows[len(rows)-1][0] != "Back" {
		t.Fatalf("symptoms %v", e)
	}
	symptoms := r.keyboardOfMessage(e)
	if got := r.press(m, button(t, symptoms, "Back").Data, buttonChat, buttonChat); got != replyBack {
		t.Fatalf("back: %q", got)
	}
	back := r.keyboardOfMessage(r.edit(msgID(m), 2))
	if len(back) != 3 || back[1].Data != more.Data {
		t.Fatalf("after Back: %v", back)
	}
	// The symptom keyboard left is dead.
	if got := r.press(m, button(t, symptoms, "No sound").Data, buttonChat, buttonChat); got != replyBadButton {
		t.Fatalf("a left keyboard answered %q", got)
	}
	r.press(m, more.Data, buttonChat, buttonChat)
	again := r.keyboardOfMessage(r.edit(msgID(m), 3))
	if got := r.press(m, button(t, again, "No sound").Data, buttonChat, buttonChat); got != "Recorded: something was wrong" {
		t.Fatalf("answered %q", got)
	}
	if e := r.edit(msgID(m), 4); !strings.HasSuffix(e["text"].(string), "Answered from Telegram: Something was wrong — No sound.") {
		t.Fatalf("edit %v", e)
	}
	given := pp.given()
	if len(given) != 1 || given[0].A.Resolution != plans.ResolutionSomethingWrong || given[0].A.Symptom != plans.SymptomNoSound {
		t.Fatalf("answers %+v", given)
	}
	// The dead symptom's press is refused, the live one answers.
	rows2 := r.auditRows()
	if len(rows2) != 2 || rows2[0].Code != "revoked" || rows2[0].Outcome != store.AuditRefused ||
		rows2[1].Fields != "resolution,symptom" || rows2[1].Outcome != store.AuditOK {
		t.Fatalf("audit %+v", rows2)
	}
}

// The symptom keyboard of an SRT sidecar's test offers "The subtitles did not
// show" where a copy's offers "Couldn't find the copy"; the answer is the
// same, and the message says it in the words pressed.
func TestTheSymptomKeyboardOfASidecar(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	for _, c := range []struct {
		id, want, not string
		seen          *plans.Seen
	}{
		{"d-sidecar", sidecarNoSubtitles, "Couldn't find the copy", &plans.Seen{Sidecar: true, Version: "SRT, eng"}},
		{"d-copy", "Couldn't find the copy", sidecarNoSubtitles, &plans.Seen{Version: "a - copy"}},
	} {
		m, bs := r.notice(pp, c.id, plans.KindCanary, "p1")
		pp.mu.Lock()
		d := pp.ds[c.id]
		d.Seen = c.seen
		pp.ds[c.id] = d
		pp.mu.Unlock()
		r.press(m, button(t, bs, "Something was wrong").Data, buttonChat, buttonChat)
		symptoms := r.keyboardOfMessage(r.edit(msgID(m), 1))
		for _, b := range symptoms {
			if b.Label == c.not {
				t.Errorf("%s offers %q", c.id, c.not)
			}
		}
		r.press(m, button(t, symptoms, c.want).Data, buttonChat, buttonChat)
		if e := r.edit(msgID(m), 2); !strings.HasSuffix(e["text"].(string), "Something was wrong — "+c.want+".") {
			t.Errorf("%s: edit %v", c.id, e)
		}
	}
	given := pp.given()
	if len(given) != 2 || given[0].A.Symptom != plans.SymptomCantFindCopy || given[1].A.Symptom != plans.SymptomCantFindCopy {
		t.Fatalf("answers %+v", given)
	}
}

// Under a sidecar's wrong card the button that undoes it removes subtitles, as
// on the page; the answer it stores is the copy's (hide_copy).
func TestASidecarsWrongButtonRemovesSubtitles(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	d := r.openDecision("d-srt", plans.KindWrong, "p1")
	d.Recipe = string(fix.RecipeSRTSidecar)
	pp.mu.Lock()
	pp.ds[d.ID] = d
	pp.mu.Unlock()
	r.n.DecisionOpened(d, "Film a")
	eventuallyTrue(t, "the notice", func() bool { return len(r.messages()) == 1 })
	m := r.messages()[0]
	bs := r.keyboardOfMessage(m)
	if len(bs) != 3 || bs[0].Label != "Test another film of this kind" || bs[1].Label != "Don't offer this fix for this device" ||
		bs[2].Label != sidecarRemove || bs[2].Stored.Resolution != plans.ResolutionHideCopy {
		t.Fatalf("buttons %+v", bs)
	}
	if got := r.press(m, bs[2].Data, buttonChat, buttonChat); got != sidecarRemoved {
		t.Fatalf("answered %q", got)
	}
	if e := r.edit(msgID(m), 1); !strings.HasSuffix(e["text"].(string), "Answered from Telegram: "+sidecarRemove+".") {
		t.Fatalf("edit %v", e)
	}
	if given := pp.given(); len(given) != 1 || given[0].A.Resolution != plans.ResolutionHideCopy {
		t.Fatalf("answers %+v", given)
	}
}

// Under a sidecar's regression card (its test was not right) the undo removes
// the subtitles and the other answer keeps them, as on the page; the answers
// stored are the copy's (undo, dismiss).
func TestASidecarsRegressionButtonsRemoveSubtitles(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	d := r.openDecision("d-srt-reg", plans.KindRegression, "p1")
	d.Recipe = string(fix.RecipeSRTSidecar)
	pp.mu.Lock()
	pp.ds[d.ID] = d
	pp.mu.Unlock()
	r.n.DecisionOpened(d, "Film a")
	eventuallyTrue(t, "the notice", func() bool { return len(r.messages()) == 1 })
	m := r.messages()[0]
	// The card speaks of the subtitles, never of a copy that plays worse.
	if text, _ := m["text"].(string); !strings.Contains(text, "The new subtitles were not right: Film a") ||
		!strings.Contains(text, sidecarRegressionText) || strings.Contains(text, "copy") || strings.Contains(text, "Undo") {
		t.Fatalf("message %q", text)
	}
	bs := r.keyboardOfMessage(m)
	if len(bs) != 2 || bs[0].Label != sidecarRemove || bs[0].Stored.Resolution != plans.ResolutionUndo ||
		bs[1].Label != "Keep the subtitles" || bs[1].Stored.Resolution != plans.ResolutionDismiss {
		t.Fatalf("buttons %+v", bs)
	}
	if got := r.press(m, bs[0].Data, buttonChat, buttonChat); got != sidecarRemoved {
		t.Fatalf("answered %q", got)
	}
	if e := r.edit(msgID(m), 1); !strings.HasSuffix(e["text"].(string), "Answered from Telegram: "+sidecarRemove+".") {
		t.Fatalf("edit %v", e)
	}
	if given := pp.given(); len(given) != 1 || given[0].A.Resolution != plans.ResolutionUndo {
		t.Fatalf("answers %+v", given)
	}
}

// "Show the loss" sends a second message naming each lossy film, what it
// loses and its size, as plain text; its approval carries the plan hash and
// answers the lossy decision; the first message's keyboard goes with it. A
// plan changed since the notice shows no list.
func TestTheLossList(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	m, bs := r.notice(pp, "d-loss", plans.KindLossy, "p1")
	if got := r.press(m, button(t, bs, "Show the loss").Data, buttonChat, buttonChat); got != replyLossBelow {
		t.Fatalf("answered %q", got)
	}
	eventuallyTrue(t, "the list", func() bool { return len(r.messages()) == 2 })
	list := r.messages()[1]
	text := list["text"].(string)
	for _, want := range []string{"Film Two — the Dolby Vision layer — 2.5 GB", "Film <b>Three</b> — picture data the device cannot show — 1.2 GB",
		"(2, 3.7 GB in all)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("list %q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "Film One") || strings.Contains(text, "s2") {
		t.Fatalf("list %q", text)
	}
	if _, ok := list["parse_mode"]; ok {
		t.Fatal("the list has a parse mode")
	}
	lbs := r.keyboardOfMessage(list)
	if len(lbs) != 2 || lbs[0].Label != "Approve the loss for 2 films" || lbs[0].Stored.PlanHash != "hash-1" ||
		lbs[1].Label != "Reject" || lbs[1].Stored.PlanHash != "" || lbs[0].Stored.Keyboard != KeyboardLoss {
		t.Fatalf("list buttons %v", lbs)
	}
	if got := r.press(list, lbs[0].Data, buttonChat, buttonChat); got != "Approved" {
		t.Fatalf("answered %q", got)
	}
	if e := r.edit(msgID(list), 1); !strings.HasSuffix(e["text"].(string), "Answered from Telegram: Approve the lossy fixes.") {
		t.Fatalf("edit %v", e)
	}
	if e := r.edit(msgID(m), 1); len(rowsOf(e)) != 0 {
		t.Fatalf("the notice keeps its keyboard: %v", e)
	}
	if a := pp.given(); len(a) != 1 || a[0].A.Resolution != plans.ResolutionApprove || a[0].A.PlanHash != "hash-1" {
		t.Fatalf("answers %+v", a)
	}

	// A plan changed since the notice: no list, the buttons go.
	m2, bs2 := r.notice(pp, "d-loss2", plans.KindLossy, "p1")
	p := pp.fakePlans["p1"]
	p.PlanHash = "hash-2"
	pp.fakePlans["p1"] = p
	if got := r.press(m2, button(t, bs2, "Show the loss").Data, buttonChat, buttonChat); got != replyPlanChanged {
		t.Fatalf("answered %q", got)
	}
	time.Sleep(20 * time.Millisecond)
	if n := len(r.messages()); n != 3 {
		t.Fatalf("%d messages: a list was sent for a changed plan", n)
	}
}

// Buttons are revoked, and their keyboards removed, when the chat is removed
// and when Telegram is switched off.
func TestTelegramButtonsRevokedWithTheChatOrTelegram(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	m, bs := r.notice(pp, "d-chat", plans.KindError, "")
	if code, _ := r.call("DELETE", "/notifications/telegram/chats/42", ""); code != 200 {
		t.Fatal(code)
	}
	if e := r.edit(msgID(m), 1); len(rowsOf(e)) != 0 {
		t.Fatalf("edit %v", e)
	}
	for _, x := range bs {
		if st, _ := r.db.TelegramButton(x.Stored.ID); st.RevokedAt.IsZero() {
			t.Fatalf("%q survived its chat", x.Label)
		}
	}

	if err := r.db.AddTelegramChat(store.TelegramChat{ChatID: buttonChat, UserID: buttonChat, PairedAt: r.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	m2, bs2 := r.notice(pp, "d-off", plans.KindError, "")
	r.put(`{"telegram":{"enabled":false}}`)
	if e := r.edit(msgID(m2), 1); len(rowsOf(e)) != 0 {
		t.Fatalf("edit %v", e)
	}
	for _, x := range bs2 {
		if st, _ := r.db.TelegramButton(x.Stored.ID); st.RevokedAt.IsZero() {
			t.Fatalf("%q survived Telegram off", x.Label)
		}
	}
	// Back on: the old buttons stay dead.
	r.put(`{"telegram":{"enabled":true}}`)
	if got := r.press(m2, button(t, bs2, "Dismiss").Data, buttonChat, buttonChat); got != replyBadButton {
		t.Fatalf("answered %q", got)
	}
	if d, _ := pp.Decision("d-off"); d.State != store.DecisionOpen {
		t.Fatal("a revoked button answered")
	}
}

// With the real plans service: a press answers through the resolve code and
// the decision records the owner via Telegram; a decision answered through
// the service elsewhere loses its keyboard.
func TestATelegramPressThroughThePlansService(t *testing.T) {
	r := buttonRig(t, nil)
	svc := plans.New(plans.Config{Store: r.db, Audit: r.db, Logf: t.Logf, OnOpen: r.n.DecisionOpened,
		OnResolve: r.n.DecisionResolved})
	r.n.UsePlans(svc)
	failed := func(id string) {
		svc.FixFinished(fixqueue.Record{ID: id, PlanID: "plan1", Title: "Film " + id, State: fixqueue.StateFailed,
			Error: "tool exited 1"})
	}
	failed("fix1")
	eventuallyTrue(t, "the error notice", func() bool { return len(r.messages()) == 1 })
	m := r.messages()[0]
	bs := r.keyboardOfMessage(m)
	if got := r.press(m, button(t, bs, "Dismiss").Data, buttonChat, buttonChat); got != "Dismissed" {
		t.Fatalf("answered %q", got)
	}
	ds, err := svc.Decisions(store.DecisionFilter{FixID: "fix1"})
	if err != nil || len(ds) != 1 {
		t.Fatalf("%+v %v", ds, err)
	}
	d := ds[0]
	if d.State != store.DecisionResolved || d.Resolution != plans.ResolutionDismiss || d.ResolvedBy == nil ||
		*d.ResolvedBy != telegramActor {
		t.Fatalf("decision %+v", d)
	}
	if rows := r.auditRows(); len(rows) != 1 || rows[0].Target != "plan1" || rows[0].Outcome != store.AuditOK {
		t.Fatalf("audit %+v", rows)
	}

	failed("fix2")
	eventuallyTrue(t, "the second notice", func() bool { return len(r.messages()) == 2 })
	m2 := r.messages()[1]
	bs2 := r.keyboardOfMessage(m2)
	ds, _ = svc.Decisions(store.DecisionFilter{FixID: "fix2"})
	if _, err := svc.Resolve(ds[0].ID, plans.ResolutionDismiss, "", plans.Actor{TokenName: "owner", Role: plans.RoleOwner,
		Client: "web"}, ""); err != nil {
		t.Fatal(err)
	}
	if e := r.edit(msgID(m2), 1); len(rowsOf(e)) != 0 {
		t.Fatalf("edit %v", e)
	}
	if got := r.press(m2, button(t, bs2, "Try again").Data, buttonChat, buttonChat); got != replyAnsweredPage {
		t.Fatalf("answered %q", got)
	}
}

// A loss list that does not fit one message says so and is incomplete, so
// no button approves films it does not show; a short one is complete.
func TestALossListThatDoesNotFitOffersNoApproval(t *testing.T) {
	long := strings.Repeat("A very long film title ", 6)
	var items []plans.Item
	for i := 0; i < 35; i++ {
		items = append(items, plans.Item{SourceID: strconv.Itoa(i), Title: long, ActionClass: plans.ClassLossy,
			Size: 4e9, Loss: "the enhancement layer is full (FEL): it carries picture data that profile 8.1 cannot keep"})
	}
	text, complete := lossText(items)
	if complete || !strings.Contains(text, "Too many to approve here") || utf8.RuneCountInString(text) > 4096 {
		t.Fatalf("complete %v, %d characters: %s", complete, utf8.RuneCountInString(text), text[len(text)-200:])
	}
	if text, complete := lossText(items[:2]); !complete || strings.Contains(text, "Too many") {
		t.Fatalf("two films: complete %v: %s", complete, text)
	}
	many := make([]plans.Item, lossListMax+1)
	for i := range many {
		many[i] = plans.Item{SourceID: strconv.Itoa(i), Title: "F", Size: 1}
	}
	if _, complete := lossText(many); complete {
		t.Fatal("over the film cap counted as complete")
	}
}

// Pressed through: a loss list too long for one message carries no button
// that approves the films, only Reject.
func TestALongLossListIsRejectOnly(t *testing.T) {
	fp := pressPlan()
	p := fp["p1"]
	for i := 0; i < lossListMax+5; i++ {
		p.Items = append(p.Items, plans.Item{SourceID: "x" + strconv.Itoa(i), Title: "Film " + strconv.Itoa(i),
			ActionClass: plans.ClassLossy, State: plans.ItemPending, Size: 1e9})
	}
	fp["p1"] = p
	r, pp := pressRig(t, fp)
	m, bs := r.notice(pp, "d-long", plans.KindLossy, "p1")
	if got := r.press(m, button(t, bs, "Show the loss").Data, buttonChat, buttonChat); got != replyLossBelow {
		t.Fatalf("answered %q", got)
	}
	eventuallyTrue(t, "the list", func() bool { return len(r.messages()) == 2 })
	list := r.messages()[1]
	if !strings.Contains(list["text"].(string), "Too many to approve here") {
		t.Fatalf("list %q", list["text"])
	}
	if lbs := r.keyboardOfMessage(list); len(lbs) != 1 || lbs[0].Label != "Reject" {
		t.Fatalf("list buttons %v", lbs)
	}
}

// A release answers what it really did: "Scheduled" when the held films of
// the kind went on to the fix queue (by then they are queued, with a fix id),
// "Nothing queued" when none did (all waiting for their lossy yes).
func TestATelegramReleaseSaysWhatItQueued(t *testing.T) {
	for _, c := range []struct {
		name   string
		moved  func(*plans.Item)
		answer string
	}{
		{"queued", func(it *plans.Item) { it.State, it.FixID = "queued", "fx-"+it.SourceID }, "Scheduled for tonight"},
		{"lossy wait", func(it *plans.Item) { it.State = plans.ItemPending }, "Nothing queued"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fp := pressPlan()
			fp["p3"] = plans.Plan{ID: "p3", State: plans.StateApproved, PlanHash: "hash-3", Items: []plans.Item{
				{SourceID: "h1", Title: "Held One", Recipe: "r1", State: plans.ItemHeld, Size: 1e9},
				{SourceID: "h2", Title: "Held Two", Recipe: "r1", State: plans.ItemHeld, Size: 1e9},
			}}
			r, pp := pressRig(t, fp)
			m, bs := r.notice(pp, "d-rel", plans.KindRelease, "p3")
			pp.mu.Lock()
			d := pp.ds["d-rel"]
			d.Card.Recipe = "r1"
			pp.ds["d-rel"] = d
			pp.after = func() {
				p := fp["p3"]
				for i := range p.Items {
					c.moved(&p.Items[i])
				}
				fp["p3"] = p
			}
			pp.mu.Unlock()
			if got := r.press(m, button(t, bs, "Fix them tonight").Data, buttonChat, buttonChat); got != c.answer {
				t.Fatalf("answered %q, want %q", got, c.answer)
			}
		})
	}
}
