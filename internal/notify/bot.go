package notify

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Pairing redeems the one-time code the UI shows. Redeem consumes code and,
// when it was valid, adds userID and chatID to the allowlist in the same
// step; it reports false for an unknown, used or expired code.
type Pairing interface {
	Redeem(ctx context.Context, code string, userID, chatID int64) (bool, error)
}

// Allowlist says whether a numeric user in a chat may use the bot. It is
// asked for every message and every button press.
type Allowlist interface {
	Allowed(ctx context.Context, userID, chatID int64) (bool, error)
}

// Press is one button press as the bot passes it to the host: what the
// button's data said, who pressed it, and in which chat and message.
type Press struct {
	Verb      Verb
	ID        string // the opaque id from the callback data
	UserID    int64
	ChatID    int64
	MessageID int64
}

// Reply is what the host says about a press: the answer under the press
// spinner and what becomes of the message. Unless Leave is set, the message
// shows Keyboard afterwards (nil removes its buttons) and, when Note is set,
// gets Note as one more line of text. Send is one more message to send to
// the same chat (a second step that does not fit under the first message).
type Reply struct {
	Answer   string
	Leave    bool
	Note     string
	Keyboard Keyboard
	Send     *Outgoing
}

// Outgoing is a message a press asks the bot to send. Sent is told its
// message id, Failed that it could not be sent; either may be nil.
type Outgoing struct {
	Text     string
	Keyboard Keyboard
	Sent     func(messageID int64)
	Failed   func()
}

// Actions does what a button asks. Press runs the host's single transaction
// — check chat, sender, button and decision state, answer the decision, use
// the buttons — and returns the real state for the user. It must be
// idempotent per opaque id: a crash between Press and the offset advance
// replays the same update, and Telegram may deliver a press twice. An error
// means nothing changed and the buttons stay for a retry.
type Actions interface {
	Press(ctx context.Context, p Press) (Reply, error)
}

// Bot is the polling loop of the one interactive Telegram bot.
type Bot struct {
	API     *Telegram
	Pairing Pairing
	Allow   Allowlist
	Actions Actions
	// PollTimeout is the long-poll wait; 0 takes 30 s.
	PollTimeout time.Duration
	// MinBackoff and MaxBackoff bound the wait after a failure; 0 takes 1 s
	// and 5 min. A Telegram retry_after wins when longer.
	MinBackoff, MaxBackoff time.Duration
	// Now is the clock; nil takes time.Now.
	Now func() time.Time

	offset atomic.Int64
	ready  bool // getMe and the webhook check passed
	status tracker
}

// Fixed replies. None of them echoes user input.
const (
	replyPaired      = "Paired. Notifications from this server will arrive in this chat."
	replyBadButton   = "This button is no longer valid."
	replyPressFailed = "Could not apply this now. Try again, or open the web UI."
)

// Status is the bot's last known health.
func (b *Bot) Status() Status { return b.status.get() }

// Offset is the next update ID the bot will ask for; every update below it
// has been fully handled.
func (b *Bot) Offset() int64 { return b.offset.Load() }

func (b *Bot) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Run polls until ctx ends, handling updates one at a time, and returns
// ctx.Err(). It returns early with an *Error only when the token is
// rejected (401/404), since polling cannot succeed then. A set webhook or a
// 409 conflict is shown in Status and retried with backoff; the webhook is
// never deleted.
func (b *Bot) Run(ctx context.Context) error {
	minB, maxB := b.MinBackoff, b.MaxBackoff
	if minB <= 0 {
		minB = time.Second
	}
	if maxB <= 0 {
		maxB = 5 * time.Minute
	}
	backoff := minB
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := b.step(ctx)
		if err == nil {
			backoff = minB
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var e *Error
		if !errors.As(err, &e) {
			e = opError("bot", "internal")
		}
		b.status.fail(b.now(), e, "")
		if s := e.HTTPStatus(); s == 401 || s == 404 {
			return e
		}
		d := max(backoff, min(e.RetryAfter, time.Hour))
		b.status.update(func(s *Status) { s.RetryAt = b.now().Add(d) })
		if err := sleepCtx(ctx, d); err != nil {
			return err
		}
		backoff = min(backoff*2, maxB)
	}
}

// step is one round: the start checks if needed, one getUpdates, and the
// updates it returned.
func (b *Bot) step(ctx context.Context) error {
	if !b.ready {
		if _, err := b.API.GetMe(ctx); err != nil {
			return err
		}
		info, err := b.API.GetWebhookInfo(ctx)
		if err != nil {
			return err
		}
		set := info.URL != ""
		b.status.update(func(s *Status) { s.WebhookSet = set })
		if set {
			return opError("getWebhookInfo", "webhook_set")
		}
		b.ready = true
	}
	poll := b.PollTimeout
	if poll <= 0 {
		poll = 30 * time.Second
	}
	ups, err := b.API.GetUpdates(ctx, b.offset.Load(), poll)
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.HTTPStatus() == 409 {
			// Another poller, or a webhook set since the start checks.
			b.ready = false
			b.status.update(func(s *Status) { s.Conflict = true })
		}
		return err
	}
	b.status.ok(b.now())
	for _, u := range ups {
		if u.UpdateID < b.offset.Load() {
			continue // already handled; a misbehaving server resent it
		}
		if ctx.Err() != nil {
			return ctx.Err() // unhandled updates stay unconfirmed and replay
		}
		b.handle(ctx, u)
	}
	return nil
}

// advance marks u handled; the next getUpdates confirms it to Telegram.
func (b *Bot) advance(u Update) {
	if next := u.UpdateID + 1; next > b.offset.Load() {
		b.offset.Store(next)
	}
}

func (b *Bot) handle(ctx context.Context, u Update) {
	switch {
	case u.CallbackQuery != nil:
		b.press(ctx, u)
	case u.Message != nil:
		b.message(ctx, u)
	default:
		b.advance(u)
	}
}

// message handles "/start <code>" in a private chat from an unpaired user.
// Everything else, and every group chat, is ignored without a reply.
func (b *Bot) message(ctx context.Context, u Update) {
	m := u.Message
	code, ok := startCode(m.Text)
	if !ok || m.From == nil || m.From.IsBot || m.Chat.Type != "private" {
		b.advance(u)
		return
	}
	if allowed, err := b.Allow.Allowed(ctx, m.From.ID, m.Chat.ID); err != nil || allowed {
		if err != nil {
			b.status.fail(b.now(), err, "allowlist: failed")
		}
		b.advance(u)
		return
	}
	paired, err := b.Pairing.Redeem(ctx, code, m.From.ID, m.Chat.ID)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		b.status.fail(b.now(), err, "pairing: failed")
	}
	b.advance(u)
	if paired {
		if _, err := b.API.SendMessage(ctx, m.Chat.ID, replyPaired, nil); err != nil {
			b.status.fail(b.now(), err, "")
		}
	}
}

// startCode extracts the code from "/start <code>" or "/start@bot <code>".
func startCode(text string) (string, bool) {
	cmd, arg, _ := strings.Cut(strings.TrimSpace(text), " ")
	if c, _, _ := strings.Cut(cmd, "@"); c != "/start" {
		return "", false
	}
	arg = strings.TrimSpace(arg)
	return arg, arg != ""
}

// press handles a button. The offset advances only after Press returned, so
// a crash during Press replays the update; answering, editing the message
// (its keyboard, an outcome line) and sending a second-step message come
// after, and their failure never replays the press.
func (b *Bot) press(ctx context.Context, u Update) {
	q := u.CallbackQuery
	if q.Message == nil || q.From.IsBot {
		b.advance(u)
		return
	}
	chatID := q.Message.Chat.ID
	allowed, err := b.Allow.Allowed(ctx, q.From.ID, chatID)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		b.status.fail(b.now(), err, "allowlist: failed")
	}
	if !allowed {
		b.advance(u) // unknown users get no answer at all
		return
	}
	verb, id, err := ParseCallback(q.Data)
	if err != nil {
		b.advance(u)
		b.answer(ctx, q.ID, replyBadButton)
		return
	}
	rep, err := b.Actions.Press(ctx, Press{Verb: verb, ID: id, UserID: q.From.ID, ChatID: chatID,
		MessageID: q.Message.MessageID})
	if err != nil {
		if ctx.Err() != nil {
			return // shutting down: leave it unconfirmed so it replays
		}
		// The host's transaction rolled back; the buttons stay for a retry.
		b.status.fail(b.now(), err, "press: failed")
		b.advance(u)
		b.answer(ctx, q.ID, replyPressFailed)
		return
	}
	b.advance(u)
	// Everything below only talks to Telegram: a failure changes nothing the
	// host keeps and never replays the press.
	b.answer(ctx, q.ID, rep.Answer)
	if !rep.Leave {
		var err error
		if rep.Note != "" && q.Message.Text != "" {
			err = b.API.EditMessage(ctx, chatID, q.Message.MessageID, q.Message.Text+"\n\n"+rep.Note, rep.Keyboard)
		} else {
			err = b.API.EditKeyboard(ctx, chatID, q.Message.MessageID, rep.Keyboard)
		}
		if err != nil {
			b.status.fail(b.now(), err, "")
		}
	}
	if o := rep.Send; o != nil {
		id, err := b.API.SendMessage(ctx, chatID, o.Text, o.Keyboard)
		switch {
		case err != nil:
			b.status.fail(b.now(), err, "")
			if o.Failed != nil {
				o.Failed()
			}
		case o.Sent != nil:
			o.Sent(id)
		}
	}
}

func (b *Bot) answer(ctx context.Context, callbackID, text string) {
	if err := b.API.AnswerCallbackQuery(ctx, callbackID, text); err != nil {
		b.status.fail(b.now(), err, "")
	}
}

// PairingCodes keeps the one current pairing code in memory: single use,
// expiring after TTL, replaced when the UI makes a new one. A restart drops
// it, which only means showing a new code.
type PairingCodes struct {
	// TTL is how long a code lives; 0 takes 10 minutes.
	TTL time.Duration
	// Now is the clock; nil takes time.Now.
	Now func() time.Time

	mu      sync.Mutex
	code    string
	expires time.Time
}

// New makes a fresh code (base64url, usable in a t.me/<bot>?start= link) and
// invalidates the previous one.
func (p *PairingCodes) New() (string, error) {
	code, err := randomID(12)
	if err != nil {
		return "", err
	}
	ttl := p.TTL
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.code, p.expires = code, p.now().Add(ttl)
	return code, nil
}

// Consume reports whether code is the current, unexpired code, and
// invalidates it either way once matched.
func (p *PairingCodes) Consume(code string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.code == "" || subtle.ConstantTimeCompare([]byte(code), []byte(p.code)) != 1 {
		return false
	}
	valid := p.now().Before(p.expires)
	p.code = ""
	return valid
}

func (p *PairingCodes) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
