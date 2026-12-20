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

// The schema before analyses kept a subtitle refusal.
const schemaBeforeSubtitleRefusal = 20

// A database written before subtitle analyses opens, keeps its analysis rows
// (with an empty refusal, the audio one untouched) and then round-trips the
// new field.
func TestAnOlderDatabaseKeepsItsAnalysesAndStoresASubtitleRefusal(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeSubtitleRefusal], "ADD COLUMN subtitle_refusal") {
		t.Fatalf("migration %d is not the subtitle refusal one", schemaBeforeSubtitleRefusal+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeSubtitleRefusal] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeSubtitleRefusal)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO analyses(source_id, item_id, title, server_path, local_path, size, mtime_ns, state,
		summary, loss, reason, error, queued_ns, started_ns, finished_ns, seconds, kind, hdr10plus, sei_messages, remux_refusal,
		audio_refusal)
		VALUES('old','','','/srv/old.mkv','',1,1,'done','','','r','',1,1,1,0,'audio',0,0,'','aac: not proved')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeSubtitleRefusal || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	got, ok, err := s.Analysis("old")
	if err != nil || !ok || got.Kind != diagnose.AnalysisAudio || got.AudioRefusal != "aac: not proved" || got.SubtitleRefusal != "" {
		t.Fatalf("%+v %v %v", got, ok, err)
	}

	in := analysis.Record{SourceID: "film", ServerPath: "/srv/film.mkv", Size: 9, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		State: analysis.StateDone, Kind: diagnose.AnalysisSubtitle, SubtitleRefusal: "the file has no ASS/SSA subtitle track"}
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	got, ok, err = s.Analysis("film")
	if err != nil || !ok || got.Kind != diagnose.AnalysisSubtitle || got.SubtitleRefusal != in.SubtitleRefusal || got.AudioRefusal != "" {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	in.SubtitleRefusal = ""
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Analysis("film"); got.SubtitleRefusal != "" {
		t.Fatalf("%+v", got)
	}
}
