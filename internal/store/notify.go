package store

import (
	"encoding/json"
	"time"

	"github.com/dc83-lab/playdocarr/internal/notify"
)

// TelegramChat is one paired private chat: the numeric user who sent the
// one-time code and the chat it came from.
type TelegramChat struct {
	ChatID   int64     `json:"chat_id"`
	UserID   int64     `json:"user_id"`
	PairedAt time.Time `json:"paired_at"`
}

// AddTelegramChat puts a chat on the allowlist. Pairing the same chat again
// replaces its user and time.
func (s *Store) AddTelegramChat(c TelegramChat) error {
	_, err := s.db.Exec(`INSERT INTO telegram_chats(chat_id, user_id, paired_ns) VALUES(?,?,?)
		ON CONFLICT(chat_id) DO UPDATE SET user_id=excluded.user_id, paired_ns=excluded.paired_ns`,
		c.ChatID, c.UserID, ns(c.PairedAt))
	return err
}

// TelegramChatAllowed reports whether this user in this chat is paired.
func (s *Store) TelegramChatAllowed(userID, chatID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM telegram_chats WHERE chat_id=? AND user_id=?`, chatID, userID).Scan(&n)
	return n > 0, err
}

// TelegramChats lists the paired chats, oldest first.
func (s *Store) TelegramChats() ([]TelegramChat, error) {
	rows, err := s.db.Query(`SELECT chat_id, user_id, paired_ns FROM telegram_chats ORDER BY paired_ns, chat_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TelegramChat
	for rows.Next() {
		var c TelegramChat
		var t int64
		if err := rows.Scan(&c.ChatID, &c.UserID, &t); err != nil {
			return nil, err
		}
		c.PairedAt = fromNS(t)
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteTelegramChat removes a chat from the allowlist; false when it was
// not there.
func (s *Store) DeleteTelegramChat(chatID int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM telegram_chats WHERE chat_id=?`, chatID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SaveNotificationStatus keeps a channel's last delivery status. A Status
// holds only "op: code" errors, so nothing secret is stored here.
func (s *Store) SaveNotificationStatus(channel string, st notify.Status) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO notification_status(channel, record) VALUES(?,?)
		ON CONFLICT(channel) DO UPDATE SET record=excluded.record`, channel, string(b))
	return err
}

// NotificationStatuses returns every stored channel status.
func (s *Store) NotificationStatuses() (map[string]notify.Status, error) {
	rows, err := s.db.Query(`SELECT channel, record FROM notification_status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]notify.Status{}
	for rows.Next() {
		var ch, rec string
		if err := rows.Scan(&ch, &rec); err != nil {
			return nil, err
		}
		var st notify.Status
		if err := json.Unmarshal([]byte(rec), &st); err != nil {
			return nil, err
		}
		out[ch] = st
	}
	return out, rows.Err()
}
