package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
)

// The schema the forecast-wiring migration upgrades from.
const schemaBeforeForecasts = 7

func TestMigrationKeepsSessionProfilesAndMarksTheirOrigin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeForecasts] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeForecasts)); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Exec(`INSERT INTO client_profiles(device_id, client, client_version, hash, device, profile, first_ns, last_ns)
		VALUES('box','App','1','h1','Example TV Box','{"a":1}',?,?)`, t1.UnixNano(), t1.UnixNano()); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeForecasts || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	ps, err := s.ClientProfiles(true)
	if err != nil || len(ps) != 1 {
		t.Fatalf("%v %+v", err, ps)
	}
	p := ps[0]
	if p.Origin != players.OriginSession || p.Hash != "h1" || string(p.Profile) != `{"a":1}` || p.Device != "Example TV Box" ||
		p.Model != "" || p.ServerCompat != "" || !p.Captured.IsZero() || p.PlayerID != "" || p.StaleReason != "" {
		t.Fatalf("an old row must survive with origin session and empty binding: %+v", p)
	}
}

func TestClientReportProfileRoundTripsItsBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t1 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	pid := players.ID("box", "Jellyfin Android TV")
	cp, ok := players.NewClientProfile("box", "Example TV Box", "Jellyfin Android TV", "0.20.1", json.RawMessage(`{"Name":"x"}`), t1)
	if !ok || cp.Origin != players.OriginSession {
		t.Fatalf("a new profile defaults to the session origin: %+v", cp)
	}
	// The same profile first arrived through a session, then the user bound
	// the app's own report to the player.
	if err := s.SaveClientProfile(cp); err != nil {
		t.Fatal(err)
	}
	bound := cp
	bound.Origin, bound.Model, bound.ServerCompat = players.OriginClientReport, "Example TV Box", "10.11.0"
	bound.Captured, bound.PlayerID, bound.LastSeen = t1.Add(time.Hour), pid, t1.Add(time.Hour)
	if err := s.SaveClientProfile(bound); err != nil {
		t.Fatal(err)
	}
	// A later session sighting only moves last_seen; it never undoes the binding.
	cp.LastSeen = t1.Add(2 * time.Hour)
	if err := s.SaveClientProfile(cp); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s = open(t, path)
	ps, err := s.ClientProfiles(false)
	if err != nil || len(ps) != 1 {
		t.Fatalf("%v %+v", err, ps)
	}
	got := ps[0]
	if got.Origin != players.OriginClientReport || got.Model != "Example TV Box" || got.ServerCompat != "10.11.0" ||
		!got.Captured.Equal(t1.Add(time.Hour)) || got.PlayerID != pid || got.StaleReason != "" ||
		!got.LastSeen.Equal(t1.Add(2*time.Hour)) {
		t.Fatalf("binding lost: %+v", got)
	}

	// Marking the bound profile stale is a re-save of the client report.
	bound.StaleReason = "the app is now 0.21.0"
	if err := s.SaveClientProfile(bound); err != nil {
		t.Fatal(err)
	}
	ps, _ = s.ClientProfiles(false)
	if ps[0].StaleReason != "the app is now 0.21.0" || ps[0].Origin != players.OriginClientReport {
		t.Fatalf("stale reason not stored: %+v", ps[0])
	}
	s.Close()
}

func TestCapturesRoundTripAndFilterByState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t1 := time.Date(2026, 3, 1, 20, 0, 0, 0, time.UTC)
	if _, err := s.LatestCapture("p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no window yet: %v", err)
	}
	c1 := players.Capture{ID: "c1", PlayerID: "p1", Opened: t1, Closes: t1.Add(10 * time.Minute), State: players.CaptureWaiting,
		Baseline: json.RawMessage(`[{"Name":"log_1.log","Size":10}]`)}
	if err := s.SaveCapture(c1); err != nil {
		t.Fatal(err)
	}
	c1.State, c1.CandidateFile, c1.Model, c1.ClientVersion = players.CaptureFound, "upload_x.log", "Example TV Box", "0.20.1"
	if err := s.SaveCapture(c1); err != nil {
		t.Fatal(err)
	}
	c2 := players.Capture{ID: "c2", PlayerID: "p1", Opened: t1.Add(time.Hour), Closes: t1.Add(70 * time.Minute),
		State: players.CaptureExpired, Note: "no report arrived"}
	s.SaveCapture(c2)
	s.SaveCapture(players.Capture{ID: "c3", PlayerID: "p2", Opened: t1.Add(30 * time.Minute), State: players.CaptureWaiting})
	s.Close()

	s = open(t, path)
	defer s.Close()
	got, err := s.CaptureByID("c1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, c1) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, c1)
	}
	if _, err := s.CaptureByID("zz"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	latest, err := s.LatestCapture("p1")
	if err != nil || latest.ID != "c2" || latest.Note != "no report arrived" || latest.Baseline != nil {
		t.Fatalf("newest window of p1: %+v %v", latest, err)
	}
	all, _ := s.Captures("")
	if len(all) != 3 || all[0].ID != "c2" || all[2].ID != "c1" {
		t.Fatalf("newest first: %+v", all)
	}
	waiting, _ := s.Captures(players.CaptureWaiting)
	if len(waiting) != 1 || waiting[0].ID != "c3" {
		t.Fatalf("state filter: %+v", waiting)
	}
}

func TestForecastsRoundTripAndReplaceUnderTheSameKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t1 := time.Date(2026, 4, 1, 3, 0, 0, 0, time.UTC)
	k := diagnose.ForecastKey{ItemID: "i1", SourceID: "s1", PlayerID: "p1", ProfileFingerprint: "fp1",
		ClientVersion: "0.20.1", ServerVersion: "12.4.0", Scenario: diagnose.Scenario(120000000, true)}
	if k.Scenario != "bitrate=120000000;lan=true" {
		t.Fatalf("scenario form: %q", k.Scenario)
	}
	if _, err := s.ForecastFor(k); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	f := diagnose.Forecast{ForecastKey: k, Transcode: true, Reasons: []string{"VideoRangeTypeNotSupported"},
		VideoCodec: "hevc", HDROutcome: diagnose.HDRKept, Checked: t1}
	if err := s.SaveForecast(f); err != nil {
		t.Fatal(err)
	}
	f.Transcode, f.DirectPlay, f.Reasons, f.VideoCodec, f.HDROutcome, f.Checked = false, true, nil, "", diagnose.HDRNone, t1.Add(time.Hour)
	if err := s.SaveForecast(f); err != nil {
		t.Fatal(err)
	}
	other := diagnose.Forecast{ForecastKey: k, DirectStream: true, Reasons: []string{"ContainerNotSupported", "AudioCodecNotSupported"},
		HDROutcome: diagnose.HDRUnknown, Checked: t1.Add(-time.Hour)}
	other.PlayerID = "p2"
	s.SaveForecast(other)
	s.Close()

	s = open(t, path)
	defer s.Close()
	got, err := s.ForecastFor(k)
	if err != nil {
		t.Fatal(err)
	}
	want := f
	want.Reasons = []string{}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the same key replaces the answer:\n got %+v\nwant %+v", got, want)
	}
	all, err := s.Forecasts()
	if err != nil || len(all) != 2 || all[0].PlayerID != "p1" || all[1].PlayerID != "p2" ||
		!reflect.DeepEqual(all[1].Reasons, other.Reasons) || !all[1].DirectStream {
		t.Fatalf("newest first: %+v %v", all, err)
	}
	if err := s.DeleteForecastsForPlayer("p1"); err != nil {
		t.Fatal(err)
	}
	if all, _ = s.Forecasts(); len(all) != 1 || all[0].PlayerID != "p2" {
		t.Fatalf("only p1's answers go: %+v", all)
	}
}

func TestForecastKeySeparatesEveryComponent(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	base := diagnose.ForecastKey{ItemID: "i", SourceID: "s", PlayerID: "p", ProfileFingerprint: "fp",
		ClientVersion: "1", ServerVersion: "12", Scenario: diagnose.Scenario(1, true)}
	variants := []func(*diagnose.ForecastKey){
		func(k *diagnose.ForecastKey) { k.ItemID = "i2" },
		func(k *diagnose.ForecastKey) { k.SourceID = "s2" },
		func(k *diagnose.ForecastKey) { k.PlayerID = "p2" },
		func(k *diagnose.ForecastKey) { k.ProfileFingerprint = "fp2" },
		func(k *diagnose.ForecastKey) { k.ClientVersion = "2" },
		func(k *diagnose.ForecastKey) { k.ServerVersion = "13" },
		func(k *diagnose.ForecastKey) { k.Scenario = diagnose.Scenario(1, false) },
	}
	if err := s.SaveForecast(diagnose.Forecast{ForecastKey: base, DirectPlay: true, HDROutcome: diagnose.HDRNone}); err != nil {
		t.Fatal(err)
	}
	for i, change := range variants {
		k := base
		change(&k)
		if _, err := s.ForecastFor(k); !errors.Is(err, ErrNotFound) {
			t.Fatalf("variant %d must not find the base answer: %v", i, err)
		}
		if err := s.SaveForecast(diagnose.Forecast{ForecastKey: k, Transcode: true, HDROutcome: diagnose.HDRSDR}); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := s.Forecasts()
	if len(all) != 1+len(variants) {
		t.Fatalf("every component is its own key: %d rows", len(all))
	}
	if got, err := s.ForecastFor(base); err != nil || !got.DirectPlay {
		t.Fatalf("the base answer is untouched: %+v %v", got, err)
	}
}
