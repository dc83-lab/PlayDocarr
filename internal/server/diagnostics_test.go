package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// diagFixer answers the fix list and the purge dry run; nothing else is asked.
type diagFixer struct {
	Fixer
	recs []fixqueue.Record
}

func (f diagFixer) Status() fixqueue.Status                   { return fixqueue.Status{On: true} }
func (f diagFixer) Records() ([]fixqueue.Record, error)       { return f.recs, nil }
func (f diagFixer) PurgePlan() ([]purge.Candidate, error)     { return nil, nil }
func (f diagFixer) PurgeDates() (map[string]time.Time, error) { return nil, nil }
func (f diagFixer) KeptTotals() (fixqueue.KeptTotals, error) {
	return fixqueue.KeptTotals{}, nil
}

// diagAnalyser answers its records and status.
type diagAnalyser struct {
	Analyser
	recs []analysis.Record
}

func (a diagAnalyser) Status() analysis.Status             { return analysis.Status{On: true} }
func (a diagAnalyser) Records() ([]analysis.Record, error) { return a.recs, nil }

// diagJournal is a fixed placement journal.
type diagJournalReader []swap.Record

func (j diagJournalReader) Jobs(int, swap.State) ([]swap.Record, error) { return j, nil }

// diagMediaLib is a media server that says its version.
type diagMediaLib struct {
	fakeLib
	err error
}

func (d diagMediaLib) Info(context.Context) (mediaserver.Info, error) {
	return mediaserver.Info{Kind: "jellyfin", Version: "10.11.2"}, d.err
}

// getDiagnosticsAs fetches the document with a bearer: status, headers, body.
func getDiagnosticsAs(t *testing.T, url, bearer string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url+"/api/v1/diagnostics", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// The diagnostics document carries the counts, the events and the redaction
// note, and none of the private strings the server holds: the library path
// and its film's title, the media server's host and address, the owner
// token, a stored named token, a secret environment value, the media-server
// key, a device name. Agent and read tokens are refused.
func TestDiagnosticsCarriesNothingPrivate(t *testing.T) {
	const (
		root      = "/srv/media/Invented Harbour Lights (2031)"
		title     = "Invented Harbour Lights"
		mediaHost = "harbour-box.example"
		mediaIP   = "192.0.2.77"
		ownerTok  = "owner-env-token-0123456789abcdef"
		envSecret = "tg-bot-9876543210:invented-secret"
		mediaKey  = "media-key-feedfacecafe"
		devName   = "Invented Attic Projector"
	)
	file := root + "/" + title + " (2031).mkv"
	recs := []fixqueue.Record{
		{ID: "f1", Title: title, ServerPath: file, LocalPath: file, Remedy: "remux", State: fixqueue.StateFailed,
			Error:      "ffmpeg: could not write " + file + ": no space left on device (token " + envSecret + ")",
			FinishedAt: time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)},
		{ID: "f2", Title: title, Remedy: "remux", State: fixqueue.StateDone},
		// A flat library: the copy's stem is the library's own folder.
		{ID: "f3", Title: "Other", Remedy: "remux", State: fixqueue.StateRefused,
			Reason:     "fix: the copy's name is already taken: Invented Shelf Of Films - direct play.mkv",
			FinishedAt: time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)},
	}
	ans := []analysis.Record{{SourceID: "s0", Title: "Zed", ServerPath: "/data/Zed (2031).mkv", State: analysis.StateRefused,
		Reason: "ffprobe: Invalid data found when processing input", FinishedAt: time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC)},
		{SourceID: "s1", Title: title, State: analysis.StateFailed, Kind: "remux",
			Error:      "Get \"http://" + mediaHost + ":8096/Items?api_key=" + mediaKey + "\": dial tcp " + mediaIP + ":8096: refused; " + title + " skipped",
			FinishedAt: time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)}}
	journal := diagJournalReader{{JobID: "j1", Op: swap.OpUndoKeepBoth, State: swap.StateConflict,
		Note: "the copy " + file + " was not the recorded file; nothing was touched; owner " + ownerTok, UpdatedAt: time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)}}

	// The named device lives in the rig's store, beside the read and agent
	// tokens; the server is served again once it is there.
	rig := newAccessRig(t, ownerTok)
	if _, err := rig.tokens.CreateDevice(store.Device{Name: devName, ProfileID: "p"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	rig.serve(t, ownerTok, func(c *Config) {
		c.LibraryRoots = []string{root}
		c.Fixes = diagFixer{recs: recs}
		c.Analysis = diagAnalyser{recs: ans}
		c.Journal = journal
		c.Media = &Media{}
		c.Media.Set(diagMediaLib{}, "jellyfin", "http://"+mediaHost+":8096", mediaKey, SourceSaved)
		c.Devices = rig.tokens
		c.Installation = []InstallSetting{
			{Env: "PLAYDOCARR_LIBRARY_ROOTS", Value: root, IsSet: true},
			{Env: "PLAYDOCARR_MEDIA_URL", Value: "http://" + mediaIP + ":8096", IsSet: true},
			{Env: "PLAYDOCARR_REMUX_FIX", Value: "on", Default: "on"},
			{Env: "PLAYDOCARR_FORECAST_EVERY", Value: "30s", Default: "1m0s", IsSet: true},
			{Env: "PLAYDOCARR_TELEGRAM_TOKEN", IsSet: true, Secret: true},
		}
		c.SecretValues = []string{envSecret}
	})

	for _, who := range []string{"bot", "viewer"} {
		if code, _, body := getDiagnosticsAs(t, rig.url, rig.secrets[who]); code != 403 {
			t.Errorf("%s token: %d %s", who, code, body)
		}
	}
	code, hdr, body := getDiagnosticsAs(t, rig.url, ownerTok)
	if code != 200 {
		t.Fatalf("owner: %d %s", code, body)
	}
	if cd := hdr.Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="playdocarr-diagnostics-`) ||
		!strings.HasSuffix(cd, `.json"`) {
		t.Errorf("Content-Disposition %q", cd)
	}
	for _, private := range []string{root, title, "Harbour", mediaHost, mediaIP, ownerTok, envSecret, mediaKey,
		devName, rig.secrets["admin"], rig.secrets["viewer"], "/srv/", "Shelf Of Films"} {
		if strings.Contains(body, private) {
			t.Errorf("the document carries %q:\n%s", private, body)
		}
	}
	for _, kept := range []string{"Invalid data found when processing input", "fix: the copy's name is already taken: <title>"} {
		if !strings.Contains(body, kept) {
			t.Errorf("the document lacks %q (a generic word was scrubbed, or the reason lost):\n%s", kept, body)
		}
	}

	var doc struct {
		Redaction string `json:"redaction"`
		Service   struct {
			Version  string            `json:"version"`
			Switches map[string]string `json:"switches"`
			Schema   int               `json:"schema_version"`
		} `json:"service"`
		Environment []map[string]string `json:"environment"`
		MediaServer map[string]any      `json:"media_server"`
		Libraries   []map[string]any    `json:"libraries"`
		Devices     map[string]any      `json:"devices"`
		Counts      struct {
			Fixes    map[string]map[string]int `json:"fixes_by_state_and_remedy"`
			Analyses map[string]int            `json:"analyses_by_state"`
			Journal  map[string]map[string]int `json:"journal_by_op_and_state"`
		} `json:"counts"`
		Events []diagEvent `json:"events"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Redaction != redactionNote || doc.Service.Version != "test" || doc.Service.Schema != store.SchemaVersion() {
		t.Errorf("service: %+v / %q", doc.Service, doc.Redaction)
	}
	if doc.Service.Switches["PLAYDOCARR_REMUX_FIX"] != "on" {
		t.Errorf("switches: %v", doc.Service.Switches)
	}
	env := map[string]map[string]string{}
	for _, e := range doc.Environment {
		env[e["env"]] = e
	}
	if e := env["PLAYDOCARR_LIBRARY_ROOTS"]; e["state"] != "set" || e["value"] != "" {
		t.Errorf("a path setting: %v", e)
	}
	if e := env["PLAYDOCARR_MEDIA_URL"]; e["value"] != "http://<host>" {
		t.Errorf("a URL setting: %v", e)
	}
	if e := env["PLAYDOCARR_FORECAST_EVERY"]; e["value"] != "30s" {
		t.Errorf("a number setting: %v", e)
	}
	if e := env["PLAYDOCARR_TELEGRAM_TOKEN"]; e["state"] != "set" || e["value"] != "" {
		t.Errorf("a secret setting: %v", e)
	}
	if doc.MediaServer["connection"] != "ok" || doc.MediaServer["version"] != "10.11.2" {
		t.Errorf("media server: %v", doc.MediaServer)
	}
	if len(doc.Libraries) != 1 || doc.Libraries[0]["id"] != LibraryID(root) {
		t.Errorf("libraries: %v", doc.Libraries)
	}
	if doc.Devices["device_count"] != float64(1) {
		t.Errorf("devices: %v", doc.Devices)
	}
	if doc.Counts.Fixes["failed"]["remux"] != 1 || doc.Counts.Fixes["done"]["remux"] != 1 ||
		doc.Counts.Analyses["failed"] != 1 || doc.Counts.Journal[string(swap.OpUndoKeepBoth)]["conflict"] != 1 {
		t.Errorf("counts: %+v", doc.Counts)
	}
	if len(doc.Events) != 5 || doc.Events[0].Source != "journal" || doc.Events[4].Source != "fix" {
		t.Fatalf("events: %+v", doc.Events)
	}
	if r := doc.Events[4].Reason; !strings.Contains(r, "<path>") || !strings.Contains(r, "<secret>") ||
		!strings.Contains(r, "no space left on device") || strings.Contains(r, "(2031)") || strings.Contains(r, ".mkv") {
		t.Errorf("fix reason: %q", r)
	}
	if r := doc.Events[1].Reason; !strings.Contains(r, "http://<host>") || !strings.Contains(r, "<ip>") ||
		!strings.Contains(r, "<title>") {
		t.Errorf("analysis reason: %q", r)
	}
}

// A media server that does not answer is "failed" with its code, and the
// rest of the document is still served.
func TestDiagnosticsMediaServerFailure(t *testing.T) {
	s := New(Config{Version: "t", Media: &Media{}})
	s.cfg.Media.Set(diagMediaLib{err: &mediaserver.StatusError{Kind: "jellyfin", Code: 401}}, "jellyfin",
		"http://box.example:8096", "k", SourceSaved)
	m := s.diagMedia(context.Background())
	if m["connection"] != "failed" || m["error"] != mediaserver.FailKeyRefused {
		t.Errorf("refused key: %v", m)
	}
	s.cfg.Media.Set(nil, "", "", "", SourceNone)
	if m := s.diagMedia(context.Background()); m["connection"] != "not_configured" {
		t.Errorf("no media server: %v", m)
	}
	if _, err := json.Marshal(s.diagnostics(context.Background())); err != nil {
		t.Fatal(errors.Unwrap(err))
	}
}
