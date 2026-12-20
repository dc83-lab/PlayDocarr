//go:build linux

package fixqueue

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// The disk states a keep-both publish can leave at its partial name, and
// whether the fix record must name that partial as a leftover copy. Each
// state also says what the journal holds as the published file (NewFile):
// on the link route the identity read under the sibling name, which on a
// filesystem that gives a linked name its own inode (mergerfs 2.33) is not
// the partial's inode.
const leftoverCopy = "the verified copy, converted"

type leftoverState struct {
	// publish leaves the disk as the publish did and returns the journaled
	// identity of the published file.
	publish  func(t *testing.T, partial, sibling string) fsops.Identity
	leftover bool
	partial  string // the partial name's content afterwards; "" = absent
	symlink  bool   // the partial name is a symlink afterwards
}

func leftoverStates() map[string]leftoverState {
	identify := func(t *testing.T, path string) fsops.Identity {
		t.Helper()
		id, err := fsops.Identify(path)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// ownInode is a link on a filesystem that gives the linked name its own
	// inode: the sibling is a new file with the same content.
	ownInode := func(t *testing.T, partial, sibling string) fsops.Identity {
		t.Helper()
		if err := os.WriteFile(sibling, []byte(leftoverCopy), 0o644); err != nil {
			t.Fatal(err)
		}
		at, before := identify(t, sibling), identify(t, partial)
		if at.Inode == before.Inode {
			t.Fatal("the simulated link shares the partial's inode")
		}
		return at
	}
	return map[string]leftoverState{
		"link with its own inode, same content": {
			publish:  ownInode,
			leftover: true, partial: leftoverCopy,
		},
		"link sharing the inode": {
			publish: func(t *testing.T, partial, sibling string) fsops.Identity {
				if err := os.Link(partial, sibling); err != nil {
					t.Fatal(err)
				}
				return identify(t, sibling)
			},
			leftover: true, partial: leftoverCopy,
		},
		"partial name holds other content": {
			publish: func(t *testing.T, partial, sibling string) fsops.Identity {
				id := ownInode(t, partial, sibling)
				if err := os.WriteFile(partial, []byte("something else, same length."), 0o644); err != nil {
					t.Fatal(err)
				}
				return id
			},
			partial: "something else, same length.",
		},
		"partial name gone (moved)": {
			publish: func(t *testing.T, partial, sibling string) fsops.Identity {
				if err := os.Rename(partial, sibling); err != nil {
					t.Fatal(err)
				}
				return identify(t, sibling)
			},
		},
		"symlink at the partial name": {
			publish: func(t *testing.T, partial, sibling string) fsops.Identity {
				id := ownInode(t, partial, sibling)
				if err := os.Remove(partial); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Base(sibling), partial); err != nil {
					t.Fatal(err)
				}
				return id
			},
			symlink: true,
		},
	}
}

func leftoverFolder(t *testing.T) (root, partial, sibling string) {
	t.Helper()
	root = t.TempDir()
	dir := filepath.Join(root, "A")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sibling = filepath.Join(dir, "A - direct play.mkv")
	partial, err := fix.PartialPath(sibling, "a-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "A.mkv"), []byte("the original film"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, []byte(leftoverCopy), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, partial, sibling
}

// checkPartialLeft: the decision removed or renamed nothing at the partial
// name.
func checkPartialLeft(t *testing.T, partial string, s leftoverState) {
	t.Helper()
	if s.symlink {
		if fi, err := os.Lstat(partial); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("the symlink at the partial name was touched: %v", err)
		}
		return
	}
	assertContent(t, partial, s.partial)
}

// Journal recovery: a keep-both left planned is resumed, the publish ends
// done, and the fix says whether the partial name is still a copy.
func TestRecoveryDecidesTheLeftoverPartialFromTheJournal(t *testing.T) {
	for name, s := range leftoverStates() {
		t.Run(name, func(t *testing.T) {
			root, partial, sibling := leftoverFolder(t)
			claimed, err := fsops.Identify(partial)
			if err != nil {
				t.Fatal(err)
			}
			j := newMemJournal()
			j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, Converted: partial, NewFile: claimed,
				State: swap.StatePlanned, UpdatedAt: time.Now()})
			store := &memStore{recs: map[string]Record{}}
			store.SaveFix(Record{ID: "a", Batch: "b", SourceID: "src-A", ServerPath: filepath.Join(filepath.Dir(sibling), "A.mkv"),
				Remedy: RemedyP7MELToP81, State: StateRunning, Attempts: 1, Partial: partial, StartedAt: time.Now(),
				Candidate: &fix.Candidate{Sibling: sibling, Partial: partial, Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}})
			sw := &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) {
				p.NewFile = s.publish(t, partial, sibling)
				p.State = swap.StateDone
				return p, nil
			}}
			New(Config{Store: store, Journal: j, Swapper: sw, Roots: []string{root}, Logf: func(string, ...any) {}}).Replay()

			rec, _, _ := store.Fix("a")
			if rec.State != StateDone || rec.Result == nil || rec.Result.Sibling != sibling {
				t.Fatalf("fix %+v", rec)
			}
			want := ""
			if s.leftover {
				want = partial
			}
			if rec.Result.LeftoverPartial != want {
				t.Fatalf("leftover %q, want %q", rec.Result.LeftoverPartial, want)
			}
			assertContent(t, sibling, leftoverCopy)
			checkPartialLeft(t, partial, s)
		})
	}
}

// The attempt's own publish: what PublishSibling journals as NewFile decides
// whether the partial name is reported, on either kind of link.
func TestPublishDecidesTheLeftoverPartialFromTheJournal(t *testing.T) {
	for name, s := range leftoverStates() {
		t.Run(name, func(t *testing.T) {
			root, partial, sibling := leftoverFolder(t)
			j := newMemJournal()
			sw := &fakeSwapper{j: j, publish: func(p swap.Record) (swap.Record, error) {
				p.NewFile = s.publish(t, partial, sibling)
				p.State = swap.StateDone
				return p, nil
			}}
			w := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: j, Swapper: sw, Roots: []string{root},
				Logf: func(string, ...any) {}})
			leftover, err := w.publish("a-1", partial, sibling, fsops.Identity{})
			if err != nil || leftover != s.leftover {
				t.Fatalf("leftover %v (%v), want %v", leftover, err, s.leftover)
			}
			checkPartialLeft(t, partial, s)
		})
	}
}

// The real swap.Swapper on a root that refuses flagged renames: the copy is
// published by link and the partial name is reported as its second name.
func TestPublishByLinkReportsTheLeftoverPartial(t *testing.T) {
	root, partial, sibling := leftoverFolder(t)
	j := newMemJournal()
	s := &swap.Swapper{Journal: j, MoveNoReplace: func(string, string) error {
		return fmt.Errorf("%w: move-no-replace: simulated EINVAL", fsops.ErrUnsupported)
	}}
	w := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: j, Swapper: s, Roots: []string{root},
		Logf: func(string, ...any) {}})
	leftover, err := w.publish("a-1", partial, sibling, fsops.Identity{})
	if err != nil || !leftover {
		t.Fatalf("leftover %v (%v)", leftover, err)
	}
	assertContent(t, partial, leftoverCopy)
	assertContent(t, sibling, leftoverCopy)
}

// A crash after the publish but before the fix was saved: the journal holds
// the keep-both done, and the start-up recovery of the running fix decides
// the leftover from that record, not from the partial's inode.
func TestPublishedBeforeCrashDecidesTheLeftoverPartialFromTheJournal(t *testing.T) {
	for name, s := range leftoverStates() {
		t.Run(name, func(t *testing.T) {
			root, partial, sibling := leftoverFolder(t)
			j := newMemJournal()
			// As in production, the candidate names the claimed partial's
			// inode, read before the publish.
			claimed, err := fsops.Identify(partial)
			if err != nil {
				t.Fatal(err)
			}
			newFile := s.publish(t, partial, sibling)
			j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, Converted: partial, NewFile: newFile,
				State: swap.StateDone, UpdatedAt: time.Now()})
			w := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: j, Roots: []string{root},
				Logf: func(string, ...any) {}})
			c := &fix.Candidate{Sibling: sibling, Partial: partial, Dev: claimed.Device, Ino: claimed.Inode}
			done, ok, _, _ := w.publishedBeforeCrash(Record{ID: "a", Attempts: 1, State: StateRunning, Candidate: c})
			// Recognised from the journal on either kind of link, a link
			// with its own inode included.
			if !ok || done.Result == nil {
				t.Fatalf("not recognised as published: %+v", done)
			}
			want := ""
			if s.leftover {
				want = partial
			}
			if done.Result.LeftoverPartial != want {
				t.Fatalf("leftover %q, want %q", done.Result.LeftoverPartial, want)
			}
			checkPartialLeft(t, partial, s)
		})
	}
}

// crashedAfterPublish is the start after a keep-both by link reached done in
// the journal but the fix was not saved: the fix is still running and names
// the claimed partial's inode, read before the publish. publish leaves the
// disk as the publish did (and after) and returns the journaled NewFile.
func crashedAfterPublish(t *testing.T, publish func(partial, sibling string) fsops.Identity) (store *memStore, partial, sibling string) {
	t.Helper()
	root, partial, sibling := leftoverFolder(t)
	claimed, err := fsops.Identify(partial)
	if err != nil {
		t.Fatal(err)
	}
	j := newMemJournal()
	j.Save(swap.Record{JobID: "a-1", Op: swap.OpKeepBoth, Path: sibling, Converted: partial,
		NewFile: publish(partial, sibling), State: swap.StateDone, UpdatedAt: time.Now()})
	store = &memStore{recs: map[string]Record{}}
	store.SaveFix(Record{ID: "a", Batch: "b", SourceID: "src-A", ServerPath: filepath.Join(filepath.Dir(sibling), "A.mkv"),
		Remedy: RemedyP7MELToP81, State: StateRunning, Attempts: 1, Partial: partial, StartedAt: time.Now(),
		Candidate: &fix.Candidate{Sibling: sibling, Partial: partial, Dev: claimed.Device, Ino: claimed.Inode,
			Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}})
	w := New(Config{Store: store, Journal: j, Roots: []string{root}, Logf: func(string, ...any) {}})
	if err := w.requeueInterrupted(); err != nil {
		t.Fatal(err)
	}
	return store, partial, sibling
}

// A publish by a link with its own inode (mergerfs 2.33), not saved before a
// stop, is recorded as done from the journal: the partial is named as the
// leftover copy and stays on disk, although it has one name only.
func TestRequeueKeepsThePartialOfAPublishByALinkWithItsOwnInode(t *testing.T) {
	ownInode := leftoverStates()["link with its own inode, same content"].publish
	store, partial, sibling := crashedAfterPublish(t, func(partial, sibling string) fsops.Identity {
		return ownInode(t, partial, sibling)
	})
	rec, _, _ := store.Fix("a")
	if rec.State != StateDone || rec.Result == nil || rec.Result.Sibling != sibling || rec.Result.LeftoverPartial != partial {
		t.Fatalf("fix %+v (result %+v)", rec, rec.Result)
	}
	assertContent(t, partial, leftoverCopy)
	assertContent(t, sibling, leftoverCopy)
}

// A journaled keep-both whose sibling name was since given another file is
// not a publish to record; the attempt is interrupted as before, and nothing
// is removed: the journal says the partial was published, so it is no
// unfinished partial of the fix's own.
func TestRequeueDoesNotRecogniseAJournaledPublishWhoseSiblingWasReplaced(t *testing.T) {
	const other = "another file under the copy's name"
	ownInode := leftoverStates()["link with its own inode, same content"].publish
	store, partial, sibling := crashedAfterPublish(t, func(partial, sibling string) fsops.Identity {
		id := ownInode(t, partial, sibling)
		if err := os.Remove(sibling); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sibling, []byte(other), 0o644); err != nil {
			t.Fatal(err)
		}
		return id
	})
	rec, _, _ := store.Fix("a")
	if rec.State == StateDone || rec.Result != nil {
		t.Fatalf("recognised as published: %+v", rec)
	}
	if rec.State != StateQueued || rec.Crashes != 1 {
		t.Fatalf("fix %+v", rec)
	}
	assertContent(t, partial, leftoverCopy)
	assertContent(t, sibling, other)
}

// A replace journaled under the attempt never reports a partial leftover,
// even where the partial name holds the copy's content.
func TestLeftoverOfAReplaceIsNeverReported(t *testing.T) {
	root, partial, sibling := leftoverFolder(t)
	id, err := fsops.Identify(partial)
	if err != nil {
		t.Fatal(err)
	}
	j := newMemJournal()
	j.Save(swap.Record{JobID: "a-1", Op: swap.OpReplace, Path: sibling, Converted: partial, NewFile: id,
		State: swap.StateDone, UpdatedAt: time.Now()})
	w := New(Config{Store: &memStore{recs: map[string]Record{}}, Journal: j, Roots: []string{root}, Logf: func(string, ...any) {}})
	if w.leftoverOfPublish("a-1", &fix.Candidate{Sibling: sibling, Partial: partial, Dev: id.Device, Ino: id.Inode}) {
		t.Fatal("a replace reported a partial leftover")
	}
}
