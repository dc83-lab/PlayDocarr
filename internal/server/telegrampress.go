package server

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// Pressing a Telegram decision button (decision 2026-12-08-telegram-decision-
// buttons). A press is the owner's answer: it runs plans.Service.ResolveWith,
// the code behind POST /decisions/{id}/resolve, as the owner through the
// client "telegram", and writes one audit row. The stored button is used in
// the same SQLite transaction that checks it; only then does the bot confirm
// the update, edit the message and answer the press.

// NotifyAudit is the audit journal as the notifier writes to it (*store.Store).
type NotifyAudit interface {
	AppendAudit(store.AuditRow) (store.AuditRow, error)
}

var _ NotifyAudit = (*store.Store)(nil)

// How a Telegram answer is recorded: the actor on the decision, and the
// audit row's token, client, method and route. The chat's numeric id goes in
// the row's client label (chats have no stored name).
const (
	telegramTokenName = "telegram"
	telegramClient    = "telegram"
	telegramMethod    = "TELEGRAM"
	telegramRoute     = "telegram decision"
)

// telegramActor is who a press answers as: the owner in person, through the
// Telegram client.
var telegramActor = plans.Actor{TokenName: telegramTokenName, Role: plans.RoleOwner, Client: telegramClient}

// What a press answers. None of them echoes user input.
const (
	replyBadButton     = "This button is no longer valid."
	replyExpired       = "Expired"
	replyPlanChanged   = "This plan changed — open the page"
	replyAnsweredPage  = "Already answered in the page"
	replyAnsweredHere  = "Already answered from Telegram"
	replyClosed        = "Already closed by the server"
	replyAnswered      = "Already answered"
	replyStillOpen     = "Noted — the question stays open"
	replyWhatWasWrong  = "What was wrong?"
	replyLossBelow     = "What it loses is in the next message"
	replyBack          = "Back"
	noteButtonsExpired = "These buttons expired. Open the page to answer."
	notePlanChanged    = "This plan changed after this message was sent. Open the page to see it as it is now and answer there."
	noteAnsweredPrefix = "Answered from Telegram: "
)

// lossListMax is how many films a loss list names; the rest are counted.
const lossListMax = 40

// symptomLabels are the page's words for each symptom (app.js FIXSYM).
var symptomLabels = map[string]string{
	plans.SymptomNoPicture:       "No picture",
	plans.SymptomWrongColours:    "Wrong colours",
	plans.SymptomNoSound:         "No sound",
	plans.SymptomSoundOutOfStep:  "Sound out of step with the picture",
	plans.SymptomStutter:         "Stutters or judders",
	plans.SymptomWontStart:       "Wouldn't start",
	plans.SymptomCantFindCopy:    "Couldn't find the copy",
	plans.SymptomServerConverted: "The server still converted it",
}

// sidecarNoSubtitles is the page's label of cant_find_copy for an SRT
// sidecar (app.js SRTSYM), which has no copy to find.
const sidecarNoSubtitles = "The subtitles did not show"

// symptomLabel is a symptom's label on a test: of an SRT sidecar, or of a
// copy.
func symptomLabel(symptom string, sidecar bool) string {
	if sidecar && symptom == plans.SymptomCantFindCopy {
		return sidecarNoSubtitles
	}
	return symptomLabels[symptom]
}

// asksOfSidecar: the decision is about an SRT sidecar — its test, or a later
// question about its kind (app.js srtAsk).
func asksOfSidecar(d plans.Decision) bool {
	return d.Seen != nil && d.Seen.Sidecar || d.Recipe == string(fix.RecipeSRTSidecar)
}

// doneWords is the short state a press answers once its answer was applied.
var doneWords = map[string]string{
	plans.ResolutionApprove:        "Approved",
	plans.ResolutionLosslessOnly:   "Approved: the fixes that lose nothing",
	plans.ResolutionReject:         "Rejected",
	plans.ResolutionPlayedRight:    "Recorded: it played right",
	plans.ResolutionSomethingWrong: "Recorded: something was wrong",
	plans.ResolutionTonight:        "Scheduled for tonight",
	plans.ResolutionNowWhenIdle:    "Scheduled for when the server is idle",
	plans.ResolutionTestAnother:    "Another film of this kind will be tested",
	plans.ResolutionDontOffer:      "This fix is no longer offered for this device",
	plans.ResolutionHideCopy:       "The copy is hidden",
	plans.ResolutionUndo:           "Undone",
	plans.ResolutionDismiss:        "Dismissed",
	plans.ResolutionRetry:          "Queued again",
}

// sidecarRemoved is doneWords' hide_copy and undo for an SRT sidecar.
const sidecarRemoved = "The subtitles are removed"

// Press implements notify.Actions: an answer, a second-step keyboard, or
// Back. Every outcome is answered with the real state; an error means the
// store failed and nothing changed.
func (n *Notifier) Press(_ context.Context, p notify.Press) (notify.Reply, error) {
	n.mu.Lock()
	ps := n.plans
	n.mu.Unlock()
	now := n.now()
	switch p.Verb {
	case notify.VerbAnswer:
		return n.pressAnswer(ps, p, now)
	case notify.VerbMore:
		return n.pressMore(ps, p, now)
	case notify.VerbBack:
		return n.pressBack(ps, p, now)
	}
	return notify.Reply{Answer: replyBadButton, Leave: true}, nil
}

// pressAnswer answers the decision with the button's stored answer.
func (n *Notifier) pressAnswer(ps NotifyPlans, p notify.Press, now time.Time) (notify.Reply, error) {
	b, err := n.cfg.Store.PressTelegramButton(p.ID, string(p.Verb), p.UserID, p.ChatID, p.MessageID, now)
	if err != nil {
		rep, code, ferr := n.refusal(ps, b, err)
		if ferr != nil {
			return notify.Reply{}, ferr // rolled back: nothing changed
		}
		n.auditPress(ps, p, b, store.AuditRefused, refusalStatus(code), code)
		return rep, nil
	}
	if ps == nil {
		n.release(b.ID)
		return notify.Reply{}, errors.New("telegram: this server keeps no decisions")
	}
	kind, sidecar := "", false
	if d, err := ps.Decision(b.DecisionID); err == nil {
		kind, sidecar = d.Kind, asksOfSidecar(d)
	}
	a := plans.Answer{Resolution: b.Resolution, PlanHash: b.PlanHash}
	if b.Resolution == plans.ResolutionSomethingWrong {
		a.Symptom = b.Arg
	}
	// didnt_watch takes the default reminder day (zero RemindOn); a release
	// names no lossy film (no LossyYes): those wait for their own yes.
	// A release says what it really queued, as the page does: the films of
	// the kind held before the press, counted again after it.
	var held map[string]bool
	planID, recipe := "", ""
	if kind == plans.KindRelease && (b.Resolution == plans.ResolutionTonight || b.Resolution == plans.ResolutionNowWhenIdle) {
		if d, err := ps.Decision(b.DecisionID); err == nil && d.Card.Recipe != "" {
			planID, recipe = d.PlanID, d.Card.Recipe
			if pl, err := ps.Get(planID); err == nil {
				held = map[string]bool{}
				for _, it := range pl.Items {
					if it.Recipe == recipe && it.State == plans.ItemHeld {
						held[it.SourceID] = true
					}
				}
			}
		}
	}
	got, err := ps.ResolveWith(b.DecisionID, a, telegramActor)
	if err != nil {
		return n.resolveRefused(ps, p, b, err, now)
	}
	if len(held) > 0 {
		if pl, err := ps.Get(planID); err == nil {
			queued := 0
			for _, it := range pl.Items {
				// Approved, or further on: the fix worker took it (queued,
				// running, done), so it carries a fix id.
				if held[it.SourceID] && (it.State == plans.ItemApproved || it.FixID != "") {
					queued++
				}
			}
			if queued == 0 {
				n.auditPress(ps, p, b, store.AuditOK, 200, "")
				n.dropOtherKeyboards(b.DecisionID, p)
				return notify.Reply{Answer: "Nothing queued",
					Note: noteAnsweredPrefix + "release. No film was queued: the films of this kind wait for their own lossy approval, or changed since analysis. Open the page to see them."}, nil
			}
		}
	}
	n.auditPress(ps, p, b, store.AuditOK, 200, "")
	words := answerWords(kind, b, sidecar)
	if got.State == store.DecisionOpen {
		// An answer that keeps the question open (not confirmed yet, not
		// watched yet, later): the buttons work again.
		n.release(b.ID)
		live, err := n.cfg.Store.TelegramKeyboard(p.ChatID, p.MessageID, b.Keyboard, now)
		if err != nil {
			n.cfg.Logf("notifications: reading a keyboard: %s", notify.SafeString(err, "store: failed"))
		}
		note := noteAnsweredPrefix + words + "."
		if w := keptWords(got); w != "" {
			note += " " + w
		}
		return notify.Reply{Answer: replyStillOpen, Note: note, Keyboard: keyboardOf(live)}, nil
	}
	n.dropOtherKeyboards(b.DecisionID, p)
	answer := doneWords[b.Resolution]
	if sidecar && (b.Resolution == plans.ResolutionHideCopy || b.Resolution == plans.ResolutionUndo) {
		answer = sidecarRemoved
	}
	if answer == "" {
		answer = "Done"
	}
	return notify.Reply{Answer: answer, Note: noteAnsweredPrefix + words + "."}, nil
}

// resolveRefused answers a press whose answer the plans refused: the press's
// marks are undone, and a changed plan or a decision answered meanwhile also
// revokes the decision's buttons.
func (n *Notifier) resolveRefused(ps NotifyPlans, p notify.Press, b store.TelegramButton, err error, now time.Time) (notify.Reply, error) {
	n.release(b.ID)
	var changed *plans.ChangedError
	switch {
	case errors.As(err, &changed), errors.Is(err, plans.ErrPlanChanged):
		n.auditPress(ps, p, b, store.AuditRefused, 409, "plan_changed")
		return n.planChanged(b, p, now), nil
	case errors.Is(err, plans.ErrDecisionResolved), errors.Is(err, plans.ErrNotFound):
		n.revokeDecision(b.DecisionID, p, now)
		n.auditPress(ps, p, b, store.AuditRefused, 409, "decision_resolved")
		ans := answeredState(ps, b.DecisionID)
		return notify.Reply{Answer: ans, Note: ans + "."}, nil
	}
	code, words := resolveRefusal(err)
	if code == "" {
		n.auditPress(ps, p, b, store.AuditError, 500, "store_error")
		return notify.Reply{}, err
	}
	n.auditPress(ps, p, b, store.AuditRefused, 409, code)
	if code == "busy" || code == "bad_request" || code == RefuseServerVersionUntested {
		// busy: worth a retry in a moment. bad_request: this answer does not
		// fit (no other film of the kind to test, say), but the decision is
		// open and its other answers still work. An untested server version:
		// the same press works once the server runs a tested one. The
		// buttons stay.
		return notify.Reply{Answer: "Not done: " + words, Leave: true}, nil
	}
	return notify.Reply{Answer: "Not done", Note: "Not done: " + words + " Open the page to see it."}, nil
}

// resolveRefusal is a refusal of the plans or the fix worker as its API error
// code and fixed words; "" when it is no refusal but a failure.
func resolveRefusal(err error) (code, words string) {
	var untested *UntestedServerError
	switch {
	case errors.As(err, &untested):
		return RefuseServerVersionUntested, "the media server's version is untested, so fixes are refused; the page says more."
	case errors.Is(err, plans.ErrPlanNotOpen):
		return "plan_not_open", "the plan is not open any more."
	case errors.Is(err, plans.ErrBadRequest), errors.Is(err, plans.ErrBadResolution):
		return "bad_request", "this answer does not fit the question any more."
	case errors.Is(err, plans.ErrOwnerOnly), errors.Is(err, plans.ErrAgentSwitchOff):
		return "role_forbidden", "this answer needs the owner."
	case errors.Is(err, plans.ErrNoBoundClient):
		return "no_bound_player", "the device has no player bound to it."
	case errors.Is(err, fixqueue.ErrBusy):
		return "busy", "a fix or the retention purge is working on this film's library now. Try again later."
	case errors.Is(err, fixqueue.ErrNotUndoable), errors.Is(err, swap.ErrNotUndoable):
		return "not_undoable", "this fix has no finished copy to undo."
	case errors.Is(err, fixqueue.ErrUndoOff):
		return "fixes_off", "fixes are switched off on this server."
	case errors.Is(err, fixqueue.ErrNotRetryable):
		return "not_retryable", "this fix cannot be queued again."
	case errors.Is(err, fixqueue.ErrNotCanary):
		return "not_awaiting_confirmation", "this test no longer waits for an answer."
	case errors.Is(err, fixqueue.ErrNotFound):
		return "not_found", "the fix is gone."
	case errors.Is(err, swap.ErrNoReplaceUnavailable), errors.Is(err, swap.ErrConflict):
		return "refused", "the file changed or the library refused it; nothing was moved."
	}
	return "", ""
}

// refusal answers a press the stored check refused, with the audit code; an
// error is a store failure (nothing changed).
func (n *Notifier) refusal(ps NotifyPlans, b store.TelegramButton, err error) (notify.Reply, string, error) {
	switch {
	case errors.Is(err, store.ErrButtonNotAllowed):
		return notify.Reply{Answer: replyBadButton, Leave: true}, "not_paired", nil
	case errors.Is(err, store.ErrButtonUnknown):
		return notify.Reply{Answer: replyBadButton, Leave: true}, "unknown_button", nil
	case errors.Is(err, store.ErrButtonChat):
		return notify.Reply{Answer: replyBadButton, Leave: true}, "wrong_chat", nil
	case errors.Is(err, store.ErrButtonExpired):
		return notify.Reply{Answer: replyExpired, Note: noteButtonsExpired}, "expired", nil
	case errors.Is(err, store.ErrButtonRevoked):
		// Answered elsewhere says so; otherwise the plan changed, Telegram
		// was switched off or the chat removed since the message was sent.
		if ans := answeredState(ps, b.DecisionID); ans != replyAnswered {
			return notify.Reply{Answer: ans, Note: ans + "."}, "decision_resolved", nil
		}
		return notify.Reply{Answer: replyBadButton, Leave: true}, "revoked", nil
	case errors.Is(err, store.ErrButtonUsed), errors.Is(err, store.ErrDecisionResolved), errors.Is(err, store.ErrNotFound):
		ans := answeredState(ps, b.DecisionID)
		if ans == replyAnswered {
			// Another press of this question is being applied right now.
			return notify.Reply{Answer: ans, Leave: true}, "used", nil
		}
		return notify.Reply{Answer: ans, Note: ans + "."}, "decision_resolved", nil
	}
	return notify.Reply{}, "", err
}

// refusalStatus is the HTTP-like status an audit row of a refused press
// carries: 403 for a press that is not this chat's to make, 409 for one the
// question's state refused.
func refusalStatus(code string) int {
	switch code {
	case "not_paired", "unknown_button", "wrong_chat":
		return 403
	}
	return 409
}

// answeredState says who answered a decision that is no longer open.
func answeredState(ps NotifyPlans, decisionID string) string {
	if ps == nil {
		return replyAnsweredPage
	}
	d, err := ps.Decision(decisionID)
	switch {
	case errors.Is(err, plans.ErrNotFound) || errors.Is(err, store.ErrNotFound):
		return replyClosed
	case err != nil:
		return replyAnsweredPage
	case d.State == store.DecisionOpen:
		return replyAnswered
	case d.ResolvedBy == nil || d.ResolvedBy.Role == plans.RoleServer:
		return replyClosed
	case d.ResolvedBy.Client == telegramClient:
		return replyAnsweredHere
	}
	return replyAnsweredPage
}

// answerWords is a pressed answer in the page's words; sidecar: to a question
// about an SRT sidecar.
func answerWords(kind string, b store.TelegramButton, sidecar bool) string {
	switch {
	case b.Resolution == plans.ResolutionSomethingWrong:
		if l := symptomLabel(b.Arg, sidecar); l != "" {
			return "Something was wrong — " + l
		}
		return "Something was wrong"
	case kind == plans.KindLossy && b.Resolution == plans.ResolutionApprove:
		return "Approve the lossy fixes"
	case kind == plans.KindLossy && b.Resolution == plans.ResolutionReject:
		return "Reject the lossy fixes"
	}
	for _, s := range decisionButtons[kind] {
		if s.Resolution == b.Resolution && s.Verb == notify.VerbAnswer {
			return s.labelFor(sidecar)
		}
	}
	return b.Label
}

// keptWords says why a question an answer left open still waits.
func keptWords(d plans.Decision) string {
	if d.UnconfirmedWords != "" {
		return "Not confirmed: " + d.UnconfirmedWords
	}
	return d.AnswerWords
}

// pressMore opens a second step: the symptom keyboard of a test that went
// wrong, or the list of what a lossy approval loses.
func (n *Notifier) pressMore(ps NotifyPlans, p notify.Press, now time.Time) (notify.Reply, error) {
	b, err := n.cfg.Store.CheckTelegramButton(p.ID, string(p.Verb), p.UserID, p.ChatID, p.MessageID, now)
	if err != nil {
		rep, _, ferr := n.refusal(ps, b, err)
		return rep, ferr
	}
	switch b.Arg {
	case KeyboardSymptoms:
		return n.symptomKeyboard(ps, p, b, now)
	case KeyboardLoss:
		return n.lossList(ps, p, b, now)
	}
	return notify.Reply{Answer: replyBadButton, Leave: true}, nil
}

// symptomKeyboard puts the symptoms of a test that went wrong, and Back, in
// place of the message's keyboard; each symptom answers something_wrong.
func (n *Notifier) symptomKeyboard(ps NotifyPlans, p notify.Press, b store.TelegramButton, now time.Time) (notify.Reply, error) {
	// A keyboard shown before (Something was wrong pressed twice) goes.
	if err := n.cfg.Store.RevokeTelegramKeyboard(p.ChatID, p.MessageID, KeyboardSymptoms, now); err != nil {
		return notify.Reply{}, err
	}
	sidecar := false
	if ps != nil {
		if d, err := ps.Decision(b.DecisionID); err == nil {
			sidecar = asksOfSidecar(d)
		}
	}
	bs := make([]store.TelegramButton, 0, len(plans.Symptoms)+1)
	for i, s := range plans.Symptoms {
		bs = append(bs, store.TelegramButton{DecisionID: b.DecisionID, Verb: string(notify.VerbAnswer),
			Keyboard: KeyboardSymptoms, Row: i, Label: symptomLabel(s, sidecar), Resolution: plans.ResolutionSomethingWrong,
			Arg: s, ChatID: p.ChatID, MessageID: p.MessageID, CreatedAt: now, ExpiresAt: b.ExpiresAt})
	}
	bs = append(bs, store.TelegramButton{DecisionID: b.DecisionID, Verb: string(notify.VerbBack),
		Keyboard: KeyboardSymptoms, Row: len(plans.Symptoms), Label: replyBack, ChatID: p.ChatID,
		MessageID: p.MessageID, CreatedAt: now, ExpiresAt: b.ExpiresAt})
	got, err := n.cfg.Store.CreateTelegramButtons(bs)
	if err != nil {
		rep, _, ferr := n.refusal(ps, b, err)
		return rep, ferr
	}
	return notify.Reply{Answer: replyWhatWasWrong, Keyboard: keyboardOf(got)}, nil
}

// lossList sends a second message naming each lossy film of the plan, what
// it loses and its size, with "Approve the loss for N films" (bound to the
// plan hash the first message was built from) and "Reject".
func (n *Notifier) lossList(ps NotifyPlans, p notify.Press, b store.TelegramButton, now time.Time) (notify.Reply, error) {
	if ps == nil {
		return notify.Reply{}, errors.New("telegram: this server keeps no plans")
	}
	d, err := ps.Decision(b.DecisionID)
	if err != nil {
		if errors.Is(err, plans.ErrNotFound) {
			return notify.Reply{Answer: replyClosed, Note: replyClosed + "."}, nil
		}
		return notify.Reply{}, err
	}
	plan, err := ps.Get(d.PlanID)
	if err != nil && !errors.Is(err, plans.ErrNotFound) {
		return notify.Reply{}, err
	}
	var lossy []plans.Item
	for _, it := range plan.Items {
		if it.State == plans.ItemPending && it.NeedsApproval() {
			lossy = append(lossy, it)
		}
	}
	if err != nil || !plan.Open() || plan.PlanHash != b.PlanHash || len(lossy) == 0 {
		return n.planChanged(b, p, now), nil
	}
	films := strconv.Itoa(len(lossy)) + " films"
	if len(lossy) == 1 {
		films = "1 film"
	}
	text, complete := lossText(lossy)
	specs := []store.TelegramButton{
		{Verb: string(notify.VerbAnswer), Label: "Reject", Resolution: plans.ResolutionReject},
	}
	if complete {
		// Approve only what the message shows, every film of it.
		specs = append([]store.TelegramButton{{Verb: string(notify.VerbAnswer), Label: "Approve the loss for " + films,
			Resolution: plans.ResolutionApprove, PlanHash: b.PlanHash}}, specs...)
	}
	labels := make([]string, len(specs))
	for i := range specs {
		labels[i] = specs[i].Label
	}
	rows := buttonRows(labels)
	for i := range specs {
		specs[i].DecisionID, specs[i].Keyboard, specs[i].Row = b.DecisionID, KeyboardLoss, rows[i]
		specs[i].ChatID, specs[i].CreatedAt, specs[i].ExpiresAt = p.ChatID, now, b.ExpiresAt
	}
	got, err := n.cfg.Store.CreateTelegramButtons(specs)
	if err != nil {
		rep, _, ferr := n.refusal(ps, b, err)
		return rep, ferr
	}
	ids := make([]string, len(got))
	for i, x := range got {
		ids[i] = x.ID
	}
	chat := p.ChatID
	out := &notify.Outgoing{Text: text, Keyboard: keyboardOf(got),
		Sent: func(msgID int64) {
			if err := n.cfg.Store.SetTelegramMessage(ids, msgID); err != nil {
				n.cfg.Logf("notifications: recording a sent keyboard: %s", notify.SafeString(err, "store: failed"))
			}
			// Answered elsewhere while the list was on its way: that
			// revocation could not know this message.
			if x, err := n.cfg.Store.TelegramButton(ids[0]); err == nil && (!x.RevokedAt.IsZero() || !x.UsedAt.IsZero()) {
				n.dropKeyboards(n.liveToken(n.Settings()), []store.TelegramMessage{{ChatID: chat, MessageID: msgID}})
			}
		},
		Failed: func() {
			if err := n.cfg.Store.RevokeTelegramButtons(ids, n.now()); err != nil {
				n.cfg.Logf("notifications: revoking unsent buttons: %s", notify.SafeString(err, "store: failed"))
			}
		},
	}
	return notify.Reply{Answer: replyLossBelow, Leave: true, Send: out}, nil
}

// lossTextBudget keeps a loss list inside one Telegram message (4096
// characters) with room for the closing line.
const lossTextBudget = 3800

// lossText lists lossy films as plain text: title, what it loses, size. Titles
// come from the media server and are sent without a parse mode; no path.
// complete is false when not every film fits in one message (more than
// lossListMax, or over the length budget): the list then says so, and the
// caller must not offer a button that approves films the list does not show.
func lossText(items []plans.Item) (text string, complete bool) {
	var total int64
	subtitles := false
	for _, it := range items {
		total += it.Size
		subtitles = subtitles || it.Remedy == fixqueue.RemedySRTSidecar
	}
	var sb strings.Builder
	if subtitles {
		// What each loses differs (subtitle styling or picture data): each
		// line says it.
		fmt.Fprintf(&sb, "What these fixes lose (%d, %s in all), as each line says. An SRT file leaves its film unchanged:\n",
			len(items), notify.SizeText(total))
	} else {
		fmt.Fprintf(&sb, "What the lossy fixes lose (%d, %s in all). Each loses picture data the device cannot show:\n",
			len(items), notify.SizeText(total))
	}
	for i, it := range items {
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = "Untitled film"
		}
		title = cutRunes(title, 80)
		loss := strings.TrimSpace(it.Loss)
		if loss == "" {
			loss = "picture data the device cannot show"
		}
		line := fmt.Sprintf("\n• %s — %s — %s", title, loss, notify.SizeText(it.Size))
		if i == lossListMax || utf8.RuneCountInString(sb.String())+utf8.RuneCountInString(line) > lossTextBudget {
			fmt.Fprintf(&sb, "\n…and %d more. Too many to approve here: open the page to see every film and approve them there.", len(items)-i)
			return sb.String(), false
		}
		sb.WriteString(line)
	}
	return sb.String(), true
}

// cutRunes shortens s to at most n characters, marking the cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// pressBack leaves a second-step keyboard: its buttons are revoked and the
// first keyboard shows again.
func (n *Notifier) pressBack(ps NotifyPlans, p notify.Press, now time.Time) (notify.Reply, error) {
	b, err := n.cfg.Store.CheckTelegramButton(p.ID, string(p.Verb), p.UserID, p.ChatID, p.MessageID, now)
	if err != nil {
		rep, _, ferr := n.refusal(ps, b, err)
		return rep, ferr
	}
	if err := n.cfg.Store.RevokeTelegramKeyboard(p.ChatID, p.MessageID, b.Keyboard, now); err != nil {
		return notify.Reply{}, err
	}
	main, err := n.cfg.Store.TelegramKeyboard(p.ChatID, p.MessageID, KeyboardMain, now)
	if err != nil {
		return notify.Reply{}, err
	}
	return notify.Reply{Answer: replyBack, Keyboard: keyboardOf(main)}, nil
}

// planChanged revokes every button of a decision whose plan changed since its
// message was built and answers so; the bot removes the pressed message's
// keyboard, the others go here.
func (n *Notifier) planChanged(b store.TelegramButton, p notify.Press, now time.Time) notify.Reply {
	n.revokeDecision(b.DecisionID, p, now)
	return notify.Reply{Answer: replyPlanChanged, Note: notePlanChanged}
}

// revokeDecision revokes a decision's live buttons and removes their
// keyboards, except the pressed message's (the bot edits that one).
func (n *Notifier) revokeDecision(decisionID string, p notify.Press, now time.Time) {
	msgs, err := n.cfg.Store.RevokeTelegramButtonsOfDecision(decisionID, now)
	if err != nil {
		n.cfg.Logf("notifications: revoking buttons: %s", notify.SafeString(err, "store: failed"))
		return
	}
	n.dropKeyboards(n.liveToken(n.Settings()), without(msgs, p))
}

// dropOtherKeyboards removes the keyboards of every other message of a
// decision a press just answered: other chats, a loss list, the first notice.
func (n *Notifier) dropOtherKeyboards(decisionID string, p notify.Press) {
	msgs, err := n.cfg.Store.TelegramMessagesOfDecision(decisionID)
	if err != nil {
		n.cfg.Logf("notifications: reading sent keyboards: %s", notify.SafeString(err, "store: failed"))
		return
	}
	n.dropKeyboards(n.liveToken(n.Settings()), without(msgs, p))
}

func without(msgs []store.TelegramMessage, p notify.Press) []store.TelegramMessage {
	out := msgs[:0:0]
	for _, m := range msgs {
		if m.ChatID != p.ChatID || m.MessageID != p.MessageID {
			out = append(out, m)
		}
	}
	return out
}

// release undoes the marks of a press whose answer was not applied.
func (n *Notifier) release(id string) {
	if err := n.cfg.Store.ReleaseTelegramPress(id); err != nil {
		n.cfg.Logf("notifications: releasing a press: %s", notify.SafeString(err, "store: failed"))
	}
}

// auditPress writes the one audit row of an answer pressed in Telegram: the
// owner through Telegram, the chat's id in the client label, the decision's
// plan as the target, and how it ended.
func (n *Notifier) auditPress(ps NotifyPlans, p notify.Press, b store.TelegramButton, outcome string, status int, code string) {
	target := b.DecisionID
	if ps != nil && b.DecisionID != "" {
		if d, err := ps.Decision(b.DecisionID); err == nil && d.PlanID != "" {
			target = d.PlanID
		}
	}
	fields := ""
	if b.Resolution != "" {
		fields = "resolution"
		if b.Resolution == plans.ResolutionSomethingWrong {
			fields += ",symptom"
		}
	}
	row := store.AuditRow{At: n.now(), TokenName: telegramTokenName, Role: plans.RoleOwner,
		Client: telegramClient + " chat " + strconv.FormatInt(p.ChatID, 10), Method: telegramMethod,
		Route: telegramRoute, Target: target, Outcome: outcome, Status: status, Code: code, Fields: fields,
		PlanHash: b.PlanHash}
	if n.cfg.Audit == nil {
		n.cfg.Logf("notifications: telegram answer %s %s (%s)", target, outcome, code)
		return
	}
	if _, err := n.cfg.Audit.AppendAudit(row); err != nil {
		n.cfg.Logf("notifications: the audit row of a telegram answer: %s", notify.SafeString(err, "store: failed"))
	}
}

// ---- Revocation ----------------------------------------------------------------

// DecisionResolved revokes the chat buttons of a decision resolved by any
// route (plans.Config.OnResolve) and removes their keyboards, best effort
// and after the store change. It may be called with the plans lock held: the
// store change is quick, the Telegram calls run on their own.
func (n *Notifier) DecisionResolved(d plans.Decision) {
	if d.State == store.DecisionOpen {
		return
	}
	n.revokeTelegram(n.liveToken(n.Settings()), func(now time.Time) ([]store.TelegramMessage, error) {
		return n.cfg.Store.RevokeTelegramButtonsOfDecision(d.ID, now)
	})
}

// ChatRemoved revokes every pending button sent to a chat taken off the
// allowlist and removes their keyboards.
func (n *Notifier) ChatRemoved(chatID int64) {
	n.revokeTelegram(n.liveToken(n.Settings()), func(now time.Time) ([]store.TelegramMessage, error) {
		return n.cfg.Store.RevokeTelegramButtonsOfChat(chatID, now)
	})
}

// revokeTelegram runs a revocation in the store, then removes the keyboards
// of the messages it names with the bot token (none when "").
func (n *Notifier) revokeTelegram(token string, revoke func(now time.Time) ([]store.TelegramMessage, error)) {
	msgs, err := revoke(n.now())
	if err != nil {
		n.cfg.Logf("notifications: revoking buttons: %s", notify.SafeString(err, "store: failed"))
		return
	}
	n.dropKeyboards(token, msgs)
}

// dropKeyboards removes the keyboards of sent messages on a goroutine of its
// own, best effort: a failure is logged and changes nothing in the store.
// Stop waits for it.
func (n *Notifier) dropKeyboards(token string, msgs []store.TelegramMessage) {
	if token == "" || len(msgs) == 0 {
		return
	}
	n.mu.Lock()
	root := n.root
	if root.Err() != nil {
		n.mu.Unlock()
		return
	}
	n.wg.Add(1)
	n.mu.Unlock()
	go func() {
		defer n.wg.Done()
		ctx, cancel := context.WithTimeout(root, time.Minute)
		defer cancel()
		api := notify.NewTelegram(n.cfg.TelegramAPI, token, n.client)
		for _, m := range msgs {
			if err := api.RemoveKeyboard(ctx, m.ChatID, m.MessageID); err != nil {
				if ctx.Err() != nil {
					return
				}
				n.cfg.Logf("notifications: removing a revoked keyboard: %s", notify.SafeString(err, "telegram: failed"))
			}
		}
	}()
}
