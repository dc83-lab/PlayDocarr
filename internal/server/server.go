// Package server is the HTTP API. It is the single source of truth: the web
// page, the CLI and the agent tools are clients of it and can do nothing it
// does not offer. No endpoint changes a media file's data: a fix writes a new
// copy, which takes its original's name only in a library whose owner chose
// replace.
package server

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/tools"
)

//go:embed ui openapi.yaml openapi-agent.yaml
var assets embed.FS

// agentOpenAPIPath serves the agent OpenAPI: the agent operations alone, for
// OpenAPI tool clients (Open WebUI's tool servers, n8n). It holds nothing
// private and is served to any caller.
const agentOpenAPIPath = "/api/v1/openapi-agent.yaml"

// Library is the media server as the API needs it.
type Library interface {
	Files(ctx context.Context) ([]diagnose.File, error)
}

type Report struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	// DeviceID and DeviceName are the named device the report was made for,
	// as it was named then; both absent for a report asked by profile_id.
	DeviceID   string            `json:"device_id,omitempty"`
	DeviceName string            `json:"device_name,omitempty"`
	Profile    diagnose.Profile  `json:"profile"`
	Summary    diagnose.Summary  `json:"summary"`
	Results    []diagnose.Result `json:"results"`
	// ConnectionNotes are the Radarr or Sonarr instances this library read
	// could not use; absent when every connection answered or none is set.
	ConnectionNotes []ConnectionNote `json:"connection_notes,omitempty"`
}

type Config struct {
	Library      Library
	Profiles     []diagnose.Profile
	LibraryRoots []string // the only directories the filesystem probe may be pointed at
	ScratchDir   string   // where file analysis and fixes keep temporary files; "" = not said
	Token        string   // owner token (PLAYDOCARR_API_TOKEN); empty = no credential acts as owner "local", unless LoginRequired
	// LoginRequired is set when the service listens beyond loopback: a request
	// with no credential is then refused even without Token, and the first
	// visit makes the owner account, or signs in with the one-time setup code
	// (IssueSetupCode).
	LoginRequired bool
	// OpenSetup (PLAYDOCARR_ACCOUNT_SETUP=on) opens the first-visit set-up at this
	// start even though an owner credential exists: the way back in after a
	// forgotten password, for whoever controls the service's settings.
	OpenSetup    bool
	Accounts     AccountStore                     // the owner account (name and password); nil = none
	Tokens       TokenStore                       // named tokens with roles; nil = none
	Audit        AuditStore                       // the audit journal of writes and refusals; nil = not kept
	Logf         func(format string, args ...any) // nil = nothing is logged
	Version      string
	Reports      ReportStore // nil = keep the last few in memory (tests, a quick try-out)
	Observed     Observed    // nil = no playback evidence; reports are forecasts only
	Media        *Media      // nil = a fixed connection built from Library
	Connect      Connect     // nil = the connection cannot be changed through the API
	Settings     SettingsStore
	Analysis     Analyser             // nil = no file analysis; profile 7 files stay "needs analysis"
	Fixes        Fixer                // nil = no fixes; the server only reports
	Plans        *plans.Service       // plans and decisions; nil = none (their endpoints answer 503)
	Journal      JournalReader        // the placement journal, read-only; nil = its endpoint answers 503
	PurgeRuns    PurgeRunStore        // retention purge run summaries; nil = not kept, last_run is null
	Tools        []tools.Status       // the media tools found at start-up, for /health
	Installation []InstallSetting     // environment settings in force, shown read-only in Settings
	Adapters     mediaserver.Registry // media-server kinds this build can connect to; nil = not listed
	Players      PlayersStore         // nil = onboarding records are not kept
	Devices      DeviceStore          // named devices; nil = none are kept
	Captures     CaptureStore         // nil = no capture windows; their endpoints answer 503
	Notifier     *Notifier            // nil = no notifications; their endpoints answer 503
	Prefs        PrefsStore           // work, placement and forecast settings; nil = kept in memory
	ForecastEnv  string               // PLAYDOCARR_FORECAST: "on" or "off" fixes the forecast switch; "" = the stored setting decides
	ForecastGap  time.Duration        // least time between two questions; 0 = DefaultForecastEvery
	// AllowUntestedServer: fixes run against a media-server version this
	// release was not tested with (EnvAllowUntestedServer=on).
	AllowUntestedServer bool
	Forecasts           ForecastStore     // nil = no answers are kept, so nothing is asked
	SubtitlePicks       SubtitlePickStore // nil = no subtitle track can be picked; its endpoints answer 503
	Now                 func() time.Time  // nil = time.Now; tests set the clock of the work window
	ProbeFS             ProbeFunc         // nil = fsops.Probe; tests pass a fake filesystem answer
	SecretValues        []string          // the secret environment values: never served, only redacted from diagnostics text

	// Disk reads the filesystem of a path, for the consent card; nil = fix.DiskOf.
	Disk func(path string) (fix.Disk, error)
}

// Observed is the record of how files were actually delivered to devices.
type Observed interface {
	SaveObservation(diagnose.Observation) error
	Observations() ([]diagnose.Observation, error)
}

// Watcher is a media server that can say what is playing right now.
type Watcher interface {
	Playing(ctx context.Context) ([]diagnose.Observation, error)
}

// SessionSource gives one look at the media server's open sessions.
type SessionSource interface {
	Sessions(ctx context.Context) (mediaserver.Snapshot, error)
}

// ProfileSink keeps the device profiles apps reported (onboarding, rule 6).
type ProfileSink interface {
	SaveClientProfile(players.ClientProfile) error
}

// staleMarker marks the device reports bound to a player stale once another
// version of its app was seen.
type staleMarker interface {
	MarkProfilesStale(playerID, version string, seen time.Time) error
}

// Watch records what is being played, and the device profiles the connected
// apps reported, until ctx ends. It only reads from the media server. Errors
// go to the caller's logger, never fatal. After each pass that reached the
// media server, seen (nil = none) gets what is playing now; it must return
// at once (Server.PlaybackSeen does).
func Watch(ctx context.Context, w SessionSource, o Observed, every time.Duration, logf func(string, ...any),
	seen func([]diagnose.Observation)) {
	t := time.NewTicker(every)
	defer t.Stop()
	failing := false
	sink, _ := o.(ProfileSink)
	marker, _ := o.(staleMarker)
	for {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		snap, err := w.Sessions(c)
		cancel()
		if err != nil && !failing {
			logf("watch: %v", err)
		}
		failing = err != nil
		for _, x := range snap.Playing {
			if err := o.SaveObservation(x); err != nil {
				logf("watch: store: %v", err)
			}
			if marker != nil && x.ClientVersion != "" {
				if err := marker.MarkProfilesStale(players.ID(x.DeviceID, x.Client), x.ClientVersion, x.LastSeen); err != nil {
					logf("watch: mark profile: %v", err)
				}
			}
		}
		if err == nil && seen != nil {
			seen(snap.Playing)
		}
		if sink != nil {
			now := mediaserver.Now()
			for _, rp := range snap.Profiles {
				cp, ok := players.NewClientProfile(rp.DeviceID, rp.Device, rp.Client, rp.ClientVersion, rp.Profile, now)
				if !ok {
					continue
				}
				if err := sink.SaveClientProfile(cp); err != nil {
					logf("watch: store profile: %v", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// observedFor is the recorded playback that speaks in a report for profile p
// made for device dev (nil = none). A device with players bound hears only
// those players: two boxes can run the same app, and what one box did says
// nothing about the other. Otherwise the profile's app counts, except a
// player bound to another device.
func (s *Server) observedFor(p diagnose.Profile, dev *store.Device) ([]diagnose.Observation, error) {
	if s.cfg.Observed == nil {
		return nil, nil
	}
	all, err := s.cfg.Observed.Observations()
	if err != nil {
		return nil, err
	}
	counts, err := s.reportHears(p, dev)
	if err != nil {
		return nil, err
	}
	var out []diagnose.Observation
	for _, o := range all {
		if counts(o) {
			out = append(out, o)
		}
	}
	return out, nil
}

// reportHears says which playback a report for profile p and device dev
// takes as evidence (see observedFor). A player is about p when the owner
// accepted p for it, or, with no profile accepted, when p covers its app.
func (s *Server) reportHears(p diagnose.Profile, dev *store.Device) (func(diagnose.Observation) bool, error) {
	accepted := map[string]string{} // player id → the profile the owner accepted for it
	if s.cfg.Players != nil {
		ps, err := s.playerList()
		if err != nil {
			return nil, err
		}
		for _, pl := range ps {
			accepted[pl.ID] = pl.ProfileID
		}
	}
	about := func(id string, o diagnose.Observation) bool {
		if a := accepted[id]; a != "" {
			return a == p.ID
		}
		return p.Describes(o)
	}
	heard, err := s.playersHeard(dev)
	if err != nil {
		return nil, err
	}
	return func(o diagnose.Observation) bool {
		id := players.ID(o.DeviceID, o.Client)
		return heard(id) && about(id, o)
	}, nil
}

// playersHeard says, by player id, which players a report for device dev
// (nil = none) may take evidence from — playback and forecasts alike. A
// device with players bound hears only those players. Otherwise every player
// may speak except one bound to another device; whether it speaks about the
// report's profile is the caller's question.
func (s *Server) playersHeard(dev *store.Device) (func(playerID string) bool, error) {
	if dev != nil && len(dev.PlayerIDs) > 0 {
		mine := map[string]bool{}
		for _, id := range dev.PlayerIDs {
			mine[id] = true
		}
		return func(id string) bool { return mine[id] }, nil
	}
	elsewhere := map[string]bool{}
	if s.cfg.Devices != nil {
		ds, err := s.cfg.Devices.Devices()
		if err != nil {
			return nil, err
		}
		for _, d := range ds {
			if dev != nil && d.ID == dev.ID {
				continue
			}
			for _, id := range d.PlayerIDs {
				elsewhere[id] = true
			}
		}
	}
	return func(id string) bool { return !elsewhere[id] }, nil
}

// reportDevice is the device a stored report was made for: nil when it names
// none, no device store is kept, or the device has since been removed.
func (s *Server) reportDevice(rep *Report) (*store.Device, error) {
	if rep.DeviceID == "" || s.cfg.Devices == nil {
		return nil, nil
	}
	d, err := s.cfg.Devices.Device(rep.DeviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// allObservations is every recorded playback, newest first; none without a store.
func (s *Server) allObservations() ([]diagnose.Observation, error) {
	if s.cfg.Observed == nil {
		return nil, nil
	}
	return s.cfg.Observed.Observations()
}

func (s *Server) observations(w http.ResponseWriter, r *http.Request) {
	var all []diagnose.Observation
	if s.cfg.Observed != nil {
		var err error
		if all, err = s.cfg.Observed.Observations(); err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
	}
	if all == nil {
		all = []diagnose.Observation{}
	}
	writeJSON(w, 200, map[string]any{"watching": s.cfg.Observed != nil, "observations": all})
}

// ReportStore keeps reports across restarts.
type ReportStore interface {
	SaveReport(Report) error
	Report(id string) (*Report, error) // nil, nil when there is no such report
	Reports(limit int) ([]ReportSummary, error)
}

type ReportSummary struct {
	ID         string           `json:"id"`
	CreatedAt  time.Time        `json:"created_at"`
	ProfileID  string           `json:"profile_id"`
	DeviceID   string           `json:"device_id,omitempty"`
	DeviceName string           `json:"device_name,omitempty"`
	Summary    diagnose.Summary `json:"summary"`
}

type memReports struct {
	mu      sync.Mutex
	reports map[string]*Report
	order   []string
}

func (m *memReports) SaveReport(r Report) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reports[r.ID] = &r
	m.order = append(m.order, r.ID)
	if len(m.order) > 20 {
		delete(m.reports, m.order[0])
		m.order = m.order[1:]
	}
	return nil
}

func (m *memReports) Report(id string) (*Report, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reports[id], nil
}

func (m *memReports) Reports(limit int) ([]ReportSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []ReportSummary{}
	for i := len(m.order) - 1; i >= 0 && len(out) < limit; i-- {
		r := m.reports[m.order[i]]
		out = append(out, ReportSummary{ID: r.ID, CreatedAt: r.CreatedAt, ProfileID: r.Profile.ID,
			DeviceID: r.DeviceID, DeviceName: r.DeviceName, Summary: r.Summary})
	}
	return out, nil
}

type Server struct {
	cfg     Config
	prefsMu sync.Mutex // one read-merge-write of the work or placement settings at a time

	connChecks connChecks     // the last check of each Radarr, Sonarr and qBittorrent connection
	arrIndex   arrIndexHolder // which library file each Radarr or Sonarr manages (arrindex.go)
	arrHTTP    *http.Client   // the client Radarr and Sonarr are read with; nil = one with arr.DefaultTimeout
	seedState  seedingState   // the qBittorrent client and hint cache the seeding question uses
	arrHints   arrHints       // the *arr "On Import" hints: the last per instance, the re-read they wait for
	// arrRescanWait bounds the wait for a rescan command; zero = two minutes.
	arrRescanWait arr.RescanWait

	probeMu sync.Mutex           // one filesystem probe at a time; guards probes
	probes  map[string]RootProbe // this run's latest probe per cleaned root

	captureMu     sync.Mutex                  // one read-change-write of a capture window at a time
	capturePollMu sync.Mutex                  // one look at the log folder at a time; taken before captureMu
	captureRead   map[string]captureCandidate // uploads already read in the open window; guarded by capturePollMu

	answer       answerRunner // what a yes to "replace the files" starts by itself (answerrun.go)
	torrentLooks sync.Map     // library root → torrentLook (replaceanswer.go)

	forecast         forecastRunner
	forecastSaved    atomic.Bool // the stored forecast switch (forecastsetting.go)
	forecastAnswered atomic.Bool // whether a person has ever set it

	listing    listing
	canaryPlay canaryPlay  // canaries passed from observed playback
	sess       sessions    // signed-in browsers and the waiting setup code
	signIns    signInLimit // failed sign-ins per client address
	started    time.Time   // when New made this server: the diagnostics' uptime
}

func New(cfg Config) *Server {
	if cfg.Reports == nil {
		cfg.Reports = &memReports{reports: map[string]*Report{}}
	}
	if cfg.Prefs == nil {
		cfg.Prefs = &memPrefs{m: map[string]string{}}
	}
	if cfg.Media == nil {
		cfg.Media = &Media{}
		if cfg.Library != nil {
			cfg.Media.Set(cfg.Library, "", "", "", SourceEnvironment)
		}
	}
	if cfg.ForecastGap <= 0 {
		cfg.ForecastGap = DefaultForecastEvery
	}
	s := &Server{cfg: cfg, started: time.Now()}
	s.forecast.wake = make(chan struct{}, 1)
	s.loadForecastSetting()
	s.startConsentCard()
	// Every read of a stored report goes through the one remux gate.
	s.cfg.Reports = offeredReports{ReportStore: cfg.Reports, s: s}
	return s
}

func (s *Server) Handler() http.Handler {
	mux, routes := s.routes()
	registered := make(map[string]bool, len(routes))
	for _, rt := range routes {
		registered[rt.Pattern] = true
	}
	var api http.Handler
	// POST /mcp sits outside /api/: it identifies its caller itself (a bearer
	// agent token only) and sends each tool call back through api, the whole
	// chain, as a request to the tool's agent operation. Every other method is
	// registered too, so that it is answered 405 here rather than by the page.
	mcp := s.mcpHandler(proxyHandler{&api})
	for _, m := range []string{"POST", "GET", "DELETE", "PUT", "PATCH", "OPTIONS"} {
		mux.Handle(m+" "+mcpPath, mcp)
	}
	api = s.guard(mux, func(r *http.Request) string {
		if _, p := mux.Handler(r); registered[p] {
			return p
		}
		return "" // no API route serves it (404, 405): recorded without one
	})
	return api
}

// proxyHandler serves through a handler set after it was made.
type proxyHandler struct{ h *http.Handler }

func (p proxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) { (*p.h).ServeHTTP(w, r) }

// routes builds the mux. Every API route goes through rt.handle with the
// least role it needs (read < agent < owner); the policy is design
// product-surface-v1 §7: read = every GET except the token and audit routes,
// agent = the agent operations under /api/v1/agent/ (agent.go; an agent
// token reaches nothing else), owner = everything else.
func (s *Server) routes() (*http.ServeMux, []route) {
	mux := http.NewServeMux()
	rt := &router{mux: mux}
	for _, op := range s.agentOps() {
		rt.handle(op.Method+" "+agentPrefix+op.Path, roleAgent, op.handler)
	}
	rt.handle("GET /api/v1/health", roleOpen, s.health)
	rt.handle("GET /api/v1/whoami", roleRead, s.whoami)                    // any identified caller: owner, agent or read
	rt.handle("GET /api/v1/session", roleOpen, s.getSession)               // whether and how the page is signed in
	rt.handle("POST /api/v1/session", roleOpen, s.createSession)           // sign in: account name and password, setup code or a token, in the body; or make the account
	rt.handle("DELETE /api/v1/session", roleOpen, s.deleteSession)         // log out
	rt.handle("PUT /api/v1/account/password", roleOwner, s.changePassword) // set the owner account's password
	rt.handle("GET /api/v1/profiles", roleRead, s.profiles)
	rt.handle("POST /api/v1/reports", roleOwner, s.createReport)
	rt.handle("GET /api/v1/reports", roleRead, s.listReports)
	rt.handle("GET /api/v1/reports/{id}", roleRead, s.getReport)
	rt.handle("POST /api/v1/filesystem-probes", roleOwner, s.probe)
	rt.handle("GET /api/v1/filesystem-probes", roleRead, s.listProbes)
	rt.handle("GET /api/v1/observations", roleRead, s.observations)
	rt.handle("GET /api/v1/settings", roleRead, s.getSettings)
	rt.handle("PUT /api/v1/settings/media-server", roleOwner, s.putMediaServer)
	rt.handle("GET /api/v1/settings/connections", roleRead, s.getConnections)
	rt.handle("PUT /api/v1/settings/connections", roleOwner, s.putConnections) // Radarr, Sonarr, qBittorrent; agents never write settings
	rt.handle("POST "+webhookPath("{instance}"), roleOpen, s.arrWebhook)       // the *arr's On Import: its own Basic password, a hint only
	rt.handle("POST /api/v1/analyses", roleOwner, s.queueAnalyses)
	rt.handle("GET /api/v1/analyses", roleRead, s.listAnalyses)
	rt.handle("DELETE /api/v1/analyses/queue", roleOwner, s.clearAnalysisQueue)
	rt.handle("POST /api/v1/fixes", roleOwner, s.queueFixes) // the direct queue; agents go through plans
	rt.handle("GET /api/v1/fixes", roleRead, s.listFixes)
	rt.handle("GET /api/v1/fixes/preview", roleRead, s.previewFix)
	rt.handle("POST /api/v1/fixes/{id}/confirm", roleOwner, s.confirmFix)    // the canary check is a person's
	rt.handle("POST /api/v1/fixes/{id}/reject", roleOwner, s.rejectFix)      // the canary stop: its batch; a kind test holds its kind
	rt.handle("POST /api/v1/fixes/{id}/undo", roleOwner, s.undoFix)          // one fix; there is no undo-all
	rt.handle("POST /api/v1/fixes/{id}/problem", roleOwner, s.reportProblem) // "something was wrong": a person's word
	// A person closes one such complaint; agents get no tool for it.
	rt.handle("POST /api/v1/fixes/{id}/complaints/{complaint}/dismiss", roleOwner, s.dismissComplaint)
	rt.handle("GET /api/v1/first-fix", roleRead, s.getFirstFix)    // the consent card: the test films against the free space
	rt.handle("POST /api/v1/first-fix", roleOwner, s.postFirstFix) // accept it: consent and exactly those films, a person's
	rt.handle("POST /api/v1/plans", roleOwner, s.createPlan)
	rt.handle("GET /api/v1/plans", roleRead, s.listPlans)
	rt.handle("GET /api/v1/plans/{id}", roleRead, s.getPlan)
	rt.handle("POST /api/v1/plans/{id}/approve", roleOwner, s.approvePlan)
	rt.handle("POST /api/v1/plans/{id}/approve-lossy", roleOwner, s.approveLossyPlan)
	rt.handle("POST /api/v1/plans/{id}/reject", roleOwner, s.rejectPlan)
	rt.handle("POST /api/v1/plans/{id}/cancel", roleOwner, s.cancelPlan)
	rt.handle("POST /api/v1/plans/{id}/test-item", roleOwner, s.swapTestItem) // which film tests a kind: a person's choice
	rt.handle("POST /api/v1/plans/{id}/release-untested", roleOwner, s.releaseUntested)
	rt.handle("GET /api/v1/decisions", roleRead, s.listDecisions)
	rt.handle("GET /api/v1/decisions/{id}", roleRead, s.getDecision)
	rt.handle("POST /api/v1/decisions/{id}/resolve", roleOwner, s.resolveDecision)
	rt.handle("DELETE /api/v1/fixes/queue", roleOwner, s.clearFixQueue)
	rt.handle("GET /api/v1/journal", roleRead, s.listJournal)
	rt.handle("GET /api/v1/purge", roleRead, s.getPurge)                              // always a dry run
	rt.handle("POST /api/v1/purge/runs", roleOwner, s.startPurge)                     // a person's run; nothing schedules one
	rt.handle("GET /api/v1/originals", roleOwner, s.getOriginals)                     // deleting an original is a person's; agents read nothing here
	rt.handle("POST /api/v1/originals", roleOwner, s.deleteOriginals)                 // every eligible film, with the list's token
	rt.handle("POST /api/v1/fixes/{id}/delete-original", roleOwner, s.deleteOriginal) // one film, with its token
	rt.handle("GET /api/v1/seeding", roleRead, s.getSeeding)                          // copies waiting for seeding to end; a torrent name only for the owner
	rt.handle("GET /api/v1/devices", roleRead, s.listDevices)
	rt.handle("GET /api/v1/devices/{id}", roleRead, s.getDevice)
	rt.handle("POST /api/v1/devices", roleOwner, s.createDevice) // agents only read devices in v1
	rt.handle("PUT /api/v1/devices/{id}", roleOwner, s.updateDevice)
	rt.handle("DELETE /api/v1/devices/{id}", roleOwner, s.deleteDevice)
	rt.handle("GET /api/v1/devices/{id}/fix-kinds", roleRead, s.getDeviceKinds)
	rt.handle("DELETE /api/v1/devices/{id}/fix-kinds/{kindID}", roleOwner, s.clearDeviceKind) // a person forgets; agents only read
	rt.handle("GET /api/v1/players", roleRead, s.listPlayers)
	rt.handle("GET /api/v1/players/known", roleRead, s.listKnownPlayers) // the media server's own device list, read only
	rt.handle("PUT /api/v1/players/{id}", roleOwner, s.putPlayer)
	rt.handle("GET /api/v1/players/{id}/profiles", roleRead, s.playerProfile)
	rt.handle("POST /api/v1/players/{id}/profile-capture", roleOwner, s.openCapture)
	rt.handle("GET /api/v1/players/{id}/profile-capture", roleRead, s.getCapture)
	rt.handle("DELETE /api/v1/players/{id}/profile-capture", roleOwner, s.cancelCapture)
	rt.handle("POST /api/v1/players/{id}/profile-capture/confirm", roleOwner, s.confirmCapture)
	rt.handle("GET /api/v1/forecast/status", roleRead, s.forecastStatus)
	rt.handle("GET /api/v1/symptoms", roleRead, s.listSymptoms)
	rt.handle("POST /api/v1/symptoms", roleOwner, s.createSymptom)
	rt.handle("GET /api/v1/settings/notifications", roleRead, s.getNotificationSettings)
	rt.handle("PUT /api/v1/settings/notifications", roleOwner, s.putNotificationSettings)
	rt.handle("GET /api/v1/settings/work", roleRead, s.getWorkSettings)
	rt.handle("PUT /api/v1/settings/work", roleOwner, s.putWorkSettings)
	rt.handle("GET /api/v1/settings/placement", roleRead, s.getPlacementSettings)
	rt.handle("PUT /api/v1/settings/placement/{root}", roleOwner, s.putPlacementSettings)
	rt.handle("GET /api/v1/settings/replace", roleRead, s.getReplaceAnswer)
	rt.handle("PUT /api/v1/settings/replace", roleOwner, s.putReplaceAnswer)  // the one yes or no, a person's
	rt.handle("POST /api/v1/settings/replace/run", roleOwner, s.resumeAnswer) // goes on after a Stop, a person's
	rt.handle("GET /api/v1/settings/replace/run", roleRead, s.getAnswerRun)   // where the service stands after a yes
	rt.handle("GET /api/v1/settings/originals", roleRead, s.getOriginalsSettings)
	rt.handle("GET /api/v1/settings/originals/{root}", roleRead, s.getOriginalsSetting)
	rt.handle("GET /api/v1/settings/originals/{root}/seeding", roleRead, s.getOriginalsSeeding)
	rt.handle("PUT /api/v1/settings/originals/{root}", roleOwner, s.putOriginalsSetting) // the consent to delete is a person's
	rt.handle("GET /api/v1/settings/agents", roleOwner, s.getAgentSettings)              // which browser Origins may call /mcp
	rt.handle("PUT /api/v1/settings/agents", roleOwner, s.putAgentSettings)
	rt.handle("GET /api/v1/settings/forecast", roleRead, s.getForecastSettings)
	rt.handle("PUT /api/v1/settings/forecast", roleOwner, s.putForecastSettings)
	rt.handle("PUT /api/v1/settings/subtitle-tracks/{id}", roleOwner, s.putSubtitlePick) // which track a person turns on in one film
	rt.handle("DELETE /api/v1/settings/subtitle-tracks/{id}", roleOwner, s.clearSubtitlePick)
	rt.handle("GET /api/v1/settings/sharing", roleRead, s.getShareSettings)
	rt.handle("PUT /api/v1/settings/sharing", roleOwner, s.putShareSettings) // preparing shareable results is a person's yes
	rt.handle("GET /api/v1/share/status", roleRead, s.getShareStatus)
	rt.handle("GET /api/v1/share/report", roleRead, s.getShareReport) // built by allow-list; the person posts it themself
	rt.handle("POST /api/v1/share/seen", roleOwner, s.postShareSeen)
	rt.handle("POST /api/v1/notifications/test", roleOwner, s.testNotification)
	rt.handle("POST /api/v1/notifications/telegram/pairing-code", roleOwner, s.telegramPairingCode)
	rt.handle("GET /api/v1/notifications/telegram/chats", roleRead, s.telegramChats)
	rt.handle("DELETE /api/v1/notifications/telegram/chats/{id}", roleOwner, s.deleteTelegramChat)
	rt.handle("GET /api/v1/audit", roleOwner, s.listAudit)
	rt.handle("GET /api/v1/diagnostics", roleOwner, s.getDiagnostics) // one redacted file for a problem report: a person's
	rt.handle("GET /api/v1/tokens", roleOwner, s.listTokens)
	rt.handle("POST /api/v1/tokens", roleOwner, s.createToken)
	rt.handle("DELETE /api/v1/tokens/{id}", roleOwner, s.revokeToken)
	rt.handle("GET /api/v1/openapi.yaml", roleRead, serveAsset("openapi.yaml"))
	rt.handle("GET "+agentOpenAPIPath, roleOpen, serveAsset("openapi-agent.yaml"))
	ui, _ := fs.Sub(assets, "ui")
	mux.Handle("GET /", http.FileServerFS(ui)) // the page itself; it reaches nothing but through the API
	return mux, rt.routes
}

// crossSiteWrite reports a browser request from another site that would
// change something. It is checked only without a token (loopback): there any
// web page the person opens could otherwise post to the API — start a fix, an
// undo or a purge; with a token such a request lacks it and gets 401. The
// browser's own Sec-Fetch-Site says where a request came from; where it does
// not send it (plain HTTP to a non-local name, older browsers) Origin's host
// name is compared, port aside, with the host asked for and a proxy's
// X-Forwarded-Host. Clients that are not browsers (the CLI, agents, webhooks)
// send neither and pass.
func crossSiteWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return true
	case "same-origin", "none":
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return true
	}
	fwd, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Host"), ",")
	for _, h := range []string{r.Host, strings.TrimSpace(fwd)} {
		if h != "" && strings.EqualFold(u.Hostname(), hostOnly(h)) {
			return false
		}
	}
	return true
}

// hostOnly is a Host header's name without its port.
func hostOnly(h string) string {
	if u, err := url.Parse("//" + h); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return h
}

// writeJSON writes one answer. An error answer's "message" is what a person
// reads: it passes through clientMessage (no Go package prefixes, no raw
// transport text), and the full text goes to the log when it changed.
func writeJSON(w http.ResponseWriter, code int, v any) {
	if code >= 400 {
		if orig, changed := cleanErrorBody(v); changed {
			logErrorAnswer(w, code, v, orig)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// serveAsset answers one embedded YAML document.
func serveAsset(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, _ := assets.ReadFile(name)
		w.Header().Set("Content-Type", "application/yaml")
		w.Write(b)
	}
}

func writeErr(w http.ResponseWriter, code int, kind, msg string) {
	writeJSON(w, code, map[string]string{"error": kind, "message": msg})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	mode := "report-only"
	if s.writesEnabled() {
		mode = "keep-both" // also where a library replaces originals; fixes.replace_enabled tells
	}
	writeJSON(w, 200, map[string]any{"status": "ok", "version": s.cfg.Version, "mode": mode,
		"writes_enabled": s.writesEnabled(), "tools": s.healthTools(), "analysis": s.healthAnalysis(),
		"fixes": s.healthFixes(),
		// The key reads the library but the server refuses it what is playing
		// (a Plex server's own token): playback is not watched until it changes.
		"media_server": map[string]any{"sessions_refused": s.cfg.Media.SessionsRefused()}})
}

// profiles lists the whole catalogue (a device may stay bound to a profile of
// another server kind) and which of it is offered for the connected server.
func (s *Server) profiles(w http.ResponseWriter, r *http.Request) {
	offered := []string{}
	for _, p := range s.offeredProfiles() {
		offered = append(offered, p.ID)
	}
	writeJSON(w, 200, map[string]any{"profiles": s.cfg.Profiles, "offered": offered,
		"media_server_kind": s.cfg.Media.Kind(), "setups": diagnose.Setups(s.cfg.Profiles)})
}

// offeredProfiles is the part of the catalogue whose app talks to the kind of
// media server connected; a profile that names no server is always in it.
func (s *Server) offeredProfiles() []diagnose.Profile {
	kind := s.cfg.Media.Kind()
	out := make([]diagnose.Profile, 0, len(s.cfg.Profiles))
	for _, p := range s.cfg.Profiles {
		if p.OfferedFor(kind) {
			out = append(out, p)
		}
	}
	return out
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// createReport diagnoses the library for one device: by profile_id, by
// device_id, or for the default device when neither is sent.
func (s *Server) createReport(w http.ResponseWriter, r *http.Request) {
	prof, dev, ok := s.reportTarget(w, r)
	if !ok {
		return
	}
	rep, err := s.makeReport(r.Context(), prof, dev)
	var me mediaError
	switch {
	case errors.Is(err, ErrNoMediaServer):
		writeErr(w, 503, "no_media_server", "no media server is configured — add its address and API key in Settings")
	case errors.As(err, &me):
		writeErr(w, 502, "media_server_error", err.Error())
	case err != nil:
		writeErr(w, 500, "store_error", err.Error())
	default:
		writeJSON(w, 201, served(rep))
	}
}

// makeReport diagnoses the library for one profile (and the device it is
// for, nil = none), stores the report and tells whoever listens. A failure
// of the media server is a mediaError (ErrNoMediaServer when none is set),
// any other one the local store's.
func (s *Server) makeReport(ctx context.Context, prof *diagnose.Profile, dev *store.Device) (Report, error) {
	return s.makeReportTelling(ctx, prof, dev, s.notifyReport)
}

// makeReportTelling is makeReport with its own way of telling the report:
// the import hint tells only the files just imported.
func (s *Server) makeReportTelling(ctx context.Context, prof *diagnose.Profile, dev *store.Device, tell func(Report)) (Report, error) {
	files, err := s.cfg.Media.Files(ctx)
	if errors.Is(err, ErrNoMediaServer) {
		return Report{}, err
	}
	if err != nil {
		return Report{}, mediaError{err}
	}
	notes := s.readArr(ctx) // never fails the report: an *arr that does not answer is a note
	obs, err := s.observedFor(*prof, dev)
	if err != nil {
		return Report{}, err
	}
	// Read once: the switch may be turned while the report is being made.
	forecastOn := s.forecastsApply()
	// Every report keeps each file's mtime, part of each forecast's key: a
	// report made with forecasts off is asked about once they are turned on.
	s.stampMTimes(files)
	markGivenPaths(files)                  // the report keeps that a path was given, never the path
	markOwnSidecars(files, s.fixRecords()) // an SRT this service made stands in for its track
	res := diagnose.DiagnoseAll(files, *prof)
	var fc []diagnose.Forecast
	if forecastOn {
		if fc, err = s.reportForecasts(ctx, *prof, dev); err != nil {
			return Report{}, mediaError{err}
		}
		diagnose.ApplyForecasts(res, fc)
	}
	diagnose.ApplyObservations(res, obs) // what was seen has the last word
	if s.cfg.Analysis != nil {
		// A file the analysis has read gets its settled remedy. Reports built
		// earlier are not rewritten; this one is new.
		diagnose.ApplyAnalyses(res, s.analysedLookup)
	}
	// A transcode over a streaming limit is a setting, advised beside the rest.
	diagnose.ApplyPlayerSettings(res, fc, obs, prof.MaxBitrateSetting())
	if forecastOn {
		diagnose.RequireEvidence(res)
		diagnose.ExplainEvidence(res, *prof, fc, obs)
	}
	sum := diagnose.Summarize(res)
	rep := Report{ID: newID(), CreatedAt: time.Now().UTC(), Profile: *prof, Summary: sum, Results: res,
		ConnectionNotes: notes}
	if dev != nil {
		rep.DeviceID, rep.DeviceName = dev.ID, dev.Name
	}
	if err := s.cfg.Reports.SaveReport(rep); err != nil {
		return Report{}, err
	}
	s.dropOutdatedPicks(res) // a file that changed is another file: its pick goes
	// Stored as the rules found it; served, told and used as the server reads
	// every report.
	rep = s.settled(rep)
	tell(rep)
	s.TestsListed() // a test copy this scan lists asks its question now
	return rep, nil
}

func (s *Server) listReports(w http.ResponseWriter, r *http.Request) {
	rows, err := s.cfg.Reports.Reports(50)
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	if rows == nil {
		rows = []ReportSummary{}
	}
	writeJSON(w, 200, map[string]any{"reports": rows})
}

// servedResult is a report row as the API serves it: the stored result and
// the route the server chooses for the file (diagnose.Choose), computed on
// the way out and never stored, so a report saved before choices existed is
// served with them too.
type servedResult struct {
	diagnose.Result
	Choice diagnose.Choice `json:"choice"`
}

// servedReport is a report as the API serves it: every row with its choice.
type servedReport struct {
	Report
	Results []servedResult `json:"results"`
}

// served copies a report for the response and sets every row's choice.
func served(rep Report) servedReport {
	out := servedReport{Report: rep, Results: make([]servedResult, len(rep.Results))}
	for i, x := range rep.Results {
		out.Results[i] = servedResult{Result: x, Choice: diagnose.Choose(x)}
	}
	return out
}

func (s *Server) getReport(w http.ResponseWriter, r *http.Request) {
	rep, err := s.cfg.Reports.Report(r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	if rep == nil {
		writeErr(w, 404, "not_found", "no such report")
		return
	}
	writeJSON(w, 200, served(*rep))
}
