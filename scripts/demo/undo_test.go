package main

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// "Undo this fix" on a seeded stage 3 fix does what it does on a real
// install: the journal holds each copy's finished side-by-side publication,
// so the real worker takes the copy's stand-in out of view under its hidden
// name and the fix reads undone. Where the doctor cannot change library files
// (off Linux) the undo is refused and nothing moves, as on a real install
// there.
func TestUndoOfASeededStage3Fix(t *testing.T) {
	dir := t.TempDir()
	if err := seed(dir); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	roots := []string{filepath.Join(localMedia, "movies"), filepath.Join(localMedia, "shows")}
	w := fixqueue.New(fixqueue.Config{Store: db, Journal: db, Roots: roots})
	h := server.New(server.Config{Fixes: w, Prefs: db}).Handler()
	_, idErr := fsops.Identify(localPath(byTitle(remuxFilm).MediaSources[0].Path))
	moves := !errors.Is(idErr, fsops.ErrUnsupported)

	for _, id := range []string{"demo-fix-11", "demo-fix-12", "demo-fix-13"} {
		rec, ok, err := db.Fix(id)
		if err != nil || !ok || rec.State != fixqueue.StateDone || rec.Result == nil {
			t.Fatalf("%s: %+v, %v, %v", id, rec, ok, err)
		}
		pub, ok, err := db.Job(rec.JobID())
		if err != nil || !ok || pub.Op != swap.OpKeepBoth || pub.State != swap.StateDone || pub.Path != rec.Result.Sibling {
			t.Fatalf("%s: journal %+v, %v, %v", id, pub, ok, err)
		}
		hidden := swap.UndoneName(pub.Path, pub.JobID)

		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, httptest.NewRequest("POST", "http://127.0.0.1:8787/api/v1/fixes/"+id+"/undo", nil))
		after, _, err := db.Fix(id)
		if err != nil {
			t.Fatal(err)
		}
		_, visErr := os.Lstat(pub.Path)
		_, hidErr := os.Lstat(hidden)
		if !moves {
			if rw.Code != 409 || after.State != fixqueue.StateDone || visErr != nil || hidErr == nil {
				t.Errorf("%s off Linux: %d %s; fix %s; copy %v, hidden %v", id, rw.Code, rw.Body, after.State, visErr, hidErr)
			}
			continue
		}
		var body struct {
			Undo swap.Record `json:"undo"`
		}
		if rw.Code != 202 || json.Unmarshal(rw.Body.Bytes(), &body) != nil {
			t.Errorf("%s: %d %s", id, rw.Code, rw.Body)
			continue
		}
		switch {
		case body.Undo.Op != swap.OpUndoKeepBoth || body.Undo.State != swap.StateDone || body.Undo.Undoes != pub.JobID:
			t.Errorf("%s: undo journaled %+v", id, body.Undo)
		case after.State != fixqueue.StateUndone || after.UndoJournalID != body.Undo.JobID:
			t.Errorf("%s: fix %s, undo journal %q", id, after.State, after.UndoJournalID)
		case !errors.Is(visErr, os.ErrNotExist):
			t.Errorf("%s: the copy %s is still in view: %v", id, pub.Path, visErr)
		case hidErr != nil:
			t.Errorf("%s: the copy is not under its hidden name %s: %v", id, hidden, hidErr)
		}
	}
}
