package server

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// fakePlans hands the notifier plans by id.
type fakePlans map[string]plans.Plan

func (f fakePlans) Get(id string) (plans.Plan, error) {
	p, ok := f[id]
	if !ok {
		return plans.Plan{}, plans.ErrNotFound
	}
	return p, nil
}

// Decision and ResolveWith: these plans answer no decision (the press tests
// use pressPlans).
func (f fakePlans) Decision(string) (plans.Decision, error) {
	return plans.Decision{}, plans.ErrNotFound
}
func (f fakePlans) ResolveWith(string, plans.Answer, plans.Actor) (plans.Decision, error) {
	return plans.Decision{}, plans.ErrNotFound
}

const buttonChat = int64(42)

// buttonRig is a notifier with Telegram on, one paired chat, no external base
// URL, and the plans given.
func buttonRig(t *testing.T, ps fakePlans) *notifyRig {
	t.Helper()
	r := newNotifyRig(t, "")
	if err := r.db.AddTelegramChat(store.TelegramChat{ChatID: buttonChat, UserID: buttonChat, PairedAt: r.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	if ps != nil {
		r.n.UsePlans(ps)
	}
	r.put(`{"telegram":{"enabled":true,"token":"` + tokA + `"}}`)
	return r
}

// openDecision opens a decision in the store and returns it as the plans
// service would announce it.
func (r *notifyRig) openDecision(id, kind, planID string) plans.Decision {
	r.t.Helper()
	if _, _, err := r.db.OpenDecision(store.DecisionRow{ID: id, Kind: kind, PlanID: planID, CreatedAt: r.clock.Now()}); err != nil {
		r.t.Fatal(err)
	}
	return plans.Decision{ID: id, Kind: kind, PlanID: planID, State: store.DecisionOpen, CreatedAt: r.clock.Now()}
}

// messages are the sent messages so far.
func (r *notifyRig) messages() []map[string]any {
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	return append([]map[string]any(nil), r.api.msgs...)
}

// sentButton is one button as Telegram received it, with what the store
// keeps for its id.
type sentButton struct {
	Row    int
	Label  string
	Data   string
	Stored store.TelegramButton
}

// keyboardOfMessage reads a sent message's keyboard and looks every button
// up in the store.
func (r *notifyRig) keyboardOfMessage(m map[string]any) []sentButton {
	r.t.Helper()
	mk, _ := m["reply_markup"].(map[string]any)
	if mk == nil {
		return nil
	}
	var out []sentButton
	rows, _ := mk["inline_keyboard"].([]any)
	for i, row := range rows {
		for _, x := range row.([]any) {
			b := x.(map[string]any)
			data := b["callback_data"].(string)
			verb, id, err := notify.ParseCallback(data)
			if err != nil {
				r.t.Fatalf("callback data %q: %v", data, err)
			}
			// The message id is recorded just after Telegram answers.
			var st store.TelegramButton
			eventuallyTrue(r.t, "the button's message id", func() bool {
				var err error
				st, err = r.db.TelegramButton(id)
				if err != nil {
					r.t.Fatalf("button %q is not stored: %v", data, err)
				}
				return st.MessageID != 0
			})
			if st.Verb != string(verb) {
				r.t.Fatalf("button %q stored with verb %q", data, st.Verb)
			}
			out = append(out, sentButton{Row: i, Label: b["text"].(string), Data: data, Stored: st})
		}
	}
	return out
}

// The words a person reads on each kind's buttons, in order, with the
// answer each stores, whether a phone shows them in one row, and which
// carry the plan hash.
var wantButtons = map[string]struct {
	labels  []string
	answers []string
	oneRow  bool
	bound   []bool
}{
	// A plan with lossy films waiting: approving it whole is not offered here.
	plans.KindPlan: {[]string{"Approve the fixes that lose nothing", "Reject the plan"},
		[]string{"a/lossless_only", "a/reject"}, false, []bool{true, false}},
	plans.KindLossy:   {[]string{"Show the loss"}, []string{"m/approve/loss"}, true, []bool{true}},
	plans.KindWhenNow: {[]string{"Run it now", "Wait for my fix hours"}, []string{"a/approve", "a/reject"}, false, nil},
	plans.KindCanary: {[]string{"It played right", "Something was wrong", "I didn't watch it yet"},
		[]string{"a/played_right", "m/something_wrong/symptoms", "a/didnt_watch"}, false, nil},
	plans.KindRelease: {[]string{"Fix them tonight", "Fix them now, when the server is idle", "Later"},
		[]string{"a/tonight", "a/now_when_idle", "a/later"}, false, nil},
	plans.KindWrong: {[]string{"Test another film of this kind", "Don't offer this fix for this device", "Hide this copy"},
		[]string{"a/test_another", "a/dont_offer", "a/hide_copy"}, false, nil},
	plans.KindRegression: {[]string{"Undo this fix", "Keep the copy"}, []string{"a/undo", "a/dismiss"}, true, nil},
	plans.KindError:      {[]string{"Try again", "Dismiss"}, []string{"a/retry", "a/dismiss"}, true, nil},
}

// Every decision kind with buttons sends them to the paired chat even with no
// external base URL: the page's words on each, the answer each stores, the
// plan hash on each approval, one row for short labels, the message id
// recorded, no link and no path anywhere. Purge conflicts go without buttons.
func TestDecisionNoticesCarryTheirKindsButtons(t *testing.T) {
	expires := time.Date(2026, 3, 6, 0, 0, 0, 0, time.UTC)
	ps := fakePlans{"p1": {ID: "p1", State: plans.StateProposed, PlanHash: "hash-1", ExpiresAt: expires, Items: []plans.Item{
		{SourceID: "s1", ActionClass: plans.ClassLossless, State: plans.ItemPending},
		{SourceID: "s2", ActionClass: plans.ClassLossy, State: plans.ItemPending},
	}}}
	r := buttonRig(t, ps)
	kinds := []string{plans.KindPlan, plans.KindLossy, plans.KindWhenNow, plans.KindCanary,
		plans.KindRelease, plans.KindWrong, plans.KindRegression, plans.KindError, plans.KindPurgeConflict}
	for i, kind := range kinds {
		id := "dec-" + kind
		r.n.DecisionOpened(r.openDecision(id, kind, "p1"), "Film a")
		eventuallyTrue(t, kind+" notice", func() bool { return len(r.messages()) == i+1 })
		m := r.messages()[i]
		text := m["text"].(string)
		// Titles only: the plan's items and their files never reach the text.
		if m["chat_id"] != float64(buttonChat) || !strings.Contains(text, ": Film a") || strings.Contains(text, "http") ||
			strings.Contains(text, "#/decisions") || strings.Contains(text, "s1") || strings.Contains(text, "/") {
			t.Fatalf("%s: %v", kind, m)
		}
		if _, ok := m["parse_mode"]; ok {
			t.Fatalf("%s: sent with a parse mode", kind)
		}
		got := r.keyboardOfMessage(m)
		want, ok := wantButtons[kind]
		if !ok {
			if len(got) != 0 {
				t.Fatalf("%s: buttons %v", kind, got)
			}
			continue
		}
		if len(got) != len(want.labels) {
			t.Fatalf("%s: %d buttons, want %v", kind, len(got), want.labels)
		}
		for j, b := range got {
			st := b.Stored
			answer := st.Verb + "/" + st.Resolution
			if st.Arg != "" {
				answer += "/" + st.Arg
			}
			if b.Label != want.labels[j] || answer != want.answers[j] {
				t.Errorf("%s button %d: %q %s, want %q %s", kind, j, b.Label, answer, want.labels[j], want.answers[j])
			}
			if (want.oneRow && b.Row != 0) || (!want.oneRow && b.Row != j) {
				t.Errorf("%s button %d on row %d", kind, j, b.Row)
			}
			bound := want.bound != nil && want.bound[j]
			if (st.PlanHash == "hash-1") != bound || (!bound && st.PlanHash != "") {
				t.Errorf("%s button %d: plan hash %q", kind, j, st.PlanHash)
			}
			if st.DecisionID != id || st.ChatID != buttonChat || st.MessageID != int64(m["message_id"].(float64)) ||
				st.Keyboard != KeyboardMain || len(b.Data) > notify.MaxCallbackData || strings.Contains(b.Data, "/") {
				t.Errorf("%s button %d: %+v %q", kind, j, st, b.Data)
			}
			// A plan's buttons last as long as the plan; others the cap.
			wantExp := r.clock.Now().Add(store.MaxTelegramButtonLife)
			if kind == plans.KindPlan || kind == plans.KindLossy {
				wantExp = expires
			}
			if !st.ExpiresAt.Equal(wantExp) {
				t.Errorf("%s button %d expires %v, want %v", kind, j, st.ExpiresAt, wantExp)
			}
		}
	}
}

// A plan without lossy items waiting has no "lossless only" button; an ended
// plan, an unknown one, or no plans at all send a plan's notice without
// buttons, since an approval must name the plan it was shown.
func TestPlanButtonsFollowThePlan(t *testing.T) {
	ps := fakePlans{
		"lossless": {ID: "lossless", State: plans.StateProposed, PlanHash: "h-ll", Items: []plans.Item{
			{SourceID: "s1", ActionClass: plans.ClassLossless, State: plans.ItemPending},
			{SourceID: "s2", ActionClass: plans.ClassLossy, State: "rejected"},
		}},
		"ended": {ID: "ended", State: "cancelled", PlanHash: "h-end"},
	}
	r := buttonRig(t, ps)
	r.n.DecisionOpened(r.openDecision("d-ll", plans.KindPlan, "lossless"), "")
	eventuallyTrue(t, "the plan notice", func() bool { return len(r.messages()) == 1 })
	var labels []string
	for _, b := range r.keyboardOfMessage(r.messages()[0]) {
		labels = append(labels, b.Label)
		if b.Stored.Resolution != plans.ResolutionReject && b.Stored.PlanHash != "h-ll" {
			t.Errorf("%q bound to %q", b.Label, b.Stored.PlanHash)
		}
		// No expiry on the plan: the cap.
		if !b.Stored.ExpiresAt.Equal(r.clock.Now().Add(store.MaxTelegramButtonLife)) {
			t.Errorf("%q expires %v", b.Label, b.Stored.ExpiresAt)
		}
	}
	if !reflect.DeepEqual(labels, []string{"Approve the plan", "Reject the plan"}) {
		t.Fatalf("labels %v", labels)
	}

	r.n.DecisionOpened(r.openDecision("d-end", plans.KindPlan, "ended"), "")
	r.n.DecisionOpened(r.openDecision("d-gone", plans.KindLossy, "nowhere"), "")
	eventuallyTrue(t, "two more notices", func() bool { return len(r.messages()) == 3 })
	for _, m := range r.messages()[1:] {
		if _, ok := m["reply_markup"]; ok {
			t.Fatalf("buttons on %v", m)
		}
	}

	bare := buttonRig(t, nil)
	bare.n.DecisionOpened(bare.openDecision("d-bare", plans.KindPlan, "lossless"), "")
	bare.n.DecisionOpened(bare.openDecision("d-err", plans.KindError, ""), "Film")
	eventuallyTrue(t, "the notices without plans", func() bool { return len(bare.messages()) == 2 })
	if _, ok := bare.messages()[0]["reply_markup"]; ok {
		t.Fatal("a plan's buttons without its plan")
	}
	if got := bare.keyboardOfMessage(bare.messages()[1]); len(got) != 2 {
		t.Fatalf("an error's buttons need no plan: %v", got)
	}
}

// A test asked again carries its buttons too, each message its own ids, and
// goes without a link when none is set.
func TestATestAskedAgainCarriesButtons(t *testing.T) {
	r := buttonRig(t, nil)
	d := r.openDecision("d-test", plans.KindCanary, "p1")
	d.Seen = &plans.Seen{Device: "Living room TV"}
	r.n.DecisionAsked(d, "Film a", plans.AskPrompt)
	r.n.DecisionAsked(d, "Film a", plans.AskReminder)
	eventuallyTrue(t, "two asks", func() bool { return len(r.messages()) == 2 })
	a, b := r.keyboardOfMessage(r.messages()[0]), r.keyboardOfMessage(r.messages()[1])
	if len(a) != 3 || len(b) != 3 || a[0].Data == b[0].Data || a[0].Stored.MessageID == b[0].Stored.MessageID {
		t.Fatalf("%v\n%v", a, b)
	}
	if text := r.messages()[0]["text"].(string); !strings.Contains(text, "Living room TV") || strings.Contains(text, "http") {
		t.Fatalf("text %q", text)
	}
}

// A decision answered before its notice went out sends nothing; a notice that
// could not be sent leaves its buttons revoked, so no press of them counts;
// a webhook gets a decision only with its link, and never buttons.
func TestDecisionButtonsAndDelivery(t *testing.T) {
	r := buttonRig(t, nil)
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"}}`)

	d := r.openDecision("d-gone", plans.KindError, "")
	if _, err := r.db.ResolveDecision(d.ID, r.clock.Now(), func(store.DecisionRow) (json.RawMessage, error) { return json.RawMessage(`{}`), nil }); err != nil {
		t.Fatal(err)
	}
	r.n.DecisionOpened(d, "Film")
	time.Sleep(30 * time.Millisecond)
	if len(r.messages()) != 0 || len(rc.got()) != 0 {
		t.Fatalf("an answered decision was sent: %v %v", r.messages(), rc.got())
	}

	r.api.mu.Lock()
	r.api.fail = 400
	r.api.mu.Unlock()
	r.n.DecisionOpened(r.openDecision("d-fail", plans.KindError, ""), "Film")
	var ids []string
	eventuallyTrue(t, "the unsent buttons", func() bool {
		ids = r.buttonIDsOf("d-fail")
		return len(ids) == 2
	})
	eventuallyTrue(t, "the revocation", func() bool {
		b, err := r.db.TelegramButton(ids[0])
		return err == nil && !b.RevokedAt.IsZero()
	})
	for _, id := range ids {
		if _, err := r.db.CheckTelegramButton(id, "a", buttonChat, buttonChat, 0, r.clock.Now()); !errors.Is(err, store.ErrButtonRevoked) {
			t.Fatalf("an unsent button: %v", err)
		}
	}
	r.api.mu.Lock()
	r.api.fail = 0
	r.api.mu.Unlock()

	// With a link, the webhook gets the decision without buttons; Telegram
	// gets both.
	r.put(`{"external_base_url":"https://dpd.example"}`)
	r.n.DecisionOpened(r.openDecision("d-link", plans.KindRegression, ""), "Film")
	eventuallyTrue(t, "both channels", func() bool { return len(r.messages()) == 1 && len(rc.got()) == 1 })
	if w := rc.got()[0]; w["link"] != "https://dpd.example/#/decisions/d-link" || w["keyboard"] != nil || w["buttons"] != nil {
		t.Fatalf("webhook %v", w)
	}
	m := r.messages()[0]
	if !strings.Contains(m["text"].(string), "https://dpd.example/#/decisions/d-link") || len(r.keyboardOfMessage(m)) != 2 {
		t.Fatalf("telegram %v", m)
	}
}

// buttonIDsOf is the ids of the buttons the notifier stored for a decision.
func (r *notifyRig) buttonIDsOf(decisionID string) []string {
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	var out []string
	for _, b := range r.rec.created {
		if b.DecisionID == decisionID {
			out = append(out, b.ID)
		}
	}
	return out
}

// Labels are laid out one per row unless every one is short.
func TestButtonRows(t *testing.T) {
	for _, c := range []struct {
		labels []string
		want   []int
	}{
		{[]string{"Try again", "Dismiss"}, []int{0, 0}},
		{[]string{"Approve the plan", "Reject"}, []int{0, 1}},
		{[]string{"a", "b", "c", "d"}, []int{0, 1, 2, 3}},
		{nil, []int{}},
	} {
		if got := buttonRows(c.labels); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: %v, want %v", c.labels, got, c.want)
		}
	}
	// Every kind with buttons answers with a resolution its kind takes.
	for kind, bs := range decisionButtons {
		for _, b := range bs {
			ok := false
			for _, res := range plans.Resolutions[kind] {
				ok = ok || res == b.Resolution
			}
			if !ok || b.Label == "" {
				t.Errorf("%s: %+v", kind, b)
			}
		}
	}
	if _, ok := decisionButtons[plans.KindPurgeConflict]; ok {
		t.Error("purge conflicts are answered on the page only")
	}
}

// With every undo refused (PLAYDOCARR_FIX=off) a decision goes without the buttons
// that undo or hide a copy, as the page leaves those answers out.
func TestNoUndoOrHideButtonsWhileUndoIsOff(t *testing.T) {
	r := buttonRig(t, fakePlans{})
	r.n.UseUndoOff(func() bool { return true })
	for i, c := range []struct {
		kind string
		want []string
	}{
		{plans.KindRegression, []string{"Keep the copy"}},
		{plans.KindWrong, []string{"Test another film of this kind", "Don't offer this fix for this device"}},
	} {
		r.n.DecisionOpened(r.openDecision("dec-off-"+c.kind, c.kind, ""), "Film a")
		eventuallyTrue(t, c.kind+" notice", func() bool { return len(r.messages()) == i+1 })
		got := r.keyboardOfMessage(r.messages()[i])
		var labels []string
		for _, b := range got {
			labels = append(labels, b.Label)
		}
		if strings.Join(labels, "|") != strings.Join(c.want, "|") {
			t.Fatalf("%s: %v, want %v", c.kind, labels, c.want)
		}
	}
}
