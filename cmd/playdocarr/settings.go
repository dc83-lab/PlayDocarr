package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/words"
)

// `playdocarr settings` shows and changes the settings the web page's Settings
// screen does, through the same API calls. A secret is never printed: the
// API returns only whether one is set.

const settingsUsage = `playdocarr settings [--json]                      every setting below
playdocarr settings media-server [--json]
playdocarr settings media-server set [--kind jellyfin|emby|plex] [--url URL] [--api-key KEY|-]
playdocarr settings connections [--json]            Radarr, Sonarr and qBittorrent (change them in the web page)
playdocarr settings notifications [--json]
playdocarr settings notifications set [flags]       see playdocarr settings notifications set -h
playdocarr settings work [--json]
playdocarr settings work set [flags]                see playdocarr settings work set -h
playdocarr settings placement [--json]
playdocarr settings placement set --root ID|PATH [flags]
playdocarr settings originals [--json]              what happens to the original of a fixed file
playdocarr settings originals set --root ID|PATH --choice report_only|keep_both|replace [--when per_film|at_once] [--keep-original-days N]
playdocarr settings originals seeding --root ID|PATH [--json]
                                             how many films that wait for a fix still seed (before you choose replace)

A secret given as "-" is read from the first line of standard input, which keeps
it out of the shell history. Sizes are decimal: 500GB, 1.5TB, 750MB; a bare
number is gigabytes.
`

func settingsCmd(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return clientCmdAll(args)
	}
	what, rest := args[0], args[1:]
	set := len(rest) > 0 && rest[0] == "set"
	if set {
		rest = rest[1:]
	}
	switch {
	case what == "media-server" && set:
		return setMediaServer(rest, os.Stdin, os.Stdout)
	case what == "media-server":
		return clientCmd("GET", "/settings", nil, rest, func(b []byte) error { return printMediaServer(os.Stdout, b) })
	case what == "connections" && !set:
		return clientCmd("GET", "/settings/connections", nil, rest, func(b []byte) error { return printConnections(os.Stdout, b) })
	case what == "notifications" && set:
		return setNotifications(rest, os.Stdin, os.Stdout)
	case what == "notifications":
		return clientCmd("GET", "/settings/notifications", nil, rest, func(b []byte) error { return printNotifications(os.Stdout, b) })
	case what == "work" && set:
		return setWork(rest, os.Stdout)
	case what == "work":
		return clientCmd("GET", "/settings/work", nil, rest, func(b []byte) error { return printWork(os.Stdout, b) })
	case what == "placement" && set:
		return setPlacement(rest, os.Stdout)
	case what == "placement":
		return clientCmd("GET", "/settings/placement", nil, rest, func(b []byte) error { return printPlacement(os.Stdout, b) })
	case what == "originals" && set:
		return setOriginals(rest, os.Stdout)
	case what == "originals" && len(rest) > 0 && rest[0] == "seeding":
		return originalsSeeding(rest[1:], os.Stdout)
	case what == "originals":
		return clientCmd("GET", "/settings/originals", nil, rest, func(b []byte) error { return printOriginals(os.Stdout, b) })
	}
	return errors.New("unknown settings command\n\n" + settingsUsage)
}

// clientCmdAll prints every section, or with --json one object holding the
// four API answers.
func clientCmdAll(args []string) error {
	fs := flag.NewFlagSet("playdocarr settings", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the API answers as one JSON object")
	fs.Usage = func() { fmt.Fprint(fs.Output(), settingsUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	parts := []struct {
		key, path string
		print     func(io.Writer, []byte) error
	}{
		{"media_server", "/settings", printMediaServer},
		{"connections", "/settings/connections", printConnections},
		{"notifications", "/settings/notifications", printNotifications},
		{"work", "/settings/work", printWork},
		{"placement", "/settings/placement", printPlacement},
		{"originals", "/settings/originals", printOriginals},
	}
	all := map[string]json.RawMessage{}
	for i, p := range parts {
		b, err := call("GET", p.path, nil)
		if err != nil {
			return err
		}
		if *asJSON {
			all[p.key] = b
			continue
		}
		if i > 0 {
			fmt.Println()
		}
		if err := p.print(os.Stdout, b); err != nil {
			return err
		}
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(all)
	}
	return nil
}

// ---- parsing helpers ------------------------------------------------------------

// parseSize reads a decimal size: 500GB, 1.5TB, 750MB, 0; a bare number is GB.
func parseSize(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	mult := 1e9
	for _, u := range []struct {
		suffix string
		mult   float64
	}{{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"KB", 1e3}, {"T", 1e12}, {"G", 1e9}, {"M", 1e6}, {"K", 1e3}, {"B", 1}} {
		if strings.HasSuffix(t, u.suffix) {
			t, mult = strings.TrimSpace(strings.TrimSuffix(t, u.suffix)), u.mult
			break
		}
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || f < 0 || f*mult > 9e18 {
		return 0, fmt.Errorf("%q is not a size (for example 500GB or 1.5TB)", s)
	}
	return int64(f*mult + 0.5), nil
}

// parsePeriod reads "HH:MM-HH:MM".
func parsePeriod(s string) (start, end string, err error) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), "-")
	if !ok {
		return "", "", fmt.Errorf("%q is not a period (for example 01:00-07:00)", s)
	}
	return strings.TrimSpace(a), strings.TrimSpace(b), nil
}

// parseBlackout reads "[DAYS] HH:MM-HH:MM": DAYS is a comma list such as
// sat,sun, or "daily"; without DAYS the period is daily.
func parseBlackout(s string) (map[string]any, error) {
	f := strings.Fields(s)
	days := []string{}
	if len(f) == 2 {
		if !strings.EqualFold(f[0], "daily") {
			for _, d := range strings.Split(f[0], ",") {
				if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
					days = append(days, d)
				}
			}
		}
		f = f[1:]
	}
	if len(f) != 1 {
		return nil, fmt.Errorf("%q is not a blackout period (for example \"sat,sun 02:00-04:00\" or \"daily 18:00-23:00\")", s)
	}
	start, end, err := parsePeriod(f[0])
	if err != nil {
		return nil, err
	}
	return map[string]any{"days": days, "start": start, "end": end}, nil
}

// readSecret returns the value, or for "-" the first line of in.
func readSecret(v string, in io.Reader) (string, error) {
	if v != "-" {
		return v, nil
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, "; ") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// visited is the set of flags given on the command line, so that only those
// are sent and every other setting keeps what is saved.
func visited(fs *flag.FlagSet) map[string]bool {
	m := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { m[f.Name] = true })
	return m
}

func noFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if fs.NFlag() == 0 {
		return errors.New("nothing to change: give at least one flag (-h lists them)")
	}
	return nil
}

func onOff(b bool, on, off string) string {
	if b {
		return on
	}
	return off
}

func setWord(b bool) string { return onOff(b, "set", "not set") }

func gbText(b int64) string { return strconv.FormatFloat(float64(b)/1e9, 'f', -1, 64) + " GB" }

func localTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.Local().Format("2006-01-02 15:04 MST")
}

// ---- media server ----------------------------------------------------------------

func printMediaServer(w io.Writer, b []byte) error {
	var r struct {
		MediaServer struct {
			Kind, URL, Source string
			APIKeySet         bool `json:"api_key_set"`
			Editable          *bool
		} `json:"media_server"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	m := r.MediaServer
	fmt.Fprintln(w, "Media server")
	if m.Source == "none" || m.Source == "" {
		fmt.Fprintln(w, "  not connected (playdocarr settings media-server set --kind K --url URL --api-key -)")
		return nil
	}
	fmt.Fprintf(w, "  %s at %s (%s)\n  API key: %s\n", m.Kind, m.URL, m.Source, setWord(m.APIKeySet))
	if m.Editable != nil && !*m.Editable {
		fmt.Fprintln(w, "  this server takes its connection from its environment only")
	}
	return nil
}

func setMediaServer(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("playdocarr settings media-server set", flag.ContinueOnError)
	kind := fs.String("kind", "", "jellyfin, emby or plex (default: the current kind)")
	url := fs.String("url", "", "media server address")
	key := fs.String("api-key", "", `API key or token; "-" reads it from standard input; empty keeps the saved key for the same kind`)
	if err := noFlags(fs, args); err != nil {
		return err
	}
	body := map[string]any{}
	v := visited(fs)
	if v["kind"] {
		body["kind"] = *kind
	}
	if v["url"] {
		body["url"] = *url
	} else {
		// The API takes the address in every change; keep the current one.
		b, err := call("GET", "/settings", nil)
		if err != nil {
			return err
		}
		var cur struct {
			MediaServer struct{ URL string } `json:"media_server"`
		}
		json.Unmarshal(b, &cur)
		body["url"] = cur.MediaServer.URL
	}
	if v["api-key"] {
		k, err := readSecret(*key, in)
		if err != nil {
			return err
		}
		body["api_key"] = k
	}
	b, err := call("PUT", "/settings/media-server", body)
	if err != nil {
		return err
	}
	var r struct {
		ConnectedTo string `json:"connected_to"`
	}
	json.Unmarshal(b, &r)
	fmt.Fprintf(out, "Connected to %s. Saved.\n", r.ConnectedTo)
	return printMediaServer(out, b)
}

// ---- connections -------------------------------------------------------------------

type connCheck struct {
	At      string
	OK      bool
	Code    string
	Version string
}

// checkText is a connection's last check: "ok (v5.1.2) 2026-01-05 12:00 UTC",
// "key_refused 2026-…", or "not tried yet".
func checkText(c *connCheck) string {
	if c == nil {
		return "not tried yet"
	}
	if c.OK {
		if c.Version != "" {
			return "ok (" + c.Version + ") " + localTime(c.At)
		}
		return "ok " + localTime(c.At)
	}
	return c.Code + " " + localTime(c.At)
}

func printConnections(w io.Writer, b []byte) error {
	var r struct {
		Arr []struct {
			Kind, Name, URL  string
			APIKeySet        bool       `json:"api_key_set"`
			PathMap          string     `json:"path_map"`
			RescanAfterFix   bool       `json:"rescan_after_fix"`
			ImportHint       bool       `json:"import_hint"`
			WebhookSecretSet bool       `json:"webhook_secret_set"`
			WebhookPath      string     `json:"webhook_path"`
			WebhookUsername  string     `json:"webhook_username"`
			LastCheck        *connCheck `json:"last_check"`
		}
		QBittorrent *struct {
			URL, Auth, Username string
			PasswordSet         bool       `json:"password_set"`
			APIKeySet           bool       `json:"api_key_set"`
			HoldWhileSeeding    bool       `json:"hold_while_seeding"`
			LastCheck           *connCheck `json:"last_check"`
		}
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	fmt.Fprintln(w, "Connections (optional; change them in the web page, Settings → Connections)")
	if len(r.Arr) == 0 {
		fmt.Fprintln(w, "  Radarr / Sonarr: none")
	}
	for _, a := range r.Arr {
		kind := map[string]string{"radarr": "Radarr", "sonarr": "Sonarr"}[a.Kind]
		if kind == "" {
			kind = a.Kind
		}
		fmt.Fprintf(w, "  %s (%s) at %s\n    API key: %s; last check: %s\n", a.Name, kind, a.URL, setWord(a.APIKeySet), checkText(a.LastCheck))
		pm := a.PathMap
		if pm == "" {
			pm = "none (its paths are this machine's)"
		}
		fmt.Fprintf(w, "    path map: %s\n", pm)
		fmt.Fprintf(w, "    rescan after a fix or undo: %s; import hint: %s", onOff(a.RescanAfterFix, "on", "off"), onOff(a.ImportHint, "on", "off"))
		if a.ImportHint {
			fmt.Fprintf(w, " (webhook %s, username %s, password %s)", a.WebhookPath, a.WebhookUsername, setWord(a.WebhookSecretSet))
		}
		fmt.Fprintln(w)
	}
	q := r.QBittorrent
	if q == nil {
		fmt.Fprintln(w, "  qBittorrent: none")
		return nil
	}
	login := "no login"
	switch q.Auth {
	case "password":
		login = fmt.Sprintf("user %s, password %s", q.Username, setWord(q.PasswordSet))
	case "api_key":
		login = "API key " + setWord(q.APIKeySet)
	}
	fmt.Fprintf(w, "  qBittorrent at %s (%s); last check: %s\n    hold while seeding: %s\n", q.URL, login, checkText(q.LastCheck), onOff(q.HoldWhileSeeding, "on", "off"))
	return nil
}

// ---- notifications -----------------------------------------------------------------

func printNotifications(w io.Writer, b []byte) error {
	var r struct {
		Webhook struct {
			Enabled        bool
			Shape          string
			URLSet         bool                               `json:"url_set"`
			SecretSet      bool                               `json:"secret_set"`
			HeaderName     string                             `json:"header_name"`
			HeaderValueSet bool                               `json:"header_value_set"`
			NtfyTopicSet   bool                               `json:"ntfy_topic_set"`
			GotifyTokenSet bool                               `json:"gotify_token_set"`
			GotifyPriority int                                `json:"gotify_priority"`
			Status         struct{ LastOK, LastError string } `json:"status"`
		}
		Telegram struct {
			Enabled     bool
			TokenSource string `json:"token_source"`
			PairedChats int    `json:"paired_chats"`
			Bot         struct{ Running bool }
		}
		Events          []string
		ExternalBaseURL string `json:"external_base_url"`
		IncludePaths    bool   `json:"include_paths"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	ev := strings.Join(r.Events, ", ")
	if ev == "" {
		ev = "none"
	}
	fmt.Fprintf(w, "Notifications\n  events: %s; file paths: %s\n", ev, onOff(r.IncludePaths, "included", "titles only"))
	if r.ExternalBaseURL != "" {
		fmt.Fprintf(w, "  links to: %s\n", r.ExternalBaseURL)
	}
	wh := r.Webhook
	fmt.Fprintf(w, "  webhook: %s, %s; address %s", onOff(wh.Enabled, "on", "off"), wh.Shape, setWord(wh.URLSet))
	switch wh.Shape {
	case "ntfy":
		fmt.Fprintf(w, ", topic %s", setWord(wh.NtfyTopicSet))
	case "gotify":
		fmt.Fprintf(w, ", token %s, priority %d", setWord(wh.GotifyTokenSet), wh.GotifyPriority)
	case "generic":
		fmt.Fprintf(w, ", signing secret %s", setWord(wh.SecretSet))
	}
	if wh.HeaderName != "" {
		fmt.Fprintf(w, ", header %s (value %s)", wh.HeaderName, setWord(wh.HeaderValueSet))
	}
	fmt.Fprintln(w)
	if wh.Status.LastError != "" {
		fmt.Fprintf(w, "    last failure: %s\n", wh.Status.LastError)
	}
	t := r.Telegram
	fmt.Fprintf(w, "  telegram: %s; token %s; bot %s; paired chats: %d\n", onOff(t.Enabled, "on", "off"),
		map[string]string{"saved": "saved here", "environment": "from PLAYDOCARR_TELEGRAM_TOKEN", "none": "not set", "": "not set"}[t.TokenSource], onOff(t.Bot.Running, "running", "not running"), t.PairedChats)
	return nil
}

func setNotifications(args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("playdocarr settings notifications set", flag.ContinueOnError)
	events := fs.String("events", "", "comma list of what to send: finding, job_done, job_failed, purge, seeding (empty = nothing)")
	paths := fs.Bool("include-paths", false, "include file paths, not only titles")
	base := fs.String("base-url", "", "address of the web page, for links in messages (empty = no links)")
	wen := fs.Bool("webhook", false, "send to a webhook")
	shape := fs.String("webhook-shape", "", "generic, discord, ntfy, gotify or apprise")
	wurl := fs.String("webhook-url", "", `webhook address (a secret); "-" reads it from standard input`)
	wsec := fs.String("webhook-secret", "", `signing secret for the generic shape; "-" reads it from standard input`)
	hname := fs.String("header-name", "", "extra header name")
	hval := fs.String("header-value", "", `extra header value (a secret); "-" reads it from standard input`)
	topic := fs.String("ntfy-topic", "", `ntfy topic (a secret); "-" reads it from standard input`)
	gtok := fs.String("gotify-token", "", `Gotify application token; "-" reads it from standard input`)
	gprio := fs.Int("gotify-priority", 0, "Gotify priority, 0-10 (0 = 5)")
	ten := fs.Bool("telegram", false, "send to Telegram (pair a chat in the web page)")
	ttok := fs.String("telegram-token", "", `bot token from @BotFather; "-" reads it from standard input`)
	var clear multi
	fs.Var(&clear, "clear", "remove a saved secret: url, secret, header_value, ntfy_topic, gotify_token or telegram_token (repeatable)")
	if err := noFlags(fs, args); err != nil {
		return err
	}
	v := visited(fs)
	// Secret flags and the API fields they fill.
	secrets := map[string]*string{"webhook-url": wurl, "webhook-secret": wsec, "header-value": hval,
		"ntfy-topic": topic, "gotify-token": gtok, "telegram-token": ttok}
	field := map[string]string{"webhook-url": "url", "webhook-secret": "secret", "header-value": "header_value",
		"ntfy-topic": "ntfy_topic", "gotify-token": "gotify_token", "telegram-token": "token"}
	fromStdin := 0
	for n, p := range secrets {
		if v[n] && *p == "-" {
			fromStdin++
		}
	}
	if fromStdin > 1 {
		return errors.New(`only one secret can be read from standard input ("-") per command`)
	}

	body, wh, tg := map[string]any{}, map[string]any{}, map[string]any{}
	if v["events"] {
		list := []string{}
		for _, e := range strings.Split(*events, ",") {
			if e = strings.TrimSpace(e); e != "" {
				list = append(list, e)
			}
		}
		body["events"] = list
	}
	if v["include-paths"] {
		body["include_paths"] = *paths
	}
	if v["base-url"] {
		body["external_base_url"] = *base
	}
	if v["webhook"] {
		wh["enabled"] = *wen
	}
	if v["webhook-shape"] {
		wh["shape"] = *shape
	}
	if v["header-name"] {
		wh["header_name"] = *hname
	}
	if v["gotify-priority"] {
		wh["gotify_priority"] = *gprio
	}
	if v["telegram"] {
		tg["enabled"] = *ten
	}
	for n, p := range secrets {
		if !v[n] {
			continue
		}
		val, err := readSecret(*p, in)
		if err != nil {
			return err
		}
		if n == "telegram-token" {
			tg[field[n]] = val
		} else {
			wh[field[n]] = val
		}
	}
	var whClear, tgClear []string
	for _, c := range clear {
		switch c {
		case "telegram_token":
			tgClear = append(tgClear, "token")
		case "url", "secret", "header_value", "ntfy_topic", "gotify_token":
			whClear = append(whClear, c)
		default:
			return fmt.Errorf("--clear %s: not a secret this command can remove", c)
		}
	}
	if whClear != nil {
		wh["clear"] = whClear
	}
	if tgClear != nil {
		tg["clear"] = tgClear
	}
	if len(wh) > 0 {
		body["webhook"] = wh
	}
	if len(tg) > 0 {
		body["telegram"] = tg
	}
	b, err := call("PUT", "/settings/notifications", body)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Saved.")
	return printNotifications(out, b)
}

// ---- work ------------------------------------------------------------------------

type workView struct {
	Settings struct {
		WindowStart string `json:"window_start"`
		WindowEnd   string `json:"window_end"`
		Blackouts   []struct {
			Days       []string
			Start, End string
		}
		NightlyLimit    int64   `json:"nightly_rewrite_limit_bytes"`
		ScratchReserve  float64 `json:"scratch_reserve_factor"`
		LibraryFloor    int64   `json:"library_free_floor_bytes"`
		LosslessConsent struct {
			Granted bool
			At      string
			Note    string
		} `json:"lossless_consent"`
		AgentMayApproveLossy bool `json:"agent_may_approve_lossy"`
		AgentMayUndo         bool `json:"agent_may_undo"`
	}
	Saved  bool
	Status struct {
		Open     bool
		Reason   string
		NextOpen string `json:"next_open"`
		TimeZone string `json:"time_zone"`
	}
}

func printWork(w io.Writer, b []byte) error {
	var r workView
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	s := r.Settings
	fmt.Fprintf(w, "Work (when fixes run, and their limits)%s\n", onOff(r.Saved, "", " — defaults, not saved yet"))
	fmt.Fprintf(w, "  window: %s-%s server time (%s)\n", s.WindowStart, s.WindowEnd, r.Status.TimeZone)
	switch {
	case r.Status.Open:
		fmt.Fprintln(w, "  now: open")
	case r.Status.NextOpen != "":
		fmt.Fprintf(w, "  now: closed — %s; opens %s\n", r.Status.Reason, localTime(r.Status.NextOpen))
	default:
		fmt.Fprintf(w, "  now: closed — %s\n", r.Status.Reason)
	}
	if len(s.Blackouts) == 0 {
		fmt.Fprintln(w, "  blackout periods: none")
	}
	for _, bo := range s.Blackouts {
		days := strings.Join(bo.Days, ",")
		if days == "" {
			days = "daily"
		}
		fmt.Fprintf(w, "  blackout: %s %s-%s\n", days, bo.Start, bo.End)
	}
	fmt.Fprintf(w, "  rewrite at most %s per night; scratch reserve %s × file size; keep %s free on the library disk\n",
		gbText(s.NightlyLimit), strconv.FormatFloat(s.ScratchReserve, 'f', -1, 64), gbText(s.LibraryFloor))
	c := s.LosslessConsent
	if c.Granted {
		fmt.Fprintf(w, "  lossless consent: given %s", localTime(c.At))
	} else {
		fmt.Fprint(w, "  lossless consent: not given (every lossless fix waits for approval)")
	}
	if c.Note != "" {
		fmt.Fprintf(w, " — %s", c.Note)
	}
	fmt.Fprintf(w, "\n  an AI agent may approve lossy fixes: %s\n", onOff(s.AgentMayApproveLossy, "yes", "no"))
	fmt.Fprintf(w, "  an AI agent may undo one fix: %s\n", onOff(s.AgentMayUndo, "yes", "no"))
	return nil
}

// workBody turns `playdocarr settings work set` flags into the PUT body.
func workBody(args []string) (map[string]any, error) {
	fs := flag.NewFlagSet("playdocarr settings work set", flag.ContinueOnError)
	window := fs.String("window", "", "work window HH:MM-HH:MM, server time; may cross midnight (22:00-06:00)")
	var blackouts multi
	fs.Var(&blackouts, "blackout", `blackout period "[DAYS] HH:MM-HH:MM", DAYS a list such as sat,sun or daily (repeatable; replaces the list)`)
	noBlackouts := fs.Bool("no-blackouts", false, "remove every blackout period")
	limit := fs.String("nightly-limit", "", "rewrite at most this much per night (default 500GB)")
	factor := fs.Float64("scratch-factor", 0, "free scratch space needed, as a multiple of the file size, 1-10 (default 1.75)")
	floor := fs.String("library-floor", "", "keep at least this much free on the library disk (default 50GB)")
	consent := fs.String("lossless-consent", "", "grant or revoke: lossless fixes may run without asking each time")
	note := fs.String("consent-note", "", "a note kept with the consent")
	agent := fs.Bool("agent-may-approve-lossy", false, "an AI agent may approve lossy fixes (default false)")
	agentUndo := fs.Bool("agent-may-undo", true, "an AI agent may undo one fix at a time (default true)")
	if err := noFlags(fs, args); err != nil {
		return nil, err
	}
	v, body := visited(fs), map[string]any{}
	if v["window"] {
		a, b, err := parsePeriod(*window)
		if err != nil {
			return nil, err
		}
		body["window_start"], body["window_end"] = a, b
	}
	if v["no-blackouts"] && *noBlackouts {
		if len(blackouts) > 0 {
			return nil, errors.New("--no-blackouts and --blackout together")
		}
		body["blackouts"] = []any{}
	}
	if len(blackouts) > 0 {
		list := []any{}
		for _, s := range blackouts {
			b, err := parseBlackout(s)
			if err != nil {
				return nil, err
			}
			list = append(list, b)
		}
		body["blackouts"] = list
	}
	for name, field := range map[string]string{"nightly-limit": "nightly_rewrite_limit_bytes", "library-floor": "library_free_floor_bytes"} {
		if v[name] {
			n, err := parseSize(*map[string]*string{"nightly-limit": limit, "library-floor": floor}[name])
			if err != nil {
				return nil, fmt.Errorf("--%s: %w", name, err)
			}
			body[field] = n
		}
	}
	if v["scratch-factor"] {
		body["scratch_reserve_factor"] = *factor
	}
	c := map[string]any{}
	switch {
	case !v["lossless-consent"]:
	case *consent == "grant":
		c["granted"] = true
	case *consent == "revoke":
		c["granted"] = false
	default:
		return nil, fmt.Errorf("--lossless-consent %s: say grant or revoke", *consent)
	}
	if v["consent-note"] {
		c["note"] = *note
	}
	if len(c) > 0 {
		body["lossless_consent"] = c
	}
	if v["agent-may-approve-lossy"] {
		body["agent_may_approve_lossy"] = *agent
	}
	if v["agent-may-undo"] {
		body["agent_may_undo"] = *agentUndo
	}
	return body, nil
}

func setWork(args []string, out io.Writer) error {
	body, err := workBody(args)
	if err != nil {
		return err
	}
	b, err := call("PUT", "/settings/work", body)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Saved.")
	return printWork(out, b)
}

// ---- placement ----------------------------------------------------------------------

type libraryView struct {
	ID, Root    string
	Saved       bool
	Recommended string
	DeleteWaits bool `json:"delete_waits"`
	UndonePurge bool `json:"undone_copies_purge"`
	Settings    struct {
		Preset          string
		SharedPath      *bool  `json:"shared_path"`
		HoldWhileLinked bool   `json:"hold_while_linked"`
		FloorBytes      int64  `json:"floor_bytes"`
		Label           string `json:"label"`
		RetentionDays   int    `json:"retention_days"`
		AutoPurge       bool   `json:"auto_purge"`
		AutoPurgeSince  string `json:"auto_purge_since"`
		AddAudio        bool   `json:"add_audio_tracks"`
		AddAudioSince   string `json:"add_audio_tracks_since"`
		MemberDisk      bool   `json:"member_disk_replace"`
		MemberDiskSince string `json:"member_disk_replace_since"`
	}
	PlacementNote string `json:"placement_note"`
	// MemberDisk is set only where the probe found a pool, or the opt-in is on.
	MemberDisk *struct {
		Available bool
		Reason    string
		Caveats   []string
	} `json:"member_disk"`
}

func printLibrary(w io.Writer, l libraryView) {
	s := l.Settings
	shared := "not answered"
	if s.SharedPath != nil {
		shared = onOff(*s.SharedPath, "yes", "no")
	}
	fmt.Fprintf(w, "  %s  %s%s\n", l.ID, l.Root, onOff(l.Saved, "", " (defaults, not saved yet)"))
	fmt.Fprintf(w, "    preset: %s%s; torrent seeds from these files: %s\n", s.Preset, onOff(s.Preset == l.Recommended, " (recommended)", "; recommended: "+l.Recommended), shared)
	fmt.Fprintf(w, "    hold while linked: %s; free floor %s; side-by-side label %q; keep originals %s\n",
		onOff(s.HoldWhileLinked, "yes", "no"), gbText(s.FloorBytes), s.Label, keepDaysText(s.RetentionDays))
	fmt.Fprintf(w, "    automatic purge: %s\n", consentText(s.AutoPurge, s.AutoPurgeSince)+waitsText(l.DeleteWaits, l.UndonePurge))
	fmt.Fprintf(w, "    added audio tracks: %s\n", audioApprovalText(s.AddAudio, s.AddAudioSince))
	if l.PlacementNote != "" {
		fmt.Fprintf(w, "    note: %s\n", l.PlacementNote)
	}
	if m := l.MemberDisk; m != nil {
		line := "off"
		if s.MemberDisk {
			line = "on"
			if s.MemberDiskSince != "" {
				line += " since " + localTime(s.MemberDiskSince)
			}
		}
		switch {
		case m.Available:
		case s.MemberDisk:
			line += ", but it cannot act now: " + m.Reason
		default:
			line += ", not possible here: " + m.Reason
		}
		fmt.Fprintf(w, "    replace through the pool's disk: %s\n", line)
		if m.Available || s.MemberDisk {
			fmt.Fprintln(w, "    what to know about it:")
			for _, c := range m.Caveats {
				fmt.Fprintf(w, "      - %s\n", c)
			}
		}
	}
}

// audioApprovalText says whether a library is approved for the added
// compatible audio track, and since when.
func audioApprovalText(on bool, since string) string {
	if !on {
		return "not approved (no compatible audio track is added to this library's films)"
	}
	if since == "" {
		return "approved (covers every film in it)"
	}
	return "approved " + localTime(since) + " (covers every film in it)"
}

// keepDaysText says how long an original is held: "14 days", or "no days"
// for 0 (deleted at the first idle moment after the copy is verified).
func keepDaysText(days int) string {
	switch days {
	case 0:
		return "no days (at the first idle moment after the copy is verified and published)"
	case 1:
		return "1 day"
	}
	return fmt.Sprintf("%d days", days)
}

// consentText says whether the purge runs by itself, and since when.
// waitsText follows a purge consent that does not act on everything yet.
func waitsText(waits, undone bool) string {
	switch {
	case !waits:
		return ""
	case undone:
		return "; for undone copies only: replaced originals wait until the owner allows the test fixes on the web page"
	}
	return "; nothing is deleted by itself until the owner allows the test fixes on the web page, apart from an original the owner asked to delete that could not go at once"
}

func consentText(on bool, since string) string {
	if !on {
		return "off (only a person starts a purge)"
	}
	if since == "" {
		return "on (consent given)"
	}
	return "on (consent given " + localTime(since) + ")"
}

func printPlacement(w io.Writer, b []byte) error {
	var r struct {
		Libraries      []libraryView
		ReplaceEnabled bool `json:"replace_enabled"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	fmt.Fprintln(w, "Placement per library")
	if len(r.Libraries) == 0 {
		fmt.Fprintln(w, "  no library folders are set (PLAYDOCARR_LIBRARY_ROOTS)")
	}
	for _, l := range r.Libraries {
		printLibrary(w, l)
	}
	if !r.ReplaceEnabled {
		fmt.Fprintln(w, "  the replace presets cannot act in this version: a fix that would replace is offered side by side")
	}
	return nil
}

// placementBody turns `playdocarr settings placement set` flags into the root and
// the PUT body.
func placementBody(args []string) (root string, body map[string]any, err error) {
	fs := flag.NewFlagSet("playdocarr settings placement set", flag.ContinueOnError)
	r := fs.String("root", "", "the library: its id or its path, as playdocarr settings placement lists them")
	preset := fs.String("preset", "", "report_only, side_by_side, replace_keep_seeding or wait_for_one_link")
	shared := fs.String("shared-path", "", "does a torrent client seed straight from these files: yes, no or unanswered")
	hold := fs.Bool("hold-while-linked", true, "keep a replaced original while anything else still links it")
	floor := fs.String("floor", "", "free space that must remain after a fix")
	label := fs.String("label", "", "name suffix of a side-by-side copy")
	days := fs.Int("retention-days", 0, "keep a replaced original (and an undone copy) at least this many days; 0 = no wait")
	audio := fs.String("add-audio-tracks", "", "approve this library for an added compatible audio track (E-AC-3, beside the original; it covers every film in the library): on or off")
	member := fs.String("member-disk-replace", "", "on a mergerfs pool, replace originals through the disk that holds the film (read what playdocarr settings placement says about it first): on or off")
	if err := noFlags(fs, args); err != nil {
		return "", nil, err
	}
	v := visited(fs)
	if !v["root"] || strings.TrimSpace(*r) == "" {
		return "", nil, errors.New("--root is required (playdocarr settings placement lists the libraries)")
	}
	body = map[string]any{}
	if v["preset"] {
		body["preset"] = *preset
	}
	if v["shared-path"] {
		switch *shared {
		case "yes":
			body["shared_path"] = true
		case "no":
			body["shared_path"] = false
		case "unanswered":
			body["shared_path"] = nil
		default:
			return "", nil, fmt.Errorf("--shared-path %s: say yes, no or unanswered", *shared)
		}
	}
	if v["hold-while-linked"] {
		body["hold_while_linked"] = *hold
	}
	if v["floor"] {
		n, err := parseSize(*floor)
		if err != nil {
			return "", nil, fmt.Errorf("--floor: %w", err)
		}
		body["floor_bytes"] = n
	}
	if v["label"] {
		body["label"] = *label
	}
	if v["retention-days"] {
		body["retention_days"] = *days
	}
	if v["add-audio-tracks"] {
		switch *audio {
		case "on":
			body["add_audio_tracks"] = true
		case "off":
			body["add_audio_tracks"] = false
		default:
			return "", nil, fmt.Errorf("--add-audio-tracks %s: say on or off", *audio)
		}
	}
	if v["member-disk-replace"] {
		switch *member {
		case "on":
			body["member_disk_replace"] = true
		case "off":
			body["member_disk_replace"] = false
		default:
			return "", nil, fmt.Errorf("--member-disk-replace %s: say on or off", *member)
		}
	}
	if len(body) == 0 {
		return "", nil, errors.New("nothing to change: give a setting besides --root")
	}
	return *r, body, nil
}

func setPlacement(args []string, out io.Writer) error {
	root, body, err := placementBody(args)
	if err != nil {
		return err
	}
	id, err := libraryIDOf(root, "playdocarr settings placement")
	if err != nil {
		return err
	}
	b, err := call("PUT", "/settings/placement/"+url.PathEscape(id), body)
	if err != nil {
		return err
	}
	var l libraryView
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	fmt.Fprintln(out, "Saved.")
	printLibrary(out, l)
	return nil
}

// libraryIDOf is the id of the library root names: its id, or its path looked
// up in GET /settings/placement (the API names a library by id). lister is
// the command that lists them, for the error.
func libraryIDOf(root, lister string) (string, error) {
	b, err := call("GET", "/settings/placement", nil)
	if err != nil {
		return "", err
	}
	var list struct{ Libraries []libraryView }
	if err := json.Unmarshal(b, &list); err != nil {
		return "", err
	}
	for _, l := range list.Libraries {
		if l.ID == root || l.Root == filepath.Clean(root) {
			return l.ID, nil
		}
	}
	return "", fmt.Errorf("no configured library is %q (%s lists them)", root, lister)
}

// ---- originals ----------------------------------------------------------------------

type originalsLibrary struct {
	ID, Root string
	Saved    bool
	Preset   string
	// DeleteWaits: something the consent below covers waits until the card is accepted.
	DeleteWaits bool `json:"delete_waits"`
	UndonePurge bool `json:"undone_copies_purge"`
	Originals   struct {
		Choice           string `json:"choice"`
		ReplaceWhen      string `json:"replace_when"`
		KeepOriginalDays int    `json:"keep_original_days"`
		AutoPurge        bool   `json:"auto_purge"`
		AutoPurgeSince   string `json:"auto_purge_since"`
	}
	ReplaceNote string `json:"replace_note"`
}

func printOriginalsLibrary(w io.Writer, l originalsLibrary) {
	o := l.Originals
	fmt.Fprintf(w, "  %s  %s%s\n", l.ID, l.Root, onOff(l.Saved, "", " (defaults, not saved yet)"))
	switch o.Choice {
	case "keep_both":
		fmt.Fprintln(w, "    keep both: the original stays and the fixed copy sits beside it (twice the space)")
	case "replace":
		fmt.Fprintf(w, "    replace: the fixed copy takes the original's name; the original is kept for undo %s, then deleted\n", keepDaysText(o.KeepOriginalDays))
		if o.ReplaceWhen == "at_once" {
			fmt.Fprintln(w, "    every film is replaced at once; seeding continues from the hidden original")
		} else {
			fmt.Fprintln(w, "    films that are not seeding are replaced at once; a film still seeding gets a copy beside it and is replaced when seeding ends")
		}
	default:
		fmt.Fprintln(w, "    report only: nothing is fixed in this library, so no original is touched")
	}
	fmt.Fprintf(w, "    automatic purge: %s\n", consentText(o.AutoPurge, o.AutoPurgeSince)+waitsText(l.DeleteWaits, l.UndonePurge))
}

func printOriginals(w io.Writer, b []byte) error {
	var r struct {
		Libraries      []originalsLibrary
		ReplaceEnabled bool `json:"replace_enabled"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	fmt.Fprintln(w, "What happens to the original of a fixed file, per library")
	if len(r.Libraries) == 0 {
		fmt.Fprintln(w, "  no library folders are set (PLAYDOCARR_LIBRARY_ROOTS)")
	}
	for _, l := range r.Libraries {
		printOriginalsLibrary(w, l)
	}
	for _, l := range r.Libraries {
		if r.ReplaceEnabled && l.ReplaceNote != "" {
			fmt.Fprintf(w, "  %s: %s\n", l.ID, l.ReplaceNote)
		}
	}
	if !r.ReplaceEnabled {
		fmt.Fprintln(w, "  replacing originals is not offered in this version: keep both is the only choice")
	}
	return nil
}

// originalsBody turns `playdocarr settings originals set` flags into the root and
// the PUT body.
func originalsBody(args []string) (root string, body map[string]any, err error) {
	fs := flag.NewFlagSet("playdocarr settings originals set", flag.ContinueOnError)
	r := fs.String("root", "", "the library: its id or its path, as playdocarr settings originals lists them")
	choice := fs.String("choice", "", "report_only (fix nothing in this library), keep_both (original and copy side by side) or replace (the copy takes the original's name)")
	when := fs.String("when", "", "with replace: per_film (recommended: films that are not seeding are replaced at once; a film still seeding gets a copy beside it and is replaced when seeding ends) or at_once (every film is replaced at once; seeding continues from the hidden original); left out, a library that replaces keeps its way")
	days := fs.Int("keep-original-days", 0, "with replace: days the original is kept for undo before it is deleted (0 = at the first idle moment; 3 and 14 are the usual)")
	if err := noFlags(fs, args); err != nil {
		return "", nil, err
	}
	v := visited(fs)
	if !v["root"] || strings.TrimSpace(*r) == "" {
		return "", nil, errors.New("--root is required (playdocarr settings originals lists the libraries)")
	}
	switch *choice {
	case "report_only", "keep_both", "replace":
	default:
		return "", nil, errors.New("--choice must be report_only, keep_both or replace")
	}
	body = map[string]any{"choice": *choice}
	if v["keep-original-days"] {
		if *choice != "replace" {
			return "", nil, errors.New("--keep-original-days goes with --choice replace")
		}
		body["keep_original_days"] = *days
	}
	if v["when"] {
		if *choice != "replace" {
			return "", nil, errors.New("--when goes with --choice replace")
		}
		if *when != "per_film" && *when != "at_once" {
			return "", nil, errors.New("--when must be per_film or at_once")
		}
		body["replace_when"] = *when
	}
	return *r, body, nil
}

// originalsSeeding prints how many of a library's films that wait for a fix
// still seed.
func originalsSeeding(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("playdocarr settings originals seeding", flag.ContinueOnError)
	r := fs.String("root", "", "the library: its id or its path, as playdocarr settings originals lists them")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	if err := noFlags(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*r) == "" {
		return errors.New("--root is required (playdocarr settings originals lists the libraries)")
	}
	id, err := libraryIDOf(*r, "playdocarr settings originals")
	if err != nil {
		return err
	}
	b, err := call("GET", "/settings/originals/"+url.PathEscape(id)+"/seeding", nil)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = out.Write(b)
		return err
	}
	var n struct {
		Known      bool   `json:"known"`
		Reason     string `json:"reason"`
		Films      int    `json:"films"`
		NotSeeding int    `json:"not_seeding"`
		Seeding    int    `json:"seeding"`
		NotKnown   int    `json:"not_known"`
	}
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	if !n.Known {
		fmt.Fprintln(out, "not known: "+n.Reason)
		return nil
	}
	fmt.Fprintf(out, "%s may need a fix\n", words.Count(n.Films, "film", ""))
	fmt.Fprintf(out, "  not seeding: %d (a replaced original is still held for the days you keep it)\n", n.NotSeeding)
	fmt.Fprintf(out, "  still seeding, or linked from another folder: %d (twice the space until that ends)\n", n.Seeding)
	fmt.Fprintf(out, "  not known: %d (treated as still seeding)\n", n.NotKnown)
	return nil
}

func setOriginals(args []string, out io.Writer) error {
	root, body, err := originalsBody(args)
	if err != nil {
		return err
	}
	id, err := libraryIDOf(root, "playdocarr settings originals")
	if err != nil {
		return err
	}
	b, err := call("PUT", "/settings/originals/"+url.PathEscape(id), body)
	if err != nil {
		return err
	}
	var l originalsLibrary
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	fmt.Fprintln(out, "Saved.")
	printOriginalsLibrary(out, l)
	return nil
}
