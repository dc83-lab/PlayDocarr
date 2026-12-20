package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// The diagnostics document (GET /api/v1/diagnostics) is the one file a person
// attaches to a problem report: what the server is, how it is set up and what
// failed lately — built from the state the server already keeps, with nothing
// private in it. Free text passes through redact; paths, URLs, keys, titles
// and the user's device names are never put in at all.

const (
	// diagnosticsEvents is how many failed, refused and conflict events the
	// document lists, newest first.
	diagnosticsEvents = 50
	// diagnosticsMediaTimeout bounds the one question put to the media
	// server (its version); a server that does not answer in time is
	// "failed" with server_unreachable.
	diagnosticsMediaTimeout = 5 * time.Second
	// diagnosticsAll stands for "every record" where a store takes a limit.
	diagnosticsAll = 1_000_000
)

// diagEvent is one failed, refused or conflict event, its reason redacted.
// Code says what the event was about: a fix's remedy, an analysis's kind, a
// journal record's op, a purge run's stop code.
type diagEvent struct {
	At     time.Time `json:"at"`
	Source string    `json:"source"` // fix, analysis, journal, purge
	State  string    `json:"state"`
	Code   string    `json:"code,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

// diagRedactor holds what redaction removes from this document's free text.
type diagRedactor struct {
	secrets, hosts, titles []string
}

// text redacts s, titles last: a title replaced first would cut a path that
// holds it in two, and the path rule would miss the part after it.
func (d diagRedactor) text(s string) string {
	return replaceVerbatim(redact(s, d.secrets, d.hosts), d.titles, "<title>")
}

// getDiagnostics is GET /api/v1/diagnostics (owner only): served as a file
// download named after today's UTC date.
func (s *Server) getDiagnostics(w http.ResponseWriter, r *http.Request) {
	doc := s.diagnostics(r.Context())
	name := "playdocarr-diagnostics-" + s.now().UTC().Format("2006-01-02") + ".json"
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	// A person reads this file: "<path>" stays "<path>", not "\u003cpath\u003e".
	enc.SetEscapeHTML(false)
	enc.Encode(doc)
}

// diagnostics builds the document. A part whose store cannot be read says so
// with "error" instead of failing the whole document: a person reporting a
// problem needs the rest of it most when something is broken.
func (s *Server) diagnostics(ctx context.Context) map[string]any {
	red := s.diagRedactor()
	fixes, fixErr := s.diagFixRecords()
	analyses, anErr := s.diagAnalysisRecords()
	for _, f := range fixes {
		red.titles = append(red.titles, f.Title)
	}
	roots := s.cfg.LibraryRoots
	for _, a := range analyses {
		red.titles = append(red.titles, a.Title)
		red.titles = append(red.titles, pathNames(a.LocalPath == "" || atRoot(a.LocalPath, roots), a.ServerPath, a.LocalPath)...)
	}
	for _, f := range fixes {
		red.titles = append(red.titles, pathNames(f.LocalPath == "" || atRoot(f.LocalPath, roots), f.ServerPath, f.LocalPath)...)
	}
	if recs, err := s.diagJournal(); err == nil {
		for _, r := range recs {
			red.titles = append(red.titles, pathNames(atRoot(r.Path, roots), r.Path, r.Converted, r.Retention, r.Quarantine, r.Source, r.Keep)...)
		}
	}
	doc := map[string]any{
		"generated_at": s.now().UTC(),
		"redaction":    redactionNote,
		"service":      s.diagService(),
		"environment":  s.diagEnvironment(),
		"tools":        s.diagTools(red),
		"media_server": s.diagMedia(ctx),
		"libraries":    s.diagLibraries(red),
		"devices":      s.diagDevices(),
		"counts":       s.diagCounts(fixes, fixErr, analyses, anErr),
		"events":       s.diagEvents(red, fixes, analyses),
	}
	return doc
}

// diagRedactor collects every secret the server holds (its own token, the
// media-server key, the secret environment values, notification and *arr
// credentials), the host names it connects to, and the names people gave
// their devices.
func (s *Server) diagRedactor() diagRedactor {
	var d diagRedactor
	_, mediaURL, mediaKey, _ := s.cfg.Media.snapshot()
	d.secrets = append(d.secrets, s.cfg.Token, mediaKey)
	d.secrets = append(d.secrets, s.cfg.SecretValues...)
	d.hosts = append(d.hosts, urlHost(mediaURL))
	if n := s.cfg.Notifier; n != nil {
		ns := n.Settings()
		d.secrets = append(d.secrets, ns.TelegramToken, n.cfg.EnvTelegramToken, ns.Webhook.Secret,
			ns.Webhook.HeaderValue, ns.Webhook.GotifyToken, ns.Webhook.NtfyTopic)
		d.hosts = append(d.hosts, urlHost(ns.Webhook.URL), urlHost(ns.ExternalBaseURL))
	}
	if c, err := s.Connections(); err == nil {
		for _, a := range c.Arr {
			d.secrets = append(d.secrets, a.APIKey, a.WebhookSecret)
			d.hosts = append(d.hosts, urlHost(a.URL))
		}
		if q := c.QBittorrent; q != nil {
			d.secrets = append(d.secrets, q.Password, q.APIKey)
			d.hosts = append(d.hosts, urlHost(q.URL))
		}
	}
	if s.cfg.Devices != nil {
		if ds, err := s.cfg.Devices.Devices(); err == nil {
			for _, dv := range ds {
				d.titles = append(d.titles, dv.Name)
			}
		}
	}
	if ps, err := s.playerList(); err == nil {
		for _, p := range ps {
			d.titles = append(d.titles, p.Device)
		}
	}
	return d
}

// urlHost is a URL's host name, "" when it has none.
func urlHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (s *Server) diagService() map[string]any {
	commit, modified := "", false
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, st := range bi.Settings {
			switch st.Key {
			case "vcs.revision":
				commit = st.Value
			case "vcs.modified":
				modified = st.Value == "true"
			}
		}
	}
	switches := map[string]string{}
	for _, in := range s.cfg.Installation {
		if !in.Secret && isSwitchValue(in.Value) {
			switches[in.Env] = strings.ToLower(in.Value)
		}
	}
	return map[string]any{
		"version": s.cfg.Version, "commit": commit, "commit_modified": modified,
		"go_version": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
		"uptime_seconds": int64(time.Since(s.started).Seconds()),
		"api_version":    apiVersion(), "schema_version": store.SchemaVersion(),
		"replace_enabled": replaceEnabled(), "writes_enabled": s.writesEnabled(),
		"analysis_on": s.workerStatus().On, "fixes_on": s.cfg.Fixes != nil && s.fixStatus().On,
		"forecast_on": s.forecastOn(), "login_required": s.cfg.LoginRequired,
		"switches": switches,
	}
}

// apiVersion is the version openapi.yaml's info block names.
func apiVersion() string {
	b, _ := assets.ReadFile("openapi.yaml")
	info := false
	for _, ln := range strings.Split(string(b), "\n") {
		switch {
		case ln == "info:":
			info = true
		case info && strings.HasPrefix(ln, "  version:"):
			return strings.TrimSpace(strings.TrimPrefix(ln, "  version:"))
		case info && ln != "" && !strings.HasPrefix(ln, " "):
			return ""
		}
	}
	return ""
}

// isSwitchValue says whether an environment value is an on/off switch.
func isSwitchValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "off", "true", "false", "yes", "no":
		return true
	}
	return false
}

// isPlainNumber says whether an environment value is a number or a duration
// (a limit, a count of days, an interval): such a value tells nothing about
// whose server it is.
func isPlainNumber(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil {
		return true
	}
	_, err := time.ParseDuration(v)
	return err == nil
}

// diagEnvironment is every environment setting the server reads: set or
// default, never a value — except an on/off switch or a plain number, and a
// URL as its scheme alone.
func (s *Server) diagEnvironment() []map[string]any {
	out := []map[string]any{}
	for _, in := range s.cfg.Installation {
		e := map[string]any{"env": in.Env, "state": "default"}
		if in.IsSet {
			e["state"] = "set"
		}
		v := strings.TrimSpace(in.Value)
		switch {
		case in.Secret || v == "":
		case isSwitchValue(v):
			e["value"] = strings.ToLower(v)
		case isPlainNumber(v):
			e["value"] = v
		case strings.Contains(v, "://"):
			if u, err := url.Parse(v); err == nil && u.Scheme != "" {
				e["value"] = u.Scheme + "://<host>"
			}
		}
		out = append(out, e)
	}
	return out
}

// diagTools is each media tool: whether it was found and the first line of
// its version output, never its install path.
func (s *Server) diagTools(red diagRedactor) []map[string]any {
	out := []map[string]any{}
	for _, t := range s.cfg.Tools {
		v, _, _ := strings.Cut(t.Version, "\n")
		e := map[string]any{"name": t.Name, "found": t.Found, "version": red.text(strings.TrimSpace(v))}
		if t.Error != "" {
			e["error"] = red.text(t.Error)
		}
		out = append(out, e)
	}
	return out
}

// diagMedia is the media server's kind and version and whether it answered;
// a failure is named by its code (mediaserver.Fail*), never by its URL.
func (s *Server) diagMedia(ctx context.Context) map[string]any {
	lib, _, key, src := s.cfg.Media.snapshot()
	out := map[string]any{"kind": s.cfg.Media.Kind(), "source": src, "api_key_set": key != "",
		"sessions_refused": s.cfg.Media.SessionsRefused()}
	if lib == nil {
		out["connection"], out["error"] = "not_configured", "no_media_server"
		return out
	}
	v, ok := lib.(versioned)
	if !ok {
		out["connection"] = "not_checked"
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, diagnosticsMediaTimeout)
	defer cancel()
	info, err := v.Info(ctx)
	if err != nil {
		out["connection"], out["error"] = "failed", mediaserver.ConnectFailure(err)
		return out
	}
	out["connection"], out["version"] = "ok", info.Version
	return out
}

// diagLibraries is one entry per configured root, named by its library id:
// what the filesystem probe found and the placement settings in force —
// never the path, nor the label a person gave it.
func (s *Server) diagLibraries(red diagRedactor) []map[string]any {
	out := []map[string]any{}
	for _, root := range s.libraryRoots() {
		e := map[string]any{"id": LibraryID(root)}
		if p, ok, err := s.StoredProbe(root); err != nil {
			e["probe_error"] = "store_error"
		} else if ok {
			c := p.Capabilities
			e["probed_at"], e["fs_type"] = p.ProbedAt, c.FSType
			e["capabilities"] = map[string]bool{"exchange": c.Exchange, "move_no_replace": c.MoveNoReplace,
				"link_no_replace": c.LinkNoReplace, "exchange_dpd": c.ExchangeDpd}
			errs := map[string]string{}
			for k, v := range map[string]string{"exchange": c.ExchangeError, "move_no_replace": c.MoveError,
				"link_no_replace": c.LinkError, "exchange_dpd": c.ExchangeDpdError, "probe": p.Error,
				"leftover": c.LeftoverWarning} {
				if v != "" {
					errs[k] = red.text(v)
				}
			}
			e["capability_errors"] = errs
			e["strongest_policy"] = p.strongestPolicy()
		} else {
			e["probed_at"] = nil
		}
		if ps, saved, err := s.PlacementSettings(root); err != nil {
			e["settings_error"] = "store_error"
		} else {
			e["settings_saved"], e["preset"], e["retention_days"] = saved, ps.Preset, ps.RetentionDays
			e["auto_purge"], e["add_audio_tracks"] = ps.AutoPurge, ps.AddAudioTracks
			e["member_disk_replace"] = ps.MemberDiskReplace
		}
		out = append(out, e)
	}
	return out
}

// diagDevices is the device profiles loaded (id and a fingerprint of the
// profile as loaded), the players with their app and the profile bound, and
// how many devices are named — never a device's name or id.
func (s *Server) diagDevices() map[string]any {
	profs := []map[string]string{}
	for _, p := range s.cfg.Profiles {
		b, _ := json.Marshal(p)
		sum := sha256.Sum256(b)
		profs = append(profs, map[string]string{"id": p.ID, "fingerprint": hex.EncodeToString(sum[:6])})
	}
	out := map[string]any{"profiles": profs}
	if ps, err := s.playerList(); err != nil {
		out["players_error"] = "store_error"
	} else {
		pl := []map[string]string{}
		for _, p := range ps {
			pl = append(pl, map[string]string{"client": p.Client, "client_version": p.ClientVersion,
				"profile_id": p.ProfileID})
		}
		out["player_count"], out["players"] = len(pl), pl
	}
	if s.cfg.Devices != nil {
		if ds, err := s.cfg.Devices.Devices(); err != nil {
			out["devices_error"] = "store_error"
		} else {
			out["device_count"] = len(ds)
		}
	}
	return out
}

func (s *Server) diagFixRecords() ([]fixqueue.Record, error) {
	if s.cfg.Fixes == nil {
		return nil, nil
	}
	return s.cfg.Fixes.Records()
}

func (s *Server) diagAnalysisRecords() ([]analysis.Record, error) {
	if s.cfg.Analysis == nil {
		return nil, nil
	}
	return s.cfg.Analysis.Records()
}

// diagJournal is every journal record, nil without a journal.
func (s *Server) diagJournal() ([]swap.Record, error) {
	if s.cfg.Journal == nil {
		return nil, nil
	}
	return s.cfg.Journal.Jobs(diagnosticsAll, "")
}

// journalOp is a record's op; a record stored before ops were kept is a replace.
func journalOp(r swap.Record) string {
	if r.Op == "" {
		return "replace"
	}
	return string(r.Op)
}

// diagCounts counts what the server keeps, by state; a store that cannot be
// read is "store_error" in its place.
func (s *Server) diagCounts(fixes []fixqueue.Record, fixErr error, analyses []analysis.Record, anErr error) map[string]any {
	out := map[string]any{}
	if reps, err := s.cfg.Reports.Reports(diagnosticsAll); err != nil {
		out["reports"] = "store_error"
	} else {
		out["reports"] = len(reps)
	}
	if anErr != nil {
		out["analyses_by_state"] = "store_error"
	} else {
		m := map[string]int{}
		for _, a := range analyses {
			m[string(a.State)]++
		}
		out["analyses_by_state"] = m
	}
	if fixErr != nil {
		out["fixes_by_state_and_remedy"] = "store_error"
	} else {
		m := map[string]map[string]int{}
		for _, f := range fixes {
			inc(m, string(f.State), f.Remedy)
		}
		out["fixes_by_state_and_remedy"] = m
	}
	if recs, err := s.diagJournal(); err != nil {
		out["journal_by_op_and_state"] = "store_error"
	} else {
		m := map[string]map[string]int{}
		for _, r := range recs {
			inc(m, journalOp(r), string(r.State))
		}
		out["journal_by_op_and_state"] = m
	}
	if s.cfg.Fixes != nil {
		if cands, err := s.cfg.Fixes.PurgePlan(); err != nil {
			out["purge_by_kind_and_state"] = "unavailable"
		} else {
			m := map[string]map[string]int{}
			for _, c := range cands {
				inc(m, string(c.Kind), string(c.State))
			}
			out["purge_by_kind_and_state"] = m
		}
	} else {
		out["purge_by_kind_and_state"] = map[string]map[string]int{}
	}
	if waiting, ended, err := s.seedingList(false); err != nil {
		out["seeding"] = "store_error"
	} else {
		out["seeding"] = map[string]int{"waiting": len(waiting), "ended": len(ended)}
	}
	if n := s.cfg.Notifier; n != nil {
		ns := n.Settings()
		out["notifications"] = map[string]bool{"webhook": ns.WebhookEnabled, "telegram": ns.TelegramEnabled}
	} else {
		out["notifications"] = nil
	}
	return out
}

// inc counts one in m[a][b].
func inc(m map[string]map[string]int, a, b string) {
	if m[a] == nil {
		m[a] = map[string]int{}
	}
	m[a][b]++
}

// diagEvents is the newest failed, refused and conflict events of fixes,
// analyses, the journal and purge runs, each reason redacted.
func (s *Server) diagEvents(red diagRedactor, fixes []fixqueue.Record, analyses []analysis.Record) []diagEvent {
	ev := []diagEvent{}
	for _, f := range fixes {
		if f.State != fixqueue.StateFailed && f.State != fixqueue.StateRefused {
			continue
		}
		why := f.Error
		if why == "" {
			why = f.Reason
		}
		why = red.text(why)
		// The taken name is the copy's: its stem is the film's file or,
		// in a flat library, the library's own folder, which no record
		// names on its own.
		if taken := fix.ErrTaken.Error() + ": "; strings.HasPrefix(why, taken) {
			why = taken + "<title>"
		}
		ev = append(ev, diagEvent{At: latest(f.FinishedAt, f.StartedAt, f.QueuedAt), Source: "fix",
			State: string(f.State), Code: f.Remedy, Reason: why})
	}
	for _, a := range analyses {
		if a.State != analysis.StateFailed && a.State != analysis.StateRefused {
			continue
		}
		why := a.Error
		if why == "" {
			why = a.Reason
		}
		ev = append(ev, diagEvent{At: latest(a.FinishedAt, a.StartedAt, a.QueuedAt), Source: "analysis",
			State: string(a.State), Code: analysis.KindOf(a), Reason: red.text(why)})
	}
	if recs, err := s.diagJournal(); err == nil {
		for _, r := range recs {
			if r.State != swap.StateConflict && r.State != swap.StateRefused {
				continue
			}
			ev = append(ev, diagEvent{At: r.UpdatedAt, Source: "journal", State: string(r.State),
				Code: journalOp(r), Reason: red.text(r.Note)})
		}
	}
	if s.cfg.PurgeRuns != nil {
		if run, ok, err := s.cfg.PurgeRuns.LastPurgeRun(); err == nil && ok && (run.Stopped != "" || run.Conflict) {
			state := "stopped"
			if run.Conflict {
				state = "conflict"
			}
			ev = append(ev, diagEvent{At: run.At, Source: "purge", State: state, Code: run.Stopped})
		}
	}
	sort.SliceStable(ev, func(i, j int) bool { return ev[i].At.After(ev[j].At) })
	if len(ev) > diagnosticsEvents {
		ev = ev[:diagnosticsEvents]
	}
	return ev
}

// pathNames returns the names a reason may carry without the rest of the
// path: the file name and its folder (and the series folder above a season
// folder), with a leading "." dropped, and the file name's stem without its
// extensions. When the file sits directly in a library root (flat says so,
// from the local path — a media server's path of the same file sits as
// directly in its own root — or when no local path was found, since then
// the folder above the file cannot be told from a root), its folder is not
// taken:
// "media" or "data" is a word, not a title.
// Free-text reasons often hold a bare name ("the copy's name is already
// taken: NAME", "unlink NAME in DIR"), which no pattern can tell from a
// sentence; every file the service worked on is in its own records, so its
// names are replaced verbatim.
func pathNames(flat bool, paths ...string) []string {
	var out []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		p = strings.ReplaceAll(p, `\`, "/")
		parts := strings.Split(strings.Trim(p, "/"), "/")
		depth := 2
		if flat {
			depth = 1
		} else if len(parts) >= 2 && seasonFolder.MatchString(parts[len(parts)-2]) {
			depth = 3
		}
		if len(parts) > depth {
			parts = parts[len(parts)-depth:]
		}
		for i, c := range parts {
			out = append(out, c)
			if t := strings.TrimLeft(c, "."); t != c {
				out = append(out, t)
				c = t
			}
			if i == len(parts)-1 {
				for stem := c; ; {
					ext := filepath.Ext(stem)
					if ext == "" || ext == stem {
						break
					}
					stem = strings.TrimSuffix(stem, ext)
					out = append(out, stem)
				}
			}
		}
	}
	return out
}

// atRoot says the file at local sits directly in a library root (or in a
// folder above one), so its folder names no film. An empty path is not.
func atRoot(local string, roots []string) bool {
	if local == "" {
		return false
	}
	dir := filepath.Clean(filepath.Dir(local))
	for _, r := range roots {
		r = filepath.Clean(r)
		if dir == r || strings.HasPrefix(r, dir+string(filepath.Separator)) || dir == string(filepath.Separator) {
			return true
		}
	}
	return false
}

// seasonFolder is a season folder's name ("Season 01", "S01", "Specials"),
// whose parent is the series' folder.
var seasonFolder = regexp.MustCompile(`(?i)^(season\s*\d+|series\s*\d+|s\d+|specials)$`)

// latest is the latest of the times given.
func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}
