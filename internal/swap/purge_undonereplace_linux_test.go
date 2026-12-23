package swap

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// An undone replace on a real filesystem: its converted file goes while the
// original is under the film's name, and stays when anything else is there.
func TestPurgeUndoneReplaceOnDisk(t *testing.T) {
	for _, other := range []bool{false, true} {
		path, done := replaced(t)
		j := &memJournal{}
		s := &Swapper{Journal: j}
		undo, err := s.UndoReplace("u1", done)
		if err != nil {
			t.Fatal(err)
		}
		if other {
			if err := os.Rename(path, path+".away"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("an upgrade"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		_, err = s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneReplace, Job: "u1", Path: undo.Quarantine,
			Identity: undo.NewFile, Visible: path, VisibleIdentity: undo.Original})
		_, there := os.Lstat(undo.Quarantine)
		if other && (!errors.Is(err, ErrConflict) || there != nil) {
			t.Fatalf("another file under %s: %v, the converted file: %v", filepath.Base(path), err, there)
		}
		if !other {
			id, idErr := fsops.Identify(path)
			if err != nil || !errors.Is(there, os.ErrNotExist) || idErr != nil || !id.Same(undo.Original) {
				t.Fatalf("purge %v, the converted file %v, the film %v", err, there, idErr)
			}
		}
	}
}
