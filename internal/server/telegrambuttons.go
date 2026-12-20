package server

import (
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// Telegram decision buttons (decision 2026-12-08-telegram-decision-buttons).
// Each decision notice sent to a paired chat carries the buttons of its kind;
// every button is stored as a single-use opaque id bound to the decision, its
// answer, the chat and the message.

// Keyboards a button belongs to: the first one under the notice, and the
// second steps a "more" button opens.
const (
	KeyboardMain     = "main"
	KeyboardSymptoms = "symptoms" // a test that went wrong: what was wrong
	KeyboardLoss     = "loss"     // a lossy approval: each film and what it loses
)

// decisionButton is one button of a kind's first keyboard. A VerbMore button
// names in Arg the second-step keyboard it opens and in Resolution the answer
// that step leads to. Bind: the answer approves a plan, so the button carries
// the plan hash the message was built from.
type decisionButton struct {
	Verb       notify.Verb
	Label      string
	Resolution string
	Arg        string
	Bind       bool
	// OnlyWithLossy: shown only while the plan has lossy items waiting.
	OnlyWithLossy bool
	// OnlyWithoutLossy: shown only while the plan has no lossy item waiting.
	// "Approve the plan" approves every pending item, so with lossy ones
	// waiting it is not offered here: their loss is approved film by film
	// from the loss list (the lossy decision), never by this button.
	OnlyWithoutLossy bool
	// SidecarLabel is the label under a question about an SRT sidecar, where
	// it differs (app.js SRTRES): subtitles beside the film, not a copy.
	SidecarLabel string
}

// decisionButtons are the first keyboards per decision kind, labelled with the
// page's words for the same answers. A kind not listed (purge conflicts) is
// answered on the page only, like the bulk answers (hide every copy of a kind,
// a whole-kind dismiss); release buttons never approve lossy held films, and
// "I didn't watch it yet" takes the default reminder day.
var decisionButtons = map[string][]decisionButton{
	plans.KindPlan: {
		{Verb: notify.VerbAnswer, Label: "Approve the plan", Resolution: plans.ResolutionApprove, Bind: true,
			OnlyWithoutLossy: true},
		{Verb: notify.VerbAnswer, Label: "Approve the fixes that lose nothing", Resolution: plans.ResolutionLosslessOnly, Bind: true,
			OnlyWithLossy: true},
		{Verb: notify.VerbAnswer, Label: "Reject the plan", Resolution: plans.ResolutionReject},
	},
	plans.KindLossy: {
		{Verb: notify.VerbMore, Label: "Show the loss", Resolution: plans.ResolutionApprove, Arg: KeyboardLoss, Bind: true},
	},
	plans.KindWhenNow: {
		{Verb: notify.VerbAnswer, Label: "Run it now", Resolution: plans.ResolutionApprove},
		{Verb: notify.VerbAnswer, Label: "Wait for my fix hours", Resolution: plans.ResolutionReject},
	},
	plans.KindCanary: {
		{Verb: notify.VerbAnswer, Label: "It played right", Resolution: plans.ResolutionPlayedRight},
		{Verb: notify.VerbMore, Label: "Something was wrong", Resolution: plans.ResolutionSomethingWrong, Arg: KeyboardSymptoms},
		{Verb: notify.VerbAnswer, Label: "I didn't watch it yet", Resolution: plans.ResolutionDidntWatch},
	},
	plans.KindRelease: {
		{Verb: notify.VerbAnswer, Label: "Fix them tonight", Resolution: plans.ResolutionTonight},
		{Verb: notify.VerbAnswer, Label: "Fix them now, when the server is idle", Resolution: plans.ResolutionNowWhenIdle},
		{Verb: notify.VerbAnswer, Label: "Later", Resolution: plans.ResolutionLater},
	},
	plans.KindWrong: {
		{Verb: notify.VerbAnswer, Label: "Test another film of this kind", Resolution: plans.ResolutionTestAnother},
		{Verb: notify.VerbAnswer, Label: "Don't offer this fix for this device", Resolution: plans.ResolutionDontOffer},
		{Verb: notify.VerbAnswer, Label: "Hide this copy", Resolution: plans.ResolutionHideCopy, SidecarLabel: sidecarRemove},
	},
	plans.KindRegression: {
		{Verb: notify.VerbAnswer, Label: "Undo this fix", Resolution: plans.ResolutionUndo, SidecarLabel: sidecarRemove},
		{Verb: notify.VerbAnswer, Label: "Keep the copy", Resolution: plans.ResolutionDismiss, SidecarLabel: "Keep the subtitles"},
	},
	plans.KindError: {
		{Verb: notify.VerbAnswer, Label: "Try again", Resolution: plans.ResolutionRetry},
		{Verb: notify.VerbAnswer, Label: "Dismiss", Resolution: plans.ResolutionDismiss},
	},
}

// sidecarRemove is the page's word for hide_copy on an SRT sidecar's wrong
// card and for the undo on its regression card (app.js SRTRES): subtitles
// beside the film, not a copy.
const sidecarRemove = "Remove these subtitles"

// labelFor is the button's label; sidecar: under a question about an SRT
// sidecar.
func (b decisionButton) labelFor(sidecar bool) string {
	if sidecar && b.SidecarLabel != "" {
		return b.SidecarLabel
	}
	return b.Label
}

// shortLabel: buttons whose labels are all this short share one row; longer
// ones go one per row, so a phone never cuts a label.
const shortLabel = 14

// buttonRows gives each of n labels its row: all on row 0 when there are at
// most three and every one is short, else one row each.
func buttonRows(labels []string) []int {
	rows := make([]int, len(labels))
	short := len(labels) <= 3
	for _, l := range labels {
		short = short && utf8.RuneCountInString(l) <= shortLabel
	}
	for i := range rows {
		if !short {
			rows[i] = i
		}
	}
	return rows
}

// decisionAsk is what the Telegram channel needs to put a decision's buttons
// under its notice; it travels with the event through the queue.
type decisionAsk struct {
	ID, Kind, PlanID string
	Sidecar          bool // about an SRT sidecar: the buttons speak of subtitles
}

// NotifyPlans is how the notifier reads a decision's plan when it builds the
// buttons (the plan hash an approval binds to, its lossy items, its expiry)
// and answers a decision when a button is pressed: through ResolveWith, the
// same code as POST /decisions/{id}/resolve (*plans.Service).
type NotifyPlans interface {
	Get(id string) (plans.Plan, error)
	Decision(id string) (plans.Decision, error)
	ResolveWith(id string, a plans.Answer, by plans.Actor) (plans.Decision, error)
}

var _ NotifyPlans = (*plans.Service)(nil)

// UsePlans gives the notifier the plans it binds approvals to and answers
// decisions through. Without it a plan or lossy notice goes without buttons
// (an approval must name the plan it was shown) and a press answers nothing.
func (n *Notifier) UsePlans(p NotifyPlans) {
	n.mu.Lock()
	n.plans = p
	n.mu.Unlock()
}

// UseUndoOff tells the notifier when every undo is refused (Server.UndoOff),
// so decisions go without the Undo and Hide buttons then, as the page does.
func (n *Notifier) UseUndoOff(f func() bool) {
	n.mu.Lock()
	n.undoOff = f
	n.mu.Unlock()
}

// undoRefused: an answer that undoes or hides a copy, refused while undo is off.
func undoRefused(r string) bool {
	return r == plans.ResolutionUndo || r == plans.ResolutionHideCopy || r == plans.ResolutionHideKind
}

// decisionKeyboard is the first keyboard of a decision as buttons to store,
// without their chat: nil when the kind has none, or when it binds to a plan
// that cannot be read or has ended (its notice then goes with the link only).
func (n *Notifier) decisionKeyboard(a decisionAsk, now time.Time) []store.TelegramButton {
	specs := decisionButtons[a.Kind]
	if len(specs) == 0 {
		return nil
	}
	var hash string
	var expires time.Time
	lossy, bind := false, false
	for _, b := range specs {
		bind = bind || b.Bind || b.OnlyWithLossy || b.OnlyWithoutLossy
	}
	if bind {
		n.mu.Lock()
		ps := n.plans
		n.mu.Unlock()
		if ps == nil || a.PlanID == "" {
			return nil
		}
		p, err := ps.Get(a.PlanID)
		if err != nil || !p.Open() || p.PlanHash == "" {
			return nil
		}
		hash, expires = p.PlanHash, p.ExpiresAt
		for _, it := range p.Items {
			lossy = lossy || it.State == plans.ItemPending && it.NeedsApproval()
		}
	}
	n.mu.Lock()
	uo := n.undoOff
	n.mu.Unlock()
	off := uo != nil && uo()
	var kept []decisionButton
	for _, b := range specs {
		if (b.OnlyWithLossy && !lossy) || (b.OnlyWithoutLossy && lossy) || (off && undoRefused(b.Resolution)) {
			continue
		}
		kept = append(kept, b)
	}
	labels := make([]string, len(kept))
	for i, b := range kept {
		labels[i] = b.labelFor(a.Sidecar)
	}
	rows := buttonRows(labels)
	out := make([]store.TelegramButton, 0, len(kept))
	for i, b := range kept {
		tb := store.TelegramButton{DecisionID: a.ID, Verb: string(b.Verb), Keyboard: KeyboardMain, Row: rows[i],
			Label: labels[i], Resolution: b.Resolution, Arg: b.Arg, CreatedAt: now, ExpiresAt: expires}
		if b.Bind {
			tb.PlanHash = hash
		}
		out = append(out, tb)
	}
	return out
}

// keyboardOf lays stored buttons out as the keyboard they were stored as.
func keyboardOf(bs []store.TelegramButton) notify.Keyboard {
	var kb notify.Keyboard
	row := -1
	for _, b := range bs {
		if len(kb) == 0 || b.Row != row {
			kb = append(kb, nil)
			row = b.Row
		}
		kb[len(kb)-1] = append(kb[len(kb)-1], notify.Button{Verb: notify.Verb(b.Verb), ID: b.ID, Label: b.Label})
	}
	return kb
}
