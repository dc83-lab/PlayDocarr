package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// Where the live media-server connection came from.
const (
	SourceNone        = "none"
	SourceEnvironment = "environment"
	SourceSaved       = "saved" // entered in Settings; wins over the environment
)

// Keys of the stored connection.
const (
	SettingMediaKind = "media_server.kind" // "" in databases from before Emby and Plex = jellyfin
	SettingMediaURL  = "media_server.url"
	SettingMediaKey  = "media_server.api_key"
)

var ErrNoMediaServer = errors.New("no media server is configured")

// DefaultKind is the media server assumed when none is named: the only kind
// that existed before the adapter contract, so old settings keep working.
const DefaultKind = "jellyfin"

// Connect builds a media-server client of the given kind and proves it works,
// returning what the server calls itself. It must only read from the server.
type Connect func(ctx context.Context, kind, url, apiKey string) (lib Library, name string, err error)

// SettingsStore keeps settings across restarts.
type SettingsStore interface {
	SetSettings(map[string]string) error
}

// Media is the media-server connection. It can be replaced while the service
// runs, so a key entered in the web page takes effect without a restart.
type Media struct {
	mu     sync.RWMutex
	lib    Library
	kind   string
	url    string
	key    string
	source string
	// gen counts Set calls, so a sessions read that started before a new
	// key was saved does not mark the new key.
	gen uint64
	// sessionsRefused: the server refused this key its sessions read (HTTP
	// 401 or 403) while it reads the library — a Plex server's own token. A
	// known state, shown on the page, not only a log line; a sessions read
	// that works, or another key saved, clears it.
	sessionsRefused bool
	// known is the server's device list as last read for this connection
	// (nil = not read yet). Only a read refills it; it names players bound
	// to a device before they were seen playing, without asking the server.
	known []mediaserver.KnownDevice
	// version is what this connection last said its version is, and
	// versionKnown whether it said one since it was set (serverversion.go).
	version      string
	versionKnown bool
}

// Set replaces the connection; the state of the key it replaces is dropped.
func (m *Media) Set(lib Library, kind, url, key, source string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if kind == "" {
		kind = DefaultKind
	}
	m.lib, m.kind, m.url, m.key, m.source = lib, kind, url, key, source
	m.gen++
	m.sessionsRefused = false
	m.known = nil
	m.version, m.versionKnown = "", false
}

// ErrNoDeviceList is returned when the connected media server keeps no list
// of the devices that connected to it (Plex), so a player is known only once
// it plays.
var ErrNoDeviceList = errors.New("this media server keeps no list of its devices")

// KnownDevices reads the connected server's device list and keeps it for
// LastKnownDevices.
func (m *Media) KnownDevices(ctx context.Context) ([]mediaserver.KnownDevice, error) {
	m.mu.RLock()
	lib, gen := m.lib, m.gen
	m.mu.RUnlock()
	if lib == nil {
		return nil, ErrNoMediaServer
	}
	dl, ok := lib.(mediaserver.DeviceLister)
	if !ok {
		return nil, ErrNoDeviceList
	}
	ds, err := dl.KnownDevices(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.gen == gen {
		m.known = ds
	}
	m.mu.Unlock()
	return ds, nil
}

// LastKnownDevices is the device list as last read for this connection,
// without asking the server; nil when it was not read.
func (m *Media) LastKnownDevices() []mediaserver.KnownDevice {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.known
}

// SessionsRefused says whether the connected server refused this key its
// sessions read the last time it was asked.
func (m *Media) SessionsRefused() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessionsRefused && m.lib != nil
}

// markSessionsRefused records that the connection just set was refused its
// sessions read when it was tested.
func (m *Media) markSessionsRefused() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessionsRefused = true
}

// sessions is every sessions read of the connected server: it records whether
// the key was refused, for the connection it was asked of.
func (m *Media) sessions(ctx context.Context, s mediaserver.Sessions) (mediaserver.Snapshot, error) {
	m.mu.RLock()
	gen := m.gen
	m.mu.RUnlock()
	snap, err := s.Sessions(ctx)
	m.noteSessions(gen, err)
	return snap, err
}

// noteSessions records the outcome of a sessions read asked of connection gen.
// An error other than a refused key (the server unreachable) says nothing
// about the key and leaves the state as it was.
func (m *Media) noteSessions(gen uint64, err error) {
	refused := mediaserver.KeyRefused(err)
	if err != nil && !refused {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen == gen {
		m.sessionsRefused = refused
	}
}

func (m *Media) snapshot() (Library, string, string, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	src := m.source
	if m.lib == nil {
		src = SourceNone
	}
	return m.lib, m.url, m.key, src
}

// Kind is the kind of media server connected or last configured.
func (m *Media) Kind() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.kind == "" {
		return DefaultKind
	}
	return m.kind
}

// Sessions is one look at the server's open sessions. A server whose adapter
// only says what is playing gives a snapshot without device profiles; one
// that cannot report sessions at all gives an empty snapshot.
func (m *Media) Sessions(ctx context.Context) (mediaserver.Snapshot, error) {
	lib, _, _, _ := m.snapshot()
	if s, ok := lib.(mediaserver.Sessions); ok {
		return m.sessions(ctx, s)
	}
	if w, ok := lib.(Watcher); ok {
		obs, err := w.Playing(ctx)
		return mediaserver.Snapshot{Playing: obs}, err
	}
	return mediaserver.Snapshot{}, nil
}

// Forecaster returns the connected server's dry-run, when it has one.
func (m *Media) Forecaster() (mediaserver.DryRun, bool) {
	lib, _, _, _ := m.snapshot()
	d, ok := lib.(mediaserver.DryRun)
	return d, ok
}

// ErrNoLogs is returned when the connected media server's log folder cannot
// be read, so no app's device report can be picked up from it.
var ErrNoLogs = errors.New("reading an app's device report is not supported by this media server")

// LogReader returns the connected server's log folder, when it offers one.
func (m *Media) LogReader() (mediaserver.LogReader, error) {
	lib, _, _, _ := m.snapshot()
	if lib == nil {
		return nil, ErrNoMediaServer
	}
	if lr, ok := lib.(mediaserver.LogReader); ok {
		return lr, nil
	}
	return nil, ErrNoLogs
}

func (m *Media) Files(ctx context.Context) ([]diagnose.File, error) {
	lib, _, _, _ := m.snapshot()
	if lib == nil {
		return nil, ErrNoMediaServer
	}
	return lib.Files(ctx)
}

// Playing makes Media a Watcher: with no connection, or one that cannot
// report sessions, there is simply nothing playing.
func (m *Media) Playing(ctx context.Context) ([]diagnose.Observation, error) {
	lib, _, _, _ := m.snapshot()
	if s, ok := lib.(mediaserver.Sessions); ok {
		snap, err := m.sessions(ctx, s)
		return snap.Playing, err
	}
	w, ok := lib.(Watcher)
	if !ok {
		return nil, nil
	}
	return w.Playing(ctx)
}

// ErrCannotWatch is returned when the connected media server cannot report
// what is playing.
var ErrCannotWatch = errors.New("the media server cannot report what is playing")

// NowPlaying is Playing for callers that must not act blind: no connection,
// or one that cannot report sessions, is an error rather than "nothing".
func (m *Media) NowPlaying(ctx context.Context) ([]diagnose.Observation, error) {
	lib, _, _, _ := m.snapshot()
	if lib == nil {
		return nil, ErrNoMediaServer
	}
	// Every open session counts, music included: the video-only list would
	// call audio playback "idle".
	if s, ok := lib.(mediaserver.Sessions); ok {
		snap, err := m.sessions(ctx, s)
		return snap.Busy, err
	}
	if b, ok := lib.(interface {
		Busy(context.Context) ([]diagnose.Observation, error)
	}); ok {
		return b.Busy(ctx)
	}
	w, ok := lib.(Watcher)
	if !ok {
		return nil, ErrCannotWatch
	}
	return w.Playing(ctx)
}

// InstallSetting is one setting read from the environment at start. Value is
// what is in force; a secret's value is never put here, only whether it is set.
type InstallSetting struct {
	Env     string `json:"env"`
	Value   string `json:"value"`
	Default string `json:"default"`
	IsSet   bool   `json:"is_set"` // the environment named it; false = the default is in force
	Secret  bool   `json:"secret,omitempty"`
	About   string `json:"about"`
}

// withoutUserinfo is an address with any user:password part removed: a read
// token sees the settings, and a proxy login in the address is a credential.
func withoutUserinfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}

// settingsView never carries the key itself — only whether one is set.
func (s *Server) settingsView() map[string]any {
	_, u, key, src := s.cfg.Media.snapshot()
	inst := s.cfg.Installation
	if inst == nil {
		inst = []InstallSetting{}
	}
	shown := make([]InstallSetting, len(inst))
	for i, v := range inst {
		v.Value, v.Default = withoutUserinfo(v.Value), withoutUserinfo(v.Default)
		shown[i] = v
	}
	inst = shown
	kinds := s.cfg.Adapters
	if kinds == nil {
		kinds = mediaserver.Registry{}
	}
	// The connected kind's capabilities, so a client reads what this server
	// cannot tell (reports_hdr10plus) without matching kinds itself; null
	// when the kind is not one this build lists.
	_, caps := s.serverCaps()
	ms := map[string]any{
		"kind": s.cfg.Media.Kind(), "url": withoutUserinfo(u), "api_key_set": key != "", "source": src,
		"editable": s.cfg.Connect != nil, "capabilities": caps, "sessions_refused": false,
	}
	if s.cfg.Media.SessionsRefused() {
		ms["sessions_refused"], ms["sessions_refused_help"] = true, s.sessionsRefusedHelp(s.cfg.Media.Kind())
	}
	s.versionView(ms)
	return map[string]any{"media_server": ms, "media_server_kinds": kinds, "installation": inst}
}

// sessionsRefusedHelp is the sentence for a key the server refused its
// sessions read: the adapter's own when it has one.
func (s *Server) sessionsRefusedHelp(kind string) string {
	name, token := "the media server", "API key"
	if a, ok := s.cfg.Adapters.Lookup(kind); ok {
		if a.SessionsRefusedHelp != "" {
			return a.SessionsRefusedHelp
		}
		name = a.Name
		if a.TokenName != "" {
			token = a.TokenName
		}
	}
	return "This " + token + " cannot see what is playing on " + name + ". Use one made by an administrator of " + name + "."
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	// The version is asked now, so a server upgraded since it was last asked
	// reads right on the page.
	s.mediaVersion(r.Context())
	v := s.settingsView()
	warnings := []string{}
	// Only the owner hears that the owner token is weak: a read token
	// holder learns nothing that helps them guess it.
	if callerOf(r).is(roleOwner) && ShortOwnerToken(s.cfg.Token) {
		warnings = append(warnings, ShortOwnerTokenWarning)
	}
	v["warnings"] = warnings
	writeJSON(w, 200, v)
}

// MinOwnerTokenLen is the shortest PLAYDOCARR_API_TOKEN that is not warned about.
const MinOwnerTokenLen = 24

// ShortOwnerTokenWarning is the line Settings → System and the start log show
// for a shorter one. The token still works: existing installs keep running.
const ShortOwnerTokenWarning = "The owner token (PLAYDOCARR_API_TOKEN) is short; use 24 or more random characters"

// ShortOwnerToken says whether a set owner token is shorter than MinOwnerTokenLen.
func ShortOwnerToken(t string) bool { return t != "" && len(t) < MinOwnerTokenLen }

func (s *Server) putMediaServer(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Connect == nil {
		writeErr(w, 409, "not_editable", "this server takes its media-server connection from its environment only")
		return
	}
	var req struct {
		Kind   string `json:"kind"`
		URL    string `json:"url"`
		APIKey string `json:"api_key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with url and api_key")
		return
	}
	req.URL, req.APIKey = strings.TrimRight(strings.TrimSpace(req.URL), "/"), strings.TrimSpace(req.APIKey)
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	_, curURL, curKey, _ := s.cfg.Media.snapshot()
	curKind := s.cfg.Media.Kind()
	if req.Kind == "" {
		req.Kind = curKind
	}
	if s.cfg.Adapters != nil {
		if _, ok := s.cfg.Adapters.Lookup(req.Kind); !ok {
			writeErr(w, 400, "bad_kind", "kind must be one of: "+strings.Join(s.cfg.Adapters.Kinds(), ", "))
			return
		}
	}
	if req.URL == "" {
		req.URL = curURL
	}
	// An empty key means "keep the one you have" — but only for the same kind
	// of server: another server's key is never sent to a new one.
	if req.APIKey == "" && req.Kind == curKind {
		req.APIKey = curKey
	}
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeErr(w, 400, "bad_url", "the address must look like http://host:8096")
		return
	}
	if req.APIKey == "" {
		writeErr(w, 400, "no_api_key", "an API key is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	lib, name, err := s.cfg.Connect(ctx, req.Kind, req.URL, req.APIKey)
	if err != nil {
		// Nothing is saved or switched: the working connection stays as it was.
		s.logf("media server test %s at %s failed: %v", req.Kind, u.Redacted(), err)
		code, msg := connectFailed(s.cfg.Adapters, req.Kind, err)
		writeErr(w, 422, code, msg)
		return
	}
	if s.cfg.Settings != nil {
		if err := s.cfg.Settings.SetSettings(map[string]string{SettingMediaKind: req.Kind, SettingMediaURL: req.URL, SettingMediaKey: req.APIKey}); err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
	}
	// The key read the library; whether it also sees what is playing is asked
	// once more. A refusal warns and is shown — it never refuses the key: the
	// reports work without playback evidence.
	refused := false
	if ss, ok := lib.(mediaserver.Sessions); ok {
		sctx, scancel := context.WithTimeout(r.Context(), 10*time.Second)
		_, serr := ss.Sessions(sctx)
		scancel()
		if refused = mediaserver.KeyRefused(serr); refused {
			s.logf("media server test %s at %s: the key cannot read sessions: %v", req.Kind, u.Redacted(), serr)
		}
	}
	s.cfg.Media.Set(lib, req.Kind, req.URL, req.APIKey, SourceSaved)
	if refused {
		s.cfg.Media.markSessionsRefused()
	}
	s.mediaVersion(r.Context())
	out := s.settingsView()
	out["connected_to"] = name
	writeJSON(w, 200, out)
}

// connectFailed turns a failed connection test into the answer's code and a
// sentence that says which of three things went wrong: nothing answered at
// the address, the server refused the key, or what answered is not this kind
// of media server.
func connectFailed(reg mediaserver.Registry, kind string, err error) (code, msg string) {
	name, token := "media", "API key"
	if a, ok := reg.Lookup(kind); ok {
		name = a.Name
		if a.TokenName != "" {
			token = a.TokenName
		}
	}
	switch code = mediaserver.ConnectFailure(err); code {
	case mediaserver.FailUnreachable:
		return code, "could not reach the server at this address (" + transportCause(err.Error()) +
			"); check the address and port, and that this service can reach that machine"
	case mediaserver.FailKeyRefused:
		return code, "the server at this address refused this " + token + "; check it, or make a new one in " + name
	}
	why := "it did not answer as " + name + " does"
	var se *mediaserver.StatusError
	if errors.As(err, &se) {
		why = "it answered HTTP " + strconv.Itoa(se.Code) + " where " + name + " answers with its own details"
	}
	return code, "this does not look like a " + name + " server: " + why + "; check the address, the port and the kind of server"
}
