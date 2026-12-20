package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// The schema before analyses kept an audio refusal.
const schemaBeforeAudioRefusal = 18

// A database written before audio analyses opens, keeps its analysis rows
// (with an empty refusal, the remux one untouched) and then round-trips the
// new field.
func TestAnOlderDatabaseKeepsItsAnalysesAndStoresAnAudioRefusal(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeAudioRefusal], "ADD COLUMN audio_refusal") {
		t.Fatalf("migration %d is not the audio refusal one", schemaBeforeAudioRefusal+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeAudioRefusal] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeAudioRefusal)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO analyses(source_id, item_id, title, server_path, local_path, size, mtime_ns, state,
		summary, loss, reason, error, queued_ns, started_ns, finished_ns, seconds, kind, hdr10plus, sei_messages, remux_refusal)
		VALUES('old','','','/srv/old.ts','',1,1,'done','','','r','',1,1,1,0,'remux',0,0,'container flv: not proved')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeAudioRefusal || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	got, ok, err := s.Analysis("old")
	if err != nil || !ok || got.Kind != diagnose.AnalysisRemux || got.RemuxRefusal != "container flv: not proved" || got.AudioRefusal != "" {
		t.Fatalf("%+v %v %v", got, ok, err)
	}

	in := analysis.Record{SourceID: "mkv", ServerPath: "/srv/a.mkv", Size: 9, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		State: analysis.StateDone, Kind: diagnose.AnalysisAudio, AudioRefusal: "aac: adding a track from it is not proved in this version"}
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	got, ok, err = s.Analysis("mkv")
	if err != nil || !ok || got.Kind != diagnose.AnalysisAudio || got.AudioRefusal != in.AudioRefusal || got.RemuxRefusal != "" {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	// A later save without a refusal clears it.
	in.AudioRefusal = ""
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Analysis("mkv"); got.AudioRefusal != "" {
		t.Fatalf("%+v", got)
	}
	all, err := s.Analyses()
	if err != nil || len(all) != 2 {
		t.Fatalf("%d records: %v", len(all), err)
	}
}
