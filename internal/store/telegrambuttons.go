package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// MaxTelegramButtonLife caps how long a sent button can be pressed, whatever
// its decision's own expiry (decision 2026-12-08-telegram-decision-buttons).
const MaxTelegramButtonLife = 7 * 24 * time.Hour

// telegramButtonRetention is how long a used, revoked or expired button row
// is kept, so that a late press still gets its real state; then it is pruned.
const telegramButtonRetention = 30 * 24 * time.Hour

// TelegramButton is one sent chat button: an opaque single-use id bound to
// one decision, one answer, one chat and one message. Verb is the callback
// verb it was sent with; Keyboard names the step it belongs to ("main" or a
// second step), and Row with Label rebuild that keyboard. Resolution, Arg
// (a symptom, a when) and PlanHash are what a press answers; PlanHash binds an
// approval to the plan the message was built from.
type TelegramButton struct {
	ID         string
	DecisionID string
	Verb       string
	Keyboard   string
	Row        int
	Label      string
	Resolution string
	Arg        string
	PlanHash   string
	ChatID     int64
	MessageID  int64 // 0 until the message is sent
	CreatedAt  time.Time
	ExpiresAt  time.Time
	UsedAt     time.Time // zero while unused
	UsedBy     string    // the id whose press used it
	RevokedAt  time.Time // zero unless revoked
}

// TelegramMessage is one sent message that carries buttons.
type TelegramMessage struct {
	ChatID, MessageID int64
}

// Why a button press is refused. Each is a real state the bot can say.
var (
	// ErrButtonNotAllowed: the sender is not paired in this chat.
	ErrButtonNotAllowed = errors.New("store: the sender is not paired in this chat")
	// ErrButtonUnknown: no such button, or it was not sent with this verb.
	ErrButtonUnknown = errors.New("store: no such button")
	// ErrButtonChat: the button was sent to another chat or message.
	ErrButtonChat = errors.New("store: the button belongs to another chat")
	// ErrButtonUsed: a press already answered this decision from Telegram.
	ErrButtonUsed = errors.New("store: the button was used")
	// ErrButtonRevoked: the decision was answered elsewhere, or Telegram or
	// the chat was switched off.
	ErrButtonRevoked = errors.New("store: the button was revoked")
	// ErrButtonExpired: the button outlived its expiry.
	ErrButtonExpired = errors.New("store: the button expired")
)

// ErrButtonBad: a button to create lacks its decision, chat or verb.
var ErrButtonBad = errors.New("store: a button needs a decision, a chat and a verb")

const telegramButtonCols = `id, decision_id, verb, keyboard, row, label, resolution, arg, plan_hash, chat_id, message_id,
	created_at, expires_at, used_at, used_by, revoked_at`

func scanTelegramButton(sc scanner) (TelegramButton, error) {
	var b TelegramButton
	var created, expires, used, revoked int64
	err := sc.Scan(&b.ID, &b.DecisionID, &b.Verb, &b.Keyboard, &b.Row, &b.Label, &b.Resolution, &b.Arg, &b.PlanHash,
		&b.ChatID, &b.MessageID, &created, &expires, &used, &b.UsedBy, &revoked)
	if err != nil {
		return TelegramButton{}, err
	}
	b.CreatedAt, b.ExpiresAt, b.UsedAt, b.RevokedAt = fromNS(created), fromNS(expires), fromNS(used), fromNS(revoked)
	return b, nil
}

func telegramButtonsIn(q querier, where string, args ...any) ([]TelegramButton, error) {
	rows, err := q.Query(`SELECT `+telegramButtonCols+` FROM telegram_buttons WHERE `+where+` ORDER BY row, rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TelegramButton{}
	for rows.Next() {
		b, err := scanTelegramButton(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// CreateTelegramButtons keeps the buttons of one keyboard, all or none, and
// returns them with their ids. An empty ID gets a fresh opaque one (16 random
// bytes, base64url); an expiry that is zero or later than CreatedAt plus
// MaxTelegramButtonLife becomes that cap. Every button's decision must be open
// (ErrDecisionResolved, ErrNotFound) and its chat paired (ErrButtonNotAllowed).
func (s *Store) CreateTelegramButtons(bs []TelegramButton) ([]TelegramButton, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := make([]TelegramButton, 0, len(bs))
	for _, b := range bs {
		if b.DecisionID == "" || b.ChatID == 0 || b.Verb == "" {
			return nil, ErrButtonBad
		}
		d, err := decisionIn(tx, b.DecisionID)
		if err != nil {
			return nil, err
		}
		if d.State != DecisionOpen {
			return nil, ErrDecisionResolved
		}
		var paired int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM telegram_chats WHERE chat_id = ?`, b.ChatID).Scan(&paired); err != nil {
			return nil, err
		}
		if paired == 0 {
			return nil, ErrButtonNotAllowed
		}
		if b.ID == "" {
			b.ID = randomURLSafe(16)
		}
		if b.CreatedAt.IsZero() {
			b.CreatedAt = time.Now()
		}
		if limit := b.CreatedAt.Add(MaxTelegramButtonLife); b.ExpiresAt.IsZero() || b.ExpiresAt.After(limit) {
			b.ExpiresAt = limit
		}
		b.UsedAt, b.UsedBy, b.RevokedAt = time.Time{}, "", time.Time{}
		if _, err := tx.Exec(`INSERT INTO telegram_buttons(id, decision_id, verb, keyboard, row, label, resolution, arg,
			plan_hash, chat_id, message_id, created_at, expires_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			b.ID, b.DecisionID, b.Verb, b.Keyboard, b.Row, b.Label, b.Resolution, b.Arg, b.PlanHash,
			b.ChatID, b.MessageID, ns(b.CreatedAt), ns(b.ExpiresAt)); err != nil {
			return nil, err
		}
		b.CreatedAt, b.ExpiresAt = fromNS(ns(b.CreatedAt)), fromNS(ns(b.ExpiresAt))
		out = append(out, b)
	}
	return out, tx.Commit()
}

// SetTelegramMessage records the message the buttons ids were sent in.
func (s *Store) SetTelegramMessage(ids []string, messageID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec(`UPDATE telegram_buttons SET message_id = ? WHERE id = ?`, messageID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TelegramButton returns one button, or ErrNotFound.
func (s *Store) TelegramButton(id string) (TelegramButton, error) {
	bs, err := telegramButtonsIn(s.db, `id = ?`, id)
	if err != nil {
		return TelegramButton{}, err
	}
	if len(bs) == 0 {
		return TelegramButton{}, ErrNotFound
	}
	return bs[0], nil
}

// TelegramKeyboard returns the live buttons of one keyboard of a message,
// row by row: what a Back press shows again.
func (s *Store) TelegramKeyboard(chatID, messageID int64, keyboard string, now time.Time) ([]TelegramButton, error) {
	return telegramButtonsIn(s.db, `chat_id = ? AND message_id = ? AND keyboard = ? AND used_at = 0 AND revoked_at = 0
		AND expires_at > ?`, chatID, messageID, keyboard, ns(now))
}

// CheckTelegramButton runs every check of a press without using the button:
// for a press that only opens or leaves a second-step keyboard. It returns
// the button whenever it exists, with the refusal if any (see
// PressTelegramButton).
func (s *Store) CheckTelegramButton(id, verb string, userID, chatID, messageID int64, now time.Time) (TelegramButton, error) {
	return s.pressTelegramButton(id, verb, userID, chatID, messageID, now, false)
}

// PressTelegramButton is the stored half of a press, in one transaction:
// the sender is paired in this chat (ErrButtonNotAllowed), the button exists
// and was sent with this verb (ErrButtonUnknown) to this chat and message
// (ErrButtonChat), is unused (ErrButtonUsed), not revoked (ErrButtonRevoked),
// not expired (ErrButtonExpired), and its decision is open (ErrDecisionResolved
// or ErrNotFound, which also revoke the decision's buttons). Then every live
// button of the decision is marked used by this press. It returns the button
// whenever it exists. A press of the button that used them, on a decision
// still open, passes again: a replay after a crash, or an answer that keeps
// the question open. ReleaseTelegramPress undoes the marks when the answer
// could not be applied.
func (s *Store) PressTelegramButton(id, verb string, userID, chatID, messageID int64, now time.Time) (TelegramButton, error) {
	return s.pressTelegramButton(id, verb, userID, chatID, messageID, now, true)
}

func (s *Store) pressTelegramButton(id, verb string, userID, chatID, messageID int64, now time.Time, use bool) (TelegramButton, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return TelegramButton{}, err
	}
	defer tx.Rollback()
	var paired int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM telegram_chats WHERE chat_id = ? AND user_id = ?`, chatID, userID).
		Scan(&paired); err != nil {
		return TelegramButton{}, err
	}
	if paired == 0 {
		return TelegramButton{}, ErrButtonNotAllowed
	}
	b, err := scanTelegramButton(tx.QueryRow(`SELECT `+telegramButtonCols+` FROM telegram_buttons WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return TelegramButton{}, ErrButtonUnknown
	}
	if err != nil {
		return TelegramButton{}, err
	}
	if b.Verb != verb {
		return TelegramButton{}, ErrButtonUnknown // forged: never say what the id is
	}
	if b.ChatID != chatID || (b.MessageID != 0 && messageID != 0 && b.MessageID != messageID) {
		return TelegramButton{}, ErrButtonChat
	}
	replay := !b.UsedAt.IsZero() && b.UsedBy == b.ID
	switch {
	case !b.UsedAt.IsZero() && !(use && replay):
		return b, ErrButtonUsed
	case !b.RevokedAt.IsZero() && b.RevokedAt.Before(b.ExpiresAt):
		return b, ErrButtonRevoked
	case !now.Before(b.ExpiresAt):
		return b, ErrButtonExpired
	}
	d, err := decisionIn(tx, b.DecisionID)
	if err != nil || d.State != DecisionOpen {
		if errors.Is(err, ErrNotFound) || err == nil {
			if _, rerr := tx.Exec(`UPDATE telegram_buttons SET revoked_at = ? WHERE decision_id = ? AND used_at = 0
				AND revoked_at = 0`, ns(now), b.DecisionID); rerr != nil {
				return b, rerr
			}
			if cerr := tx.Commit(); cerr != nil {
				return b, cerr
			}
			if err == nil {
				err = ErrDecisionResolved
			}
		}
		return b, err
	}
	if use && !replay {
		if _, err := tx.Exec(`UPDATE telegram_buttons SET used_at = ?, used_by = ? WHERE decision_id = ? AND used_at = 0
			AND revoked_at = 0`, ns(now), b.ID, b.DecisionID); err != nil {
			return b, err
		}
		b.UsedAt, b.UsedBy = fromNS(ns(now)), b.ID
	}
	return b, tx.Commit()
}

// TelegramMessagesOfDecision lists every sent message that carried buttons
// of a decision, in any chat and in any state: the keyboards a press answered
// elsewhere leaves to remove.
func (s *Store) TelegramMessagesOfDecision(decisionID string) ([]TelegramMessage, error) {
	rows, err := s.db.Query(`SELECT DISTINCT chat_id, message_id FROM telegram_buttons WHERE decision_id = ?
		AND message_id != 0 ORDER BY chat_id, message_id`, decisionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TelegramMessage{}
	for rows.Next() {
		var m TelegramMessage
		if err := rows.Scan(&m.ChatID, &m.MessageID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ReleaseTelegramPress undoes the marks press id made, when its answer could
// not be applied and the decision still waits: the buttons work again.
func (s *Store) ReleaseTelegramPress(id string) error {
	_, err := s.db.Exec(`UPDATE telegram_buttons SET used_at = 0, used_by = '' WHERE used_by = ? AND revoked_at = 0`, id)
	return err
}

// revokeTelegram revokes the live buttons a where clause selects and returns
// the messages that carried them, so that their keyboards can be removed.
func (s *Store) revokeTelegram(now time.Time, where string, args ...any) ([]TelegramMessage, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	live := `used_at = 0 AND revoked_at = 0 AND (` + where + `)`
	rows, err := tx.Query(`SELECT DISTINCT chat_id, message_id FROM telegram_buttons WHERE `+live+
		` ORDER BY chat_id, message_id`, args...)
	if err != nil {
		return nil, err
	}
	out := []TelegramMessage{}
	for rows.Next() {
		var m TelegramMessage
		if err := rows.Scan(&m.ChatID, &m.MessageID); err != nil {
			rows.Close()
			return nil, err
		}
		if m.MessageID != 0 {
			out = append(out, m)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE telegram_buttons SET revoked_at = ? WHERE `+live, append([]any{ns(now)}, args...)...); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// RevokeTelegramButtonsOfDecision revokes the live buttons of a decision
// answered elsewhere (page, CLI, agent, expiry).
func (s *Store) RevokeTelegramButtonsOfDecision(decisionID string, now time.Time) ([]TelegramMessage, error) {
	return s.revokeTelegram(now, `decision_id = ?`, decisionID)
}

// RevokeTelegramButtonsOfChat revokes the live buttons sent to a chat that
// was removed.
func (s *Store) RevokeTelegramButtonsOfChat(chatID int64, now time.Time) ([]TelegramMessage, error) {
	return s.revokeTelegram(now, `chat_id = ?`, chatID)
}

// RevokeAllTelegramButtons revokes every live button: Telegram was switched
// off.
func (s *Store) RevokeAllTelegramButtons(now time.Time) ([]TelegramMessage, error) {
	return s.revokeTelegram(now, `1 = 1`)
}

// RevokeTelegramKeyboard revokes the live buttons of one keyboard of a
// message: a second-step keyboard the message no longer shows.
func (s *Store) RevokeTelegramKeyboard(chatID, messageID int64, keyboard string, now time.Time) error {
	_, err := s.revokeTelegram(now, `chat_id = ? AND message_id = ? AND keyboard = ?`, chatID, messageID, keyboard)
	return err
}

// RevokeTelegramButtons revokes the live buttons named: a keyboard whose
// message could not be sent, so that no press of it can ever count.
func (s *Store) RevokeTelegramButtons(ids []string, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	where := `id IN (?` + strings.Repeat(`,?`, len(ids)-1) + `)`
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	_, err := s.revokeTelegram(now, where, args...)
	return err
}

// ExpireTelegramButtons marks the live buttons whose expiry has passed and
// returns the messages that carried them; a later press of one says
// ErrButtonExpired. Rows closed longer than 30 days ago are deleted.
func (s *Store) ExpireTelegramButtons(now time.Time) ([]TelegramMessage, error) {
	msgs, err := s.revokeTelegram(now, `expires_at <= ?`, ns(now))
	if err != nil {
		return nil, err
	}
	cut := ns(now.Add(-telegramButtonRetention))
	_, err = s.db.Exec(`DELETE FROM telegram_buttons WHERE expires_at < ? OR (used_at != 0 AND used_at < ?)
		OR (revoked_at != 0 AND revoked_at < ?)`, cut, cut, cut)
	return msgs, err
}
