package server

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

func TestJournalIsListedReadOnlyNewestFirst(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	db.Save(swap.Record{JobID: "f1-1", Op: swap.OpKeepBoth, Path: "/library/a - direct play.mkv", State: swap.StateDone, UpdatedAt: t0})
	db.Save(swap.Record{JobID: "f2-1", Op: swap.OpKeepBoth, Path: "/library/b - direct play.mkv", State: swap.StateConflict,
		Note: "the sibling name holds a different file; nothing was touched", UpdatedAt: t0.Add(time.Minute)})
	db.Save(swap.Record{JobID: "f3-1", Op: swap.OpKeepBoth, Path: "/library/c - direct play.mkv", State: swap.StatePlanned, UpdatedAt: t0.Add(2 * time.Minute)})
	s := httptest.NewServer(New(Config{Journal: db, Token: "t"}).Handler())
	defer s.Close()

	if resp, _ := do(t, "GET", s.URL+"/api/v1/journal", "", ""); resp.StatusCode != 401 {
		t.Fatalf("the journal needs the token: %d", resp.StatusCode)
	}
	resp, m := do(t, "GET", s.URL+"/api/v1/journal", "t", "")
	recs, _ := m["records"].([]any)
	if resp.StatusCode != 200 || len(recs) != 3 || recs[0].(map[string]any)["job_id"] != "f3-1" {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	_, m = do(t, "GET", s.URL+"/api/v1/journal?state=conflict", "t", "")
	recs, _ = m["records"].([]any)
	if len(recs) != 1 || recs[0].(map[string]any)["note"] == "" || recs[0].(map[string]any)["op"] != "keep_both" {
		t.Fatalf("state filter: %v", m)
	}
	_, m = do(t, "GET", s.URL+"/api/v1/journal?limit=1", "t", "")
	if recs, _ = m["records"].([]any); len(recs) != 1 {
		t.Fatalf("limit: %v", m)
	}
	_, m = do(t, "GET", s.URL+"/api/v1/journal?state=refused", "t", "")
	if recs, ok := m["records"].([]any); !ok || len(recs) != 0 {
		t.Fatalf("an empty list, not null: %v", m)
	}
	for _, q := range []string{"?limit=0", "?limit=501", "?limit=x", "?state=undone"} {
		if resp, m := do(t, "GET", s.URL+"/api/v1/journal"+q, "t", ""); resp.StatusCode != 400 || m["error"] != "bad_request" {
			t.Fatalf("%s: %d %v", q, resp.StatusCode, m)
		}
	}
	for _, method := range []string{"POST", "DELETE", "PUT"} {
		if resp, _ := do(t, method, s.URL+"/api/v1/journal", "t", "{}"); resp.StatusCode != 405 {
			t.Fatalf("%s must not change the journal: %d", method, resp.StatusCode)
		}
	}

	none := httptest.NewServer(New(Config{}).Handler())
	defer none.Close()
	if resp, m := do(t, "GET", none.URL+"/api/v1/journal", "", ""); resp.StatusCode != 503 || m["error"] != "journal_unavailable" {
		t.Fatalf("no journal: %d %v", resp.StatusCode, m)
	}
}

// recordsFixer answers Records only; any other Fixer call panics.
type recordsFixer struct {
	Fixer
	recs []fixqueue.Record
	err  error
}

func (f recordsFixer) Records() ([]fixqueue.Record, error) { return f.recs, f.err }

// The journal view says which records are of an SRT subtitle file beside a
// film, so a client words them without GET /fixes: by the fix the job belongs
// to, and by a .srt library name when the fix store does not answer.
func TestJournalTellsASubtitleFileFromACopy(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	db.Save(swap.Record{JobID: "s-1-1", Op: swap.OpKeepBoth, Path: "/library/B.eng.srt", State: swap.StateDone, UpdatedAt: t0})
	db.Save(swap.Record{JobID: "u1", Op: swap.OpUndoKeepBoth, Undoes: "s-1-1", Path: "/library/B.eng.srt", State: swap.StateDone, UpdatedAt: t0.Add(time.Minute)})
	db.Save(swap.Record{JobID: "p1", Op: swap.OpPurge, Purges: "s-1-1", Path: "/library/.B.eng.srt.dpd-undone-s-1-1", State: swap.StateDone, UpdatedAt: t0.Add(2 * time.Minute)})
	db.Save(swap.Record{JobID: "c-1-1", Op: swap.OpKeepBoth, Path: "/library/C - direct play.mkv", State: swap.StateDone, UpdatedAt: t0.Add(3 * time.Minute)})
	db.Save(swap.Record{JobID: "u2", Op: swap.OpUndoKeepBoth, Undoes: "c-1-1", Path: "/library/C - direct play.mkv", State: swap.StateDone, UpdatedAt: t0.Add(4 * time.Minute)})
	fixes := []fixqueue.Record{{ID: "s-1", Remedy: fixqueue.RemedySRTSidecar}, {ID: "c-1", Remedy: fixqueue.RemedyRemuxToMKV}}

	subs := func(f Fixer) string {
		s := httptest.NewServer(New(Config{Journal: db, Fixes: f, Token: "t"}).Handler())
		defer s.Close()
		resp, m := do(t, "GET", s.URL+"/api/v1/journal", "t", "")
		recs, _ := m["records"].([]any)
		if resp.StatusCode != 200 || len(recs) != 5 {
			t.Fatalf("%d %v", resp.StatusCode, m)
		}
		out := map[string]bool{}
		for _, r := range recs {
			rec := r.(map[string]any)
			if rec["path"] == "" || rec["state"] != "done" {
				t.Fatalf("the stored record is shown whole: %v", rec)
			}
			out[rec["job_id"].(string)] = rec["subtitle_file"] == true
		}
		return fmt.Sprint(out)
	}
	want := map[string]bool{"s-1-1": true, "u1": true, "p1": true, "c-1-1": false, "u2": false}
	if got := subs(recordsFixer{recs: fixes}); got != fmt.Sprint(want) {
		t.Errorf("by the fix: %v, want %v", got, want)
	}
	// Without the fix store a publication or its undo is told by its .srt
	// name; a purge's hidden name is not read that way.
	want["p1"] = false
	if got := subs(recordsFixer{err: errors.New("disk")}); got != fmt.Sprint(want) {
		t.Errorf("by the name, fix store failing: %v, want %v", got, want)
	}
	if got := subs(nil); got != fmt.Sprint(want) {
		t.Errorf("by the name, no fixes: %v, want %v", got, want)
	}
}
