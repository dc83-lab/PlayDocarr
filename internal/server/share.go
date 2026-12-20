package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/share"
)

// Shareable player results (release plan E8; decision
// docs/decisions/2026-12-11-share-results-person-sent.md). Off by default:
// first setup asks once, Settings changes it. When on, the service builds the
// report (internal/share) and shows it; the person posts it themself through
// the issue form. Nothing here opens an outbound connection.

// Keys of the stored sharing settings.
const (
	// SettingSharePrepare is "on" or "off"; "" = never answered (off).
	SettingSharePrepare = "share.prepare"
	// settingShareShown is a JSON array of the disagreement rows' keys the
	// owner has seen, so Home reminds only of a new one.
	settingShareShown = "share.shown"
)

// shareShownMax bounds the remembered rows; the oldest go first.
const shareShownMax = 2000

// ShareFormURL is the issue form a person posts a report through. Only the
// title, profile id, app and app version are added to it as query values.
const ShareFormURL = "https://github.com/dc83-lab/playdocarr/issues/new?template=player-results.yml"

// SharePrepareQuestion is the first-setup question, word for word.
const SharePrepareQuestion = "Prepare shareable player results and remind me when they differ from the shipped profile? " +
	"You review and post each report yourself."

// shareOffMessage is the plain reason the report is refused while the
// setting is off.
const shareOffMessage = "preparing shareable player results is off; turn it on in Settings → Share results"

// SharePrepare says whether the owner said yes; answered is false until the
// question was answered at all.
func (s *Server) SharePrepare() (on, answered bool, err error) {
	v, err := s.cfg.Prefs.Setting(SettingSharePrepare)
	return v == "on", v == "on" || v == "off", err
}

func (s *Server) shareShown() (map[string]bool, []string, error) {
	var list []string
	if _, err := s.loadDoc(settingShareShown, &list); err != nil {
		return nil, nil, err
	}
	m := make(map[string]bool, len(list))
	for _, k := range list {
		m[k] = true
	}
	return m, list, nil
}

// shareReport builds the report from what is stored now. The media server is
// asked its version when withServerVersion, and when a player's forecasts may
// count: an answer is current only under the server's version now. Home's
// reminder needs it for nothing else, so without such a player loading Home
// never waits on the server, and with one at most previewVersionTimeout.
func (s *Server) shareReport(ctx context.Context, withServerVersion bool) (share.Report, error) {
	in := share.Input{ServiceVersion: s.cfg.Version, ServerKind: s.cfg.Media.Kind(), Catalogue: s.cfg.Profiles}
	// One snapshot: the version and the address must belong to one connection.
	lib, serverURL, _, _ := s.cfg.Media.snapshot()
	var targets []forecastTarget
	if _, canAsk := lib.(mediaserver.DryRun); canAsk && s.forecastOn() {
		var err error
		if targets, err = s.forecastTargets("", serverURL); err != nil {
			return share.Report{}, err
		}
	}
	if withServerVersion || len(targets) > 0 {
		in.ServerVersion = versionOf(ctx, lib)
	}
	rows, err := s.cfg.Reports.Reports(1)
	if err != nil {
		return share.Report{}, err
	}
	if len(rows) > 0 {
		rep, err := s.cfg.Reports.Report(rows[0].ID)
		if err != nil {
			return share.Report{}, err
		}
		if rep != nil {
			for _, r := range rep.Results {
				if r.File.ItemID != "" {
					in.Files = append(in.Files, r.File)
				}
			}
		}
	}
	// A server that does not say its version leaves every answer unused.
	if in.ServerVersion != "" && len(targets) > 0 {
		in.CurrentKeys = map[string]diagnose.ForecastKey{}
		for _, t := range targets {
			t.key.ServerVersion = in.ServerVersion
			in.CurrentKeys[t.player.ID] = t.key
		}
		if in.Forecasts, err = s.cfg.Forecasts.Forecasts(); err != nil {
			return share.Report{}, err
		}
	}
	if in.Observations, err = s.allObservations(); err != nil {
		return share.Report{}, err
	}
	if in.Players, err = s.playerList(); err != nil {
		return share.Report{}, err
	}
	return share.Build(in), nil
}

// disagreements are the keys of the report's rows that contradict the
// shipped profile or that it does not cover — what Home reminds of. A key
// names the player and the row without its count, so more of the same
// playback is not new. Where playback decided the row, the forecast is left
// out too: an answer that ages or arrives later makes no new disagreement.
func disagreements(rep share.Report) []string {
	var out []string
	listed := map[string]bool{}
	for _, p := range rep.Players {
		for _, r := range p.Rows {
			if r.Matches != share.MatchContradicts && r.Matches != share.MatchNotInProfile {
				continue
			}
			r.Count = 0
			if r.Observed != share.None && r.Observed != share.Unknown {
				r.Forecast, r.ForecastReasons, r.HDROutcome = "", nil, ""
			}
			b, _ := json.Marshal(struct {
				P, A, V string
				R       share.Row
			}{p.ProfileID, p.App, p.AppVersion, r})
			sum := sha256.Sum256(b)
			if k := hex.EncodeToString(sum[:12]); !listed[k] {
				listed[k] = true
				out = append(out, k)
			}
		}
	}
	return out
}

// disagreementsHash names one set of disagreement rows, so a "seen" marks
// exactly the rows the person was shown.
func disagreementsHash(keys []string) string {
	k := slices.Clone(keys)
	slices.Sort(k)
	sum := sha256.Sum256([]byte(strings.Join(k, ",")))
	return hex.EncodeToString(sum[:12])
}

// shareForm is the issue form's address for one player of the report.
type shareForm struct {
	ProfileID  string `json:"profile_id"`
	App        string `json:"app"`
	AppVersion string `json:"app_version"`
	URL        string `json:"url"`
}

// shareForms are the form addresses, one per player of the report: the
// template, a title, the profile id, the app and its version — nothing else.
func shareForms(rep share.Report) []shareForm {
	out := []shareForm{}
	for _, p := range rep.Players {
		q := url.Values{}
		q.Set("title", "Player results: "+p.ProfileID+" / "+p.App+" "+p.AppVersion)
		q.Set("profile_id", p.ProfileID)
		q.Set("app", p.App)
		q.Set("app_version", p.AppVersion)
		out = append(out, shareForm{ProfileID: p.ProfileID, App: p.App, AppVersion: p.AppVersion,
			URL: ShareFormURL + "&" + q.Encode()})
	}
	return out
}

func (s *Server) getShareSettings(w http.ResponseWriter, r *http.Request) {
	on, answered, err := s.SharePrepare()
	if err != nil {
		writeErr(w, 500, "store_error", "the sharing settings could not be read")
		return
	}
	writeJSON(w, 200, map[string]any{"prepare": on, "answered": answered, "question": SharePrepareQuestion, "form_url": ShareFormURL})
}

func (s *Server) putShareSettings(w http.ResponseWriter, r *http.Request) {
	var u struct {
		Prepare *bool `json:"prepare"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil || u.Prepare == nil {
		writeErr(w, 400, "bad_request", "body must be {\"prepare\": true|false}")
		return
	}
	v := "off"
	if *u.Prepare {
		v = "on"
	}
	if err := s.cfg.Prefs.SetSettings(map[string]string{SettingSharePrepare: v}); err != nil {
		writeErr(w, 500, "store_error", "the sharing settings could not be saved")
		return
	}
	writeJSON(w, 200, map[string]any{"prepare": *u.Prepare, "answered": true, "question": SharePrepareQuestion, "form_url": ShareFormURL})
}

// shareOn answers 409 and false while preparing is off.
func (s *Server) shareOn(w http.ResponseWriter) bool {
	on, _, err := s.SharePrepare()
	if err != nil {
		writeErr(w, 500, "store_error", "the sharing settings could not be read")
		return false
	}
	if !on {
		writeErr(w, 409, "sharing_off", shareOffMessage)
		return false
	}
	return true
}

// getShareReport is the report itself, exactly what a person pastes or
// attaches; with ?download=1 it is served as a file.
func (s *Server) getShareReport(w http.ResponseWriter, r *http.Request) {
	if !s.shareOn(w) {
		return
	}
	rep, err := s.shareReport(r.Context(), true)
	if err != nil {
		writeErr(w, 500, "store_error", "the player results could not be read")
		return
	}
	b, err := share.Encode(rep)
	if err != nil {
		writeErr(w, 409, "report_too_large", err.Error())
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="player-results-`+s.now().UTC().Format("2006-01-02")+`.json"`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	w.Write(b)
}

// shareStatus is what Home and the Share results screen read: the setting,
// whether a disagreement row is new since the owner last saw the report, and
// the form address per player.
type shareStatus struct {
	Prepare       bool        `json:"prepare"`
	Answered      bool        `json:"answered"`
	Disagreements int         `json:"disagreements"`
	New           int         `json:"new"`
	Remind        bool        `json:"remind"`
	Hash          string      `json:"hash"`
	Forms         []shareForm `json:"forms"`
	// Report is what the hash and the forms were built from; only when asked for.
	Report *share.Report `json:"report,omitempty"`
	// ReportError says why a report asked for is not there: it is too large.
	ReportError string `json:"report_error,omitempty"`
}

func (s *Server) shareStatusNow(ctx context.Context, withReport bool) (shareStatus, []string, error) {
	on, answered, err := s.SharePrepare()
	st := shareStatus{Prepare: on, Answered: answered, Forms: []shareForm{}}
	if err != nil || !on {
		return st, nil, err
	}
	rep, err := s.shareReport(ctx, withReport)
	if err != nil {
		return st, nil, err
	}
	keys := disagreements(rep)
	seen, _, err := s.shareShown()
	if err != nil {
		return st, nil, err
	}
	st.Disagreements, st.Hash, st.Forms = len(keys), disagreementsHash(keys), shareForms(rep)
	for _, k := range keys {
		if !seen[k] {
			st.New++
		}
	}
	st.Remind = st.New > 0
	if withReport {
		if _, err := share.Encode(rep); err != nil {
			st.ReportError = err.Error()
		} else {
			st.Report = &rep
		}
	}
	return st, keys, nil
}

// getShareStatus answers with the status; ?report=1 adds the report it was
// built from, so the page shows a report, its form links and its hash that
// belong together, whatever is played meanwhile.
func (s *Server) getShareStatus(w http.ResponseWriter, r *http.Request) {
	st, _, err := s.shareStatusNow(r.Context(), r.URL.Query().Get("report") == "1")
	if err != nil {
		writeErr(w, 500, "store_error", "the player results could not be read")
		return
	}
	writeJSON(w, 200, st)
}

// postShareSeen records that the owner was shown the report whose
// disagreement rows hash to the given value; Home then stops reminding of
// them. A hash of another set (the report changed meanwhile) is refused, so
// no row is marked seen that was not shown.
func (s *Server) postShareSeen(w http.ResponseWriter, r *http.Request) {
	var u struct {
		Hash string `json:"hash"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil || u.Hash == "" {
		writeErr(w, 400, "bad_request", "body must be {\"hash\": \"…\"} from GET /share/status")
		return
	}
	if !s.shareOn(w) {
		return
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	st, keys, err := s.shareStatusNow(r.Context(), false)
	if err != nil {
		writeErr(w, 500, "store_error", "the player results could not be read")
		return
	}
	if u.Hash != st.Hash {
		writeErr(w, 409, "report_changed", "the player results changed since they were shown; open them again")
		return
	}
	seen, list, err := s.shareShown()
	if err != nil {
		writeErr(w, 500, "store_error", "the sharing settings could not be read")
		return
	}
	for _, k := range keys {
		if !seen[k] {
			seen[k] = true
			list = append(list, k)
		}
	}
	if len(list) > shareShownMax {
		list = list[len(list)-shareShownMax:]
	}
	if err := s.saveDoc(settingShareShown, list); err != nil {
		writeErr(w, 500, "store_error", "the sharing settings could not be saved")
		return
	}
	st.New, st.Remind = 0, false
	writeJSON(w, 200, st)
}
