package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// The background forecast runner (decisions 2026-11-21-onboarding rules 5 and
// 7, 2026-11-30-device-profile-source-on-jellyfin-12): it asks the media
// server's dry run how the newest report's files would play on each
// forecast-ready player. Off unless turned on in Settings or by PLAYDOCARR_FORECAST
// (forecastsetting.go); then only inside the work window, never while a fix
// runs, one question at a time.

const (
	EnvForecast      = "PLAYDOCARR_FORECAST"
	EnvForecastEvery = "PLAYDOCARR_FORECAST_EVERY"

	DefaultForecastEvery = 5 * time.Second
	minForecastEvery     = time.Second

	forecastIdle    = time.Minute      // between looks while there is nothing to ask
	forecastTimeout = 30 * time.Second // one question, admission read included
	// A refused or failed file is left alone until the next night.
	forecastRetry = 20 * time.Hour
	// How long copyFront's answer is reused under one report: a fix that
	// finishes or is undone changes the front within this; a newer report (a
	// copy listed by a scan) is worked out again on the next step.
	forecastFrontEvery = time.Minute
)

// ForecastStore keeps the media server's answers.
type ForecastStore interface {
	SaveForecast(diagnose.Forecast) error
	Forecasts() ([]diagnose.Forecast, error)
}

// ForecastEnv reads the forecast switches: fixed is "on" or "off" as the
// environment sets it, "" when it does not and the stored setting decides. A
// value it does not know is an error: "on" must never be guessed.
func ForecastEnv(getenv func(string) string) (fixed string, every time.Duration, err error) {
	switch fixed = getenv(EnvForecast); fixed {
	case "", forecastEnvOn, forecastEnvOff:
	default:
		return "", 0, fmt.Errorf("%s=%s: must be on or off", EnvForecast, fixed)
	}
	every = DefaultForecastEvery
	if v := getenv(EnvForecastEvery); v != "" {
		if every, err = time.ParseDuration(v); err != nil || every < minForecastEvery {
			return "", 0, fmt.Errorf("%s=%s: must be a time of at least 1s, such as 5s", EnvForecastEvery, v)
		}
	}
	return fixed, every, nil
}

// forecastTarget is one player that may be asked about now, with everything
// but the file that makes up an answer's key.
type forecastTarget struct {
	profile json.RawMessage
	bitrate int64
	key     diagnose.ForecastKey // the file's part (fileless) empty

	player   players.Player
	reported time.Time // when the player's device report was bound
}

// keyFor is the key of the question about f: the file's part comes from the
// report's file, whose MTime is the service's own stat (stampMTimes).
func (t forecastTarget) keyFor(f diagnose.File) diagnose.ForecastKey {
	k := t.key
	k.ItemID, k.SourceID, k.FileSize, k.FileMTime = f.ItemID, f.SourceID, f.Size, f.MTime
	return k
}

// fileless is k without the file's part: what the player, its profile and
// versions make of the key.
func fileless(k diagnose.ForecastKey) diagnose.ForecastKey {
	k.ItemID, k.SourceID, k.FileSize, k.FileMTime = "", "", 0, 0
	return k
}

// stampMTimes reads each file's modification time through the library root
// (the analysis worker's path rule, as localOf), so that a forecast's key
// tells a file from another of the same size put under the same name. A file
// the rule refuses or that cannot be read keeps 0, which matches on size alone.
func (s *Server) stampMTimes(files []diagnose.File) {
	l, ok := s.cfg.Analysis.(locator)
	if !ok {
		return
	}
	for i := range files {
		files[i].MTime = 0
		if files[i].Path == "" {
			continue
		}
		local, err := l.Locate(files[i].Path)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(local); err == nil {
			files[i].MTime = fi.ModTime().Unix()
		}
	}
}

type forecastJob struct {
	t   forecastTarget
	key diagnose.ForecastKey
}

// ForecastWaiting says why nothing is asked now.
type ForecastWaiting struct {
	Reason string     `json:"reason"`
	Detail string     `json:"detail"`
	Next   *time.Time `json:"next,omitempty"`
}

// ForecastStatus is the runner's state and its counters since the start.
type ForecastStatus struct {
	On           bool             `json:"on"`
	SetBy        string           `json:"set_by"` // what decides On: ForecastSetBySettings or ForecastSetByEnvironment
	EverySeconds float64          `json:"every_seconds"`
	Waiting      *ForecastWaiting `json:"waiting"`
	Pending      int              `json:"pending"`
	Calls        int              `json:"calls"`
	Refused      map[string]int   `json:"refused"`
	Errors       int              `json:"errors"`
	LastError    string           `json:"last_error"`
	LastRun      *time.Time       `json:"last_run"`
}

type forecastRunner struct {
	wake chan struct{} // ends the wait between two steps; made by New

	step sync.Mutex // one step at a time; guards the fields up to mu

	last  time.Time // when the last file was taken up
	basis string    // what queue was built from
	// front is copyFront's answer for frontReport, worked out at frontAt;
	// frontKey is its part of basis.
	front       [][]diagnose.File
	frontKey    string
	frontReport string
	frontAt     time.Time
	queue       []forecastJob                      // still to ask
	tried       map[diagnose.ForecastKey]time.Time // refused or failed, left alone for forecastRetry
	reportID    string
	files       []diagnose.File // of the report reportID
	// noUser holds the players the media server named no user for: their
	// files are not queued until a play on the player names one.
	noUser map[string]string // player id → its device name

	mu     sync.Mutex
	status ForecastStatus
}

func (f *forecastRunner) note(change func(*ForecastStatus)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.status)
}

func (f *forecastRunner) wait(reason, detail string, next time.Time) {
	w := &ForecastWaiting{Reason: reason, Detail: detail}
	if !next.IsZero() {
		w.Next = &next
	}
	f.note(func(st *ForecastStatus) { st.Waiting = w })
}

func (f *forecastRunner) fail(err error) {
	f.note(func(st *ForecastStatus) { st.Errors++; st.LastError = err.Error() })
}

func (f *forecastRunner) refuse(why string) {
	f.note(func(st *ForecastStatus) {
		if st.Refused == nil {
			st.Refused = map[string]int{}
		}
		st.Refused[why]++
	})
}

func (f *forecastRunner) snapshot() ForecastStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.status
	st.Refused = map[string]int{}
	for k, v := range f.status.Refused {
		st.Refused[k] = v
	}
	return st
}

func (s *Server) forecastStatus(w http.ResponseWriter, r *http.Request) {
	st := s.forecast.snapshot()
	st.On, st.SetBy, st.EverySeconds = s.forecastOn(), s.forecastSettings().SetBy, s.cfg.ForecastGap.Seconds()
	switch {
	case !st.On:
		st.Pending = 0 // what was queued while it was on is not asked
		st.Waiting = &ForecastWaiting{Reason: "off", Detail: s.forecastOffDetail()}
	case st.Waiting == nil && st.LastRun == nil:
		st.Waiting = &ForecastWaiting{Reason: "starting", Detail: "the first look has not been made yet"}
	}
	writeJSON(w, 200, st)
}

// forecastTargets is every player that may be asked about now, under the
// media server version given.
func (s *Server) forecastTargets(serverVersion, serverURL string) ([]forecastTarget, error) {
	if s.cfg.Players == nil {
		return nil, nil
	}
	ps, err := s.playerList()
	if err != nil {
		return nil, err
	}
	cps, err := s.cfg.Players.ClientProfiles(true)
	if err != nil {
		return nil, err
	}
	var out []forecastTarget
	for _, p := range ps {
		cp, why := players.ForecastProfile(p, cps)
		if why != "" {
			continue
		}
		// The limit the app itself streams with, sent as the app sends it.
		var limit struct{ MaxStreamingBitrate int64 }
		json.Unmarshal(cp.Profile, &limit)
		out = append(out, forecastTarget{profile: cp.Profile, bitrate: limit.MaxStreamingBitrate, player: p, reported: cp.Captured,
			key: diagnose.ForecastKey{PlayerID: p.ID, ProfileFingerprint: cp.Hash, ClientVersion: cp.ClientVersion,
				ServerVersion: serverVersion, Scenario: diagnose.Scenario(limit.MaxStreamingBitrate, localAddress(serverURL))}})
	}
	return out, nil
}

// currentForecasts keeps the answers given under a target's current key; an
// answer for an older profile, app version or server version stays stored but
// is never used.
func currentForecasts(all []diagnose.Forecast, targets []forecastTarget) []diagnose.Forecast {
	now := map[diagnose.ForecastKey]bool{}
	for _, t := range targets {
		now[t.key] = true
	}
	var out []diagnose.Forecast
	for _, f := range all {
		if now[fileless(f.ForecastKey)] {
			out = append(out, f)
		}
	}
	return out
}

// versioned is a media server that says its version.
type versioned interface {
	Info(context.Context) (mediaserver.Info, error)
}

// forecastVersion is the media server's version; an answer without one names
// no forecast.
func forecastVersion(ctx context.Context, v versioned) (string, error) {
	info, err := v.Info(ctx)
	if err == nil && info.Version == "" {
		err = errors.New("the media server did not say its version")
	}
	return info.Version, err
}

// reportForecasts is every stored answer that may speak in a report for this
// device profile and device dev (nil = none): given under the current key of
// a forecast-ready player the profile is about and the report hears (the
// playersHeard rule, as for playback: two boxes can run the same app). It
// puts no question to the dry run.
func (s *Server) reportForecasts(ctx context.Context, prof diagnose.Profile, dev *store.Device) ([]diagnose.Forecast, error) {
	lib, serverURL, _, _ := s.cfg.Media.snapshot()
	about, ok := lib.(versioned)
	if _, canAsk := lib.(mediaserver.DryRun); !canAsk || !ok {
		return nil, nil
	}
	all, err := s.forecastTargets("", serverURL)
	if err != nil {
		return nil, err
	}
	heard, err := s.playersHeard(dev)
	if err != nil {
		return nil, storeError{err}
	}
	var targets []forecastTarget
	for _, t := range all {
		if heard(t.player.ID) && t.isAbout(prof) {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, forecastTimeout)
	defer cancel()
	version, err := forecastVersion(ctx, about)
	if err != nil {
		return nil, err
	}
	byPlayer := map[string]forecastTarget{}
	for i := range targets {
		targets[i].key.ServerVersion = version
		byPlayer[targets[i].player.ID] = targets[i]
	}
	stored, err := s.cfg.Forecasts.Forecasts()
	if err != nil {
		return nil, storeError{err}
	}
	out := currentForecasts(stored, targets)
	for i := range out {
		t := byPlayer[out[i].PlayerID]
		out[i].Player, out[i].Reported = t.name(), t.reported
	}
	return out, nil
}

// localAddress says whether a media-server address is on the local network,
// by its form alone: the server sees the doctor's question from there.
func localAddress(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	if h != "" && !strings.Contains(h, ".") {
		return true // a container or host name without a domain
	}
	for _, end := range []string{".local", ".lan", ".internal", ".home.arpa"} {
		if strings.HasSuffix(h, end) {
			return true
		}
	}
	return false
}

// newestReportFiles are the files of the newest stored report, read once per
// report. Caller holds the step lock.
func (s *Server) newestReportFiles() (string, []diagnose.File, error) {
	f := &s.forecast
	rows, err := s.cfg.Reports.Reports(1)
	if err != nil || len(rows) == 0 {
		return "", nil, err
	}
	if rows[0].ID == f.reportID {
		return f.reportID, f.files, nil
	}
	rep, err := s.cfg.Reports.Report(rows[0].ID)
	if err != nil || rep == nil {
		return "", nil, err
	}
	files := make([]diagnose.File, 0, len(rep.Results))
	for _, r := range rep.Results {
		if r.File.ItemID != "" {
			files = append(files, r.File)
		}
	}
	// A report made before every report kept mtimes has none: stamped now,
	// so the answers are keyed as the next report will look them up.
	if !slices.ContainsFunc(files, func(x diagnose.File) bool { return x.MTime != 0 }) {
		s.stampMTimes(files)
	}
	f.reportID, f.files = rep.ID, files
	return f.reportID, f.files, nil
}

// copyFront is the report's files the copy check waits on, one group per
// finished fix that kept its copy beside the original (an undone fix has no
// copy to check) and whose copy the report lists, newest finished first: the
// copy, then its original. The pairing is the copy check's (fixViews): the
// copy at copyPath under a source id other than the original's listed one,
// the original at its path or, when the report does not list that path, under
// any source id it had (fileHistory).
func (s *Server) copyFront(files []diagnose.File) ([][]diagnose.File, error) {
	if s.cfg.Fixes == nil {
		return nil, nil
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return nil, err
	}
	recs = slices.DeleteFunc(slices.Clone(recs), func(x fixqueue.Record) bool { return !besideCopy(x) })
	if len(recs) == 0 {
		return nil, nil
	}
	slices.SortStableFunc(recs, func(a, b fixqueue.Record) int { return b.FinishedAt.Compare(a.FinishedAt) })
	byPath := map[string]int{}
	for i, file := range files {
		// The same rows the copy check reads (reportListing): a path's last row
		// that has a source id.
		if file.Path != "" && file.SourceID != "" {
			byPath[file.Path] = i
		}
	}
	var out [][]diagnose.File
	for _, x := range recs {
		ci, ok := byPath[copyPath(x)]
		if !ok {
			continue
		}
		oi, listed := byPath[x.ServerPath]
		origSource := x.SourceID
		if listed {
			origSource = files[oi].SourceID
		}
		c := files[ci]
		if c.SourceID == "" || c.SourceID == origSource {
			continue // the scan has not listed the copy as a file of its own yet
		}
		group := []diagnose.File{c}
		if listed {
			group = append(group, files[oi])
		} else {
			orig, _ := fileHistory(x, c.SourceID)
			for _, file := range files {
				if slices.ContainsFunc(orig, func(sp idSpan) bool { return sp.id != "" && sp.id == file.SourceID }) {
					group = append(group, file)
				}
			}
		}
		out = append(out, group)
	}
	return out, nil
}

// forecastQueue brings the queue up to date: it is rebuilt when it ran out or
// when what it was built from changed. The copies of finished fixes and their
// originals go first (copyFront), so the copy check can answer soon after the
// scan that lists a copy; the rest follows in the report's order. Caller holds
// the step lock.
func (s *Server) forecastQueue(targets []forecastTarget, reportID string, files []diagnose.File, now time.Time) error {
	f := &s.forecast
	// The front reads every fix record, so it is worked out again only for a
	// new report or after forecastFrontEvery, not on every step.
	if f.frontReport != reportID || now.Sub(f.frontAt) >= forecastFrontEvery || now.Before(f.frontAt) {
		front, err := s.copyFront(files)
		if err != nil {
			return err
		}
		// A fix finished, undone or its copy first listed changes what goes first.
		var key strings.Builder
		for _, g := range front {
			key.WriteString("\x01")
			for _, file := range g {
				key.WriteString("\x00" + file.ItemID + "\x00" + file.SourceID)
			}
		}
		f.front, f.frontKey, f.frontReport, f.frontAt = front, key.String(), reportID, now
	}
	front := f.front
	var b strings.Builder
	b.WriteString(reportID)
	for _, t := range targets {
		// A user seen on a player since changes what can be asked.
		fmt.Fprintf(&b, "\x00%+v\x00%t", t.key, t.player.UserID != "")
	}
	b.WriteString(f.frontKey)
	basis := b.String()
	if basis == f.basis && len(f.queue) > 0 {
		return nil
	}
	all, err := s.cfg.Forecasts.Forecasts()
	if err != nil {
		return err
	}
	known := map[diagnose.ForecastKey]bool{}
	for _, a := range currentForecasts(all, targets) {
		known[a.ForecastKey] = true
	}
	for k, at := range f.tried {
		if now.Sub(at) >= forecastRetry {
			delete(f.tried, k)
		} else {
			known[k] = true
		}
	}
	f.basis, f.queue = basis, nil
	for id := range f.noUser { // a player no longer asked about waits for nothing
		still := false
		for _, t := range targets {
			still = still || t.player.ID == id
		}
		if !still {
			delete(f.noUser, id)
		}
	}
	var ready []forecastTarget
	for _, t := range targets {
		if t.player.UserID != "" {
			delete(f.noUser, t.player.ID)
		} else if _, wait := f.noUser[t.player.ID]; wait {
			continue
		}
		ready = append(ready, t)
	}
	add := func(t forecastTarget, file diagnose.File) {
		if k := t.keyFor(file); !known[k] {
			known[k] = true
			f.queue = append(f.queue, forecastJob{t: t, key: k})
		}
	}
	for _, g := range front {
		for _, t := range ready {
			for _, file := range g {
				add(t, file)
			}
		}
	}
	for _, t := range ready {
		for _, file := range files {
			add(t, file)
		}
	}
	return nil
}

// ForecastStep asks at most one question and says how long to wait before the
// next step. With forecasts off, outside the work window or while a fix runs
// it asks the media server nothing at all.
func (s *Server) ForecastStep(ctx context.Context) (time.Duration, error) {
	if !s.forecastOn() {
		return forecastIdle, nil
	}
	f := &s.forecast
	f.step.Lock()
	defer f.step.Unlock()
	now := s.now()
	broken := func(err error) (time.Duration, error) {
		if ctx.Err() != nil { // shutting down, not a failure
			return forecastIdle, nil
		}
		f.fail(err)
		f.wait("error", err.Error(), time.Time{})
		return forecastIdle, err
	}

	ws, _, err := s.WorkSettings()
	if err != nil {
		return broken(err)
	}
	if open, reason, next := work.Open(now, ws); !open {
		f.wait("outside_window", reason, next)
		return forecastIdle, nil
	}
	if s.fixStatus().Running != nil {
		f.wait("fix_running", "a fix is running", time.Time{})
		return forecastIdle, nil
	}
	if d := s.cfg.ForecastGap - now.Sub(f.last); !f.last.IsZero() && d > 0 {
		return d, nil
	}
	// One snapshot: the version, the address and the question must belong to
	// the same connection.
	lib, serverURL, _, _ := s.cfg.Media.snapshot()
	if lib == nil {
		f.wait("no_media_server", ErrNoMediaServer.Error(), time.Time{})
		return forecastIdle, nil
	}
	dry, canAsk := lib.(mediaserver.DryRun)
	about, hasInfo := lib.(versioned)
	if !canAsk || !hasInfo {
		f.wait("not_supported", "this media server cannot say how a file would play", time.Time{})
		return forecastIdle, nil
	}
	reportID, files, err := s.newestReportFiles()
	if err != nil {
		return broken(err)
	}
	if reportID == "" {
		f.wait("no_report", "there is no report yet", time.Time{})
		return forecastIdle, nil
	}
	targets, err := s.forecastTargets("", serverURL)
	if err != nil {
		return broken(err)
	}
	if len(targets) == 0 {
		f.basis, f.queue = "", nil
		f.note(func(st *ForecastStatus) { st.Pending = 0 })
		f.wait("no_player", "no player is ready for a forecast", time.Time{})
		return forecastIdle, nil
	}
	askCtx, cancel := context.WithTimeout(ctx, forecastTimeout)
	defer cancel()
	// Read before every question: the server may be upgraded between two.
	version, err := forecastVersion(askCtx, about)
	if err != nil {
		return broken(err)
	}
	for i := range targets {
		targets[i].key.ServerVersion = version
	}
	if err := s.forecastQueue(targets, reportID, files, now); err != nil {
		return broken(err)
	}
	if len(f.queue) == 0 {
		f.note(func(st *ForecastStatus) { st.Pending = 0 })
		if len(f.noUser) > 0 {
			f.waitNoUser()
			return forecastIdle, nil
		}
		f.wait("nothing_to_ask", "every file of the newest report has been asked about", time.Time{})
		return forecastIdle, nil
	}
	job := f.queue[0]
	f.queue = f.queue[1:]
	f.last = now
	at, left := now.UTC(), len(f.queue)
	f.note(func(st *ForecastStatus) { st.Waiting, st.Pending, st.LastRun = nil, left, &at })

	// The queue may predate the latest play: ask as the user seen on the
	// player now, not when the job was queued.
	user := job.t.player.UserID
	for _, t := range targets {
		if t.player.ID == job.t.player.ID {
			user = t.player.UserID
			break
		}
	}
	ans, err := dry.Forecast(askCtx, mediaserver.ForecastRequest{ItemID: job.key.ItemID, SourceID: job.key.SourceID,
		UserID: user, DeviceID: job.t.player.DeviceID, Profile: job.t.profile, MaxBitrate: job.t.bitrate})
	if ctx.Err() != nil {
		return forecastIdle, nil
	}
	if err != nil {
		if f.tried == nil {
			f.tried = map[diagnose.ForecastKey]time.Time{}
		}
		f.tried[job.key] = now
	}
	if errors.Is(err, mediaserver.ErrNoUser) {
		// Every file of this player would fail the same way: leave them all
		// until a play on it names the user, and ask nothing more this step.
		delete(f.tried, job.key)
		if f.noUser == nil {
			f.noUser = map[string]string{}
		}
		f.noUser[job.t.player.ID] = playerName(job.t.player)
		keep := f.queue[:0]
		for _, j := range f.queue {
			if j.t.player.ID != job.t.player.ID {
				keep = append(keep, j)
			}
		}
		f.queue = keep
		left := len(f.queue)
		f.note(func(st *ForecastStatus) { st.Pending = left })
		f.waitNoUser()
		return s.cfg.ForecastGap, nil
	}
	if errors.Is(err, mediaserver.ErrNotAdmitted) {
		f.refuse(strings.TrimPrefix(err.Error(), mediaserver.ErrNotAdmitted.Error()+": "))
		return s.cfg.ForecastGap, nil
	}
	f.note(func(st *ForecastStatus) { st.Calls++ })
	if err == nil {
		err = s.cfg.Forecasts.SaveForecast(diagnose.Forecast{ForecastKey: job.key, DirectPlay: ans.DirectPlay,
			DirectStream: ans.DirectStream, Transcode: ans.Transcode, Reasons: ans.Reasons, VideoCodec: ans.VideoCodec,
			HDROutcome: ans.HDROutcome, Checked: s.now().UTC()})
	}
	if err != nil {
		f.fail(err)
	}
	return s.cfg.ForecastGap, err
}

// RunForecasts steps until ctx ends. Off in Settings, it idles and starts as
// soon as the switch is turned on. It returns at once only when nothing can
// turn forecasts on while the service runs: the environment says off, or no
// answers are kept.
func (s *Server) RunForecasts(ctx context.Context, logf func(string, ...any)) {
	if s.cfg.Forecasts == nil || s.cfg.ForecastEnv == forecastEnvOff {
		return
	}
	failing := false
	for {
		wait, err := s.ForecastStep(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !failing {
			logf("forecast: %v", err)
		}
		failing = err != nil
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.forecast.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// waitNoUser says which players wait for a play to name their user.
func (f *forecastRunner) waitNoUser() {
	var names []string
	for _, n := range f.noUser {
		names = append(names, n)
	}
	sort.Strings(names)
	f.wait("no_user", "the media server names no user for "+strings.Join(names, ", ")+
		": play anything on it once, and its files are asked about after that", time.Time{})
}

func playerName(p players.Player) string {
	if p.Device != "" {
		return p.Device
	}
	return p.Client
}
