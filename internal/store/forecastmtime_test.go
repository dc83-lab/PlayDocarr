package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// The schema before a forecast's key carried the file's modification time.
const schemaBeforeForecastMTime = 19

// A database written before the modification time was part of a forecast's
// key opens; its cached answers are dropped (they are asked again), and
// answers for two files of the same size that differ only in their time are
// two rows.
func TestAnOlderDatabaseDropsItsForecastsAndKeysThemByModificationTime(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeForecastMTime], "file_mtime") {
		t.Fatalf("migration %d is not the forecast mtime one", schemaBeforeForecastMTime+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeForecastMTime] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeForecastMTime)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO forecasts(item_id, source_id, file_size, player_id, profile_fingerprint, client_version,
		server_version, scenario, direct_play, direct_stream, transcode, reasons, video_codec, hdr_outcome, checked_ns)
		VALUES('i','s',2000,'p','fp','1.0','12.4.0','sc',0,0,1,'["AudioCodecNotSupported"]','h264','sdr',1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeForecastMTime || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	if all, err := s.Forecasts(); err != nil || len(all) != 0 {
		t.Fatalf("cached answers must be dropped: %v %+v", err, all)
	}

	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	key := diagnose.ForecastKey{ItemID: "i", SourceID: "s", FileSize: 2_000, FileMTime: 1_700_000_000, PlayerID: "p",
		ProfileFingerprint: "fp", ClientVersion: "1.0", ServerVersion: "12.4.0", Scenario: "sc"}
	first := diagnose.Forecast{ForecastKey: key, Transcode: true, Reasons: []string{"AudioCodecNotSupported"}, Checked: at}
	replaced := first
	replaced.FileMTime, replaced.Transcode, replaced.DirectPlay, replaced.Checked = 1_700_000_500, false, true, at.Add(time.Hour)
	for _, f := range []diagnose.Forecast{first, replaced} {
		if err := s.SaveForecast(f); err != nil {
			t.Fatal(err)
		}
	}
	if all, err := s.Forecasts(); err != nil || len(all) != 2 {
		t.Fatalf("two times, two answers: %v %+v", err, all)
	}
	got, err := s.ForecastFor(key)
	if err != nil || got.FileMTime != key.FileMTime || !got.Transcode || got.DirectPlay {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = s.ForecastFor(replaced.ForecastKey)
	if err != nil || got.FileMTime != replaced.FileMTime || !got.DirectPlay {
		t.Fatalf("%+v %v", got, err)
	}
	other := key
	other.FileMTime = 0
	if _, err := s.ForecastFor(other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a time not asked about must not match: %v", err)
	}
}
