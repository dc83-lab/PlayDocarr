package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// lostAnswerRig is buttonRig with a client that gives up on an answer after
// a short wait, so that a held answer from the fake Telegram is lost.
func lostAnswerRig(t *testing.T) *notifyRig {
	t.Helper()
	r := newNotifyRigWith(t, "", notify.NewClient(300*time.Millisecond, 0))
	if err := r.db.AddTelegramChat(store.TelegramChat{ChatID: buttonChat, UserID: buttonChat, PairedAt: r.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	r.put(`{"telegram":{"enabled":true,"token":"` + tokA + `"}}`)
	return r
}

func (r *notifyRig) tries() int {
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	return r.api.tries
}

// buttonsOf counts the buttons the notifier stored for a decision.
func (r *notifyRig) buttonsOf(decisionID string) int {
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	n := 0
	for _, b := range r.rec.created {
		if b.DecisionID == decisionID {
			n++
		}
	}
	return n
}

// A decision event Telegram accepted is never sent to that chat again: a
// repeat of the same event id sends nothing and stores no new buttons.
func TestATelegramSendAcceptedIsNotSentAgain(t *testing.T) {
	r, pp := pressRig(t, pressPlan())
	r.notice(pp, "d1", plans.KindError, "")
	buttons := r.buttonsOf("d1")
	if buttons == 0 {
		t.Fatal("the decision was sent without buttons")
	}
	d, _ := pp.Decision("d1")
	r.n.DecisionOpened(d, "Film d1") // the same event again
	// The queue is one worker in order: once the next decision is out, the
	// repeat was handled.
	r.notice(pp, "d2", plans.KindError, "")
	msgs := r.messages()
	if len(msgs) != 2 || r.tries() != 2 {
		t.Fatalf("messages %d, tries %d; want 2 and 2", len(msgs), r.tries())
	}
	if !strings.Contains(msgs[1]["text"].(string), "Film d2") {
		t.Fatalf("second message is not d2's: %v", msgs[1]["text"])
	}
	if got := r.buttonsOf("d1"); got != buttons {
		t.Fatalf("the repeat stored buttons: %d, was %d", got, buttons)
	}
}

// A send whose answer is lost may have been delivered and the Bot API cannot
// say: it is tried exactly once more, never the full three tries. Both
// answers lost: two sends, the failure on the channel's status.
func TestATelegramSendWhoseAnswersAreLostIsTriedOnceMore(t *testing.T) {
	r := lostAnswerRig(t)
	r.api.mu.Lock()
	r.api.hold = 10
	r.api.mu.Unlock()
	r.n.DecisionOpened(r.openDecision("d1", plans.KindError, ""), "Film d1")
	eventuallyTrue(t, "the failure", func() bool { return r.n.channelStatus(ChannelTelegram).LastError != "" })
	if got := r.n.channelStatus(ChannelTelegram).LastError; got != "sendMessage: timeout" {
		t.Fatalf("status %q", got)
	}
	if r.tries() != 2 {
		t.Fatalf("tries %d, want 2", r.tries())
	}
}

// The documented at-least-once case: the first answer is lost, the second
// try is answered, and the person can get the message twice. Once accepted,
// a repeat of the event sends nothing more.
func TestATelegramSendWhoseFirstAnswerIsLostCanArriveTwice(t *testing.T) {
	r := lostAnswerRig(t)
	r.api.mu.Lock()
	r.api.hold = 1
	r.api.mu.Unlock()
	d := r.openDecision("d1", plans.KindError, "")
	r.n.DecisionOpened(d, "Film d1")
	eventuallyTrue(t, "the delivery", func() bool { return !r.n.channelStatus(ChannelTelegram).LastOK.IsZero() })
	if st := r.n.channelStatus(ChannelTelegram); st.LastError != "" {
		t.Fatalf("status %+v", st)
	}
	if len(r.messages()) != 2 || r.tries() != 2 {
		t.Fatalf("messages %d, tries %d; want 2 and 2", len(r.messages()), r.tries())
	}
	r.n.DecisionOpened(d, "Film d1")
	r.n.DecisionOpened(r.openDecision("d2", plans.KindError, ""), "Film d2")
	eventuallyTrue(t, "the next decision", func() bool { return len(r.messages()) == 3 })
	if r.tries() != 3 {
		t.Fatalf("tries %d, want 3", r.tries())
	}
}

// An answer that did come back (here 503) is no lost answer: the full three
// tries still run.
func TestATelegramSendRefusedIsTriedThreeTimes(t *testing.T) {
	r := lostAnswerRig(t)
	r.api.mu.Lock()
	r.api.fail = 503
	r.api.mu.Unlock()
	r.n.DecisionOpened(r.openDecision("d1", plans.KindError, ""), "Film d1")
	eventuallyTrue(t, "the failure", func() bool { return r.n.channelStatus(ChannelTelegram).LastError != "" })
	if r.tries() != 3 {
		t.Fatalf("tries %d, want 3", r.tries())
	}
}
