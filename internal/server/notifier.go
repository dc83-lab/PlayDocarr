package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// Notification channels (decision 2026-11-21-connectors). Both are off until
// the owner turns them on in Settings.
const (
	ChannelWebhook  = "webhook"
	ChannelTelegram = "telegram"
)

// Keys of the stored notification settings. The secrets among them are
// write-only: no API answer ever carries their values.
const (
	SettingNotifyWebhookEnabled     = "notifications.webhook.enabled"
	SettingNotifyWebhookShape       = "notifications.webhook.shape"
	SettingNotifyWebhookURL         = "notifications.webhook.url"          // secret: Discord and Apprise URLs embed a token
	SettingNotifyWebhookSecret      = "notifications.webhook.secret"       // secret
	SettingNotifyWebhookHeaderName  = "notifications.webhook.header_name"  //
	SettingNotifyWebhookHeaderValue = "notifications.webhook.header_value" // secret
	SettingNotifyNtfyTopic          = "notifications.webhook.ntfy_topic"   // secret: on a public ntfy server the topic is the password
	SettingNotifyGotifyToken        = "notifications.webhook.gotify_token" // secret
	SettingNotifyGotifyPriority     = "notifications.webhook.gotify_priority"
	SettingNotifyTelegramEnabled    = "notifications.telegram.enabled"
	SettingNotifyTelegramToken      = "notifications.telegram.token" // secret
	SettingNotifyEvents             = "notifications.events"         // JSON array of event kinds
	SettingNotifyBaseURL            = "notifications.external_base_url"
	SettingNotifyIncludePaths       = "notifications.include_paths"
)

// EnvTelegramToken is the bot token read from the environment when none is
// saved in Settings; a saved token wins.
const EnvTelegramToken = "PLAYDOCARR_TELEGRAM_TOKEN"

// EventKinds are the kinds the owner can switch on and off. A digest is a
// fold of findings, so it follows "finding"; a test-send is always sent.
// Each is ticked by default; an install that saved its own list keeps it.
var EventKinds = []notify.Kind{notify.KindFinding, notify.KindJobDone, notify.KindJobFailed, notify.KindPurge, notify.KindSeeding}

// WebhookShapes are the five fixed webhook body formats.
var WebhookShapes = []notify.Shape{notify.ShapeGeneric, notify.ShapeDiscord, notify.ShapeNtfy, notify.ShapeGotify, notify.ShapeApprise}

// Digest rule (decision rule 7): more than DigestThreshold single findings
// within DigestWindow, or one scan batch, become one digest.
const (
	DigestWindow    = 60 * time.Second
	DigestThreshold = 3
	digestMaxTitles = 10
)

// PairingTTL is how long a Telegram pairing code stays valid.
const PairingTTL = 10 * time.Minute

// deliveryAttempts bounds the tries of one queued delivery; a test-send
// tries once, so the owner sees the real answer at once.
const deliveryAttempts = 3

// acceptedLimit bounds how many Telegram sends the notifier remembers as
// accepted (acceptedSends); the oldest is forgotten first.
const acceptedLimit = 4096

// NotifySettings are the notification settings in force.
type NotifySettings struct {
	WebhookEnabled  bool
	Webhook         notify.WebhookConfig
	TelegramEnabled bool
	TelegramToken   string // saved in Settings; the environment's token is in NotifierConfig
	Events          []notify.Kind
	ExternalBaseURL string
	IncludePaths    bool
}

// allows reports whether events of kind k are sent at all. A decision is
// always sent, like a test: it is what waits for the owner. So is a Radarr or
// Sonarr warning: the *arr may download the item again.
func (s NotifySettings) allows(k notify.Kind) bool {
	if k == notify.KindTest || k == notify.KindArrWarning || k.IsDecision() {
		return true
	}
	if k == notify.KindDigest {
		k = notify.KindFinding
	}
	for _, e := range s.Events {
		if e == k {
			return true
		}
	}
	return false
}

// NotifyStore is what the notifier keeps in the database (*store.Store).
type NotifyStore interface {
	Setting(key string) (string, error)
	SetSettings(map[string]string) error
	AddTelegramChat(store.TelegramChat) error
	TelegramChatAllowed(userID, chatID int64) (bool, error)
	TelegramChats() ([]store.TelegramChat, error)
	DeleteTelegramChat(chatID int64) (bool, error)
	SaveNotificationStatus(channel string, st notify.Status) error
	NotificationStatuses() (map[string]notify.Status, error)
	CreateTelegramButtons([]store.TelegramButton) ([]store.TelegramButton, error)
	SetTelegramMessage(ids []string, messageID int64) error
	TelegramButton(id string) (store.TelegramButton, error)
	RevokeTelegramButtons(ids []string, now time.Time) error
	ExpireTelegramButtons(now time.Time) ([]store.TelegramMessage, error)
	PressTelegramButton(id, verb string, userID, chatID, messageID int64, now time.Time) (store.TelegramButton, error)
	CheckTelegramButton(id, verb string, userID, chatID, messageID int64, now time.Time) (store.TelegramButton, error)
	ReleaseTelegramPress(id string) error
	TelegramKeyboard(chatID, messageID int64, keyboard string, now time.Time) ([]store.TelegramButton, error)
	RevokeTelegramKeyboard(chatID, messageID int64, keyboard string, now time.Time) error
	RevokeTelegramButtonsOfDecision(decisionID string, now time.Time) ([]store.TelegramMessage, error)
	RevokeTelegramButtonsOfChat(chatID int64, now time.Time) ([]store.TelegramMessage, error)
	RevokeAllTelegramButtons(now time.Time) ([]store.TelegramMessage, error)
	TelegramMessagesOfDecision(decisionID string) ([]store.TelegramMessage, error)
}

var _ NotifyStore = (*store.Store)(nil)

// NotifyClock is the digest window's time source; tests move it by hand.
type NotifyClock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

type realNotifyClock struct{}

func (realNotifyClock) Now() time.Time { return time.Now() }
func (realNotifyClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// NotifierConfig is what NewNotifier needs. Zero values take production
// defaults.
type NotifierConfig struct {
	Store            NotifyStore
	Audit            NotifyAudit    // the journal a Telegram answer is recorded in; nil = only logged
	EnvTelegramToken string         // PLAYDOCARR_TELEGRAM_TOKEN
	TelegramAPI      string         // "" = the public Bot API; tests point it at a fake
	Client           *notify.Client // nil = notify.NewClient(0, 0)
	Clock            NotifyClock
	Logf             func(format string, args ...any)
	RetryBackoff     time.Duration // first wait between delivery tries; 0 = 1 s
	BotPollTimeout   time.Duration // Telegram long-poll wait; 0 = 30 s
	BotMinBackoff    time.Duration // first wait after a bot failure; 0 = 1 s
	QueueSize        int           // events waiting per channel; 0 = 256
}

// Notifier is the notification hub: it turns what the service learns into
// events, folds bursts into digests, and delivers them to the enabled
// channels on their own goroutines, so that Emit never blocks a caller or a
// job. It also runs the Telegram bot while Telegram is on.
type Notifier struct {
	cfg    NotifierConfig
	client *notify.Client
	codes  *notify.PairingCodes
	queues map[string]chan queued

	mu         sync.Mutex
	set        NotifySettings
	gens       map[string]*channelGen
	status     map[string]notify.Status
	pending    []Finding
	windowStop func() bool
	accepted   acceptedSends
	botUser    string // bot username from getMe, for botUserTok
	botUserTok string
	plans      NotifyPlans // the plans decision buttons bind to; nil = plan approvals go without buttons
	undoOff    func() bool // every undo refused now (PLAYDOCARR_FIX=off): no Undo or Hide buttons; nil = never
	root       context.Context
	rootCancel context.CancelFunc
	wg         sync.WaitGroup

	botMu   sync.Mutex // serialises starting and stopping the bot
	bot     *botRun
	lastBot *notify.Bot // the bot that ran last, for its status after it stopped
}

// channelGen is one configuration of a channel. Its context ends when the
// channel is switched off or reconfigured, which aborts a delivery in flight
// and its retries: disabling takes effect at once.
type channelGen struct {
	ctx    context.Context
	cancel context.CancelFunc
	key    string // what the configuration was, to tell a change
}

// acceptedSends remembers, per event id and chat, the message id Telegram
// gave a send it accepted, so that the same event is never sent to that chat
// again. It lives in memory, like the delivery queues: nothing is redelivered
// after a restart. Guarded by Notifier.mu.
type acceptedSends struct {
	ids   map[acceptedKey]int64
	order []acceptedKey // oldest first, for the bound
}

type acceptedKey struct {
	event string
	chat  int64
}

func (a *acceptedSends) get(k acceptedKey) (int64, bool) {
	id, ok := a.ids[k]
	return id, ok
}

func (a *acceptedSends) put(k acceptedKey, messageID int64) {
	if a.ids == nil {
		a.ids = map[acceptedKey]int64{}
	}
	if _, ok := a.ids[k]; ok {
		return
	}
	if len(a.order) >= acceptedLimit {
		delete(a.ids, a.order[0])
		a.order = a.order[1:]
	}
	a.ids[k] = messageID
	a.order = append(a.order, k)
}

// sentBefore reports whether Telegram already accepted event id for chatID.
func (n *Notifier) sentBefore(id string, chatID int64) bool {
	if id == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	_, ok := n.accepted.get(acceptedKey{id, chatID})
	return ok
}

// rememberSent records that Telegram accepted event id for chatID.
func (n *Notifier) rememberSent(id string, chatID, messageID int64) {
	if id == "" {
		return
	}
	n.mu.Lock()
	n.accepted.put(acceptedKey{id, chatID}, messageID)
	n.mu.Unlock()
}

type botRun struct {
	bot    *notify.Bot
	token  string
	cancel context.CancelFunc
	done   chan struct{}
}

func (r *botRun) running() bool {
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// NewNotifier loads the saved settings and channel status. Nothing is sent
// and the bot does not run until Start.
func NewNotifier(cfg NotifierConfig) (*Notifier, error) {
	if cfg.Store == nil {
		return nil, errors.New("notifier: no store")
	}
	if cfg.Clock == nil {
		cfg.Clock = realNotifyClock{}
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = time.Second
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 256
	}
	cfg.EnvTelegramToken = strings.TrimSpace(cfg.EnvTelegramToken)
	n := &Notifier{cfg: cfg, client: cfg.Client, gens: map[string]*channelGen{}}
	if n.client == nil {
		n.client = notify.NewClient(0, 0)
	}
	n.codes = &notify.PairingCodes{TTL: PairingTTL, Now: cfg.Clock.Now}
	n.queues = map[string]chan queued{
		ChannelWebhook:  make(chan queued, cfg.QueueSize),
		ChannelTelegram: make(chan queued, cfg.QueueSize),
	}
	set, err := loadNotifySettings(cfg.Store)
	if err != nil {
		return nil, err
	}
	st, err := cfg.Store.NotificationStatuses()
	if err != nil {
		return nil, err
	}
	n.set, n.status = set, st
	if !n.enabled(set, ChannelTelegram) {
		// Telegram went off while the server was down (its token left the
		// environment): no button sent before may count any more.
		if _, err := cfg.Store.RevokeAllTelegramButtons(cfg.Clock.Now()); err != nil {
			return nil, err
		}
	}
	// The context of a channel before Start is only replaced by Start.
	n.root, n.rootCancel = context.WithCancel(context.Background())
	n.regen()
	return n, nil
}

// Start runs the delivery goroutines and, when Telegram is on, the bot,
// until ctx ends or Stop is called.
func (n *Notifier) Start(ctx context.Context) {
	n.mu.Lock()
	n.rootCancel()
	n.root, n.rootCancel = context.WithCancel(ctx)
	n.gens = map[string]*channelGen{}
	n.regen()
	root := n.root
	n.mu.Unlock()
	for name, q := range n.queues {
		n.wg.Add(1)
		go n.work(root, name, q)
	}
	n.wg.Add(1)
	go n.expireLoop(root, time.Hour)
	n.applyBot()
}

// expireLoop closes the Telegram buttons whose time has passed, once at the
// start and then every interval: their keyboards are removed from the chats,
// and rows closed more than 30 days ago are deleted.
func (n *Notifier) expireLoop(ctx context.Context, every time.Duration) {
	defer n.wg.Done()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		n.ExpireButtons()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ExpireButtons closes the Telegram buttons whose time has passed and
// removes their keyboards (best effort).
func (n *Notifier) ExpireButtons() {
	msgs, err := n.cfg.Store.ExpireTelegramButtons(n.now())
	if err != nil {
		n.cfg.Logf("notifications: expiring buttons: %s", notify.SafeString(err, "store: failed"))
		return
	}
	n.dropKeyboards(n.liveToken(n.Settings()), msgs)
}

// Stop ends delivery and the bot and waits for them. Events still queued
// are dropped; a notification is never worth delaying a shutdown.
func (n *Notifier) Stop() {
	n.mu.Lock()
	n.rootCancel()
	if n.windowStop != nil {
		n.windowStop()
		n.windowStop = nil
	}
	n.mu.Unlock()
	n.botMu.Lock()
	if n.bot != nil {
		n.bot.cancel()
		<-n.bot.done
		n.bot = nil
	}
	n.botMu.Unlock()
	n.wg.Wait()
}

func (n *Notifier) now() time.Time { return n.cfg.Clock.Now() }

// telegramToken is the token in force: saved wins over the environment.
func (n *Notifier) telegramToken(s NotifySettings) (token, source string) {
	switch {
	case s.TelegramToken != "":
		return s.TelegramToken, SourceSaved
	case n.cfg.EnvTelegramToken != "":
		return n.cfg.EnvTelegramToken, SourceEnvironment
	}
	return "", SourceNone
}

// enabled reports whether channel name may send with settings s.
func (n *Notifier) enabled(s NotifySettings, name string) bool {
	switch name {
	case ChannelWebhook:
		return s.WebhookEnabled
	case ChannelTelegram:
		tok, _ := n.telegramToken(s)
		return s.TelegramEnabled && tok != ""
	}
	return false
}

// genKey is what a channel's configuration is; a change starts a new
// generation and aborts deliveries of the old one.
func (n *Notifier) genKey(s NotifySettings, name string) string {
	if !n.enabled(s, name) {
		return "off"
	}
	var b []byte
	if name == ChannelWebhook {
		b, _ = json.Marshal(s.Webhook)
	} else {
		tok, _ := n.telegramToken(s)
		b = []byte(tok)
	}
	return string(b)
}

// regen replaces the generation of every channel whose configuration
// changed. n.mu is held.
func (n *Notifier) regen() {
	for _, name := range []string{ChannelWebhook, ChannelTelegram} {
		key := n.genKey(n.set, name)
		if g := n.gens[name]; g != nil {
			if g.key == key {
				continue
			}
			g.cancel()
		}
		ctx, cancel := context.WithCancel(n.root)
		n.gens[name] = &channelGen{ctx: ctx, cancel: cancel, key: key}
	}
}

// Settings returns the settings in force.
func (n *Notifier) Settings() NotifySettings {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.set
}

// apply puts saved settings in force: a switched-off or changed channel
// stops at once, and the bot starts, stops or restarts to match.
func (n *Notifier) apply(s NotifySettings) {
	n.mu.Lock()
	if tok, _ := n.telegramToken(s); tok != n.botUserTok {
		n.botUser, n.botUserTok = "", ""
	}
	before := n.liveToken(n.set)
	n.set = s
	n.regen()
	n.mu.Unlock()
	if before != "" && before != n.liveToken(s) {
		// Telegram switched off, or another bot: presses of the old bot's
		// buttons can no longer reach this server, so none may count later.
		n.revokeTelegram(before, func(now time.Time) ([]store.TelegramMessage, error) {
			return n.cfg.Store.RevokeAllTelegramButtons(now)
		})
	}
	n.applyBot()
}

// liveToken is the Telegram token in force under s, or "" when Telegram is
// off there.
func (n *Notifier) liveToken(s NotifySettings) string {
	if !n.enabled(s, ChannelTelegram) {
		return ""
	}
	tok, _ := n.telegramToken(s)
	return tok
}

// applyBot makes the running bot match the settings: on with a token runs
// one bot; off, no token or a changed token stops the old one first.
func (n *Notifier) applyBot() {
	n.botMu.Lock()
	defer n.botMu.Unlock()
	n.mu.Lock()
	s, root := n.set, n.root
	n.mu.Unlock()
	token, _ := n.telegramToken(s)
	want := s.TelegramEnabled && token != "" && root.Err() == nil
	if n.bot != nil && (!want || n.bot.token != token || !n.bot.running()) {
		n.bot.cancel()
		<-n.bot.done
		n.bot = nil
	}
	if !want || n.bot != nil {
		return
	}
	b := &notify.Bot{
		API:     notify.NewTelegram(n.cfg.TelegramAPI, token, n.client),
		Pairing: n, Allow: n, Actions: n,
		PollTimeout: n.cfg.BotPollTimeout, MinBackoff: n.cfg.BotMinBackoff,
		Now: n.now,
	}
	ctx, cancel := context.WithCancel(root)
	r := &botRun{bot: b, token: token, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		if err := b.Run(ctx); err != nil && ctx.Err() == nil {
			// Only a rejected token ends the loop early; saving the
			// settings again starts it anew.
			n.cfg.Logf("telegram bot stopped: %s", notify.SafeString(err, "bot: failed"))
		}
	}()
	n.bot, n.lastBot = r, b
}

// BotRunning reports whether the Telegram bot is polling now.
func (n *Notifier) BotRunning() bool {
	n.botMu.Lock()
	defer n.botMu.Unlock()
	return n.bot != nil && n.bot.running()
}

func (n *Notifier) botStatus() (bool, notify.Status) {
	n.botMu.Lock()
	defer n.botMu.Unlock()
	var st notify.Status
	if n.lastBot != nil {
		st = n.lastBot.Status()
	}
	return n.bot != nil && n.bot.running(), st
}

// ---- Events ------------------------------------------------------------------

// queued is one event waiting for a channel. ask is set for a decision
// notice: the Telegram channel puts the decision's buttons under it.
type queued struct {
	e   notify.Event
	ask *decisionAsk
}

// Emit queues e for every enabled channel that takes its kind and returns at
// once; a full queue drops the event rather than wait.
func (n *Notifier) Emit(e notify.Event) { n.emit(e, nil) }

// emit is Emit with the decision whose buttons go under a Telegram notice. A
// decision notice without a link goes to Telegram only: there its buttons
// answer it, while a webhook's receiver could not open it.
func (n *Notifier) emit(e notify.Event, ask *decisionAsk) {
	if e.ID == "" {
		id, err := notify.NewEventID()
		if err != nil {
			return
		}
		e.ID = id
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = n.now()
	}
	s := n.Settings()
	if !s.allows(e.Kind) {
		return
	}
	for _, name := range []string{ChannelWebhook, ChannelTelegram} {
		if !n.enabled(s, name) || (name == ChannelWebhook && e.Kind.IsDecision() && e.Link == "") {
			continue
		}
		select {
		case n.queues[name] <- queued{e: e, ask: ask}:
		default:
			n.cfg.Logf("notifications: %s queue is full; an event was dropped", name)
		}
	}
}

// Finding is one file that will not direct-play, as a notification tells it.
type Finding struct {
	Title   string
	Path    string // the media server's path; sent only when the owner allows paths
	Profile string // device profile name
	Reason  string
}

// Findings reports files that will not direct-play. A scan batch of more
// than one file becomes one digest at once. A single finding waits in the
// digest window: when the window closes, up to DigestThreshold findings go
// out one by one, more than that as one digest.
func (n *Notifier) Findings(batch []Finding) {
	if len(batch) == 0 || !n.Settings().allows(notify.KindFinding) {
		return
	}
	if len(batch) > 1 {
		n.Emit(n.digestEvent(batch))
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.pending = append(n.pending, batch[0])
	if n.windowStop == nil {
		n.windowStop = n.cfg.Clock.AfterFunc(DigestWindow, n.flushWindow)
	}
}

func (n *Notifier) flushWindow() {
	n.mu.Lock()
	p := n.pending
	n.pending, n.windowStop = nil, nil
	n.mu.Unlock()
	if len(p) > DigestThreshold {
		n.Emit(n.digestEvent(p))
		return
	}
	for _, f := range p {
		n.Emit(n.findingEvent(f))
	}
}

func (n *Notifier) findingEvent(f Finding) notify.Event {
	s := n.Settings()
	text := f.Reason
	if f.Profile != "" {
		text = "On " + f.Profile + ": " + f.Reason
	}
	if s.IncludePaths && f.Path != "" {
		text += "\n" + f.Path
	}
	return notify.Event{Kind: notify.KindFinding, Title: "Will not play directly: " + nonEmpty(f.Title, "a file"),
		Text: text, Link: uiLink(s.ExternalBaseURL, "library")}
}

func (n *Notifier) digestEvent(fs []Finding) notify.Event {
	s := n.Settings()
	title := fmt.Sprintf("%d files will not play directly", len(fs))
	if p := fs[0].Profile; p != "" {
		same := true
		for _, f := range fs {
			same = same && f.Profile == p
		}
		if same {
			title += " on " + p
		}
	}
	var lines []string
	for i, f := range fs {
		if i == digestMaxTitles {
			lines = append(lines, fmt.Sprintf("…and %d more.", len(fs)-digestMaxTitles))
			break
		}
		l := "- " + nonEmpty(f.Title, "a file")
		if s.IncludePaths && f.Path != "" {
			l += " — " + f.Path
		}
		lines = append(lines, l)
	}
	return notify.Event{Kind: notify.KindDigest, Title: title, Text: strings.Join(lines, "\n"),
		Link: uiLink(s.ExternalBaseURL, "library")}
}

// AnalysisFinished tells that a file analysis ended (analysis.Config.OnFinish).
// A failure's error text is never sent: it may name local paths.
func (n *Notifier) AnalysisFinished(rec analysis.Record) {
	s := n.Settings()
	title := nonEmpty(rec.Title, "a file")
	// A finished or failed analysis is listed under Activity → History.
	e := notify.Event{Link: uiLink(s.ExternalBaseURL, "activity?t=history")}
	switch rec.State {
	case analysis.StateDone:
		e.Kind, e.Title = notify.KindJobDone, "File analysis finished: "+title
		if analysis.KindOf(rec) == diagnose.AnalysisHDR10Plus {
			if rec.HDR10Plus > 0 {
				e.Text = "This file carries HDR10+ metadata; an HDR10 copy without it keeps every picture bit."
			} else {
				e.Text = "No HDR10+ metadata was found in this file; there is nothing to remove."
			}
			break
		}
		if analysis.KindOf(rec) == diagnose.AnalysisRemux {
			if rec.RemuxRefusal == "" {
				e.Text = "Every stream of this file can be copied unchanged into a Matroska file."
			} else {
				e.Text = "This file cannot be remuxed provably: " + rec.RemuxRefusal + "."
			}
			break
		}
		if analysis.KindOf(rec) == diagnose.AnalysisAudio {
			if rec.AudioRefusal == "" {
				e.Text = "A compatible audio track can be added to this file beside every original stream; it needs your approval."
			} else {
				e.Text = "A compatible audio track cannot be added to this file provably: " + rec.AudioRefusal + "."
			}
			break
		}
		if analysis.KindOf(rec) == diagnose.AnalysisSubtitle {
			if rec.SubtitleRefusal == "" {
				e.Text = "This file has styled subtitles an SRT file may be made from. The SRT is checked line by line when it is made; " +
					"the styling is lost, so it needs your approval."
			} else {
				e.Text = "An SRT subtitle file cannot be made from this file provably: " + rec.SubtitleRefusal + "."
			}
			break
		}
		switch rec.Loss {
		case dovi.LossNone:
			e.Text = "Converting this Dolby Vision profile 7 file to profile 8.1 loses nothing."
		case dovi.LossPicture:
			e.Text = "Converting this file would lose picture data; it needs your approval."
		default:
			e.Text = "The analysis could not tell whether a conversion is lossless."
		}
	case analysis.StateFailed:
		e.Kind, e.Title = notify.KindJobFailed, "File analysis failed: "+title
		e.Text = "Nothing was changed. The reason is on the Activity screen, under History."
	default:
		return
	}
	if s.IncludePaths && rec.ServerPath != "" {
		e.Text += "\n" + rec.ServerPath
	}
	n.Emit(e)
}

// FixFinished tells of a published copy or a failed fix; queued, stopped and
// refused fixes are not news.
func (n *Notifier) FixFinished(rec fixqueue.Record) {
	s := n.Settings()
	title := nonEmpty(rec.Title, "a file")
	// An ended fix is listed under Activity → History; a test copy waiting
	// for a person's check heads the Queue tab.
	e := notify.Event{Link: uiLink(s.ExternalBaseURL, "activity?t=history")}
	if rec.State == fixqueue.StateDone && rec.Canary {
		e.Link = uiLink(s.ExternalBaseURL, "activity")
	}
	switch rec.State {
	case fixqueue.StateDone:
		e.Kind, e.Title = notify.KindJobDone, "Copy ready: "+title
		e.Text = "A verified Dolby Vision profile 8.1 copy now sits next to the original; the original is unchanged."
		if rec.Remedy == fixqueue.RemedyHDR10PlusToHDR10 {
			e.Text = "A verified HDR10 copy (the picture bit for bit, without the HDR10+ metadata) now sits next to the original; the original is unchanged."
		}
		if rec.Remedy == fixqueue.RemedyRemuxToMKV {
			e.Text = "A verified Matroska copy (every stream bit for bit, only the file type changed) now sits next to the original; the original is unchanged."
		}
		if rec.Remedy == fixqueue.RemedyAddEAC3Track {
			e.Text = "A verified copy with a compatible E-AC-3 track added (every original stream bit for bit, the new track the default) " +
				"now sits next to the original; the original is unchanged."
		}
		if rec.Remedy == fixqueue.RemedySRTSidecar {
			e.Kind, e.Title = notify.KindJobDone, "Subtitles ready: "+title
			e.Text = "A verified SRT subtitle file (every line's text and timing checked against the styled track) now sits next to " +
				"the film; the film is unchanged."
		}
		if rec.Result != nil && rec.Result.Replaced {
			e.Text = strings.Replace(e.Text, "now sits next to the original; the original is unchanged.",
				"took the original's name; the original is kept aside, unchanged, so you can undo this.", 1)
		}
		switch {
		case rec.Canary && rec.Remedy == fixqueue.RemedySRTSidecar:
			e.Text += " It is the test of its kind: once your media server has scanned the film again you will be asked to play it on your device with these subtitles turned on and say whether they showed. The rest of its kind waits until then."
		case rec.Canary:
			e.Text += " It is the test copy of its kind: once your media server lists it you will be asked to play it on your device and say whether it played right. The rest of its kind waits until then."
		}
	case fixqueue.StateFailed:
		e.Kind, e.Title = notify.KindJobFailed, "Fix failed: "+title
		e.Text = "The original is unchanged and no copy was published. The reason is on the Activity screen, under History."
		if rec.PlacementBegun {
			e.Text = placementBegunText
		}
	default:
		return
	}
	if s.IncludePaths {
		if rec.Result != nil && rec.Result.Sibling != "" {
			e.Text += "\n" + rec.Result.Sibling
		} else if rec.ServerPath != "" {
			e.Text += "\n" + rec.ServerPath
		}
	}
	n.Emit(e)
}

// ArrRescanWarning tells that, after a fix, a replace or an undo, the Radarr
// or Sonarr that manages the file took the copy, lost the file, names
// another one, or still describes the file that was there before
// (fixqueue.Config.OnRescan). Nothing was done about it; the owner checks the
// item in the *arr. Paths only when allowed.
func (n *Notifier) ArrRescanWarning(rec fixqueue.Record) {
	a := rec.ArrRescan
	if a == nil || !a.Warning() {
		return
	}
	s := n.Settings()
	who := "Radarr"
	if a.Kind == "sonarr" {
		who = "Sonarr"
	}
	e := notify.Event{Kind: notify.KindArrWarning, Title: "Check " + who + ": " + nonEmpty(rec.Title, "a file"),
		Text: a.Note + ".", Link: uiLink(s.ExternalBaseURL, "activity?t=history")}
	if s.IncludePaths {
		if a.Managed != "" {
			e.Text += "\n" + who + " manages: " + a.Managed
		}
		if a.StreamData == "" { // else the managed file is the expected one
			e.Text += "\nExpected: " + a.Expected
		}
	}
	n.Emit(e)
}

// PurgeFinished tells that a person's retention purge run ended: how many
// hidden copies it deleted, the space freed and whether it stopped at a
// conflict. Counts only — never a path or a title, even with paths allowed.
func (n *Notifier) PurgeFinished(run fixqueue.PurgeRun) {
	e := notify.PurgeSummary(run.Removed, run.FreedBytes, run.Conflict, uiLink(n.Settings().ExternalBaseURL, "settings?a=s-cleanup"))
	n.Emit(e)
}

// AutoPurgeFinished tells that an automatic purge run removed names or
// stopped at a conflict: on a library with the consent, it names the consent
// (fixqueue.ConsentBy); without it, the run acted only on originals a person
// asked to delete, and says so. Counts only, like PurgeFinished.
func (n *Notifier) AutoPurgeFinished(run fixqueue.PurgeRun) {
	consent := ""
	if run.Consent != nil {
		consent = fixqueue.ConsentBy(*run.Consent)
	}
	n.Emit(notify.AutoPurgeSummary(run.Removed, run.FreedBytes, run.Conflict, consent, uiLink(n.Settings().ExternalBaseURL, "settings?a=s-cleanup")))
}

// decisionTitles are the notification titles of the decision kinds, and
// decisionTexts what each asks. Neither carries a note: a failed fix's note
// quotes its error, which may name local paths.
var (
	decisionTitles = map[notify.Kind]string{
		notify.KindDecisionPlan:          "A plan waits for your approval",
		notify.KindDecisionLossy:         "Lossy fixes wait for your approval",
		notify.KindDecisionWhenNow:       "A plan asks to run now",
		notify.KindDecisionCanary:        "Ready to test",
		notify.KindDecisionRegression:    "A copy plays worse than its original",
		notify.KindDecisionError:         "A fix failed",
		notify.KindDecisionRelease:       "The test passed: fix the rest?",
		notify.KindDecisionWrong:         "A copy was not right",
		notify.KindDecisionPurgeConflict: "The automatic purge stopped",
	}
	decisionTexts = map[notify.Kind]string{
		notify.KindDecisionPlan:       "Approve its fixes that lose nothing, or reject the plan.",
		notify.KindDecisionLossy:      "These fixes lose something — picture data the device cannot show, or subtitle styling. Approve or reject them.",
		notify.KindDecisionWhenNow:    "It asks to run outside the work window. Allow it, or let it wait for the window.",
		notify.KindDecisionCanary:     "Play the new copy on the plan's device, then answer: did the picture and sound play right? Only your answer lets the rest of its kind run.",
		notify.KindDecisionRegression: "Undo the fix, or dismiss this.",
		notify.KindDecisionError:      "The original is unchanged. Retry the fix, or dismiss this.",
		notify.KindDecisionRelease:    "The device played the test copy right, and the server saw it. The rest of its kind waits for one click: tonight, or now when the server is idle.",
		notify.KindDecisionWrong:      "The rest of its kind is held on that device; other kinds go on. See what may help, test another film, or stop offering this fix there. Nothing is hidden or deleted on its own.",
		notify.KindDecisionPurgeConflict: "A hidden name no longer held the file this service recorded; nothing was removed there. " +
			"No automatic purge runs until you look at the file and dismiss this.",
	}
)

// placementBegunText is what a notice says of a fix that failed once putting
// its copy in the library had begun (fixqueue.Record.PlacementBegun). What
// became of the files is in the fix's error, which names local paths and is
// never sent.
const placementBegunText = "It failed after it had begun to put its copy in the library. " +
	"The reason, and where the files are, is on the Activity screen, under History."

// sidecarReleaseText is the release notice of an SRT sidecar's kind when its
// decision carries no note.
const sidecarReleaseText = "You said the test's new subtitles showed on the device. The rest of its kind waits for one click: " +
	"tonight, or now when the server is idle."

// sidecarWrongTitle is the wrong and regression decisions' title for an SRT
// sidecar's kind: subtitles beside the film, not a copy.
const sidecarWrongTitle = "The new subtitles were not right"

// sidecarRegressionText is the regression decision's text for an SRT sidecar
// when it carries no note: its answers remove the subtitle file or keep it,
// never undo a copy.
const sidecarRegressionText = "Remove these subtitles, or keep them."

// sidecarWrongText is the wrong decision's text for an SRT sidecar's kind: its
// card as the page shows it — the note, which names the symptom, then what may
// help, cheapest first. Neither names a path. A decision that carries no note
// or no advice gets the general text.
func sidecarWrongText(d plans.Decision) string {
	if strings.TrimSpace(d.Note) == "" || len(d.Advice) == 0 {
		return decisionTexts[notify.KindDecisionWrong]
	}
	var sb strings.Builder
	sb.WriteString(d.Note)
	for i, a := range d.Advice {
		fmt.Fprintf(&sb, "\n%d. %s", i+1, a)
	}
	return sb.String() + "\nNothing is hidden or deleted on its own."
}

// DecisionOpened announces a decision that just opened (plans.Config.OnOpen):
// one event whose id is the decision's id, so a receiver drops a repeat, and
// whose link opens the decision's page. On Telegram the decision's buttons go
// under it, and it goes even with no external base URL (then without the
// link); a webhook gets it only with the link. fileTitle is the file a fix's
// decision is about; its path is never sent.
func (n *Notifier) DecisionOpened(d plans.Decision, fileTitle string) {
	kind := notify.DecisionKind(d.Kind)
	if kind == "" {
		return
	}
	link := notify.DecisionLink(n.Settings().ExternalBaseURL, d.ID)
	title, text := decisionTitles[kind], decisionTexts[kind]
	if kind == notify.KindDecisionWrong && asksOfSidecar(d) {
		title, text = sidecarWrongTitle, sidecarWrongText(d)
	}
	if kind == notify.KindDecisionRegression && asksOfSidecar(d) {
		// Its note (plans.rejectCanary) names the film and the subtitles; it
		// names no path.
		title, text = sidecarWrongTitle, nonEmpty(strings.TrimSpace(d.Note), sidecarRegressionText)
	}
	if kind == notify.KindDecisionError && d.PlacementBegun {
		text = placementBegunText
	}
	if t := strings.TrimSpace(fileTitle); t != "" {
		title += ": " + t
	}
	if kind == notify.KindDecisionCanary && strings.TrimSpace(d.Note) != "" {
		// A test's note is its ready notice: the film, the device, the
		// version to pick, how many wait. It names no path.
		text = d.Note
	}
	if kind == notify.KindDecisionRelease && d.Recipe == string(fix.RecipeSRTSidecar) {
		// An SRT sidecar's test passes on the person's word: the decision's own
		// note says whether the server saw anything. It names no path.
		text = nonEmpty(d.Note, sidecarReleaseText)
	}
	n.emit(notify.Event{ID: d.ID, Kind: kind, Title: title, Text: text, Link: link, CreatedAt: d.CreatedAt},
		&decisionAsk{ID: d.ID, Kind: d.Kind, PlanID: d.PlanID, Sidecar: asksOfSidecar(d)})
}

// DecisionAsked asks a waiting test's question again (plans.Config.OnAsk):
// once when its copy was first seen playing on the device, once on the
// reminder day. Each is its own event (id <decision id>-<ask>), so a
// receiver drops a repeat of it but not the other. Like DecisionOpened, it
// carries the test's buttons on Telegram and goes there without a link too.
func (n *Notifier) DecisionAsked(d plans.Decision, fileTitle, ask string) {
	link := notify.DecisionLink(n.Settings().ExternalBaseURL, d.ID)
	if d.Kind != plans.KindCanary {
		return
	}
	dev := "the device"
	if d.Seen != nil && d.Seen.Device != "" {
		dev = d.Seen.Device
	}
	var title, text string
	switch ask {
	case plans.AskPrompt:
		title = "Did it play right?"
		text = "The new copy was just seen playing on " + dev + ". When you have watched a bit, answer: did the picture and sound play right?"
	case plans.AskReminder:
		title = "A test still waits for you"
		text = "The new copy waits for one look on " + dev + ". Two minutes and one jump ahead is enough; then answer whether the picture and sound played right."
	default:
		return
	}
	if d.Seen != nil && d.Seen.Sidecar {
		title, text = sidecarAsked(ask, dev, d.Seen.SubtitlesToTurnOn())
	}
	if t := strings.TrimSpace(fileTitle); t != "" {
		title += ": " + t
	}
	id := d.ID + "-" + ask
	if ask == plans.AskReminder && d.Seen != nil && !d.Seen.RemindAt.IsZero() {
		// "I didn't watch" picks a new time and the reminder is sent again: a
		// receiver that drops repeats by id (and the Telegram channel's own
		// accepted-send memory) must not drop that one, even when the new
		// time falls on the same UTC date.
		id += "-" + d.Seen.RemindAt.UTC().Format("20060102T150405Z")
	}
	n.emit(notify.Event{ID: id, Kind: notify.KindDecisionCanary, Title: title, Text: text, Link: link,
		CreatedAt: n.now()}, &decisionAsk{ID: d.ID, Kind: d.Kind, PlanID: d.PlanID, Sidecar: asksOfSidecar(d)})
}

// sidecarAsked is DecisionAsked's title and text for the test of an SRT
// subtitle file: the film itself plays, not a new copy, and only the person
// can tell whether its subtitles showed.
func sidecarAsked(ask, dev, subtitles string) (title, text string) {
	const question = "did they show, with the video not converted?"
	if ask == plans.AskReminder {
		return "A test still waits for you", "New subtitles wait for one look on " + dev + ". Open the film itself (there is no new copy) " +
			"and turn on " + subtitles + ". Two minutes and one jump ahead is enough; then answer: " + question
	}
	return "Did the subtitles show?", "The film itself (there is no new copy) was just seen playing on " + dev + ". Turn on " +
		subtitles + ". When you have watched a bit, answer: " + question
}

func nonEmpty(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// uiLink is a link to a screen of the web page under externalBaseURL, or ""
// when none is set. Credentials, query and fragment of the base are dropped:
// a link never carries them. (Decision rule 2 links each notification to a
// decision record; until fix plans exist, the link opens the screen.)
func uiLink(externalBaseURL, screen string) string {
	if externalBaseURL == "" {
		return ""
	}
	u, err := url.Parse(externalBaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return strings.TrimRight(u.String(), "/") + "/#/" + screen
}

// ---- Delivery ------------------------------------------------------------------

func (n *Notifier) work(root context.Context, name string, q chan queued) {
	defer n.wg.Done()
	for {
		select {
		case <-root.Done():
			return
		case qe := <-q:
			e := qe.e
			n.mu.Lock()
			s, g := n.set, n.gens[name]
			n.mu.Unlock()
			// Settings are read at delivery: a channel switched off while
			// the event waited sends nothing.
			if !n.enabled(s, name) || !s.allows(e.Kind) {
				continue
			}
			err := n.deliver(g.ctx, name, s, qe, deliveryAttempts)
			if errors.Is(err, errNothingToSend) || g.ctx.Err() != nil {
				continue // switched off, reconfigured or shutting down: not this channel's health
			}
			n.record(name, err)
		}
	}
}

// errNothingToSend: Telegram is on but no chat is paired yet, or the
// decision a notice asks was answered before it could be sent.
var errNothingToSend = errors.New("no paired chat")

func (n *Notifier) deliver(ctx context.Context, name string, s NotifySettings, q queued, attempts int) error {
	e := q.e
	switch name {
	case ChannelWebhook:
		w := &notify.Webhook{Config: s.Webhook, Client: n.client, MaxAttempts: attempts, Backoff: n.cfg.RetryBackoff, Now: n.now}
		return w.Send(ctx, e)
	case ChannelTelegram:
		token, _ := n.telegramToken(s)
		chats, err := n.cfg.Store.TelegramChats()
		if err != nil {
			return &notify.Error{Op: "sendMessage", Code: "store"}
		}
		if len(chats) == 0 {
			return errNothingToSend
		}
		api := notify.NewTelegram(n.cfg.TelegramAPI, token, n.client)
		var keyboard []store.TelegramButton
		if q.ask != nil {
			keyboard = n.decisionKeyboard(*q.ask, n.now())
		}
		var last error
		sent := false
		for _, c := range chats {
			if n.sentBefore(e.ID, c.ChatID) {
				// Telegram accepted this event for this chat already: a
				// repeat of it sends nothing and stores no buttons.
				sent = true
				continue
			}
			err := n.sendDecisionTelegram(ctx, api, c.ChatID, e, keyboard, attempts)
			switch {
			case errors.Is(err, errNothingToSend):
			case err != nil:
				last = err
			default:
				sent = true
			}
		}
		if last == nil && !sent {
			return errNothingToSend
		}
		return last
	}
	return &notify.Error{Op: "notify", Code: "unknown_channel"}
}

// sendDecisionTelegram sends e to one chat, with the buttons of keyboard
// stored for that chat first. A decision answered meanwhile, or a chat
// removed meanwhile, sends nothing there (errNothingToSend); buttons that
// cannot be stored leave the notice with its link only. Once sent, the
// buttons learn their message; buttons of a message that could not be sent
// are revoked, and a keyboard revoked while it was on its way is removed.
func (n *Notifier) sendDecisionTelegram(ctx context.Context, api *notify.Telegram, chatID int64, e notify.Event,
	keyboard []store.TelegramButton, attempts int) error {
	var ids []string
	if len(keyboard) > 0 {
		bs := make([]store.TelegramButton, len(keyboard))
		for i, b := range keyboard {
			b.ChatID = chatID
			bs[i] = b
		}
		got, err := n.cfg.Store.CreateTelegramButtons(bs)
		switch {
		case errors.Is(err, store.ErrDecisionResolved), errors.Is(err, store.ErrButtonNotAllowed):
			return errNothingToSend
		case err != nil:
			n.cfg.Logf("notifications: storing the buttons of a decision: %s", notify.SafeString(err, "store: failed"))
		default:
			e.Keyboard = keyboardOf(got)
			for _, b := range got {
				ids = append(ids, b.ID)
			}
		}
	}
	msgID, err := n.sendTelegram(ctx, api, chatID, e, attempts)
	if len(ids) == 0 {
		return err
	}
	if err != nil {
		if rerr := n.cfg.Store.RevokeTelegramButtons(ids, n.now()); rerr != nil {
			n.cfg.Logf("notifications: revoking unsent buttons: %s", notify.SafeString(rerr, "store: failed"))
		}
		return err
	}
	if err := n.cfg.Store.SetTelegramMessage(ids, msgID); err != nil {
		n.cfg.Logf("notifications: recording a sent keyboard: %s", notify.SafeString(err, "store: failed"))
	}
	// Answered elsewhere while the message was on its way: that revocation
	// could not know the message, so the keyboard goes now.
	if b, err := n.cfg.Store.TelegramButton(ids[0]); err == nil && (!b.RevokedAt.IsZero() || !b.UsedAt.IsZero()) {
		if err := api.RemoveKeyboard(ctx, chatID, msgID); err != nil {
			n.cfg.Logf("notifications: removing a revoked keyboard: %s", notify.SafeString(err, "telegram: failed"))
		}
	}
	return nil
}

// sendTelegram sends e to one chat, retrying network failures, 5xx and 429
// with the same event, and returns the message id, which it remembers for
// the event and chat. A try whose answer was lost (a timeout or a dropped
// connection) may still have been delivered, and the Bot API has no call to
// ask: it is tried at most once more, so a lost answer can still mean two
// messages (at-least-once), never three.
func (n *Notifier) sendTelegram(ctx context.Context, api *notify.Telegram, chatID int64, e notify.Event, attempts int) (int64, error) {
	wait := n.cfg.RetryBackoff
	var last *notify.Error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			d := wait
			if last.RetryAfter > d {
				d = min(last.RetryAfter, time.Minute)
			}
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				return 0, &notify.Error{Op: "sendMessage", Code: "canceled"}
			case <-t.C:
			}
			wait *= 2
		}
		id, err := api.SendEvent(ctx, chatID, e)
		if err == nil {
			n.rememberSent(e.ID, chatID, id)
			return id, nil
		}
		if !errors.As(err, &last) {
			return 0, &notify.Error{Op: "sendMessage", Code: "internal"}
		}
		if !last.Temporary() {
			break
		}
		if last.AnswerLost() && attempts > i+2 {
			attempts = i + 2 // one more try after a lost answer, whatever came before
		}
	}
	return 0, last
}

// record keeps the outcome of a delivery as the channel's status, in memory
// and in the database. Only notify.SafeString text is kept.
func (n *Notifier) record(name string, err error) {
	n.mu.Lock()
	st := n.status[name]
	now := n.now()
	if err == nil {
		st.LastOK = now
	} else {
		st.LastError, st.LastErrorAt = notify.SafeString(err, name+": failed"), now
	}
	n.status[name] = st
	n.mu.Unlock()
	if err := n.cfg.Store.SaveNotificationStatus(name, st); err != nil {
		n.cfg.Logf("notifications: saving the %s status: %s", name, notify.SafeString(err, "store: failed"))
	}
}

func (n *Notifier) channelStatus(name string) notify.Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status[name]
}

// Errors of a test-send that are about the setup, not the delivery.
var (
	ErrChannelOff    = errors.New("this channel is off")
	ErrNoPairedChats = errors.New("no Telegram chat is paired yet")
	ErrUnknownChan   = errors.New("unknown channel")
)

// Test sends a test event to one channel now, once, and returns the
// delivery's safe error. Unlike Emit it waits, so the page can show the
// answer.
func (n *Notifier) Test(ctx context.Context, name string) error {
	if name != ChannelWebhook && name != ChannelTelegram {
		return ErrUnknownChan
	}
	s := n.Settings()
	if !n.enabled(s, name) {
		return ErrChannelOff
	}
	id, err := notify.NewEventID()
	if err != nil {
		return &notify.Error{Op: "notify", Code: "internal"}
	}
	e := notify.Event{ID: id, Kind: notify.KindTest, Title: "Test from PlayDocarr",
		Text: "Notifications from this server reach you here.", Link: uiLink(s.ExternalBaseURL, "settings"),
		CreatedAt: n.now()}
	err = n.deliver(ctx, name, s, queued{e: e}, 1)
	if errors.Is(err, errNothingToSend) {
		return ErrNoPairedChats
	}
	n.record(name, err)
	return err
}

// ---- Telegram: pairing, allowlist, buttons -----------------------------------

// Redeem implements notify.Pairing: the code is consumed and the chat put on
// the allowlist in one step.
func (n *Notifier) Redeem(_ context.Context, code string, userID, chatID int64) (bool, error) {
	if !n.codes.Consume(code) {
		return false, nil
	}
	if err := n.cfg.Store.AddTelegramChat(store.TelegramChat{ChatID: chatID, UserID: userID, PairedAt: n.now()}); err != nil {
		return false, &notify.Error{Op: "pairing", Code: "store"}
	}
	return true, nil
}

// Allowed implements notify.Allowlist from the paired chats.
func (n *Notifier) Allowed(_ context.Context, userID, chatID int64) (bool, error) {
	ok, err := n.cfg.Store.TelegramChatAllowed(userID, chatID)
	if err != nil {
		return false, &notify.Error{Op: "allowlist", Code: "store"}
	}
	return ok, nil
}

// Press (notify.Actions) is in telegrampress.go.

var (
	_ notify.Pairing   = (*Notifier)(nil)
	_ notify.Allowlist = (*Notifier)(nil)
	_ notify.Actions   = (*Notifier)(nil)
)

// PairingCode is a fresh one-time code and the t.me link that sends it.
type PairingCode struct {
	Code        string    `json:"code"`
	ExpiresAt   time.Time `json:"expires_at"`
	BotUsername string    `json:"bot_username"`
	Link        string    `json:"link"`
}

// NewPairingCode makes a new code (the previous one stops working) and asks
// Telegram for the bot's username for the deep link.
func (n *Notifier) NewPairingCode(ctx context.Context) (PairingCode, error) {
	s := n.Settings()
	if !n.enabled(s, ChannelTelegram) {
		return PairingCode{}, ErrChannelOff
	}
	token, _ := n.telegramToken(s)
	n.mu.Lock()
	user := ""
	if n.botUserTok == token {
		user = n.botUser
	}
	n.mu.Unlock()
	if user == "" {
		me, err := notify.NewTelegram(n.cfg.TelegramAPI, token, n.client).GetMe(ctx)
		if err != nil {
			return PairingCode{}, err
		}
		user = me.Username
		n.mu.Lock()
		n.botUser, n.botUserTok = user, token
		n.mu.Unlock()
	}
	expires := n.now().Add(PairingTTL)
	code, err := n.codes.New()
	if err != nil {
		return PairingCode{}, &notify.Error{Op: "pairing", Code: "internal"}
	}
	pc := PairingCode{Code: code, ExpiresAt: expires.UTC(), BotUsername: user}
	if user != "" {
		pc.Link = "https://t.me/" + url.PathEscape(user) + "?start=" + code
	}
	return pc, nil
}

// ---- Settings ------------------------------------------------------------------

func loadNotifySettings(st NotifyStore) (NotifySettings, error) {
	keys := []string{SettingNotifyWebhookEnabled, SettingNotifyWebhookShape, SettingNotifyWebhookURL,
		SettingNotifyWebhookSecret, SettingNotifyWebhookHeaderName, SettingNotifyWebhookHeaderValue,
		SettingNotifyNtfyTopic, SettingNotifyGotifyToken, SettingNotifyGotifyPriority,
		SettingNotifyTelegramEnabled, SettingNotifyTelegramToken, SettingNotifyEvents,
		SettingNotifyBaseURL, SettingNotifyIncludePaths}
	v := map[string]string{}
	for _, k := range keys {
		x, err := st.Setting(k)
		if err != nil {
			return NotifySettings{}, err
		}
		v[k] = x
	}
	s := NotifySettings{
		WebhookEnabled: v[SettingNotifyWebhookEnabled] == "true",
		Webhook: notify.WebhookConfig{
			Shape: notify.Shape(v[SettingNotifyWebhookShape]), URL: v[SettingNotifyWebhookURL],
			Secret: v[SettingNotifyWebhookSecret], HeaderName: v[SettingNotifyWebhookHeaderName],
			HeaderValue: v[SettingNotifyWebhookHeaderValue], NtfyTopic: v[SettingNotifyNtfyTopic],
			GotifyToken: v[SettingNotifyGotifyToken],
		},
		TelegramEnabled: v[SettingNotifyTelegramEnabled] == "true",
		TelegramToken:   v[SettingNotifyTelegramToken],
		ExternalBaseURL: v[SettingNotifyBaseURL],
		IncludePaths:    v[SettingNotifyIncludePaths] == "true",
		Events:          append([]notify.Kind(nil), EventKinds...),
	}
	if s.Webhook.Shape == "" {
		s.Webhook.Shape = notify.ShapeGeneric
	}
	s.Webhook.GotifyPriority, _ = strconv.Atoi(v[SettingNotifyGotifyPriority])
	if ev := v[SettingNotifyEvents]; ev != "" {
		var kinds []notify.Kind
		if err := json.Unmarshal([]byte(ev), &kinds); err == nil {
			s.Events = kinds
		}
	}
	return s, nil
}

func (s NotifySettings) kv() map[string]string {
	b := func(x bool) string { return strconv.FormatBool(x) }
	ev, _ := json.Marshal(s.Events)
	if s.Events == nil {
		ev = []byte("[]")
	}
	return map[string]string{
		SettingNotifyWebhookEnabled: b(s.WebhookEnabled), SettingNotifyWebhookShape: string(s.Webhook.Shape),
		SettingNotifyWebhookURL: s.Webhook.URL, SettingNotifyWebhookSecret: s.Webhook.Secret,
		SettingNotifyWebhookHeaderName: s.Webhook.HeaderName, SettingNotifyWebhookHeaderValue: s.Webhook.HeaderValue,
		SettingNotifyNtfyTopic: s.Webhook.NtfyTopic, SettingNotifyGotifyToken: s.Webhook.GotifyToken,
		SettingNotifyGotifyPriority:  strconv.Itoa(s.Webhook.GotifyPriority),
		SettingNotifyTelegramEnabled: b(s.TelegramEnabled), SettingNotifyTelegramToken: s.TelegramToken,
		SettingNotifyEvents: string(ev), SettingNotifyBaseURL: s.ExternalBaseURL,
		SettingNotifyIncludePaths: b(s.IncludePaths),
	}
}

// Save stores s and puts it in force.
func (n *Notifier) Save(s NotifySettings) error {
	if err := n.cfg.Store.SetSettings(s.kv()); err != nil {
		return err
	}
	n.apply(s)
	return nil
}
