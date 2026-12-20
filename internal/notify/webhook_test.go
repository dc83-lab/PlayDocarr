package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type captured struct {
	method, path string
	header       http.Header
	body         []byte
}

// recorder is a webhook receiver answering with the given statuses in turn
// (the last one repeats).
type recorder struct {
	mu       sync.Mutex
	statuses []int
	got      []captured
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.got = append(r.got, captured{req.Method, req.URL.Path, req.Header.Clone(), body})
	status := http.StatusOK
	if n := len(r.got); len(r.statuses) > 0 {
		status = r.statuses[min(n, len(r.statuses))-1]
	}
	r.mu.Unlock()
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "0")
	}
	w.WriteHeader(status)
}

var testTime = time.Date(2026, 11, 21, 3, 4, 5, 0, time.UTC)

func testEvent() Event {
	return Event{
		ID: "evt-1", Kind: KindFinding, Title: "Film (2020) will not direct-play",
		Text: "HEVC Main10 is not supported by Living-room TV.", Link: "https://dpd.example.org/#/decisions/d1",
		CreatedAt: testTime,
	}
}

func TestWebhookShapes(t *testing.T) {
	cases := []struct {
		name    string
		cfg     WebhookConfig
		path    string
		headers map[string]string
		body    map[string]any
	}{
		{
			name: "generic signed with custom header",
			cfg:  WebhookConfig{Shape: ShapeGeneric, Secret: "s3cret", HeaderName: "x-receiver-token", HeaderValue: "abc"},
			path: "/hook",
			headers: map[string]string{
				"Content-Type":     "application/json",
				"X-Receiver-Token": "abc",
			},
			body: map[string]any{
				"version": 1.0, "id": "evt-1", "kind": "finding", "title": "Film (2020) will not direct-play",
				"text": "HEVC Main10 is not supported by Living-room TV.", "link": "https://dpd.example.org/#/decisions/d1",
				"created_at": "2026-11-21T03:04:05Z",
			},
		},
		{
			name: "discord",
			cfg:  WebhookConfig{Shape: ShapeDiscord},
			path: "/hook",
			body: map[string]any{
				"content":          "**Film (2020) will not direct-play**\nHEVC Main10 is not supported by Living-room TV.\n\nhttps://dpd.example.org/#/decisions/d1",
				"allowed_mentions": map[string]any{"parse": []any{}},
			},
		},
		{
			name: "ntfy",
			cfg:  WebhookConfig{Shape: ShapeNtfy, NtfyTopic: "playdocarr"},
			path: "/",
			body: map[string]any{
				"topic": "playdocarr", "title": "Film (2020) will not direct-play",
				"message": "HEVC Main10 is not supported by Living-room TV.",
				"actions": []any{map[string]any{"action": "view", "label": "Open", "url": "https://dpd.example.org/#/decisions/d1"}},
			},
		},
		{
			name:    "gotify",
			cfg:     WebhookConfig{Shape: ShapeGotify, GotifyToken: "app-token"},
			path:    "/message",
			headers: map[string]string{"X-Gotify-Key": "app-token"},
			body: map[string]any{
				"title":    "Film (2020) will not direct-play",
				"message":  "HEVC Main10 is not supported by Living-room TV.\n\nhttps://dpd.example.org/#/decisions/d1",
				"priority": 5.0,
			},
		},
		{
			name: "apprise",
			cfg:  WebhookConfig{Shape: ShapeApprise},
			path: "/notify/key",
			body: map[string]any{
				"title": "Film (2020) will not direct-play",
				"body":  "HEVC Main10 is not supported by Living-room TV.\n\nhttps://dpd.example.org/#/decisions/d1",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			srv := httptest.NewServer(rec)
			defer srv.Close()
			cfg := tc.cfg
			cfg.URL = srv.URL
			if tc.path != "/message" && tc.path != "/" {
				cfg.URL += tc.path
			}
			w := &Webhook{Config: cfg, Client: NewClient(0, 0), Now: func() time.Time { return testTime }}
			if err := w.Send(context.Background(), testEvent()); err != nil {
				t.Fatal(err)
			}
			if len(rec.got) != 1 {
				t.Fatalf("%d requests", len(rec.got))
			}
			got := rec.got[0]
			if got.method != http.MethodPost || got.path != tc.path {
				t.Errorf("%s %s, want POST %s", got.method, got.path, tc.path)
			}
			for k, v := range tc.headers {
				if got.header.Get(k) != v {
					t.Errorf("header %s = %q, want %q", k, got.header.Get(k), v)
				}
			}
			var body map[string]any
			if err := json.Unmarshal(got.body, &body); err != nil {
				t.Fatal(err)
			}
			want, _ := json.Marshal(tc.body)
			have, _ := json.Marshal(body)
			if string(want) != string(have) {
				t.Errorf("body\n got %s\nwant %s", have, want)
			}
			sig := got.header.Get(SignatureHeader)
			if cfg.Shape == ShapeGeneric {
				if sig != Sign("s3cret", got.body) || !strings.HasPrefix(sig, "sha256=") || len(sig) != 7+64 {
					t.Errorf("signature %q", sig)
				}
			} else if sig != "" {
				t.Errorf("signature on a %s webhook", cfg.Shape)
			}
			if st := w.Status(); !st.LastOK.Equal(testTime) || st.LastError != "" {
				t.Errorf("status %+v", st)
			}
		})
	}
}

func TestWebhookGenericUnsignedWithoutSecret(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	w := &Webhook{Config: WebhookConfig{Shape: ShapeGeneric, URL: srv.URL}}
	e := testEvent()
	e.Link = ""
	if err := w.Send(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if rec.got[0].header.Get(SignatureHeader) != "" {
		t.Error("signed without a secret")
	}
	if strings.Contains(string(rec.got[0].body), `"link"`) {
		t.Error("empty link sent")
	}
}

func TestDiscordContentLimit(t *testing.T) {
	e := testEvent()
	e.Text = strings.Repeat("я", 3000)
	if n := len([]rune(discordContent(e))); n != discordLimit {
		t.Fatalf("content is %d runes", n)
	}
}

func TestWebhookRetries(t *testing.T) {
	cases := []struct {
		name     string
		statuses []int
		requests int
		err      string
	}{
		{"5xx then ok", []int{502, 503, 200}, 3, ""},
		{"429 then ok", []int{429, 200}, 2, ""},
		{"gives up after three", []int{500}, 3, "webhook_send: http_500"},
		{"4xx is final", []int{400}, 1, "webhook_send: http_400"},
		{"redirect is final", []int{302}, 1, "webhook_send: http_302"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{statuses: tc.statuses}
			srv := httptest.NewServer(rec)
			defer srv.Close()
			w := &Webhook{Config: WebhookConfig{Shape: ShapeGeneric, URL: srv.URL + "/hook/" + sentinel}, Backoff: time.Millisecond}
			err := w.Send(context.Background(), testEvent())
			if got := SafeString(err, "other"); got != tc.err {
				t.Fatalf("error %q, want %q", got, tc.err)
			}
			if len(rec.got) != tc.requests {
				t.Fatalf("%d requests, want %d", len(rec.got), tc.requests)
			}
			for _, r := range rec.got {
				if string(r.body) != string(rec.got[0].body) {
					t.Fatal("a retry changed the body (and so possibly the event ID)")
				}
			}
			if st := w.Status(); st.LastError != tc.err {
				t.Errorf("status error %q", st.LastError)
			}
		})
	}
}

func TestWebhookTransportFailureHidesSecret(t *testing.T) {
	w := &Webhook{
		Config:  WebhookConfig{Shape: ShapeGeneric, URL: closedURL(t) + "/hook/" + sentinel + "?token=" + sentinel, Secret: sentinel},
		Backoff: time.Millisecond,
	}
	err := w.Send(context.Background(), testEvent())
	wantCode(t, err, "webhook_send", "connection_refused")
	if strings.Contains(w.Status().LastError, "SENTINEL") {
		t.Fatal("secret in status")
	}
}

func TestWebhookConfigValidate(t *testing.T) {
	bad := []WebhookConfig{
		{Shape: "slack", URL: "https://example.org"},
		{Shape: ShapeGeneric, URL: "file:///etc/passwd"},
		{Shape: ShapeGeneric, URL: ""},
		{Shape: ShapeNtfy, URL: "https://ntfy.example.org"},
		{Shape: ShapeGotify, URL: "https://gotify.example.org"},
		{Shape: ShapeGeneric, URL: "https://example.org", HeaderName: "content-type", HeaderValue: "x"},
		{Shape: ShapeGeneric, URL: "https://example.org", HeaderName: "X-DPD-Signature", HeaderValue: "x"},
		{Shape: ShapeGeneric, URL: "https://example.org", HeaderName: "X-A", HeaderValue: "x\r\nX-B: y"},
	}
	for i, c := range bad {
		if c.Validate() == nil {
			t.Errorf("case %d accepted", i)
			continue
		}
		if strings.Contains(c.Validate().Error(), "example.org") {
			t.Errorf("case %d: error names a value", i)
		}
	}
	w := &Webhook{Config: bad[0]}
	wantCode(t, w.Send(context.Background(), testEvent()), "webhook_send", "invalid_config")
}
