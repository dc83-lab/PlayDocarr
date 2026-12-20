package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// DefaultTelegramAPI is the public Bot API.
const DefaultTelegramAPI = "https://api.telegram.org"

// telegramLimit is the Bot API's message text limit.
const telegramLimit = 4096

// Telegram is a minimal Bot API client. The token lives in every request
// path; Client keeps it out of every error.
type Telegram struct {
	base   string
	token  string
	client *Client
}

// NewTelegram returns a client for apiBase (empty takes DefaultTelegramAPI)
// and the bot token. A nil client takes NewClient(0, 0).
func NewTelegram(apiBase, token string, client *Client) *Telegram {
	if apiBase == "" {
		apiBase = DefaultTelegramAPI
	}
	if client == nil {
		client = NewClient(0, 0)
	}
	return &Telegram{base: strings.TrimRight(apiBase, "/"), token: token, client: client}
}

// User is a Telegram user or bot.
type User struct {
	ID       int64  `json:"id"`
	IsBot    bool   `json:"is_bot"`
	Username string `json:"username,omitempty"`
}

// Chat is a Telegram chat; Type is "private", "group", "supergroup" or "channel".
type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

// Message is the part of a Bot API message the bot reads.
type Message struct {
	MessageID int64  `json:"message_id"`
	From      *User  `json:"from,omitempty"`
	Chat      Chat   `json:"chat"`
	Text      string `json:"text,omitempty"`
}

// CallbackQuery is a button press.
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data,omitempty"`
}

// Update is one item from getUpdates.
type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

// WebhookInfo is what getWebhookInfo reports; only whether a URL is set
// matters here, and the URL itself is never shown.
type WebhookInfo struct {
	URL                string `json:"url"`
	PendingUpdateCount int    `json:"pending_update_count"`
}

// apiResponse is the Bot API envelope. description is ignored on purpose:
// only op and code leave this package.
type apiResponse struct {
	OK         bool            `json:"ok"`
	Result     json.RawMessage `json:"result"`
	ErrorCode  int             `json:"error_code"`
	Parameters *struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// call POSTs params as JSON to method and decodes result into out.
func (t *Telegram) call(ctx context.Context, method string, params, out any, timeout time.Duration) error {
	body, err := json.Marshal(params)
	if err != nil {
		return opError(method, "invalid_request")
	}
	resp, err := t.client.Send(ctx, method, Request{
		Method:  http.MethodPost,
		URL:     t.base + "/bot" + t.token + "/" + method,
		Header:  http.Header{"Content-Type": {"application/json"}},
		Body:    body,
		Timeout: timeout,
	})
	if err != nil {
		return err
	}
	var env apiResponse
	decodeErr := json.Unmarshal(resp.Body, &env)
	if resp.Status != http.StatusOK || decodeErr != nil || !env.OK {
		status := resp.Status
		if decodeErr == nil && env.ErrorCode != 0 {
			status = env.ErrorCode
		}
		if status == http.StatusOK {
			return opError(method, "bad_response")
		}
		e := statusError(method, &Response{Status: status, Header: resp.Header})
		if env.Parameters != nil && env.Parameters.RetryAfter > 0 {
			e.RetryAfter = time.Duration(env.Parameters.RetryAfter) * time.Second
		}
		return e
	}
	if out != nil && json.Unmarshal(env.Result, out) != nil {
		return opError(method, "bad_response")
	}
	return nil
}

// GetMe checks the token and returns the bot's own user.
func (t *Telegram) GetMe(ctx context.Context) (User, error) {
	var u User
	err := t.call(ctx, "getMe", struct{}{}, &u, 0)
	return u, err
}

// GetWebhookInfo reports whether a Bot API webhook is set. A set webhook
// blocks polling; the caller shows it, and never deletes it.
func (t *Telegram) GetWebhookInfo(ctx context.Context) (WebhookInfo, error) {
	var w WebhookInfo
	err := t.call(ctx, "getWebhookInfo", struct{}{}, &w, 0)
	return w, err
}

// GetUpdates long-polls for messages and button presses from offset on,
// waiting up to poll on the server side. Passing offset confirms every
// earlier update to Telegram.
func (t *Telegram) GetUpdates(ctx context.Context, offset int64, poll time.Duration) ([]Update, error) {
	secs := int(poll / time.Second)
	params := map[string]any{
		"offset":          offset,
		"timeout":         secs,
		"allowed_updates": []string{"message", "callback_query"},
	}
	var ups []Update
	err := t.call(ctx, "getUpdates", params, &ups, poll+DefaultTimeout)
	return ups, err
}

type inlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type inlineKeyboard struct {
	InlineKeyboard [][]inlineButton `json:"inline_keyboard"`
}

// markup is k as the Bot API's reply_markup; an empty k is an empty
// keyboard, which removes the buttons of an edited message.
func (k Keyboard) markup() (inlineKeyboard, error) {
	if err := k.Validate(); err != nil {
		return inlineKeyboard{}, err
	}
	rows := make([][]inlineButton, 0, len(k))
	for _, r := range k {
		row := make([]inlineButton, 0, len(r))
		for _, b := range r {
			data, _ := EncodeCallback(b.Verb, b.ID) // Validate checked it
			row = append(row, inlineButton{Text: b.Label, CallbackData: data})
		}
		rows = append(rows, row)
	}
	return inlineKeyboard{InlineKeyboard: rows}, nil
}

// SendMessage sends plain text (no parse mode, so file names cannot inject
// markup) with the keyboard under it, and returns the message ID.
func (t *Telegram) SendMessage(ctx context.Context, chatID int64, text string, kb Keyboard) (int64, error) {
	params := map[string]any{
		"chat_id":              chatID,
		"text":                 truncate(text, telegramLimit),
		"link_preview_options": map[string]bool{"is_disabled": true},
	}
	if len(kb) > 0 {
		m, err := kb.markup()
		if err != nil {
			return 0, opError("sendMessage", "invalid_request")
		}
		params["reply_markup"] = m
	}
	var m Message
	if err := t.call(ctx, "sendMessage", params, &m, 0); err != nil {
		return 0, err
	}
	return m.MessageID, nil
}

// SendEvent sends e as a message with its keyboard and returns the message
// ID, which the host keeps to remove the buttons when it revokes them.
func (t *Telegram) SendEvent(ctx context.Context, chatID int64, e Event) (int64, error) {
	if err := e.Validate(); err != nil {
		return 0, opError("sendMessage", "invalid_event")
	}
	return t.SendMessage(ctx, chatID, messageText(e, true, telegramLimit), e.Keyboard)
}

// EditMessage replaces the text and the keyboard of a sent message, as
// plain text again; an empty kb leaves the message without buttons.
func (t *Telegram) EditMessage(ctx context.Context, chatID, messageID int64, text string, kb Keyboard) error {
	m, err := kb.markup()
	if err != nil {
		return opError("editMessageText", "invalid_request")
	}
	return t.call(ctx, "editMessageText", map[string]any{
		"chat_id":              chatID,
		"message_id":           messageID,
		"text":                 truncate(text, telegramLimit),
		"link_preview_options": map[string]bool{"is_disabled": true},
		"reply_markup":         m,
	}, nil, 0)
}

// EditKeyboard replaces only the keyboard of a sent message; an empty kb
// removes its buttons.
func (t *Telegram) EditKeyboard(ctx context.Context, chatID, messageID int64, kb Keyboard) error {
	m, err := kb.markup()
	if err != nil {
		return opError("editMessageReplyMarkup", "invalid_request")
	}
	return t.call(ctx, "editMessageReplyMarkup", map[string]any{
		"chat_id":      chatID,
		"message_id":   messageID,
		"reply_markup": m,
	}, nil, 0)
}

// AnswerCallbackQuery ends the press spinner with text shown to the user.
func (t *Telegram) AnswerCallbackQuery(ctx context.Context, callbackID, text string) error {
	return t.call(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": callbackID,
		"text":              truncate(text, 200),
	}, nil, 0)
}

// RemoveKeyboard removes the buttons from a sent message.
func (t *Telegram) RemoveKeyboard(ctx context.Context, chatID, messageID int64) error {
	return t.EditKeyboard(ctx, chatID, messageID, nil)
}
