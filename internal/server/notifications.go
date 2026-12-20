package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// Notification endpoints (product spec §3.7). Secrets are write-only: a GET
// says whether each one is set, never what it is, and an error names the
// field that is wrong, never the value sent.

func (s *Server) notifier(w http.ResponseWriter) *Notifier {
	if s.cfg.Notifier == nil {
		writeErr(w, 503, "notifications_unavailable", "notifications are not available on this server")
	}
	return s.cfg.Notifier
}

func (n *Notifier) view() map[string]any {
	s := n.Settings()
	_, tokSrc := n.telegramToken(s)
	running, botSt := n.botStatus()
	chats, _ := n.cfg.Store.TelegramChats()
	events := s.Events
	if events == nil {
		events = []notify.Kind{}
	}
	return map[string]any{
		"webhook": map[string]any{
			"enabled": s.WebhookEnabled, "shape": s.Webhook.Shape,
			"url_set": s.Webhook.URL != "", "secret_set": s.Webhook.Secret != "",
			"header_name": s.Webhook.HeaderName, "header_value_set": s.Webhook.HeaderValue != "",
			"ntfy_topic_set": s.Webhook.NtfyTopic != "", "gotify_token_set": s.Webhook.GotifyToken != "",
			"gotify_priority": s.Webhook.GotifyPriority,
			"status":          n.channelStatus(ChannelWebhook),
		},
		"telegram": map[string]any{
			"enabled": s.TelegramEnabled, "token_set": tokSrc != SourceNone, "token_source": tokSrc,
			"bot":          map[string]any{"running": running, "status": botSt},
			"status":       n.channelStatus(ChannelTelegram),
			"paired_chats": len(chats),
		},
		"events": events, "event_kinds": EventKinds, "shapes": WebhookShapes,
		"external_base_url": s.ExternalBaseURL, "include_paths": s.IncludePaths,
	}
}

func (s *Server) getNotificationSettings(w http.ResponseWriter, r *http.Request) {
	if n := s.notifier(w); n != nil {
		writeJSON(w, 200, n.view())
	}
}

// notifyUpdate is the PUT body. An absent field keeps what is saved. A
// secret sent empty keeps the saved one too; "clear" removes secrets.
type notifyUpdate struct {
	Webhook *struct {
		Enabled        *bool    `json:"enabled"`
		Shape          *string  `json:"shape"`
		URL            *string  `json:"url"`
		Secret         *string  `json:"secret"`
		HeaderName     *string  `json:"header_name"`
		HeaderValue    *string  `json:"header_value"`
		NtfyTopic      *string  `json:"ntfy_topic"`
		GotifyToken    *string  `json:"gotify_token"`
		GotifyPriority *int     `json:"gotify_priority"`
		Clear          []string `json:"clear"`
	} `json:"webhook"`
	Telegram *struct {
		Enabled *bool    `json:"enabled"`
		Token   *string  `json:"token"`
		Clear   []string `json:"clear"`
	} `json:"telegram"`
	Events          *[]notify.Kind `json:"events"`
	ExternalBaseURL *string        `json:"external_base_url"`
	IncludePaths    *bool          `json:"include_paths"`
}

var telegramTokenRe = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]{20,}$`)

// keepSecret applies one secret field of an update: empty keeps the old one.
func keepSecret(dst *string, v *string) {
	if v != nil {
		if t := strings.TrimSpace(*v); t != "" {
			*dst = t
		}
	}
}

// mergeNotify applies an update to the settings in force and returns the
// names of the fields that are wrong.
func (n *Notifier) mergeNotify(cur NotifySettings, u notifyUpdate) (NotifySettings, []string) {
	s := cur
	s.Webhook = cur.Webhook
	s.Events = slices.Clone(cur.Events)
	var bad []string
	if wu := u.Webhook; wu != nil {
		if wu.Enabled != nil {
			s.WebhookEnabled = *wu.Enabled
		}
		if wu.Shape != nil {
			s.Webhook.Shape = notify.Shape(strings.ToLower(strings.TrimSpace(*wu.Shape)))
		}
		keepSecret(&s.Webhook.URL, wu.URL)
		keepSecret(&s.Webhook.Secret, wu.Secret)
		keepSecret(&s.Webhook.HeaderValue, wu.HeaderValue)
		keepSecret(&s.Webhook.NtfyTopic, wu.NtfyTopic)
		keepSecret(&s.Webhook.GotifyToken, wu.GotifyToken)
		if wu.HeaderName != nil {
			s.Webhook.HeaderName = strings.TrimSpace(*wu.HeaderName)
		}
		if wu.GotifyPriority != nil {
			s.Webhook.GotifyPriority = *wu.GotifyPriority
		}
		for _, c := range wu.Clear {
			switch c {
			case "url":
				s.Webhook.URL = ""
			case "secret":
				s.Webhook.Secret = ""
			case "header_value":
				s.Webhook.HeaderValue = ""
			case "ntfy_topic":
				s.Webhook.NtfyTopic = ""
			case "gotify_token":
				s.Webhook.GotifyToken = ""
			default:
				bad = append(bad, "webhook.clear")
			}
		}
	}
	if tu := u.Telegram; tu != nil {
		if tu.Enabled != nil {
			s.TelegramEnabled = *tu.Enabled
		}
		if tu.Token != nil {
			if t := strings.TrimSpace(*tu.Token); t != "" {
				if !telegramTokenRe.MatchString(t) {
					bad = append(bad, "telegram.token")
				}
				s.TelegramToken = t
			}
		}
		for _, c := range tu.Clear {
			if c == "token" {
				s.TelegramToken = ""
			} else {
				bad = append(bad, "telegram.clear")
			}
		}
	}
	if u.Events != nil {
		s.Events = []notify.Kind{}
		for _, k := range *u.Events {
			if !slices.Contains(EventKinds, k) {
				bad = append(bad, "events")
				break
			}
			if !slices.Contains(s.Events, k) {
				s.Events = append(s.Events, k)
			}
		}
	}
	if u.ExternalBaseURL != nil {
		s.ExternalBaseURL = strings.TrimRight(strings.TrimSpace(*u.ExternalBaseURL), "/")
	}
	if u.IncludePaths != nil {
		s.IncludePaths = *u.IncludePaths
	}

	// Validation of the merged whole.
	wc := s.Webhook
	if !slices.Contains(WebhookShapes, wc.Shape) {
		bad = append(bad, "webhook.shape")
	}
	if wc.URL != "" || s.WebhookEnabled {
		if u, err := url.Parse(wc.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			bad = append(bad, "webhook.url")
		}
	}
	if wc.HeaderName != "" || wc.HeaderValue != "" {
		probe := notify.WebhookConfig{Shape: notify.ShapeGeneric, URL: "http://receiver.invalid", HeaderName: wc.HeaderName, HeaderValue: wc.HeaderValue}
		if wc.HeaderName == "" || probe.Validate() != nil {
			bad = append(bad, "webhook.header_name")
		}
	}
	if s.WebhookEnabled && wc.Shape == notify.ShapeNtfy && wc.NtfyTopic == "" {
		bad = append(bad, "webhook.ntfy_topic")
	}
	if s.WebhookEnabled && wc.Shape == notify.ShapeGotify && wc.GotifyToken == "" {
		bad = append(bad, "webhook.gotify_token")
	}
	if wc.GotifyPriority < 0 || wc.GotifyPriority > 10 {
		bad = append(bad, "webhook.gotify_priority")
	}
	if tok, _ := n.telegramToken(s); s.TelegramEnabled && tok == "" {
		bad = append(bad, "telegram.token")
	}
	if b := s.ExternalBaseURL; b != "" {
		if u, err := url.Parse(b); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			bad = append(bad, "external_base_url")
		}
	}
	slices.Sort(bad)
	return s, slices.Compact(bad)
}

func (s *Server) putNotificationSettings(w http.ResponseWriter, r *http.Request) {
	n := s.notifier(w)
	if n == nil {
		return
	}
	var u notifyUpdate
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		// The decoder's message can quote what was sent; it is not echoed.
		writeErr(w, 400, "bad_request", "body must be a JSON object of notification settings")
		return
	}
	next, bad := n.mergeNotify(n.Settings(), u)
	if len(bad) > 0 {
		writeJSON(w, 400, map[string]any{"error": "invalid_settings",
			"message": "these fields are missing or invalid: " + strings.Join(bad, ", "), "fields": bad})
		return
	}
	if err := n.Save(next); err != nil {
		writeErr(w, 500, "store_error", "the settings could not be saved")
		return
	}
	writeJSON(w, 200, n.view())
}

func (s *Server) testNotification(w http.ResponseWriter, r *http.Request) {
	n := s.notifier(w)
	if n == nil {
		return
	}
	var req struct {
		Channel string `json:"channel"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with channel")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	err := n.Test(ctx, req.Channel)
	switch {
	case errors.Is(err, ErrUnknownChan):
		writeJSON(w, 400, map[string]any{"error": "bad_channel", "message": "channel must be webhook or telegram", "fields": []string{"channel"}})
	case errors.Is(err, ErrChannelOff):
		writeErr(w, 409, "channel_off", "turn this channel on and save its settings first")
	case errors.Is(err, ErrNoPairedChats):
		writeErr(w, 409, "no_paired_chats", "no Telegram chat is paired yet: make a pairing code and send it to the bot")
	case err != nil:
		writeJSON(w, 502, map[string]any{"error": "delivery_failed", "message": notify.SafeString(err, req.Channel+": failed"),
			"status": n.channelStatus(req.Channel)})
	default:
		writeJSON(w, 200, map[string]any{"channel": req.Channel, "ok": true, "status": n.channelStatus(req.Channel)})
	}
}

func (s *Server) telegramPairingCode(w http.ResponseWriter, r *http.Request) {
	n := s.notifier(w)
	if n == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	pc, err := n.NewPairingCode(ctx)
	switch {
	case errors.Is(err, ErrChannelOff):
		writeErr(w, 409, "channel_off", "turn Telegram on with a bot token and save first")
	case err != nil:
		writeErr(w, 502, "telegram_error", notify.SafeString(err, "telegram: failed"))
	default:
		writeJSON(w, 201, pc)
	}
}

func (n *Notifier) chats() ([]store.TelegramChat, error) {
	c, err := n.cfg.Store.TelegramChats()
	if c == nil {
		c = []store.TelegramChat{}
	}
	return c, err
}

func (s *Server) telegramChats(w http.ResponseWriter, r *http.Request) {
	n := s.notifier(w)
	if n == nil {
		return
	}
	c, err := n.chats()
	if err != nil {
		writeErr(w, 500, "store_error", "the paired chats could not be read")
		return
	}
	writeJSON(w, 200, map[string]any{"chats": c})
}

func (s *Server) deleteTelegramChat(w http.ResponseWriter, r *http.Request) {
	n := s.notifier(w)
	if n == nil {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "bad_id", "message": "the chat id must be a number", "fields": []string{"id"}})
		return
	}
	ok, err := n.cfg.Store.DeleteTelegramChat(id)
	if err != nil {
		writeErr(w, 500, "store_error", "the chat could not be removed")
		return
	}
	if !ok {
		writeErr(w, 404, "unknown_chat", "no paired chat with this id")
		return
	}
	n.ChatRemoved(id)
	c, _ := n.chats()
	writeJSON(w, 200, map[string]any{"chats": c})
}

// notifyReport tells the notifier about the files a new report found that
// will not direct-play. Paths go along; the notifier drops them unless the
// owner allowed paths.
func (s *Server) notifyReport(rep Report) {
	if s.cfg.Notifier == nil {
		return
	}
	var fs []Finding
	for _, r := range rep.Results {
		if r.Verdict != diagnose.NoDirectPlay {
			continue
		}
		f := Finding{Title: r.File.Title, Path: r.File.Path, Profile: rep.Profile.Name}
		if len(r.Findings) > 0 {
			f.Reason = r.Findings[0].Reason
		}
		fs = append(fs, f)
	}
	s.cfg.Notifier.Findings(fs)
}
