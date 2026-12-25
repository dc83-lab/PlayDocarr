package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// The Radarr or Sonarr "On Import" webhook, off by default (an instance's
// "import hint" switch). It is only a hint: an import schedules a library
// re-read soon and, when file analysis is on and the imported file needs
// analysis, queues that analysis. It never starts a fix, and it bypasses
// neither the work window nor the seeding hold — the analysis and fix
// workers keep their own rules. The route is open to the network, like the
// *arr that calls it, and is authenticated by HTTP Basic: username
// WebhookUsername, password the instance's webhook secret.

// Webhook events the hint takes; any other answers 204 and does nothing.
const (
	HookEventDownload = "Download" // On Import (and On Upgrade, the same event)
	HookEventTest     = "Test"     // the *arr's Test button
)

// Codes of a refused or unusable hint, on the instance's last hint.
const (
	HookWrongSecret = "wrong_secret" // the Basic username or password did not match
	HookBadRequest  = "bad_request"  // the body was not the *arr's JSON
	HookTooLarge    = "too_large"    // the body was over hookBodyMax
	HookNoFile      = "no_file"      // a Download event that named no file
)

// hookBodyMax bounds a webhook body: a Sonarr season pack names every
// episode, still far below this.
const hookBodyMax = 1 << 20

// DefaultHookDelay is how long after the first unanswered import the library
// is read again: the imports of the next minutes join that one read.
const DefaultHookDelay = 2 * time.Minute

// hookPendingMax bounds the imported files kept for the next re-read; past
// it the re-read still happens, the extra files only wait for a later one.
const hookPendingMax = 1000

// hookReadTimeout bounds the re-read itself.
const hookReadTimeout = 5 * time.Minute

// hookPrefix is the webhook route's path without the instance.
var hookPrefix = webhookPath("")

// hookPath reports a webhook address: the prefix and one path segment.
func hookPath(p string) bool {
	rest, ok := strings.CutPrefix(p, hookPrefix)
	return ok && rest != "" && !strings.Contains(rest, "/")
}

// ArrHint is the last webhook call of an instance in this run, for the
// settings page: when, which event, and whether it was taken.
type ArrHint struct {
	At    time.Time `json:"at"`
	Event string    `json:"event,omitempty"` // Download or Test; empty when the call was refused before its body was read
	OK    bool      `json:"ok"`
	Code  string    `json:"code,omitempty"` // why not OK: wrong_secret, bad_request, too_large, no_file, bad_path_map
}

// arrHints keeps the last hint per instance and the imports waiting for the
// re-read. One re-read is armed at a time.
type arrHints struct {
	mu      sync.Mutex
	last    map[string]ArrHint
	pending map[string]bool // local paths of the files imported since the last re-read
	armed   bool
	// after arms the re-read (nil = time.AfterFunc); delay is the wait
	// (zero = DefaultHookDelay). Tests set both.
	after func(time.Duration, func())
	delay time.Duration
}

func (h *arrHints) record(id string, v ArrHint) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == nil {
		h.last = map[string]ArrHint{}
	}
	h.last[id] = v
}

func (h *arrHints) get(id string) *ArrHint {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.last[id]
	if !ok {
		return nil
	}
	return &v
}

// add keeps an imported file (local path, "" = none usable) and reports
// whether a re-read must be armed now: none is waiting yet.
func (h *arrHints) add(local string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pending == nil {
		h.pending = map[string]bool{}
	}
	if local != "" && len(h.pending) < hookPendingMax {
		h.pending[local] = true
	}
	if h.armed {
		return false
	}
	h.armed = true
	return true
}

// take ends the wait and hands over the files it gathered.
func (h *arrHints) take() map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.pending
	h.pending, h.armed = nil, false
	return p
}

// hookBody is what the hint reads of a Radarr or Sonarr webhook.
type hookBody struct {
	EventType string `json:"eventType"`
	Movie     *struct {
		FolderPath string `json:"folderPath"`
	} `json:"movie"`
	MovieFile *hookFile `json:"movieFile"`
	Series    *struct {
		Path string `json:"path"`
	} `json:"series"`
	EpisodeFile *hookFile `json:"episodeFile"`
}

type hookFile struct {
	Path         string `json:"path"`
	RelativePath string `json:"relativePath"`
}

// arrPath is the imported file as the *arr names it: its full path, or its
// folder and relative path joined; "" when the body names none.
func (b hookBody) arrPath() string {
	join := func(dir string, f *hookFile) string {
		if f == nil {
			return ""
		}
		if f.Path != "" {
			return f.Path
		}
		if dir == "" || f.RelativePath == "" {
			return ""
		}
		sep := "/"
		if strings.Contains(dir, `\`) { // a Windows *arr
			sep = `\`
		}
		return strings.TrimRight(dir, `/\`) + sep + f.RelativePath
	}
	if b.MovieFile != nil {
		dir := ""
		if b.Movie != nil {
			dir = b.Movie.FolderPath
		}
		return join(dir, b.MovieFile)
	}
	dir := ""
	if b.Series != nil {
		dir = b.Series.Path
	}
	return join(dir, b.EpisodeFile)
}

// arrWebhook takes one webhook call of an instance.
func (s *Server) arrWebhook(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("instance")
	conns, err := s.Connections()
	if err != nil {
		writeErr(w, 500, "store_error", "the connections could not be read")
		return
	}
	var conn *ArrConnection
	for i := range conns.Arr {
		if conns.Arr[i].ID == id {
			conn = &conns.Arr[i]
		}
	}
	// An unknown instance and one whose hint is off look the same.
	if conn == nil || !conn.ImportHint || conn.WebhookSecret == "" {
		writeErr(w, 404, "not_found", "no webhook is taken at this address; switch on the import hint of the connection in Settings")
		return
	}
	user, pass, ok := r.BasicAuth()
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(WebhookUsername))
	passOK := subtle.ConstantTimeCompare([]byte(pass), []byte(conn.WebhookSecret))
	if !ok || userOK&passOK != 1 {
		s.arrHints.record(conn.ID, ArrHint{At: s.now(), Code: HookWrongSecret})
		w.Header().Set("WWW-Authenticate", `Basic realm="playdocarr webhook"`)
		writeErr(w, 401, "unauthorized", "the webhook's username or password is wrong; copy them again from Settings → Connections")
		return
	}
	var body hookBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, hookBodyMax)).Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.arrHints.record(conn.ID, ArrHint{At: s.now(), Code: HookTooLarge})
			writeErr(w, 413, HookTooLarge, "the webhook body is too large")
			return
		}
		s.arrHints.record(conn.ID, ArrHint{At: s.now(), Code: HookBadRequest})
		writeErr(w, 400, HookBadRequest, "the body must be the JSON "+arr.Name(conn.Kind)+" sends")
		return
	}
	switch body.EventType {
	case HookEventTest:
		s.arrHints.record(conn.ID, ArrHint{At: s.now(), Event: HookEventTest, OK: true})
		w.WriteHeader(http.StatusNoContent)
		return
	case HookEventDownload:
	default:
		w.WriteHeader(http.StatusNoContent) // Grab, Rename, Health, …: not a hint
		return
	}
	hint := ArrHint{At: s.now(), Event: HookEventDownload, OK: true}
	local := ""
	if p := body.arrPath(); p == "" {
		hint.OK, hint.Code = false, HookNoFile
	} else if pm, err := s.arrPathMap(*conn); err != nil {
		hint.OK, hint.Code = false, CodeBadPathMap
	} else {
		local = libpath.Canonical(pm.Map(p)) // as localOf and the fix records resolve it
	}
	s.arrHints.record(conn.ID, hint)
	// The library is read again either way: the import changed it.
	if s.arrHints.add(local) {
		delay := s.arrHints.delay
		if delay <= 0 {
			delay = DefaultHookDelay
		}
		after := s.arrHints.after
		if after == nil {
			after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
		}
		after(delay, s.hintReread)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "event": HookEventDownload})
}

// locator is the file-analysis worker's path rule: a media-server path to
// this machine's (*analysis.Worker has it).
type locator interface {
	Locate(serverPath string) (string, error)
}

// localOf is a media-server path as this machine sees it, "" when the path
// rules refuse it. Without the analysis worker's rule the path is taken as is.
// Either way symlinks are followed (libpath.Canonical), as for the webhook's
// path and the *arr index.
func (s *Server) localOf(serverPath string) string {
	if l, ok := s.cfg.Analysis.(locator); ok {
		p, err := l.Locate(serverPath)
		if err != nil {
			return ""
		}
		return libpath.Canonical(p)
	}
	return libpath.Canonical(serverPath)
}

// hintReread is the re-read the imports waited for: a report for the
// default device, telling only the files just imported, and the analysis of
// those that need it when file analysis is on. Nothing here starts a fix.
func (s *Server) hintReread() {
	imported := s.arrHints.take()
	dev, found, err := s.defaultDevice()
	if err != nil {
		s.logf("import hint: devices: %v", err)
		return
	}
	if !found {
		s.logf("import hint: no default device, so the library was not read again")
		return
	}
	i, ok := s.profile(dev.ProfileID)
	if !ok {
		s.logf("import hint: the default device's profile %q is not in the catalogue", dev.ProfileID)
		return
	}
	isImported := func(x diagnose.Result) bool {
		if len(imported) == 0 || x.File.Path == "" {
			return false
		}
		return imported[s.localOf(x.File.Path)]
	}
	ctx, cancel := context.WithTimeout(context.Background(), hookReadTimeout)
	defer cancel()
	rep, err := s.makeReportTelling(ctx, &s.cfg.Profiles[i], &dev, func(rep Report) {
		only := rep
		only.Results = nil
		for _, x := range rep.Results {
			if isImported(x) {
				only.Results = append(only.Results, x)
			}
		}
		s.notifyReport(only) // the import's own findings, not the whole library again
	})
	if err != nil {
		s.logf("import hint: the library could not be read again: %v", err)
		return
	}
	if s.cfg.Analysis == nil || !s.cfg.Analysis.Status().On {
		return
	}
	var ids []string
	for _, x := range rep.Results {
		if x.File.SourceID != "" && diagnose.NeedsAnalysis(x) && isImported(x) {
			ids = append(ids, x.File.SourceID)
		}
	}
	if len(ids) == 0 {
		return
	}
	res, err := s.enqueueAnalyses(&rep, ids)
	if err != nil {
		s.logf("import hint: queueing the analysis: %v", err)
		return
	}
	s.logf("import hint: imported files queued for analysis: %d", res.Queued)
}
