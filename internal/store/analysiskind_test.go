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
	"github.com/dc83-lab/playdocarr/internal/dovi"
)

// The schema before analyses kept their kind.
const schemaBeforeAnalysisKind = 8

func TestAnHDR10PlusAnalysisRoundTripsItsKindAndCounts(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	in := analysis.Record{SourceID: "h", ServerPath: "/srv/h.mkv", Size: 9, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		State: analysis.StateDone, Kind: diagnose.AnalysisHDR10Plus, HDR10Plus: 1234, SEIMessages: 56, Reason: "r"}
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Analysis("h")
	if err != nil || !ok || got.Kind != in.Kind || got.HDR10Plus != 1234 || got.SEIMessages != 56 || !got.ModTime.Equal(in.ModTime) {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	// A later save of the same file as another kind replaces every field.
	in.Kind, in.HDR10Plus, in.SEIMessages = diagnose.AnalysisDVProfile7, 0, 0
	in.Summary, in.Loss = &dovi.Summary{Frames: 1, Profile: 7}, dovi.LossNone
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Analysis("h"); got.Kind != diagnose.AnalysisDVProfile7 || got.HDR10Plus != 0 || got.SEIMessages != 0 || got.Summary == nil {
		t.Fatalf("%+v", got)
	}
}

// A row stored before analyses kept their kind reads as a profile 7 one.
func TestAnOldAnalysisRowIsAProfile7Analysis(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeAnalysisKind], "ADD COLUMN kind") {
		t.Fatalf("migration %d is not the analysis kind one", schemaBeforeAnalysisKind+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeAnalysisKind] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeAnalysisKind)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO analyses(source_id, item_id, title, server_path, local_path, size, mtime_ns, state,
		summary, loss, reason, error, queued_ns, started_ns, finished_ns, seconds)
		VALUES('old','','','/srv/old.mkv','',1,1,'done','','none','r','',1,1,1,0)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	got, ok, err := s.Analysis("old")
	if err != nil || !ok || got.Kind != "" || analysis.KindOf(got) != diagnose.AnalysisDVProfile7 || got.HDR10Plus != 0 {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
}
