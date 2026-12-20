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

// The schema before analyses kept which subtitle track they were about.
const schemaBeforeSubtitleTrack = 21

// A database written before a subtitle analysis could name its track opens,
// keeps its rows (about the track the file's own flags choose) and then
// round-trips a named one.
func TestAnOlderDatabaseKeepsItsAnalysesAndStoresASubtitleTrack(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeSubtitleTrack], "ADD COLUMN subtitle_track") {
		t.Fatalf("migration %d is not the subtitle track one", schemaBeforeSubtitleTrack+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeSubtitleTrack] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeSubtitleTrack)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO analyses(source_id, item_id, title, server_path, local_path, size, mtime_ns, state,
		summary, loss, reason, error, queued_ns, started_ns, finished_ns, seconds, kind, hdr10plus, sei_messages, remux_refusal,
		audio_refusal, subtitle_refusal)
		VALUES('old','','','/srv/old.mkv','',1,1,'done','','','r','',1,1,1,0,'subtitle',0,0,'','','no track')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeSubtitleTrack || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	got, ok, err := s.Analysis("old")
	if err != nil || !ok || got.SubtitleRefusal != "no track" || got.SubtitleTrack != nil {
		t.Fatalf("%+v %v %v", got, ok, err)
	}

	in := analysis.Record{SourceID: "film", ServerPath: "/srv/film.mkv", Size: 9, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		State: analysis.StateDone, Kind: diagnose.AnalysisSubtitle, SubtitleTrack: &diagnose.SubtitleTrack{Index: 3, Language: "eng"}}
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Analysis("film"); err != nil || !ok || got.SubtitleTrack == nil || !diagnose.SameTrack(got.SubtitleTrack, in.SubtitleTrack) {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	in.SubtitleTrack = nil
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Analysis("film"); got.SubtitleTrack != nil {
		t.Fatalf("%+v", got)
	}
}
