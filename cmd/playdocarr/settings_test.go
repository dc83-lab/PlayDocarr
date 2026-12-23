package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// settingsAPI is a real API with two library roots, settings kept in memory.
func settingsAPI(t *testing.T) *httptest.Server {
	prof := diagnose.Profile{ID: "p", Name: "P", Tier: 4, Source: "test", Containers: []string{"mkv"},
		VideoCodecs: []string{"hevc"}, AudioCodecs: []string{"ac3"}}
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	n, err := server.NewNotifier(server.NotifierConfig{Store: db}) // never started: nothing is sent
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(server.New(server.Config{Profiles: []diagnose.Profile{prof}, Version: "t",
		LibraryRoots: []string{"/library/films", "/library/series"}, Notifier: n, Settings: db, Prefs: db,
		Now: func() time.Time { return time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC) }}).Handler())
	t.Cleanup(api.Close)
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	return api
}

func TestOriginalsFlags(t *testing.T) {
	root, body, err := originalsBody([]string{"--root", "/library/films", "--choice", "replace", "--keep-original-days", "0"})
	j, _ := json.Marshal(body)
	if err != nil || root != "/library/films" || string(j) != `{"choice":"replace","keep_original_days":0}` {
		t.Fatalf("%q %s %v", root, j, err)
	}
	_, body, _ = originalsBody([]string{"--root", "x", "--choice", "replace", "--when", "at_once"})
	if j, _ := json.Marshal(body); string(j) != `{"choice":"replace","replace_when":"at_once"}` {
		t.Fatalf("at once: %s", j)
	}
	_, body, _ = originalsBody([]string{"--root", "x", "--choice", "keep_both"})
	if j, _ := json.Marshal(body); string(j) != `{"choice":"keep_both"}` {
		t.Fatalf("keep both: %s", j)
	}
	_, body, _ = originalsBody([]string{"--root", "x", "--choice", "report_only"})
	if j, _ := json.Marshal(body); string(j) != `{"choice":"report_only"}` {
		t.Fatalf("report only: %s", j)
	}
	for _, args := range [][]string{{"--choice", "keep_both"}, {"--root", "x"}, {"--root", "x", "--choice", "delete"},
		{"--root", "x", "--choice", "keep_both", "--when", "per_film"}, {"--root", "x", "--choice", "replace", "--when", "later"},
		{"--root", "x", "--choice", "report_only", "--keep-original-days", "3"},
		{"--root", "x", "--choice", "keep_both", "--keep-original-days", "3"}} {
		if _, _, err := originalsBody(args); err == nil {
			t.Errorf("%v must fail", args)
		}
	}
}

func TestOriginalsCommandsRoundTrip(t *testing.T) {
	settingsAPI(t)
	var out bytes.Buffer
	if err := setOriginals([]string{"--root", "/library/films", "--choice", "keep_both"}, &out); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "Saved.") || !strings.Contains(s, "keep both") || !strings.Contains(s, "automatic purge: off") {
		t.Fatalf("keep both:\n%s", s)
	}
	// Replacing needs the torrent question answered first; the server says so.
	err := setOriginals([]string{"--root", "/library/films", "--choice", "replace", "--keep-original-days", "3"}, &out)
	if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "shared_path must be answered") {
		t.Fatalf("replace before the torrent question: %v", err)
	}
	if err := setOriginals([]string{"--root", "/elsewhere", "--choice", "keep_both"}, &out); err == nil || !strings.Contains(err.Error(), "playdocarr settings originals lists them") {
		t.Fatalf("unknown root: %v", err)
	}
	b, _ := call("GET", "/settings/originals", nil)
	out.Reset()
	printOriginals(&out, b)
	if s := out.String(); !strings.Contains(s, "/library/series (defaults, not saved yet)") || !strings.Contains(s, "report only") ||
		strings.Contains(s, "keep both is the only choice") {
		t.Fatalf("list:\n%s", s)
	}
}

// The counts are told group by group; with nothing to count from no number is.
func TestOriginalsSeedingCount(t *testing.T) {
	answer := `{"known":true,"films":6,"not_seeding":3,"seeding":2,"not_known":1}`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/settings/originals/abc/seeding" {
			w.Write([]byte(answer))
			return
		}
		w.Write([]byte(`{"libraries":[{"id":"abc","root":"/m"}]}`))
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	var out bytes.Buffer
	if err := originalsSeeding([]string{"--root", "/m"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"6 films may need a fix", "not seeding: 3", "linked from another folder: 2", "not known: 1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	answer = `{"known":false,"reason":"there is no report yet","films":0,"not_seeding":0,"seeding":0,"not_known":0}`
	if err := originalsSeeding([]string{"--root", "/m"}, &out); err != nil || out.String() != "not known: there is no report yet\n" {
		t.Fatalf("%v %q", err, out.String())
	}
}

func TestOriginalsPrintsReplaceAndConsent(t *testing.T) {
	var out bytes.Buffer
	printOriginals(&out, []byte(`{"replace_enabled":true,"libraries":[{"id":"abc","root":"/m","saved":true,"preset":"wait_for_one_link",
		"originals":{"choice":"replace","keep_original_days":0,"auto_purge":true,"auto_purge_since":"2026-01-05T12:00:00Z"}}]}`))
	s := out.String()
	for _, want := range []string{"replace: the fixed copy takes the original's name", "no days (at the first idle moment",
		"a film still seeding gets a copy beside it and is replaced when seeding ends", "automatic purge: on (consent given 2026-01-05"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "only choice") {
		t.Fatalf("gate open, yet:\n%s", s)
	}
}

func TestParseSizesPeriodsAndBlackouts(t *testing.T) {
	for in, want := range map[string]int64{"500GB": 500e9, "1.5TB": 1.5e12, "750 mb": 750e6, "0": 0, "50": 50e9, "2G": 2e9, "100B": 100} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "lots", "-5GB", "1e30TB"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) must fail", in)
		}
	}
	for in, want := range map[string]string{
		"sat,sun 02:00-04:00": `{"days":["sat","sun"],"end":"04:00","start":"02:00"}`,
		"daily 18:00-23:00":   `{"days":[],"end":"23:00","start":"18:00"}`,
		"04:00-04:30":         `{"days":[],"end":"04:30","start":"04:00"}`,
		"SAT 23:00-01:00":     `{"days":["sat"],"end":"01:00","start":"23:00"}`,
	} {
		b, err := parseBlackout(in)
		if j, _ := json.Marshal(b); err != nil || string(j) != want {
			t.Errorf("parseBlackout(%q) = %s, %v; want %s", in, j, err, want)
		}
	}
	for _, in := range []string{"", "sat sun 02:00-04:00", "sat 0200"} {
		if _, err := parseBlackout(in); err == nil {
			t.Errorf("parseBlackout(%q) must fail", in)
		}
	}
}

func TestWorkFlagsSendOnlyWhatWasGiven(t *testing.T) {
	body, err := workBody([]string{"--window", "22:00-06:00", "--blackout", "sat,sun 02:00-04:00", "--blackout", "daily 18:00-19:00",
		"--nightly-limit", "200GB", "--lossless-consent", "grant", "--agent-may-approve-lossy=false"})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := json.Marshal(body)
	want := `{"agent_may_approve_lossy":false,"blackouts":[{"days":["sat","sun"],"end":"04:00","start":"02:00"},{"days":[],"end":"19:00","start":"18:00"}],"lossless_consent":{"granted":true},"nightly_rewrite_limit_bytes":200000000000,"window_end":"06:00","window_start":"22:00"}`
	if string(j) != want {
		t.Fatalf("body\n got %s\nwant %s", j, want)
	}
	if b, _ := workBody([]string{"--no-blackouts"}); len(b["blackouts"].([]any)) != 0 {
		t.Fatalf("--no-blackouts: %v", b)
	}
	for _, args := range [][]string{{}, {"--lossless-consent", "yes"}, {"--window", "0100"}, {"--no-blackouts", "--blackout", "01:00-02:00"}, {"--library-floor", "much"}} {
		if _, err := workBody(args); err == nil {
			t.Errorf("%v must fail", args)
		}
	}
}

func TestPlacementFlags(t *testing.T) {
	root, body, err := placementBody([]string{"--root", "/library/films/", "--preset", "side_by_side", "--shared-path", "unanswered", "--floor", "100GB", "--hold-while-linked=false"})
	j, _ := json.Marshal(body)
	if err != nil || root != "/library/films/" || string(j) != `{"floor_bytes":100000000000,"hold_while_linked":false,"preset":"side_by_side","shared_path":null}` {
		t.Fatalf("%q %s %v", root, j, err)
	}
	for _, args := range [][]string{{"--preset", "side_by_side"}, {"--root", "x"}, {"--root", "x", "--shared-path", "maybe"}} {
		if _, _, err := placementBody(args); err == nil {
			t.Errorf("%v must fail", args)
		}
	}
}

func TestSettingsCommandsRoundTrip(t *testing.T) {
	settingsAPI(t)
	var out bytes.Buffer
	if err := setWork([]string{"--window", "23:00-05:00", "--blackout", "sun 01:00-02:00", "--lossless-consent", "grant", "--consent-note", "read the plan"}, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"window: 23:00-05:00", "blackout: sun 01:00-02:00", "lossless consent: given", "read the plan", "may approve lossy fixes: no", "rewrite at most 500 GB"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	out.Reset()
	if err := setPlacement([]string{"--root", "/library/series/", "--preset", "side_by_side", "--label", "tv"}, &out); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "/library/series") || !strings.Contains(s, "preset: side_by_side") || !strings.Contains(s, `label "tv"`) {
		t.Fatalf("placement:\n%s", s)
	}
	if err := setPlacement([]string{"--root", "/elsewhere", "--preset", "side_by_side"}, &out); err == nil || !strings.Contains(err.Error(), "no configured library") {
		t.Fatalf("unknown root: %v", err)
	}
	b, _ := call("GET", "/settings/placement", nil)
	out.Reset()
	printPlacement(&out, b)
	if s := out.String(); !strings.Contains(s, "/library/films (defaults, not saved yet)") || strings.Contains(s, "cannot act in this version") {
		t.Fatalf("list:\n%s", s)
	}
}

func TestConnectionsPrintWithoutSecrets(t *testing.T) {
	settingsAPI(t)
	b, err := call("GET", "/settings/connections", nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := printConnections(&out, b); err != nil || !strings.Contains(out.String(), "Radarr / Sonarr: none") || !strings.Contains(out.String(), "qBittorrent: none") {
		t.Fatalf("empty: %v\n%s", err, out.String())
	}
	out.Reset()
	printConnections(&out, []byte(`{"arr":[{"id":"abc","kind":"sonarr","name":"Series","url":"http://sonarr:8989","api_key_set":true,
		"path_map":"/tv=/library/series","rescan_after_fix":true,"import_hint":true,"webhook_secret_set":true,
		"webhook_path":"/api/v1/hooks/arr/abc","webhook_username":"dpd","last_check":{"at":"2026-01-05T12:00:00Z","ok":false,"code":"key_refused"}}],
		"qbittorrent":{"url":"http://qbittorrent:8080","auth":"password","username":"admin","password_set":true,"hold_while_seeding":true,
		"last_check":{"at":"2026-01-05T12:00:00Z","ok":true,"version":"v5.1.2"}}}`))
	s := out.String()
	for _, want := range []string{"Series (Sonarr) at http://sonarr:8989", "API key: set; last check: key_refused 2026-01-05",
		"path map: /tv=/library/series", "rescan after a fix or undo: on; import hint: on (webhook /api/v1/hooks/arr/abc, username dpd, password set)",
		"qBittorrent at http://qbittorrent:8080 (user admin, password set); last check: ok (v5.1.2)", "hold while seeding: on"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
}

func TestNotificationSecretsAreNeverPrinted(t *testing.T) {
	settingsAPI(t)
	const secret = "https://hooks.example.org/very-secret-token-0123456789"
	var out bytes.Buffer
	err := setNotifications([]string{"--webhook", "--webhook-shape", "generic", "--webhook-url", "-", "--events", "finding,job_failed"},
		strings.NewReader(secret+"\n"), &out)
	if err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if strings.Contains(s, "very-secret") || !strings.Contains(s, "webhook: on, generic; address set") || !strings.Contains(s, "events: finding, job_failed") {
		t.Fatalf("print:\n%s", s)
	}
	out.Reset()
	b, _ := call("GET", "/settings", nil)
	if err := printMediaServer(&out, b); err != nil || !strings.Contains(out.String(), "not connected") {
		t.Fatalf("media server: %v\n%s", err, out.String())
	}
	if err := setNotifications([]string{"--webhook-url", "-", "--telegram-token", "-"}, strings.NewReader("a\nb\n"), &out); err == nil {
		t.Fatal("two secrets from standard input must be refused")
	}
	if err := setNotifications([]string{"--clear", "password"}, strings.NewReader(""), &out); err == nil {
		t.Fatal("unknown --clear must be refused")
	}
}
