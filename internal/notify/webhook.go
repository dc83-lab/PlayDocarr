package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"
)

// Shape is the body format a webhook receiver expects. There are five fixed
// shapes and no template engine.
type Shape string

// Webhook shapes.
const (
	// ShapeGeneric is this service's own versioned JSON, optionally signed.
	ShapeGeneric Shape = "generic"
	// ShapeDiscord is a Discord channel webhook.
	ShapeDiscord Shape = "discord"
	// ShapeNtfy is an ntfy JSON publish to the server's root URL.
	ShapeNtfy Shape = "ntfy"
	// ShapeGotify is a Gotify server; the URL is its base, /message is added.
	ShapeGotify Shape = "gotify"
	// ShapeApprise is an Apprise API notify URL, e.g. .../notify/<key>.
	ShapeApprise Shape = "apprise"
)

// SignatureHeader carries "sha256=<hex HMAC-SHA256 of the body>" on generic
// webhooks when a secret is set.
const SignatureHeader = "X-DPD-Signature"

// discordLimit is Discord's message content limit.
const discordLimit = 2000

// WebhookConfig is one outbound webhook. Secrets in it are write-only for
// the API; this package never puts any of them into an error.
type WebhookConfig struct {
	Shape Shape
	URL   string
	// Secret signs generic bodies (SignatureHeader).
	Secret string
	// HeaderName/HeaderValue is one optional custom header, e.g. an
	// Authorization for an ntfy or Apprise server behind auth.
	HeaderName  string
	HeaderValue string
	// NtfyTopic is the ntfy topic (ntfy shape, required).
	NtfyTopic string
	// GotifyToken is the Gotify application token (gotify shape, required).
	GotifyToken string
	// GotifyPriority is the Gotify priority; 0 takes 5.
	GotifyPriority int
}

// reservedHeaders may not be set by the custom header: they would break the
// body, the signature or a shape's own authentication.
var reservedHeaders = map[string]bool{
	"Content-Type": true, "Content-Length": true, "Host": true, "Transfer-Encoding": true,
	"X-Gotify-Key": true,
}

// Validate checks the configuration. Its messages name fields, never values.
func (c WebhookConfig) Validate() error {
	switch c.Shape {
	case ShapeGeneric, ShapeDiscord, ShapeNtfy, ShapeGotify, ShapeApprise:
	default:
		return errors.New("notify: unknown webhook shape")
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("notify: webhook url must be an http or https url")
	}
	if c.HeaderName != "" {
		name := textproto.CanonicalMIMEHeaderKey(c.HeaderName)
		if reservedHeaders[name] || name == textproto.CanonicalMIMEHeaderKey(SignatureHeader) || strings.ContainsAny(c.HeaderName, " :\r\n") ||
			strings.ContainsAny(c.HeaderValue, "\r\n") {
			return errors.New("notify: custom header name is reserved or invalid")
		}
	}
	if c.Shape == ShapeNtfy && c.NtfyTopic == "" {
		return errors.New("notify: ntfy needs a topic")
	}
	if c.Shape == ShapeGotify && c.GotifyToken == "" {
		return errors.New("notify: gotify needs an application token")
	}
	return nil
}

// Webhook sends events to one configured receiver.
type Webhook struct {
	Config WebhookConfig
	Client *Client
	// MaxAttempts bounds delivery tries; 0 takes 3.
	MaxAttempts int
	// Backoff is the wait before the second try, doubled each time; 0 takes
	// one second. A 429 Retry-After wins when longer, capped at a minute.
	Backoff time.Duration
	// Now is the clock; nil takes time.Now.
	Now func() time.Time

	status tracker
}

// Status is the channel's last known health.
func (w *Webhook) Status() Status { return w.status.get() }

const webhookOp = "webhook_send"

// Send delivers e, retrying network failures, 5xx and 429 with the same
// body (and so the same event ID). The returned error is safe to show.
func (w *Webhook) Send(ctx context.Context, e Event) error {
	now := w.now
	if err := w.Config.Validate(); err != nil {
		err := opError(webhookOp, "invalid_config")
		w.status.fail(now(), err, "")
		return err
	}
	if err := e.Validate(); err != nil {
		err := opError(webhookOp, "invalid_event")
		w.status.fail(now(), err, "")
		return err
	}
	req, err := w.request(e)
	if err != nil {
		err := opError(webhookOp, "invalid_event")
		w.status.fail(now(), err, "")
		return err
	}
	attempts := w.MaxAttempts
	if attempts <= 0 {
		attempts = 3
	}
	wait := w.Backoff
	if wait <= 0 {
		wait = time.Second
	}
	client := w.Client
	if client == nil {
		client = NewClient(0, 0)
	}
	var last *Error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			d := wait
			if last.RetryAfter > d {
				d = min(last.RetryAfter, time.Minute)
			}
			if err := sleepCtx(ctx, d); err != nil {
				last = opError(webhookOp, "canceled")
				break
			}
			wait *= 2
		}
		resp, err := client.Send(ctx, webhookOp, req)
		if err == nil && resp.Status >= 200 && resp.Status < 300 {
			w.status.ok(now())
			return nil
		}
		if err != nil {
			errors.As(err, &last)
		} else {
			last = statusError(webhookOp, resp)
		}
		if !last.Temporary() {
			break
		}
	}
	w.status.fail(now(), last, "")
	return last
}

func (w *Webhook) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// request builds the shape's body and headers once, for every attempt.
func (w *Webhook) request(e Event) (Request, error) {
	c := w.Config
	h := http.Header{"Content-Type": {"application/json"}}
	target := c.URL
	var payload any
	switch c.Shape {
	case ShapeGeneric:
		created := e.CreatedAt
		if created.IsZero() {
			created = w.now()
		}
		payload = genericBody{Version: 1, ID: e.ID, Kind: e.Kind, Title: e.Title, Text: e.Text,
			Link: e.Link, CreatedAt: created.UTC().Format(time.RFC3339)}
	case ShapeDiscord:
		payload = map[string]any{
			"content": discordContent(e),
			// File names in titles must never ping anyone.
			"allowed_mentions": map[string]any{"parse": []string{}},
		}
	case ShapeNtfy:
		msg := e.Text
		if msg == "" {
			msg = e.Title // ntfy shows a placeholder for an empty message
		}
		body := map[string]any{"topic": c.NtfyTopic, "title": e.Title, "message": truncate(msg, 4000)}
		if e.Link != "" {
			body["actions"] = []map[string]string{{"action": "view", "label": "Open", "url": e.Link}}
		}
		payload = body
	case ShapeGotify:
		prio := c.GotifyPriority
		if prio == 0 {
			prio = 5
		}
		target = strings.TrimRight(c.URL, "/") + "/message"
		h.Set("X-Gotify-Key", c.GotifyToken)
		payload = map[string]any{"title": e.Title, "message": messageText(e, false, 4000), "priority": prio}
	case ShapeApprise:
		payload = map[string]string{"title": e.Title, "body": messageText(e, false, 4000)}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Request{}, err
	}
	if c.Shape == ShapeGeneric && c.Secret != "" {
		h.Set(SignatureHeader, Sign(c.Secret, body))
	}
	if c.HeaderName != "" {
		h.Set(c.HeaderName, c.HeaderValue)
	}
	return Request{Method: http.MethodPost, URL: target, Header: h, Body: body}, nil
}

// genericBody is version 1 of the generic webhook schema.
type genericBody struct {
	Version   int    `json:"version"`
	ID        string `json:"id"`
	Kind      Kind   `json:"kind"`
	Title     string `json:"title"`
	Text      string `json:"text"`
	Link      string `json:"link,omitempty"`
	CreatedAt string `json:"created_at"`
}

// Sign returns the SignatureHeader value for body: "sha256=<hex>".
// Receivers recompute it and compare in constant time.
func Sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func discordContent(e Event) string {
	head := "**" + e.Title + "**"
	rest := messageText(Event{Text: e.Text, Link: e.Link}, false, discordLimit)
	if rest == "" {
		return truncate(head, discordLimit)
	}
	return truncate(head+"\n"+rest, discordLimit)
}
