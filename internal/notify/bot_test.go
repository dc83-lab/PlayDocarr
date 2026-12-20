package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBotAPI is an in-memory Telegram Bot API.
type fakeBotAPI struct {
	token string

	mu         sync.Mutex
	updates    []Update
	calls      []apiCall
	offsets    []int64 // offset of every getUpdates
	webhookURL string
	conflict   bool
	status     int // forced HTTP status for every call, if set
	nextMsgID  int64
}

type apiCall struct {
	method string
	params map[string]any
}

func newFakeBotAPI(t *testing.T) (*fakeBotAPI, *httptest.Server) {
	f := &fakeBotAPI{token: sentinel, nextMsgID: 100}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeBotAPI) push(u ...Update) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, u...)
}

func (f *fakeBotAPI) callsOf(method string) []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []apiCall
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (f *fakeBotAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method, ok := strings.CutPrefix(r.URL.Path, "/bot"+f.token+"/")
	if !ok {
		reply(w, 404, map[string]any{"ok": false, "error_code": 404, "description": "Not Found"})
		return
	}
	var params map[string]any
	json.NewDecoder(r.Body).Decode(&params)
	f.mu.Lock()
	f.calls = append(f.calls, apiCall{method, params})
	if f.status != 0 {
		status := f.status
		f.mu.Unlock()
		reply(w, status, map[string]any{"ok": false, "error_code": status, "description": "token " + f.token,
			"parameters": map[string]any{"retry_after": 3}})
		return
	}
	switch method {
	case "getMe":
		f.mu.Unlock()
		reply(w, 200, map[string]any{"ok": true, "result": User{ID: 1, IsBot: true, Username: "dpd_test_bot"}})
	case "getWebhookInfo":
		url := f.webhookURL
		f.mu.Unlock()
		reply(w, 200, map[string]any{"ok": true, "result": WebhookInfo{URL: url}})
	case "getUpdates":
		if f.conflict {
			f.mu.Unlock()
			reply(w, 409, map[string]any{"ok": false, "error_code": 409, "description": "Conflict: terminated by other getUpdates request"})
			return
		}
		offset := int64(params["offset"].(float64))
		f.offsets = append(f.offsets, offset)
		var out []Update
		for _, u := range f.updates {
			if u.UpdateID >= offset {
				out = append(out, u)
			}
		}
		f.mu.Unlock()
		if len(out) == 0 {
			select { // a short long-poll
			case <-time.After(10 * time.Millisecond):
			case <-r.Context().Done():
			}
		}
		reply(w, 200, map[string]any{"ok": true, "result": out})
	case "sendMessage":
		f.nextMsgID++
		id := f.nextMsgID
		f.mu.Unlock()
		reply(w, 200, map[string]any{"ok": true, "result": Message{MessageID: id}})
	default:
		f.mu.Unlock()
		reply(w, 200, map[string]any{"ok": true, "result": true})
	}
}

// host is a fake of what the service provides: a pairing code store, an
// allowlist and idempotent actions.
type host struct {
	codes *PairingCodes

	mu      sync.Mutex
	allowed map[[2]int64]bool
	presses []string
	done    map[string]bool
	err     error
	onPress func()
	reply   func(Press) Reply // what a press answers; nil = a fixed answer that removes the keyboard
}

func newHost() *host {
	return &host{codes: &PairingCodes{}, allowed: map[[2]int64]bool{}, done: map[string]bool{}}
}

func (h *host) Redeem(_ context.Context, code string, user, chat int64) (bool, error) {
	if !h.codes.Consume(code) {
		return false, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.allowed[[2]int64{user, chat}] = true
	return true, nil
}

func (h *host) Allowed(_ context.Context, user, chat int64) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.allowed[[2]int64{user, chat}], nil
}

func (h *host) Press(_ context.Context, p Press) (Reply, error) {
	if h.onPress != nil {
		h.onPress()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.presses = append(h.presses, string(p.Verb)+":"+p.ID)
	if h.err != nil {
		return Reply{}, h.err
	}
	if h.reply != nil {
		return h.reply(p), nil
	}
	if h.done[p.ID] {
		return Reply{Answer: "Already scheduled."}, nil
	}
	h.done[p.ID] = true
	return Reply{Answer: "Scheduled for the first idle moment."}, nil
}

func (h *host) pressed() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.presses...)
}

func newBot(srv *httptest.Server, h *host) *Bot {
	return &Bot{
		API:         NewTelegram(srv.URL, sentinel, NewClient(2*time.Second, 0)),
		Pairing:     h,
		Allow:       h,
		Actions:     h,
		PollTimeout: time.Millisecond,
		MinBackoff:  5 * time.Millisecond,
		MaxBackoff:  20 * time.Millisecond,
	}
}

// runBot runs b until the returned stop is called.
func runBot(t *testing.T, b *Bot) (stop func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	return func() error { cancel(); return <-done }
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

const (
	userID = int64(4242)
	chatID = int64(4242)
)

func private(id int64, from int64, text string) Update {
	return Update{UpdateID: id, Message: &Message{MessageID: id, From: &User{ID: from}, Chat: Chat{ID: from, Type: "private"}, Text: text}}
}

func pressUpdate(id int64, from, chat int64, data string) Update {
	return Update{UpdateID: id, CallbackQuery: &CallbackQuery{
		ID: "cq" + string(rune('a'+id)), From: User{ID: from}, Data: data,
		Message: &Message{MessageID: 77, Chat: Chat{ID: chat, Type: "private"}},
	}}
}

func TestBotPairing(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	h := newHost()
	code, _ := h.codes.New()
	api.push(
		Update{UpdateID: 1, Message: &Message{From: &User{ID: 7}, Chat: Chat{ID: -100, Type: "group"}, Text: "/start " + code}},
		private(2, 8, "/start wrong-code"),
		private(3, 8, "hello"),
		private(4, userID, "/start "+code),
		private(5, 9, "/start "+code), // already used
	)
	b := newBot(srv, h)
	stop := runBot(t, b)
	waitFor(t, "all updates handled", func() bool { return b.Offset() == 6 })
	stop()

	for _, k := range [][2]int64{{7, -100}, {8, 8}, {9, 9}} {
		if h.allowed[k] {
			t.Errorf("%v was paired", k)
		}
	}
	if !h.allowed[[2]int64{userID, chatID}] {
		t.Fatal("valid pairing refused")
	}
	sent := api.callsOf("sendMessage")
	if len(sent) != 1 || int64(sent[0].params["chat_id"].(float64)) != chatID || sent[0].params["text"] != replyPaired {
		t.Fatalf("sendMessage calls %+v", sent)
	}
	ups := api.callsOf("getUpdates")
	allowed := ups[0].params["allowed_updates"].([]any)
	if len(allowed) != 2 || allowed[0] != "message" || allowed[1] != "callback_query" {
		t.Errorf("allowed_updates %v", allowed)
	}
	if _, ok := ups[0].params["timeout"]; !ok {
		t.Error("no long-poll timeout")
	}
}

func TestBotPressFlow(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	h := newHost()
	h.allowed[[2]int64{userID, chatID}] = true
	id, _ := NewOpaqueID()
	data, _ := EncodeCallback(VerbAnswer, id)
	b := newBot(srv, h)
	h.onPress = func() {
		// While Press runs, nothing has confirmed the update yet.
		if b.Offset() > 10 {
			t.Errorf("offset %d advanced before Press returned", b.Offset())
		}
		api.mu.Lock()
		for _, o := range api.offsets {
			if o > 10 {
				t.Errorf("update confirmed to Telegram before Press returned")
			}
		}
		api.mu.Unlock()
	}
	api.push(pressUpdate(10, userID, chatID, data))
	stop := runBot(t, b)
	waitFor(t, "keyboard removed", func() bool { return len(api.callsOf("editMessageReplyMarkup")) == 1 })
	stop()

	if got := h.pressed(); len(got) != 1 || got[0] != "a:"+id {
		t.Fatalf("presses %v", got)
	}
	ans := api.callsOf("answerCallbackQuery")
	if len(ans) != 1 || ans[0].params["text"] != "Scheduled for the first idle moment." || ans[0].params["callback_query_id"] != "cqk" {
		t.Fatalf("answers %+v", ans)
	}
	edit := api.callsOf("editMessageReplyMarkup")[0].params
	if edit["message_id"].(float64) != 77 || int64(edit["chat_id"].(float64)) != chatID {
		t.Fatalf("edit %+v", edit)
	}
	if kb := edit["reply_markup"].(map[string]any)["inline_keyboard"].([]any); len(kb) != 0 {
		t.Fatalf("keyboard not emptied: %v", kb)
	}
	if b.Offset() != 11 {
		t.Fatalf("offset %d", b.Offset())
	}
}

// What the host's reply asks becomes of the message: an outcome line added to
// its text with the keyboard removed, a second keyboard in place of the
// first, a message left alone, and a further message whose id the host
// learns.
func TestBotPressReplies(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	h := newHost()
	h.allowed[[2]int64{userID, chatID}] = true
	ids := make([]string, 4)
	data := make([]string, 4)
	for i := range ids {
		ids[i], _ = NewOpaqueID()
		data[i], _ = EncodeCallback(VerbAnswer, ids[i])
	}
	second := Keyboard{{{Verb: VerbBack, ID: ids[0], Label: "Back"}}}
	sentID := make(chan int64, 1)
	h.reply = func(p Press) Reply {
		switch p.ID {
		case ids[0]:
			return Reply{Answer: "Approved", Note: "Approved from Telegram."}
		case ids[1]:
			return Reply{Answer: "What was wrong?", Keyboard: second}
		case ids[2]:
			return Reply{Answer: "Not yours", Leave: true}
		default:
			return Reply{Answer: "Here is the list", Leave: true, Send: &Outgoing{Text: "The list", Keyboard: second,
				Sent: func(id int64) { sentID <- id }}}
		}
	}
	for i, d := range data {
		u := pressUpdate(int64(i+1), userID, chatID, d)
		u.CallbackQuery.Message.Text = "Approve the plan?"
		api.push(u)
	}
	b := newBot(srv, h)
	stop := runBot(t, b)
	waitFor(t, "all handled", func() bool { return b.Offset() == 5 && len(api.callsOf("sendMessage")) == 1 })
	stop()

	text := api.callsOf("editMessageText")
	if len(text) != 1 || text[0].params["text"] != "Approve the plan?\n\nApproved from Telegram." {
		t.Fatalf("editMessageText %+v", text)
	}
	if kb := text[0].params["reply_markup"].(map[string]any)["inline_keyboard"].([]any); len(kb) != 0 {
		t.Fatalf("keyboard kept after an answer: %v", kb)
	}
	kbs := api.callsOf("editMessageReplyMarkup")
	if len(kbs) != 1 {
		t.Fatalf("editMessageReplyMarkup %+v", kbs)
	}
	rows := kbs[0].params["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	if len(rows) != 1 || rows[0].([]any)[0].(map[string]any)["text"] != "Back" {
		t.Fatalf("second keyboard %v", rows)
	}
	sent := api.callsOf("sendMessage")[0].params
	if sent["text"] != "The list" || sent["reply_markup"] == nil {
		t.Fatalf("second message %v", sent)
	}
	select {
	case id := <-sentID:
		if id != 101 {
			t.Fatalf("message id %d", id)
		}
	case <-time.After(10 * time.Second): // a deadline for a slow, loaded machine; success returns at once
		t.Fatal("the host never learnt the second message's id")
	}
	if n := len(api.callsOf("answerCallbackQuery")); n != 4 {
		t.Fatalf("%d answers", n)
	}
}

func TestBotUnknownUserIgnored(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	h := newHost()
	h.allowed[[2]int64{userID, chatID}] = true
	id, _ := NewOpaqueID()
	data, _ := EncodeCallback(VerbAnswer, id)
	api.push(
		pressUpdate(1, 999, chatID, data), // stranger in a paired chat
		pressUpdate(2, userID, 555, data), // paired user, other chat
		private(3, 999, "/start anything"),
	)
	b := newBot(srv, h)
	stop := runBot(t, b)
	waitFor(t, "updates handled", func() bool { return b.Offset() == 4 })
	stop()
	if len(h.pressed()) != 0 {
		t.Fatal("Press called for an unknown user")
	}
	for _, m := range []string{"answerCallbackQuery", "editMessageReplyMarkup", "sendMessage"} {
		if n := len(api.callsOf(m)); n != 0 {
			t.Errorf("%s called %d times for an unknown user", m, n)
		}
	}
}

func TestBotDuplicateDelivery(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	h := newHost()
	h.allowed[[2]int64{userID, chatID}] = true
	id, _ := NewOpaqueID()
	data, _ := EncodeCallback(VerbAnswer, id)
	api.push(pressUpdate(1, userID, chatID, data), pressUpdate(2, userID, chatID, data))
	b := newBot(srv, h)
	stop := runBot(t, b)
	waitFor(t, "both answered", func() bool { return len(api.callsOf("answerCallbackQuery")) == 2 })
	stop()
	if got := h.pressed(); len(got) != 2 || got[0] != "a:"+id || got[1] != got[0] {
		t.Fatalf("presses %v", got)
	}
	if ans := api.callsOf("answerCallbackQuery"); ans[1].params["text"] != "Already scheduled." {
		t.Fatalf("second answer %v", ans[1].params["text"])
	}
}

func TestBotCrashDuringPressReplays(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	h := newHost()
	h.allowed[[2]int64{userID, chatID}] = true
	id, _ := NewOpaqueID()
	data, _ := EncodeCallback(VerbAnswer, id)
	api.push(pressUpdate(5, userID, chatID, data))

	ctx, crash := context.WithCancel(context.Background())
	h.onPress = crash // the process dies while the host's transaction runs
	first := newBot(srv, h)
	if err := first.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("run: %v", err)
	}
	api.mu.Lock()
	for _, o := range api.offsets {
		if o > 5 {
			t.Fatalf("update confirmed to Telegram (offset %d) across a crash", o)
		}
	}
	api.mu.Unlock()

	h.onPress = nil
	second := newBot(srv, h) // a restart starts with no offset
	stop := runBot(t, second)
	waitFor(t, "replayed press answered", func() bool { return len(api.callsOf("answerCallbackQuery")) == 1 })
	stop()
	if got := h.pressed(); len(got) != 2 || got[0] != got[1] {
		t.Fatalf("presses %v, want the same press twice", got)
	}
}

func TestBotBadCallbackAndPressError(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	h := newHost()
	h.allowed[[2]int64{userID, chatID}] = true
	h.err = errors.New("database is locked; token " + sentinel)
	id, _ := NewOpaqueID()
	data, _ := EncodeCallback(VerbAnswer, id)
	api.push(
		pressUpdate(1, userID, chatID, "v1:a:/media/film.mkv"),
		pressUpdate(2, userID, chatID, data),
	)
	b := newBot(srv, h)
	stop := runBot(t, b)
	waitFor(t, "both answered", func() bool { return len(api.callsOf("answerCallbackQuery")) == 2 })
	stop()
	if got := h.pressed(); len(got) != 1 {
		t.Fatalf("presses %v", got)
	}
	ans := api.callsOf("answerCallbackQuery")
	if ans[0].params["text"] != replyBadButton || ans[1].params["text"] != replyPressFailed {
		t.Fatalf("answers %v / %v", ans[0].params["text"], ans[1].params["text"])
	}
	if n := len(api.callsOf("editMessageReplyMarkup")); n != 0 {
		t.Fatal("keyboard removed after a failed press")
	}
	if st := b.Status(); st.LastError != "press: failed" {
		t.Fatalf("status %q", st.LastError)
	}
}

func TestBotConflictAndWebhook(t *testing.T) {
	t.Run("409", func(t *testing.T) {
		api, srv := newFakeBotAPI(t)
		api.conflict = true
		b := newBot(srv, newHost())
		stop := runBot(t, b)
		waitFor(t, "conflict status", func() bool { st := b.Status(); return st.Conflict && !st.RetryAt.IsZero() })
		stop()
		if st := b.Status(); st.LastError != "getUpdates: http_409" {
			t.Fatalf("status %+v", st)
		}
		api.mu.Lock()
		api.conflict = false
		api.mu.Unlock()
		stop = runBot(t, b)
		waitFor(t, "conflict cleared", func() bool { return !b.Status().Conflict })
		stop()
	})
	t.Run("webhook set", func(t *testing.T) {
		api, srv := newFakeBotAPI(t)
		api.webhookURL = "https://elsewhere.example.org/hook"
		b := newBot(srv, newHost())
		stop := runBot(t, b)
		waitFor(t, "webhook status", func() bool { return b.Status().WebhookSet })
		waitFor(t, "a recheck", func() bool { return len(api.callsOf("getWebhookInfo")) >= 2 })
		stop()
		if n := len(api.callsOf("getUpdates")); n != 0 {
			t.Errorf("polled %d times with a webhook set", n)
		}
		if n := len(api.callsOf("deleteWebhook")); n != 0 {
			t.Error("deleteWebhook was called")
		}
		st := b.Status()
		if st.LastError != "getWebhookInfo: webhook_set" || strings.Contains(st.LastError, "elsewhere") {
			t.Fatalf("status %+v", st)
		}
	})
}

func TestBotRejectedTokenStops(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	api.status = http.StatusUnauthorized
	b := newBot(srv, newHost())
	err := b.Run(context.Background())
	wantCode(t, err, "getMe", "http_401")
	if strings.Contains(b.Status().LastError, "SENTINEL") {
		t.Fatal("token in status")
	}
}

func TestTelegramRetryAfter(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	api.status = http.StatusTooManyRequests
	_, err := NewTelegram(srv.URL, sentinel, nil).GetUpdates(context.Background(), 0, 0)
	wantCode(t, err, "getUpdates", "http_429")
	var e *Error
	errors.As(err, &e)
	if e.RetryAfter != 3*time.Second {
		t.Fatalf("retry after %v", e.RetryAfter)
	}
}

func TestTelegramSendEventKeyboard(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	ids := make([]string, 3)
	for i := range ids {
		ids[i], _ = NewOpaqueID()
	}
	e := testEvent()
	e.Kind = KindDecisionCanary
	e.Keyboard = Keyboard{
		{{Verb: VerbAnswer, ID: ids[0], Label: "Played right"}},
		{{Verb: VerbMore, ID: ids[1], Label: "Something was wrong"}, {Verb: VerbAnswer, ID: ids[2], Label: "I didn't watch"}},
	}
	msgID, err := NewTelegram(srv.URL, sentinel, nil).SendEvent(context.Background(), chatID, e)
	if err != nil || msgID != 101 {
		t.Fatalf("send: %d %v", msgID, err)
	}
	p := api.callsOf("sendMessage")[0].params
	if _, ok := p["parse_mode"]; ok {
		t.Error("parse_mode set: file names could inject markup")
	}
	if !strings.HasPrefix(p["text"].(string), e.Title+"\n\n") || !strings.HasSuffix(p["text"].(string), e.Link) {
		t.Errorf("text %q", p["text"])
	}
	want := [][][2]string{
		{{"Played right", "v1:a:" + ids[0]}},
		{{"Something was wrong", "v1:m:" + ids[1]}, {"I didn't watch", "v1:a:" + ids[2]}},
	}
	checkKeyboard(t, p["reply_markup"], want)

	// A finding never carries buttons.
	e.Kind = KindFinding
	if _, err := NewTelegram(srv.URL, sentinel, nil).SendEvent(context.Background(), chatID, e); err == nil {
		t.Fatal("a finding was sent with buttons")
	}
}

// checkKeyboard compares a reply_markup as the fake server decoded it with
// rows of {label, callback data}.
func checkKeyboard(t *testing.T, markup any, want [][][2]string) {
	t.Helper()
	m, ok := markup.(map[string]any)
	if !ok {
		t.Fatalf("reply_markup %v", markup)
	}
	rows := m["inline_keyboard"].([]any)
	if len(rows) != len(want) {
		t.Fatalf("%d rows, want %d: %v", len(rows), len(want), rows)
	}
	for i, r := range rows {
		row := r.([]any)
		if len(row) != len(want[i]) {
			t.Fatalf("row %d has %d buttons, want %d", i, len(row), len(want[i]))
		}
		for j, b := range row {
			bm := b.(map[string]any)
			if bm["text"] != want[i][j][0] || bm["callback_data"] != want[i][j][1] {
				t.Errorf("button %d.%d = %v", i, j, bm)
			}
		}
	}
}

func TestTelegramEditMessageAndKeyboard(t *testing.T) {
	api, srv := newFakeBotAPI(t)
	tg := NewTelegram(srv.URL, sentinel, nil)
	ctx := context.Background()
	id, _ := NewOpaqueID()
	back, _ := NewOpaqueID()
	kb := Keyboard{{{Verb: VerbAnswer, ID: id, Label: "Picture"}}, {{Verb: VerbBack, ID: back, Label: "Back"}}}

	if err := tg.EditKeyboard(ctx, chatID, 77, kb); err != nil {
		t.Fatal(err)
	}
	p := api.callsOf("editMessageReplyMarkup")[0].params
	if p["message_id"].(float64) != 77 || int64(p["chat_id"].(float64)) != chatID {
		t.Fatalf("edit keyboard %+v", p)
	}
	checkKeyboard(t, p["reply_markup"], [][][2]string{{{"Picture", "v1:a:" + id}}, {{"Back", "v1:b:" + back}}})

	long := strings.Repeat("x", telegramLimit+10)
	if err := tg.EditMessage(ctx, chatID, 77, long, nil); err != nil {
		t.Fatal(err)
	}
	p = api.callsOf("editMessageText")[0].params
	if p["message_id"].(float64) != 77 || int64(p["chat_id"].(float64)) != chatID {
		t.Fatalf("edit text %+v", p)
	}
	if _, ok := p["parse_mode"]; ok {
		t.Error("parse_mode set on an edit")
	}
	if n := len([]rune(p["text"].(string))); n != telegramLimit {
		t.Errorf("edited text is %d runes", n)
	}
	checkKeyboard(t, p["reply_markup"], nil) // no buttons left

	if err := tg.EditMessage(ctx, chatID, 77, "t", kb); err != nil {
		t.Fatal(err)
	}
	checkKeyboard(t, api.callsOf("editMessageText")[1].params["reply_markup"],
		[][][2]string{{{"Picture", "v1:a:" + id}}, {{"Back", "v1:b:" + back}}})

	// A bad button never reaches Telegram.
	bad := Keyboard{{{Verb: VerbAnswer, ID: "/media/film.mkv", Label: "x"}}}
	for _, err := range []error{tg.EditKeyboard(ctx, chatID, 77, bad), tg.EditMessage(ctx, chatID, 77, "t", bad)} {
		if err == nil {
			t.Fatal("a bad keyboard was sent")
		}
	}
	if _, err := tg.SendMessage(ctx, chatID, "t", Keyboard{{}}); err == nil {
		t.Fatal("an empty row was sent")
	}
	if n := len(api.callsOf("editMessageReplyMarkup")) + len(api.callsOf("editMessageText")) + len(api.callsOf("sendMessage")); n != 3 {
		t.Fatalf("%d calls reached Telegram, want 3", n)
	}
}

// The bot token is in every request path; no error or status may show it,
// whatever goes wrong underneath.
func TestTelegramTokenNeverLeaks(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(hangHandler))
	defer hang.Close()
	for name, base := range map[string]string{"closed listener": closedURL(t), "hanging server": hang.URL} {
		t.Run(name, func(t *testing.T) {
			tg := NewTelegram(base, sentinel, NewClient(50*time.Millisecond, 0))
			ctx := context.Background()
			_, err1 := tg.GetMe(ctx)
			_, err2 := tg.GetWebhookInfo(ctx)
			_, err3 := tg.SendMessage(ctx, chatID, "hi", nil)
			err4 := tg.AnswerCallbackQuery(ctx, "cq", "ok")
			err5 := tg.RemoveKeyboard(ctx, chatID, 1)
			err6 := tg.EditMessage(ctx, chatID, 1, "t", nil)
			for _, err := range []error{err1, err2, err3, err4, err5, err6} {
				if err == nil || strings.Contains(err.Error(), "SENTINEL") || strings.Contains(err.Error(), "bot") {
					t.Fatalf("error %v", err)
				}
			}

			b := &Bot{API: tg, Pairing: newHost(), Allow: newHost(), Actions: newHost(), MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
			stop := runBot(t, b)
			waitFor(t, "a failure in status", func() bool { return b.Status().LastError != "" })
			stop()
			st := b.Status()
			raw, _ := json.Marshal(st)
			if strings.Contains(string(raw), "SENTINEL") || !strings.HasPrefix(st.LastError, "getMe: ") {
				t.Fatalf("status %s", raw)
			}
		})
	}
}
