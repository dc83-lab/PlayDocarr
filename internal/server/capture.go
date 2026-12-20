package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/profilereport"
)

// The guided capture window (decision
// 2026-11-30-device-profile-source-on-jellyfin-12): the user opens a window
// for one of their players and sends the app's device report from it; the
// doctor reads the report from the media server's log folder, and the user
// confirms it by the device model. The media server is only ever read, and
// only while a window is open.

const (
	captureWindow  = 10 * time.Minute
	captureEvery   = 15 * time.Second
	captureTimeout = 20 * time.Second // one look at the log folder
	uploadPrefix   = "upload_"        // Jellyfin's name for a document an app uploaded

	noteExpired = "no report arrived — check that 'Allow client log upload' is on in Jellyfin's dashboard (it is by default), then try again"
	noteMoved   = "the media server connection changed while the window was open; start again"
)

// CaptureStore keeps capture windows across restarts.
type CaptureStore interface {
	SaveCapture(players.Capture) error
	// Captures returns windows newest first, all of them for state "".
	Captures(state string) ([]players.Capture, error)
}

// captureBaseline is what the log folder held when the window opened, and
// which server it was: another server's folder compares with nothing.
type captureBaseline struct {
	Server string                `json:"server"`
	Files  []mediaserver.LogFile `json:"files"`
}

// captureCandidate is one uploaded file, read and parsed once.
type captureCandidate struct {
	file string
	rep  profilereport.Report
	err  error
}

// captureRefusal is why a capture request cannot be met, as the API answers.
type captureRefusal struct {
	code      int
	kind, msg string
}

func (r *captureRefusal) write(w http.ResponseWriter) { writeErr(w, r.code, r.kind, r.msg) }

func captureOpen(c players.Capture, now time.Time) bool {
	switch c.State {
	case players.CaptureWaiting, players.CaptureFound, players.CaptureInvalid:
		return now.Before(c.Closes)
	}
	return false
}

// openCaptures returns the windows still open, and closes those whose time
// ran out with nothing received. Caller holds captureMu.
func (s *Server) openCaptures() ([]players.Capture, error) {
	now := s.now().UTC()
	var out []players.Capture
	for _, st := range []string{players.CaptureWaiting, players.CaptureFound, players.CaptureInvalid} {
		cs, err := s.cfg.Captures.Captures(st)
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			if captureOpen(c, now) {
				out = append(out, c)
			} else if c.State == players.CaptureWaiting {
				c.State, c.Note = players.CaptureExpired, noteExpired
				if err := s.cfg.Captures.SaveCapture(c); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

// latestCapture is the player's newest window, expired if its time ran out.
// Caller holds captureMu.
func (s *Server) latestCapture(playerID string) (players.Capture, bool, error) {
	if _, err := s.openCaptures(); err != nil {
		return players.Capture{}, false, err
	}
	all, err := s.cfg.Captures.Captures("")
	if err != nil {
		return players.Capture{}, false, err
	}
	for _, c := range all {
		if c.PlayerID == playerID {
			return c, true, nil
		}
	}
	return players.Capture{}, false, nil
}

// capturePlayer finds the player a capture request names.
func (s *Server) capturePlayer(r *http.Request) (players.Player, *captureRefusal) {
	if s.cfg.Players == nil || s.cfg.Captures == nil {
		return players.Player{}, &captureRefusal{503, "no_store", "this server keeps no onboarding records"}
	}
	p, ok, err := s.findPlayer(r.PathValue("id"))
	if err != nil {
		return p, &captureRefusal{500, "store_error", err.Error()}
	}
	if !ok {
		return p, &captureRefusal{404, "not_found", "no such player; players appear after something is watched on them"}
	}
	return p, nil
}

// captureAllowed says why this player's app report would not describe what
// the user watches, nil when it does.
func captureAllowed(p players.Player) *captureRefusal {
	switch {
	case p.State != players.StateMine:
		return &captureRefusal{409, "not_confirmed", "confirm first that this is one of your players"}
	case p.OpensIn != players.OpensInApp:
		return &captureRefusal{409, "not_in_app", "say first that films open in this app; otherwise its report does not describe what plays them"}
	}
	return nil
}

func (s *Server) logReader() (mediaserver.LogReader, *captureRefusal) {
	lr, err := s.cfg.Media.LogReader()
	switch {
	case errors.Is(err, ErrNoMediaServer):
		return nil, &captureRefusal{503, "no_media_server", "no media server is configured — add its address and API key in Settings"}
	case err != nil:
		return nil, &captureRefusal{409, "not_supported", err.Error()}
	}
	return lr, nil
}

func (s *Server) openCapture(w http.ResponseWriter, r *http.Request) {
	p, ref := s.capturePlayer(r)
	if ref == nil {
		ref = captureAllowed(p)
	}
	if ref != nil {
		ref.write(w)
		return
	}
	// Held over the listing, so two requests cannot both open a window.
	s.capturePollMu.Lock()
	defer s.capturePollMu.Unlock()
	s.captureMu.Lock()
	open, err := s.openCaptures()
	s.captureMu.Unlock()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	if len(open) > 0 {
		writeErr(w, 409, "capture_open", "a capture window is already open until "+
			open[0].Closes.UTC().Format("15:04 UTC")+"; finish or cancel it first")
		return
	}
	lr, ref := s.logReader()
	if ref != nil {
		ref.write(w)
		return
	}
	_, url, _, _ := s.cfg.Media.snapshot()
	ctx, cancel := context.WithTimeout(r.Context(), captureTimeout)
	defer cancel()
	files, err := lr.Logs(ctx)
	if err != nil {
		writeErr(w, 502, "media_server_error", err.Error())
		return
	}
	base, err := json.Marshal(captureBaseline{Server: url, Files: uploads(files)})
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	now := s.now().UTC()
	c := players.Capture{ID: newID(), PlayerID: p.ID, Opened: now, Closes: now.Add(captureWindow),
		State: players.CaptureWaiting, Baseline: base}
	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	if err := s.cfg.Captures.SaveCapture(c); err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 201, c)
}

func (s *Server) getCapture(w http.ResponseWriter, r *http.Request) {
	p, ref := s.capturePlayer(r)
	if ref != nil {
		ref.write(w)
		return
	}
	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	c, ok, err := s.latestCapture(p.ID)
	switch {
	case err != nil:
		writeErr(w, 500, "store_error", err.Error())
	case !ok:
		writeErr(w, 404, "no_capture", "no capture window was opened for this player")
	default:
		writeJSON(w, 200, c)
	}
}

func (s *Server) cancelCapture(w http.ResponseWriter, r *http.Request) {
	p, ref := s.capturePlayer(r)
	if ref != nil {
		ref.write(w)
		return
	}
	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	c, ok, err := s.latestCapture(p.ID)
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "no_capture", "no capture window was opened for this player")
		return
	}
	// A found report can be turned down after the window closed, too.
	if c.State != players.CaptureFound && !captureOpen(c, s.now()) {
		writeErr(w, 409, "not_open", "this capture window is already "+c.State)
		return
	}
	c.State, c.Note = players.CaptureCancelled, ""
	if err := s.cfg.Captures.SaveCapture(c); err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 200, c)
}

func (s *Server) confirmCapture(w http.ResponseWriter, r *http.Request) {
	p, ref := s.capturePlayer(r)
	if ref == nil {
		ref = captureAllowed(p)
	}
	if ref != nil {
		ref.write(w)
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with model, the device model as shown")
		return
	}
	// A second report may have arrived since the last look.
	if err := s.PollCaptures(r.Context()); err != nil {
		writeErr(w, 502, "media_server_error", err.Error())
		return
	}
	s.captureMu.Lock()
	c, ok, err := s.latestCapture(p.ID)
	s.captureMu.Unlock()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	if ref := confirmable(c, ok, req.Model); ref != nil {
		ref.write(w)
		return
	}
	lr, ref := s.logReader()
	if ref != nil {
		ref.write(w)
		return
	}
	// The connection may have changed after the window closed, when nothing
	// polls any more: the file would then be another server's.
	if _, url, _, _ := s.cfg.Media.snapshot(); baselineOf(c).Server != url {
		writeErr(w, 409, "media_server_changed", noteMoved)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), captureTimeout)
	defer cancel()
	doc, err := lr.Log(ctx, c.CandidateFile)
	if err != nil {
		writeErr(w, 502, "media_server_error", err.Error())
		return
	}
	rep, err := profilereport.Parse(doc)
	if err == nil {
		err = reportFits(p, rep)
	}
	if err == nil && (rep.Model != c.Model || rep.ClientVersion != c.ClientVersion) {
		err = errors.New("the report changed after it was shown")
	}
	if err != nil {
		writeErr(w, 409, "report_changed", err.Error())
		return
	}
	now := s.now().UTC()
	cp, ok := players.NewClientProfile(p.DeviceID, p.Device, p.Client, rep.ClientVersion, rep.Profile, now)
	if !ok {
		writeErr(w, 409, "report_changed", profilereport.ErrBadProfile.Error())
		return
	}
	cp.Origin, cp.Model, cp.ServerCompat = players.OriginClientReport, rep.Model, rep.ServerCompat
	cp.Captured, cp.PlayerID = now, p.ID

	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	cur, ok, err := s.latestCapture(p.ID) // it may have been cancelled meanwhile
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	ref = confirmable(cur, ok, req.Model)
	if ref == nil && (cur.ID != c.ID || cur.CandidateFile != c.CandidateFile) {
		ref = &captureRefusal{409, "report_changed", "the capture window changed meanwhile; look at it again"}
	}
	if ref != nil {
		ref.write(w)
		return
	}
	// The profile first: a failure in between leaves the window confirmable.
	if err := s.cfg.Players.SaveClientProfile(cp); err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	cur.State, cur.Note = players.CaptureConfirmed, ""
	if err := s.cfg.Captures.SaveCapture(cur); err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 200, cur)
}

func confirmable(c players.Capture, ok bool, model string) *captureRefusal {
	switch {
	case !ok:
		return &captureRefusal{404, "no_capture", "no capture window was opened for this player"}
	case c.State != players.CaptureFound:
		msg := "there is no report to confirm: the capture window is " + c.State
		if c.Note != "" {
			msg += " (" + c.Note + ")"
		}
		return &captureRefusal{409, "not_found_yet", msg}
	case model != c.Model:
		return &captureRefusal{409, "wrong_model", "the report is from " + c.Model + "; confirm it with exactly that model"}
	}
	return nil
}

// reportFits says why a valid report is not this player's, nil when it is.
func reportFits(p players.Player, r profilereport.Report) error {
	switch {
	case !strings.EqualFold(r.Client, p.Client):
		return fmt.Errorf("the report is from %s, but this player is %s", clip(r.Client), p.Client)
	case r.ClientVersion != p.ClientVersion:
		return fmt.Errorf("the report is from app version %s, but this player was last seen with version %s — play something on it, then send the report again",
			said(r.ClientVersion), said(p.ClientVersion))
	case r.Model == "":
		return errors.New("the report does not name the device model, so it cannot be confirmed")
	}
	return nil
}

func said(v string) string {
	if v == "" {
		return "unknown"
	}
	return clip(v)
}

// clip keeps a value from an uploaded document short enough for a sentence.
func clip(v string) string {
	if r := []rune(v); len(r) > 100 {
		return string(r[:100]) + "…"
	}
	return v
}

// judge is the window's state given every file uploaded in it. Reports of
// another app or app version are not this player's and do not make a window
// ambiguous; an unusable file does not hide a good report.
func judge(c players.Capture, p players.Player, cands []captureCandidate) players.Capture {
	var fits []captureCandidate
	var why error
	for _, k := range cands {
		err := k.err
		if err == nil {
			err = reportFits(p, k.rep)
		}
		if err != nil {
			why = err
			continue
		}
		fits = append(fits, k)
	}
	switch {
	case len(fits) > 1:
		c.State, c.CandidateFile, c.Model, c.ClientVersion = players.CaptureAmbiguous, "", "", ""
		c.Note = fmt.Sprintf("%d device reports arrived while the window was open, so it is not certain which one is this player's; start again and send only one", len(fits))
	case len(fits) == 1:
		k := fits[0]
		c.State, c.Note = players.CaptureFound, ""
		c.CandidateFile, c.Model, c.ClientVersion = k.file, k.rep.Model, k.rep.ClientVersion
	case why != nil:
		c.State, c.CandidateFile, c.Model, c.ClientVersion = players.CaptureInvalid, "", "", ""
		c.Note = why.Error()
	}
	return c
}

func uploads(files []mediaserver.LogFile) []mediaserver.LogFile {
	out := []mediaserver.LogFile{}
	for _, f := range files {
		if strings.HasPrefix(f.Name, uploadPrefix) {
			out = append(out, f)
		}
	}
	return out
}

func sameLog(a, b mediaserver.LogFile) bool {
	return a.Created.Equal(b.Created) && a.Modified.Equal(b.Modified) && a.Size == b.Size
}

func baselineOf(c players.Capture) captureBaseline {
	var b captureBaseline
	json.Unmarshal(c.Baseline, &b)
	return b
}

// PollCaptures looks once at the media server's log folder for every open
// window. With none open it asks the media server nothing.
func (s *Server) PollCaptures(ctx context.Context) error {
	if s.cfg.Captures == nil || s.cfg.Players == nil {
		return nil
	}
	s.capturePollMu.Lock()
	defer s.capturePollMu.Unlock()
	s.captureMu.Lock()
	open, err := s.openCaptures()
	s.captureMu.Unlock()
	if err != nil {
		return err
	}
	if len(open) == 0 {
		s.captureRead = nil
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()
	for _, c := range open {
		next, err := s.lookForReport(ctx, c)
		if err != nil {
			return err
		}
		if err := s.settleCapture(c, next); err != nil {
			return err
		}
	}
	return nil
}

// lookForReport returns the window as the log folder now says it is. A file
// that cannot be read leaves the window as it was until the next look: with
// one report unread, another cannot be called the only one.
func (s *Server) lookForReport(ctx context.Context, c players.Capture) (players.Capture, error) {
	base := baselineOf(c)
	lr, err := s.cfg.Media.LogReader()
	_, url, _, _ := s.cfg.Media.snapshot()
	if err != nil || url != base.Server {
		c.State, c.CandidateFile, c.Model, c.ClientVersion = players.CaptureCancelled, "", "", ""
		c.Note = noteMoved
		return c, nil
	}
	p, ok, err := s.findPlayer(c.PlayerID)
	if err != nil || !ok {
		return c, err
	}
	files, err := lr.Logs(ctx)
	if err != nil {
		return c, err
	}
	before := map[string]mediaserver.LogFile{}
	for _, f := range base.Files {
		before[f.Name] = f
	}
	var cands []captureCandidate
	for _, f := range uploads(files) {
		if old, known := before[f.Name]; known && sameLog(old, f) {
			continue
		}
		k, err := s.readCandidate(ctx, lr, c.ID, f)
		if err != nil {
			return c, err
		}
		cands = append(cands, k)
	}
	return judge(c, p, cands), nil
}

// readCandidate reads and parses one file once; a file that changed since is
// read again. Caller holds capturePollMu.
func (s *Server) readCandidate(ctx context.Context, lr mediaserver.LogReader, captureID string, f mediaserver.LogFile) (captureCandidate, error) {
	key := fmt.Sprintf("%s\x00%s\x00%d\x00%d", captureID, f.Name, f.Modified.UnixNano(), f.Size)
	if k, ok := s.captureRead[key]; ok {
		return k, nil
	}
	k := captureCandidate{file: f.Name}
	doc, err := lr.Log(ctx, f.Name)
	switch {
	case errors.Is(err, mediaserver.ErrLogTooLarge):
		k.err = err
	case err != nil:
		return k, err
	default:
		k.rep, k.err = profilereport.Parse(doc)
	}
	if s.captureRead == nil {
		s.captureRead = map[string]captureCandidate{}
	}
	s.captureRead[key] = k
	return k, nil
}

// settleCapture stores what a look found, unless the user cancelled or the
// window ended while the media server was being asked.
func (s *Server) settleCapture(was, next players.Capture) error {
	if next.State == was.State && next.Note == was.Note && next.CandidateFile == was.CandidateFile &&
		next.Model == was.Model && next.ClientVersion == was.ClientVersion {
		return nil
	}
	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	open, err := s.openCaptures()
	if err != nil {
		return err
	}
	for _, c := range open {
		if c.ID == was.ID {
			return s.cfg.Captures.SaveCapture(next)
		}
	}
	return nil
}

// RunCaptures polls for open windows until ctx ends.
func (s *Server) RunCaptures(ctx context.Context, logf func(string, ...any)) {
	t := time.NewTicker(captureEvery)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := s.PollCaptures(ctx)
		if err != nil && !failing {
			logf("device report capture: %v", err)
		}
		failing = err != nil
	}
}
