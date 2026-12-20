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

// The schema before analyses kept a remux refusal.
const schemaBeforeRemuxRefusal = 17

// A database written before remux analyses opens, keeps its analysis rows
// (with an empty refusal) and then round-trips the new field.
func TestAnOlderDatabaseKeepsItsAnalysesAndStoresARemuxRefusal(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeRemuxRefusal], "ADD COLUMN remux_refusal") {
		t.Fatalf("migration %d is not the remux refusal one", schemaBeforeRemuxRefusal+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeRemuxRefusal] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeRemuxRefusal)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO analyses(source_id, item_id, title, server_path, local_path, size, mtime_ns, state,
		summary, loss, reason, error, queued_ns, started_ns, finished_ns, seconds, kind, hdr10plus, sei_messages)
		VALUES('old','','','/srv/old.mkv','',1,1,'done','','','r','',1,1,1,0,'hdr10plus',12,3)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeRemuxRefusal || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	got, ok, err := s.Analysis("old")
	if err != nil || !ok || got.Kind != diagnose.AnalysisHDR10Plus || got.HDR10Plus != 12 || got.SEIMessages != 3 || got.RemuxRefusal != "" {
		t.Fatalf("%+v %v %v", got, ok, err)
	}

	in := analysis.Record{SourceID: "ts", ServerPath: "/srv/a.ts", Size: 9, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		State: analysis.StateDone, Kind: diagnose.AnalysisRemux, RemuxRefusal: "stream 2 is of type data; the copy would drop it"}
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	got, ok, err = s.Analysis("ts")
	if err != nil || !ok || got.Kind != diagnose.AnalysisRemux || got.RemuxRefusal != in.RemuxRefusal {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	// A later save without a refusal clears it.
	in.RemuxRefusal = ""
	if err := s.SaveAnalysis(in); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Analysis("ts"); got.RemuxRefusal != "" {
		t.Fatalf("%+v", got)
	}
	all, err := s.Analyses()
	if err != nil || len(all) != 2 {
		t.Fatalf("%d records: %v", len(all), err)
	}
}
