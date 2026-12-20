package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// secretMark is in every secret these tests save. It must never come back in
// a response body, a status or a stored status.
const secretMark = "SENTINELsecret0123456789"

// Telegram-shaped tokens carrying the mark.
const (
	tokA = "111:" + secretMark + "AAAA"
	tokB = "222:" + secretMark + "BBBB"
	tokE = "333:" + secretMark + "EEEE"
)

// manualClock is a NotifyClock that moves only when the test says so.
type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*manualTimer
}

type manualTimer struct {
	at   time.Time
	f    func()
	done bool
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &manualTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !t.done
		t.done = true
		return was
	}
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []func()
	for _, t := range c.timers {
		if !t.done && !t.at.After(c.now) {
			t.done = true
			due = append(due, t.f)
		}
	}
	c.mu.Unlock()
	for _, f := range due {
		f()
	}
}

// receiver is a webhook endpoint that records what it was sent.
type receiver struct {
	mu     sync.Mutex
	bodies []map[string]any
	status int // answer; 0 = 204
	srv    *httptest.Server
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var m map[string]any
		json.NewDecoder(req.Body).Decode(&m)
		r.mu.Lock()
		r.bodies = append(r.bodies, m)
		st := r.status
		r.mu.Unlock()
		if st == 0 {
			st = 204
		}
		w.WriteHeader(st)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) got() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.bodies...)
}

func (r *receiver) setStatus(s int) {
	r.mu.Lock()
	r.status = s
	r.mu.Unlock()
}

// botAPI is a fake Telegram Bot API that answers for several tokens. Its
// error descriptions repeat the token, as a careless API would.
type botAPI struct {
	mu      sync.Mutex
	tokens  map[string]bool // tokens it accepts
	updates []notify.Update
	polls   map[string]int   // getUpdates calls per token
	sent    []int64          // chat ids sendMessage went to
	msgs    []map[string]any // every sendMessage's parameters, with "message_id" added
	edits   []map[string]any // every other call's parameters, with "method" added
	fail    int              // forced status for sendMessage
	tries   int              // every sendMessage call, failed or not
	hold    int              // the next sendMessage calls accepted with their answer held back
	srv     *httptest.Server
}

func newBotAPI(t *testing.T, tokens ...string) *botAPI {
	b := &botAPI{tokens: map[string]bool{}, polls: map[string]int{}}
	for _, k := range tokens {
		b.tokens[k] = true
	}
	b.srv = httptest.NewServer(b)
	t.Cleanup(b.srv.Close)
	return b
}

func (b *botAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, _ := strings.CutPrefix(r.URL.Path, "/bot")
	token, method, _ := strings.Cut(rest, "/")
	var params map[string]any
	json.NewDecoder(r.Body).Decode(&params)
	b.mu.Lock()
	if !b.tokens[token] {
		b.mu.Unlock()
		reply(w, 401, map[string]any{"ok": false, "error_code": 401, "description": "Unauthorized " + token})
		return
	}
	switch method {
	case "getMe":
		b.mu.Unlock()
		reply(w, 200, map[string]any{"ok": true, "result": notify.User{ID: 1, IsBot: true, Username: "dpd_test_bot"}})
	case "getWebhookInfo":
		b.mu.Unlock()
		reply(w, 200, map[string]any{"ok": true, "result": map[string]any{"url": ""}})
	case "getUpdates":
		b.polls[token]++
		offset := int64(params["offset"].(float64))
		var out []notify.Update
		for _, u := range b.updates {
			if u.UpdateID >= offset {
				out = append(out, u)
			}
		}
		b.mu.Unlock()
		if len(out) == 0 {
			select {
			case <-time.After(5 * time.Millisecond):
			case <-r.Context().Done():
			}
		}
		reply(w, 200, map[string]any{"ok": true, "result": out})
	case "sendMessage":
		b.tries++
		if b.fail != 0 {
			st := b.fail
			b.mu.Unlock()
			reply(w, st, map[string]any{"ok": false, "error_code": st, "description": "Bad Request: token " + token})
			return
		}
		b.sent = append(b.sent, int64(params["chat_id"].(float64)))
		id := int64(100 + len(b.msgs))
		params["message_id"] = float64(id)
		b.msgs = append(b.msgs, params)
		held := b.hold > 0
		if held {
			b.hold--
		}
		b.mu.Unlock()
		if held {
			// Delivered, but the answer never comes back before the
			// caller gives up.
			<-r.Context().Done()
			return
		}
		reply(w, 200, map[string]any{"ok": true, "result": notify.Message{MessageID: id}})
	default:
		if params != nil {
			params["method"] = method
			b.edits = append(b.edits, params)
		}
		b.mu.Unlock()
		reply(w, 200, map[string]any{"ok": true, "result": true})
	}
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (b *botAPI) pollsOf(token string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.polls[token]
}

func (b *botAPI) push(u notify.Update) {
	b.mu.Lock()
	b.updates = append(b.updates, u)
	b.mu.Unlock()
}

type notifyRig struct {
	t     *testing.T
	db    *store.Store
	n     *Notifier
	clock *manualClock
	api   *botAPI
	http  *httptest.Server
	rec   *recStore // the notifier's store, which remembers the buttons it stored

	lastUpdate int64 // the last update id pushed to the bot
}

// recStore is the store, remembering every Telegram button it created.
type recStore struct {
	*store.Store
	mu      sync.Mutex
	created []store.TelegramButton
}

func (s *recStore) CreateTelegramButtons(bs []store.TelegramButton) ([]store.TelegramButton, error) {
	got, err := s.Store.CreateTelegramButtons(bs)
	if err == nil {
		s.mu.Lock()
		s.created = append(s.created, got...)
		s.mu.Unlock()
	}
	return got, err
}

func newNotifyRig(t *testing.T, envToken string, files ...diagnose.File) *notifyRig {
	t.Helper()
	return newNotifyRigWith(t, envToken, nil, files...)
}

// newNotifyRigWith is newNotifyRig with the notifier's outbound client (nil =
// the default).
func newNotifyRigWith(t *testing.T, envToken string, client *notify.Client, files ...diagnose.File) *notifyRig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &notifyRig{t: t, db: db, clock: &manualClock{now: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)},
		api: newBotAPI(t, tokA, tokB, tokE), rec: &recStore{Store: db}}
	r.n, err = NewNotifier(NotifierConfig{Store: r.rec, Audit: db, EnvTelegramToken: envToken, TelegramAPI: r.api.srv.URL,
		Client: client, Clock: r.clock, Logf: t.Logf, RetryBackoff: time.Millisecond, BotPollTimeout: time.Second,
		BotMinBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	r.n.Start(context.Background())
	t.Cleanup(r.n.Stop)
	r.http = httptest.NewServer(New(Config{Library: fakeLib{files}, Profiles: []diagnose.Profile{prof},
		Notifier: r.n, Version: "test"}).Handler())
	t.Cleanup(r.http.Close)
	return r
}

// call makes one API call and checks that its body never carries a secret.
func (r *notifyRig) call(method, path, body string) (int, map[string]any) {
	r.t.Helper()
	req, _ := http.NewRequest(method, r.http.URL+"/api/v1"+path, strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), secretMark) {
		r.t.Fatalf("%s %s returned a secret: %s", method, path, raw)
	}
	var m map[string]any
	json.Unmarshal(raw, &m)
	return resp.StatusCode, m
}

func (r *notifyRig) put(body string) map[string]any {
	r.t.Helper()
	code, m := r.call("PUT", "/settings/notifications", body)
	if code != 200 {
		r.t.Fatalf("PUT: %d %v", code, m)
	}
	return m
}

// noStoredSecret checks the stored channel status.
func (r *notifyRig) noStoredSecret() {
	r.t.Helper()
	st, err := r.db.NotificationStatuses()
	if err != nil {
		r.t.Fatal(err)
	}
	b, _ := json.Marshal(st)
	if strings.Contains(string(b), secretMark) {
		r.t.Fatalf("a stored status carries a secret: %s", b)
	}
}

func eventuallyTrue(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func sub(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

func TestNotificationSettingsNeverReturnSecrets(t *testing.T) {
	r := newNotifyRig(t, "")
	code, m := r.call("GET", "/settings/notifications", "")
	if code != 200 || sub(m, "webhook")["url_set"] != false || sub(m, "telegram")["token_source"] != "none" {
		t.Fatalf("%d %v", code, m)
	}
	if ev := m["events"].([]any); len(ev) != 5 || ev[3] != "purge" || ev[4] != "seeding" {
		t.Fatalf("default events: %v", ev)
	}
	m = r.put(`{"webhook":{"enabled":true,"shape":"gotify","url":"http://127.0.0.1:1/` + secretMark + `",
		"secret":"` + secretMark + `","header_name":"X-Auth","header_value":"` + secretMark + `",
		"gotify_token":"` + secretMark + `","gotify_priority":7},
		"telegram":{"enabled":true,"token":"` + tokA + `"},
		"events":["job_failed"],"external_base_url":"https://dpd.example/","include_paths":true}`)
	wh, tg := sub(m, "webhook"), sub(m, "telegram")
	for _, k := range []string{"url_set", "secret_set", "header_value_set", "gotify_token_set"} {
		if wh[k] != true {
			t.Errorf("%s = %v", k, wh[k])
		}
	}
	if wh["header_name"] != "X-Auth" || wh["gotify_priority"] != 7.0 || tg["token_set"] != true || tg["token_source"] != "saved" ||
		m["external_base_url"] != "https://dpd.example" || m["include_paths"] != true {
		t.Fatalf("%v", m)
	}
	// An empty secret keeps the saved one; clear removes it.
	m = r.put(`{"webhook":{"url":"","secret":"","clear":["header_value"],"header_name":""}}`)
	wh = sub(m, "webhook")
	if wh["url_set"] != true || wh["secret_set"] != true || wh["header_value_set"] != false || wh["header_name"] != "" {
		t.Fatalf("%v", wh)
	}
	// The values stay in the database for delivery.
	if v, _ := r.db.Setting(SettingNotifyWebhookSecret); v != secretMark {
		t.Fatalf("stored secret %q", v)
	}
	// Errors name the fields, never the values.
	code, m = r.call("PUT", "/settings/notifications", `{"webhook":{"url":"ftp://`+secretMark+`","shape":"carrier-pigeon"},
		"telegram":{"token":"`+secretMark+`"},"events":["everything"],"external_base_url":"https://user:`+secretMark+`@dpd.example"}`)
	if code != 400 || m["error"] != "invalid_settings" {
		t.Fatalf("%d %v", code, m)
	}
	want := []string{"events", "external_base_url", "telegram.token", "webhook.shape", "webhook.url"}
	if got, _ := json.Marshal(m["fields"]); string(got) != `["`+strings.Join(want, `","`)+`"]` {
		t.Fatalf("fields %s", got)
	}
	// An unknown field is refused without quoting it.
	if code, _ := r.call("PUT", "/settings/notifications", `{"`+secretMark+`":1}`); code != 400 {
		t.Fatalf("%d", code)
	}
	// A required secret cannot be dropped from an enabled channel.
	code, m = r.call("PUT", "/settings/notifications", `{"webhook":{"clear":["gotify_token"]}}`)
	if code != 400 || !strings.Contains(m["message"].(string), "webhook.gotify_token") {
		t.Fatalf("%d %v", code, m)
	}
	// The settings survive a restart of the notifier.
	n2, err := NewNotifier(NotifierConfig{Store: r.db})
	if err != nil {
		t.Fatal(err)
	}
	if s := n2.Settings(); s.Webhook.GotifyToken != secretMark || s.TelegramToken != tokA || len(s.Events) != 1 || !s.IncludePaths {
		t.Fatalf("%+v", s)
	}
}

func TestTestSendReachesTheWebhookAndFailuresAreSafe(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	if code, m := r.call("POST", "/notifications/test", `{"channel":"webhook"}`); code != 409 || m["error"] != "channel_off" {
		t.Fatalf("%d %v", code, m)
	}
	r.put(`{"webhook":{"enabled":true,"shape":"generic","url":"` + rc.srv.URL + `/hook/` + secretMark + `"},
		"external_base_url":"https://dpd.example"}`)
	code, m := r.call("POST", "/notifications/test", `{"channel":"webhook"}`)
	if code != 200 || m["ok"] != true || sub(m, "status")["last_ok"] == nil {
		t.Fatalf("%d %v", code, m)
	}
	got := rc.got()
	if len(got) != 1 || got[0]["kind"] != "test" || got[0]["link"] != "https://dpd.example/#/settings" {
		t.Fatalf("%v", got)
	}
	rc.setStatus(500)
	code, m = r.call("POST", "/notifications/test", `{"channel":"webhook"}`)
	if code != 502 || m["error"] != "delivery_failed" || !strings.Contains(m["message"].(string), "500") {
		t.Fatalf("%d %v", code, m)
	}
	if len(rc.got()) != 2 {
		t.Fatalf("a test-send retried: %d calls", len(rc.got()))
	}
	_, m = r.call("GET", "/settings/notifications", "")
	if st := sub(sub(m, "webhook"), "status"); st["last_error"] == nil || st["last_ok"] == nil {
		t.Fatalf("%v", st)
	}
	r.noStoredSecret()
	if code, _ := r.call("POST", "/notifications/test", `{"channel":"pager"}`); code != 400 {
		t.Fatal(code)
	}
}

func TestAReportBatchIsOneDigestAndJobsFollowTheFilter(t *testing.T) {
	p7 := func(title string) diagnose.File {
		return diagnose.File{Title: title, Path: "/media/" + title + ".mkv", Container: "mp4",
			Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}
	}
	r := newNotifyRig(t, "", p7("one"), p7("two"), p7("three"))
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"}}`)
	if code, m := r.call("POST", "/reports", `{"profile_id":"p"}`); code != 201 {
		t.Fatalf("%d %v", code, m)
	}
	eventuallyTrue(t, "the digest", func() bool { return len(rc.got()) == 1 })
	d := rc.got()[0]
	if d["kind"] != "digest" || d["title"] != "3 files will not play directly on P" || d["link"] != nil {
		t.Fatalf("%v", d)
	}
	if text := d["text"].(string); !strings.Contains(text, "- two") || strings.Contains(text, "/media/") {
		t.Fatalf("text %q", text)
	}

	r.put(`{"events":["job_failed"],"include_paths":true}`)
	r.n.AnalysisFinished(analysis.Record{SourceID: "s1", Title: "ok one", State: analysis.StateDone, Loss: dovi.LossNone})
	r.n.AnalysisFinished(analysis.Record{SourceID: "s2", Title: "bad one", ServerPath: "/media/bad.mkv",
		State: analysis.StateFailed, Error: "open /local/secret/place: denied"})
	eventuallyTrue(t, "the failure", func() bool { return len(rc.got()) == 2 })
	time.Sleep(20 * time.Millisecond) // the done job, filtered out, must not follow
	got := rc.got()
	if len(got) != 2 || got[1]["kind"] != "job_failed" || got[1]["title"] != "File analysis failed: bad one" {
		t.Fatalf("%v", got)
	}
	if text := got[1]["text"].(string); strings.Contains(text, "/local/") || !strings.Contains(text, "/media/bad.mkv") {
		t.Fatalf("text %q", text)
	}
}

func TestDigestRuleWithAClock(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"}}`)
	one := func(title string) {
		r.n.Findings([]Finding{{Title: title, Profile: "P", Reason: "the box cannot decode this"}})
	}

	// Three in a window go out one by one when it closes.
	one("a")
	r.clock.Advance(30 * time.Second)
	one("b")
	one("c")
	time.Sleep(20 * time.Millisecond)
	if n := len(rc.got()); n != 0 {
		t.Fatalf("sent before the window closed: %d", n)
	}
	r.clock.Advance(30 * time.Second)
	eventuallyTrue(t, "three findings", func() bool { return len(rc.got()) == 3 })
	for _, b := range rc.got() {
		if b["kind"] != "finding" || !strings.HasPrefix(b["text"].(string), "On P: ") {
			t.Fatalf("%v", b)
		}
	}

	// A fourth in the next window turns it into one digest.
	for _, x := range []string{"d", "e", "f", "g"} {
		one(x)
	}
	r.clock.Advance(DigestWindow)
	eventuallyTrue(t, "the digest", func() bool { return len(rc.got()) == 4 })
	time.Sleep(20 * time.Millisecond)
	got := rc.got()
	if len(got) != 4 || got[3]["kind"] != "digest" || got[3]["title"] != "4 files will not play directly on P" {
		t.Fatalf("%v", got)
	}

	// Findings switched off: nothing waits in the window.
	r.put(`{"events":["job_done"]}`)
	one("h")
	r.clock.Advance(DigestWindow)
	time.Sleep(20 * time.Millisecond)
	if len(rc.got()) != 4 {
		t.Fatal("a filtered finding was sent")
	}
}

func TestDisablingAChannelAbortsItsRetries(t *testing.T) {
	r := newNotifyRig(t, "")
	r.n.cfg.RetryBackoff = time.Hour // the second try would wait an hour
	rc := newReceiver(t)
	rc.setStatus(503)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"}}`)
	r.n.Emit(notify.Event{Kind: notify.KindJobDone, Title: "x"})
	eventuallyTrue(t, "the first try", func() bool { return len(rc.got()) == 1 })
	start := time.Now()
	r.put(`{"webhook":{"enabled":false}}`)
	r.n.Emit(notify.Event{Kind: notify.KindJobDone, Title: "y"})
	time.Sleep(20 * time.Millisecond)
	if len(rc.got()) != 1 {
		t.Fatalf("sent after disabling: %d", len(rc.got()))
	}
	r.n.Stop() // returns at once: the retry wait was aborted
	if time.Since(start) > 2*time.Second {
		t.Fatal("the retry kept the channel busy")
	}
	if st := r.n.channelStatus(ChannelWebhook); st.LastError != "" {
		t.Fatalf("an aborted delivery was recorded as a failure: %+v", st)
	}
}

func TestTelegramPairingAllowlistAndRemoval(t *testing.T) {
	r := newNotifyRig(t, "")
	if code, m := r.call("POST", "/notifications/telegram/pairing-code", ""); code != 409 {
		t.Fatalf("%d %v", code, m)
	}
	r.put(`{"telegram":{"enabled":true,"token":"` + tokA + `"}}`)
	if code, m := r.call("POST", "/notifications/test", `{"channel":"telegram"}`); code != 409 || m["error"] != "no_paired_chats" {
		t.Fatalf("%d %v", code, m)
	}
	code, m := r.call("POST", "/notifications/telegram/pairing-code", "")
	if code != 201 || m["bot_username"] != "dpd_test_bot" {
		t.Fatalf("%d %v", code, m)
	}
	c := m["code"].(string)
	if m["link"] != "https://t.me/dpd_test_bot?start="+c {
		t.Fatalf("link %v", m["link"])
	}
	if exp, _ := time.Parse(time.RFC3339, m["expires_at"].(string)); !exp.Equal(r.clock.Now().Add(PairingTTL)) {
		t.Fatalf("expires %v", m["expires_at"])
	}
	r.api.push(notify.Update{UpdateID: 1, Message: &notify.Message{MessageID: 1, From: &notify.User{ID: 42},
		Chat: notify.Chat{ID: 42, Type: "private"}, Text: "/start " + c}})
	eventuallyTrue(t, "the chat to pair", func() bool {
		_, m := r.call("GET", "/notifications/telegram/chats", "")
		ch, _ := m["chats"].([]any)
		return len(ch) == 1 && ch[0].(map[string]any)["chat_id"] == 42.0
	})
	if ok, _ := r.n.Allowed(context.Background(), 42, 42); !ok {
		t.Fatal("a paired chat is not allowed")
	}
	if reply, err := r.n.Press(context.Background(), notify.Press{Verb: notify.VerbAnswer, ID: "x", UserID: 42, ChatID: 42}); err != nil ||
		reply.Answer != replyBadButton || !reply.Leave {
		t.Fatalf("%+v %v", reply, err)
	}
	if code, m := r.call("POST", "/notifications/test", `{"channel":"telegram"}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	// Telegram's error text repeats the token; it never reaches a response.
	r.api.mu.Lock()
	r.api.fail = 400
	r.api.mu.Unlock()
	if code, m := r.call("POST", "/notifications/test", `{"channel":"telegram"}`); code != 502 {
		t.Fatalf("%d %v", code, m)
	}
	r.noStoredSecret()
	if code, _ := r.call("DELETE", "/notifications/telegram/chats/42", ""); code != 200 {
		t.Fatal(code)
	}
	if code, _ := r.call("DELETE", "/notifications/telegram/chats/42", ""); code != 404 {
		t.Fatal(code)
	}
	if code, _ := r.call("DELETE", "/notifications/telegram/chats/abc", ""); code != 400 {
		t.Fatal(code)
	}
	if ok, _ := r.n.Allowed(context.Background(), 42, 42); ok {
		t.Fatal("a removed chat is still allowed")
	}
	// A used code does not pair a second chat.
	r.api.push(notify.Update{UpdateID: 2, Message: &notify.Message{MessageID: 2, From: &notify.User{ID: 43},
		Chat: notify.Chat{ID: 43, Type: "private"}, Text: "/start " + c}})
	time.Sleep(30 * time.Millisecond)
	if ok, _ := r.n.Allowed(context.Background(), 43, 43); ok {
		t.Fatal("a used code paired again")
	}
}

func TestTheBotFollowsTheSettings(t *testing.T) {
	r := newNotifyRig(t, tokE)
	_, m := r.call("GET", "/settings/notifications", "")
	if tg := sub(m, "telegram"); tg["token_source"] != "environment" || sub(tg, "bot")["running"] != false {
		t.Fatalf("%v", tg)
	}
	r.put(`{"telegram":{"enabled":true}}`) // the environment's token
	eventuallyTrue(t, "polling with the environment token", func() bool { return r.api.pollsOf(tokE) > 0 })

	r.put(`{"telegram":{"token":"` + tokA + `"}}`) // saved wins
	eventuallyTrue(t, "polling with the saved token", func() bool { return r.api.pollsOf(tokA) > 0 })
	e := r.api.pollsOf(tokE)
	time.Sleep(30 * time.Millisecond)
	if r.api.pollsOf(tokE) != e {
		t.Fatal("the old bot still polls")
	}
	_, m = r.call("GET", "/settings/notifications", "")
	if tg := sub(m, "telegram"); tg["token_source"] != "saved" || sub(tg, "bot")["running"] != true {
		t.Fatalf("%v", tg)
	}

	r.put(`{"telegram":{"enabled":false}}`)
	if r.n.BotRunning() {
		t.Fatal("the bot runs while Telegram is off")
	}
	a := r.api.pollsOf(tokA)
	time.Sleep(30 * time.Millisecond)
	if r.api.pollsOf(tokA) != a {
		t.Fatal("the bot still polls after Telegram was switched off")
	}

	// A token Telegram rejects stops the bot; saving a good one restarts it.
	r.api.mu.Lock()
	delete(r.api.tokens, tokB)
	r.api.mu.Unlock()
	r.put(`{"telegram":{"enabled":true,"token":"` + tokB + `"}}`)
	eventuallyTrue(t, "the rejected bot to stop", func() bool { return !r.n.BotRunning() })
	_, m = r.call("GET", "/settings/notifications", "")
	if st := sub(sub(sub(m, "telegram"), "bot"), "status"); st["last_error"] == nil {
		t.Fatalf("%v", st)
	}
	r.put(`{"telegram":{"token":"` + tokA + `"}}`)
	eventuallyTrue(t, "the bot to run again", r.n.BotRunning)

	r.n.Stop()
	if r.n.BotRunning() {
		t.Fatal("the bot outlived Stop")
	}
}

func TestUILinkNeverCarriesCredentials(t *testing.T) {
	for base, want := range map[string]string{
		"":                                   "",
		"https://dpd.example":                "https://dpd.example/#/library",
		"https://u:p@dpd.example/x/?k=v#top": "https://dpd.example/x/#/library",
		"ftp://dpd.example":                  "",
	} {
		if got := uiLink(base, "library"); got != want {
			t.Errorf("uiLink(%q) = %q, want %q", base, got, want)
		}
	}
}

func TestNotificationsWithoutANotifierAnswer503(t *testing.T) {
	s := srv("")
	defer s.Close()
	for _, c := range [][2]string{{"GET", "/settings/notifications"}, {"POST", "/notifications/telegram/pairing-code"},
		{"GET", "/notifications/telegram/chats"}, {"DELETE", "/notifications/telegram/chats/" + strconv.Itoa(1)}} {
		if resp, _ := do(t, c[0], s.URL+"/api/v1"+c[1], "", "{}"); resp.StatusCode != 503 {
			t.Errorf("%s %s: %d", c[0], c[1], resp.StatusCode)
		}
	}
}

// An HDR10+ analysis and an HDR10 copy are told as what they are, not as a
// Dolby Vision conversion.
func TestNotifyHDR10PlusWording(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["job_done"]}`)
	r.n.AnalysisFinished(analysis.Record{SourceID: "s1", Title: "plus", State: analysis.StateDone,
		Kind: diagnose.AnalysisHDR10Plus, HDR10Plus: 1200})
	r.n.AnalysisFinished(analysis.Record{SourceID: "s2", Title: "none", State: analysis.StateDone,
		Kind: diagnose.AnalysisHDR10Plus})
	r.n.FixFinished(fixqueue.Record{Title: "copy", State: fixqueue.StateDone, Remedy: fixqueue.RemedyHDR10PlusToHDR10})
	eventuallyTrue(t, "three events", func() bool { return len(rc.got()) == 3 })
	got := rc.got()
	for i, want := range []string{"HDR10+ metadata; an HDR10 copy", "No HDR10+ metadata was found", "verified HDR10 copy"} {
		text := got[i]["text"].(string)
		if !strings.Contains(text, want) || strings.Contains(text, "Dolby Vision") || strings.Contains(text, "could not tell") {
			t.Fatalf("event %d: %q", i, text)
		}
	}
}

// A finished analysis or fix links to Activity → History, where ended work is
// listed; a test copy waiting for a person's check links to the Queue tab,
// which it heads. The text names the screen the link opens.
func TestNotifyJobLinksOpenTheRightTab(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["job_done","job_failed"],"external_base_url":"https://dpd.example"}`)
	r.n.AnalysisFinished(analysis.Record{SourceID: "s1", Title: "a", State: analysis.StateDone, Loss: dovi.LossNone})
	r.n.AnalysisFinished(analysis.Record{SourceID: "s2", Title: "b", State: analysis.StateFailed})
	r.n.FixFinished(fixqueue.Record{Title: "c", State: fixqueue.StateDone})
	r.n.FixFinished(fixqueue.Record{Title: "d", State: fixqueue.StateFailed})
	r.n.FixFinished(fixqueue.Record{Title: "e", State: fixqueue.StateDone, Canary: true})
	eventuallyTrue(t, "five events", func() bool { return len(rc.got()) == 5 })
	hist, queue := "https://dpd.example/#/activity?t=history", "https://dpd.example/#/activity"
	for i, want := range []string{hist, hist, hist, hist, queue} {
		if got := rc.got()[i]; got["link"] != want {
			t.Errorf("event %d (%v): link %v, want %s", i, got["title"], got["link"], want)
		}
	}
	for _, i := range []int{1, 3} {
		if text := rc.got()[i]["text"].(string); !strings.Contains(text, "on the Activity screen, under History") || strings.Contains(text, "Work") {
			t.Errorf("event %d: %q", i, text)
		}
	}
}
