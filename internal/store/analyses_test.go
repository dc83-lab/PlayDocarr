package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/dovi"
)

func TestAnalysesRoundTripQueueOrderAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	mt := time.Date(2025, 5, 6, 7, 8, 9, 123456789, time.UTC)
	save := func(r analysis.Record) {
		t.Helper()
		if err := s.SaveAnalysis(r); err != nil {
			t.Fatal(err)
		}
	}
	// Queued out of id order: the queue is by time, not by key.
	save(analysis.Record{SourceID: "b", State: analysis.StateQueued, QueuedAt: t0.Add(2 * time.Second)})
	save(analysis.Record{SourceID: "a", State: analysis.StateQueued, QueuedAt: t0.Add(3 * time.Second)})
	save(analysis.Record{SourceID: "c", ItemID: "i", Title: "T", ServerPath: "/srv/c.mkv", LocalPath: "/l/c.mkv",
		Size: 42, ModTime: mt, State: analysis.StateRunning, QueuedAt: t0.Add(time.Second), StartedAt: t0.Add(time.Minute)})
	save(analysis.Record{SourceID: "d", State: analysis.StateDone, Summary: &dovi.Summary{Frames: 10, Profile: 7, Layer: dovi.LayerMEL},
		Loss: dovi.LossNone, Reason: "r", QueuedAt: t0, FinishedAt: t0.Add(time.Hour), Seconds: 1.5})

	next, ok, err := s.NextQueuedAnalysis()
	if err != nil || !ok || next.SourceID != "b" {
		t.Fatalf("oldest queued first: %+v %v %v", next, ok, err)
	}
	s.Close()

	s = open(t, path) // a restart: the running one goes back to the queue, at its old place
	defer s.Close()
	if n, err := s.RequeueRunningAnalyses(); err != nil || n != 1 {
		t.Fatalf("requeue: %d %v", n, err)
	}
	c, ok, err := s.Analysis("c")
	if err != nil || !ok || c.State != analysis.StateQueued || !c.StartedAt.IsZero() ||
		!c.ModTime.Equal(mt) || c.Size != 42 || c.LocalPath != "/l/c.mkv" || c.ServerPath != "/srv/c.mkv" || c.Title != "T" {
		t.Fatalf("%+v %v %v", c, ok, err)
	}
	if next, _, _ = s.NextQueuedAnalysis(); next.SourceID != "c" {
		t.Fatalf("the interrupted one keeps its place: %s", next.SourceID)
	}
	d, _, _ := s.Analysis("d")
	if d.Summary == nil || d.Summary.Layer != dovi.LayerMEL || d.Loss != dovi.LossNone || d.Seconds != 1.5 || !d.FinishedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("%+v", d)
	}
	if _, ok, err := s.Analysis("zz"); ok || err != nil {
		t.Fatalf("missing: %v %v", ok, err)
	}
	list, err := s.Analyses()
	if err != nil || len(list) != 4 || list[0].SourceID != "c" || list[3].SourceID != "d" {
		t.Fatalf("queue first, results after: %+v %v", list, err)
	}
	if n, err := s.ClearAnalysisQueue(); err != nil || n != 3 {
		t.Fatalf("clear: %d %v", n, err)
	}
	if list, _ = s.Analyses(); len(list) != 1 || list[0].SourceID != "d" {
		t.Fatalf("results are kept: %+v", list)
	}
	if err := s.DeleteAnalysis("d"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Analysis("d"); ok {
		t.Fatal("deleted")
	}
}
