//go:build linux

package swap

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

type memJournal struct{ recs []Record }

func (m *memJournal) Save(r Record) error { m.recs = append(m.recs, r); return nil }
func (m *memJournal) last() Record        { return m.recs[len(m.recs)-1] }

// copyNow is the identity of the copy at p as its verification would have
// recorded it: read now, just before Replace. A read that fails gives the
// zero identity, which Replace never matches.
func copyNow(p string) fsops.Identity {
	id, _ := fsops.Identify(p)
	return id
}

func put(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}
func get(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

// lib builds a directory with the original A under the library name and the
// converted A' under a temp name, and returns the identity of A as a plan
// would have recorded it.
func lib(t *testing.T) (dir, path, conv string, orig fsops.Identity) {
	t.Helper()
	dir = t.TempDir()
	path, conv = filepath.Join(dir, "Film (2020).mkv"), filepath.Join(dir, ".Film (2020).mkv.dpd-tmp-j1")
	put(t, path, "A original")
	put(t, conv, "A' converted")
	orig, err := fsops.Identify(path)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestReplaceHappyPath(t *testing.T) {
	_, path, conv, orig := lib(t)
	j := &memJournal{}
	s := &Swapper{Journal: j}
	r, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if err != nil {
		t.Fatal(err)
	}
	if get(t, path) != "A' converted" || get(t, r.Retention) != "A original" {
		t.Fatal("wrong files after replace")
	}
	if _, err := os.Stat(conv); !os.IsNotExist(err) {
		t.Fatal("temp name should be gone")
	}
	if j.last().State != StateDone {
		t.Fatalf("state %s", j.last().State)
	}
}

// The acceptance test of the no-overwrite invariant (A / A' / B).
// A is the original, A' its conversion. After the job checked A and before
// it exchanges, a download manager imports an upgrade B over the library
// name. A rename-based swap would now destroy B and report success.
// Required outcome: B is under the library name, byte for byte; A' still
// exists; the job reports a conflict.
func TestConcurrentImportIsNotLost_BeforeExchange(t *testing.T) {
	dir, path, conv, orig := lib(t)
	j := &memJournal{}
	s := &Swapper{Journal: j}
	s.Hooks.BeforeExchange = func() {
		// The importer's own act: write B beside and rename it over the name.
		b := filepath.Join(dir, "incoming")
		put(t, b, "B upgraded release")
		if err := os.Rename(b, path); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, path) != "B upgraded release" {
		t.Fatalf("B was lost: library name now holds %q", get(t, path))
	}
	if get(t, r.Quarantine) != "A' converted" {
		t.Fatal("converted file must survive in quarantine")
	}
	if j.last().State != StateConflict {
		t.Fatalf("state %s", j.last().State)
	}
}

// Between the copy's verification and the exchange, another program renames
// B over the library name: the replace is a journaled conflict and nothing is
// renamed — B keeps the name, the copy stays under its own name, nothing is
// parked or quarantined.
func TestReplaceRefusesAForeignOriginalWithNothingRenamed(t *testing.T) {
	_, path, conv, orig := lib(t)
	verified := copyNow(conv)
	importOver(t, path, "B upgraded release")
	j := &memJournal{}
	r, err := (&Swapper{Journal: j}).Replace("j1", path, conv, orig, verified)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), OriginalNotVerified) {
		t.Fatalf("want a conflict, got %v", err)
	}
	if get(t, path) != "B upgraded release" || get(t, conv) != "A' converted" {
		t.Fatal("a name changed")
	}
	gone(t, r.Retention)
	gone(t, r.Quarantine)
	if len(j.recs) != 1 || j.recs[0].State != StateConflict {
		t.Fatalf("journal %+v", j.recs)
	}
}

// The copy changed after it was verified (rewritten in place, or another
// file under its name): it is not exchanged; both names keep their files.
func TestReplaceRefusesACopyChangedAfterVerification(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, conv string){
		"rewritten": func(t *testing.T, conv string) { put(t, conv, "A' changed afterwards") },
		"replaced":  func(t *testing.T, conv string) { importOver(t, conv, "A' changed afterwards") },
	} {
		t.Run(name, func(t *testing.T) {
			_, path, conv, orig := lib(t)
			verified := copyNow(conv)
			change(t, conv)
			j := &memJournal{}
			r, err := (&Swapper{Journal: j}).Replace("j1", path, conv, orig, verified)
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), CopyNotVerified) {
				t.Fatalf("want a conflict, got %v", err)
			}
			if get(t, path) != "A original" || get(t, conv) != "A' changed afterwards" {
				t.Fatal("a name changed")
			}
			gone(t, r.Retention)
			gone(t, r.Quarantine)
			if len(j.recs) != 1 || j.recs[0].State != StateConflict || !j.recs[0].NewFile.Same(verified) {
				t.Fatalf("journal %+v", j.recs)
			}
		})
	}
}

// Unchanged since verification: the exchange runs and journals the copy's
// verified identity.
func TestReplaceExchangesTheVerifiedPair(t *testing.T) {
	_, path, conv, orig := lib(t)
	verified := copyNow(conv)
	j := &memJournal{}
	r, err := (&Swapper{Journal: j}).Replace("j1", path, conv, orig, verified)
	if err != nil || r.State != StateDone || !r.NewFile.Same(verified) {
		t.Fatalf("%+v %v", r, err)
	}
	if get(t, path) != "A' converted" || get(t, r.Retention) != "A original" {
		t.Fatal("not exchanged")
	}
}

// Same race, but B arrives before the job even starts its checks.
func TestChangedLibraryFileIsRefused(t *testing.T) {
	_, path, conv, orig := lib(t)
	put(t, path, "B upgraded release")
	s := &Swapper{Journal: &memJournal{}}
	_, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, path) != "B upgraded release" {
		t.Fatal("B was lost")
	}
}

// B arrives right after the exchange: it overwrites A' (the importer's act,
// not ours). The original A must still be parked and intact.
func TestImportAfterExchangeKeepsOriginal(t *testing.T) {
	dir, path, conv, orig := lib(t)
	s := &Swapper{Journal: &memJournal{}}
	s.Hooks.AfterExchange = func() {
		b := filepath.Join(dir, "incoming")
		put(t, b, "B upgraded release")
		if err := os.Rename(b, path); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if err != nil {
		t.Fatal(err)
	}
	if get(t, path) != "B upgraded release" || get(t, r.Retention) != "A original" {
		t.Fatal("B or A lost")
	}
}

// Another program puts X over the copy's temp name after the last check and
// before the exchange: X is not published. The original is back under the
// library name, X under the temp name, and nothing is parked or quarantined.
func TestCopySwappedBeforeExchangeIsNotPublished(t *testing.T) {
	_, path, conv, orig := lib(t)
	j := &memJournal{}
	s := &Swapper{Journal: j}
	s.Hooks.BeforeExchange = func() { importOver(t, conv, "X another file") }
	r, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if !errors.Is(err, ErrConflict) || !strings.HasPrefix(r.Note, CopySwapped) || j.last().State != StateConflict {
		t.Fatalf("want a conflict, got %v %+v", err, j.last())
	}
	if back, err := fsops.Identify(path); err != nil || !back.Same(orig) {
		t.Fatalf("the original is not back under its name: %v", err)
	}
	if get(t, conv) != "X another file" {
		t.Fatal("the other file lost its name")
	}
	gone(t, r.Retention)
	gone(t, r.Quarantine)
}

// The same, with a crash right after the exchange: the restart cannot tell
// that file from one imported over a good exchange whose journal write was
// lost, so in both histories, and once the journal says "exchanged", the file
// keeps the library name, nothing moves and the job is a conflict.
func TestResumeOfAnExchangeWithAForeignFileAtTheName(t *testing.T) {
	_, path, conv, orig := lib(t)
	newID := copyNow(conv)
	importOver(t, conv, "X another file")
	if err := fsops.Exchange(conv, path); err != nil { // the step before the crash
		t.Fatal(err)
	}
	r := Record{JobID: "j1", Op: OpReplace, Path: path, Converted: conv, Original: orig, NewFile: newID, State: StatePlanned}
	r.Retention, r.Quarantine = Names(path, "j1")
	j := &memJournal{}
	if _, err := (&Swapper{Journal: j}).Resume(r); !errors.Is(err, ErrConflict) || j.last().State != StateConflict ||
		!strings.HasPrefix(j.last().Note, CopyUnconfirmed) || !strings.Contains(j.last().Note, conv) {
		t.Fatalf("want a conflict, got %v %+v", err, j.last())
	}
	if get(t, path) != "X another file" || get(t, conv) != "A original" {
		t.Fatal("a file was touched")
	}

	for st, why := range map[State]string{StatePlanned: CopyUnconfirmed, StateExchanged: CopyOverwritten} {
		_, path, conv, orig := lib(t)
		newID := copyNow(conv)
		if err := fsops.Exchange(conv, path); err != nil {
			t.Fatal(err)
		}
		importOver(t, path, "B upgraded release")
		r := Record{JobID: "j1", Op: OpReplace, Path: path, Converted: conv, Original: orig, NewFile: newID, State: st}
		r.Retention, r.Quarantine = Names(path, "j1")
		out, err := (&Swapper{Journal: j}).Resume(r)
		if !errors.Is(err, ErrConflict) || out.State != StateConflict || !strings.HasPrefix(out.Note, why) {
			t.Fatalf("%s: want a conflict, got %v %+v", st, err, out)
		}
		if get(t, path) != "B upgraded release" || get(t, conv) != "A original" {
			t.Fatalf("%s: a file was touched", st)
		}
	}
}

// A copy already published beside the original goes back to its own name and
// stays there when either name cannot be read right after the exchange.
func TestUnreadablePublishedCopyStaysUnderItsOwnName(t *testing.T) {
	for _, displaced := range []bool{false, true} {
		_, path, conv, orig := lib(t)
		verified := copyNow(conv)
		j := &memJournal{}
		s := &Swapper{Journal: j}
		unreadable, why := path, CopyUnread
		if displaced {
			unreadable, why = conv, "the file the exchange displaced could not be read"
		}
		reads, exchanged := 0, false
		s.Hooks.BeforeExchange = func() { exchanged = true }
		s.identify = func(p string) (fsops.Identity, error) {
			if exchanged && p == unreadable {
				if reads++; reads == 1 { // a passing error: the next read works
					return fsops.Identity{}, os.ErrPermission
				}
			}
			return fsops.Identify(p)
		}
		r, err := s.Replace(LaterReplaceJob("j1"), path, conv, orig, verified)
		if !errors.Is(err, ErrConflict) || !strings.HasPrefix(r.Note, why) || !CopyStays(r) || j.last().State != StateConflict {
			t.Fatalf("want a conflict, got %v %+v", err, j.last())
		}
		if get(t, path) != "A original" || get(t, conv) != "A' converted" {
			t.Fatal("the files are not back under their names")
		}
		gone(t, r.Retention)
		gone(t, r.Quarantine)
	}
}

// An upgrade imported over the film right before the exchange that follows a
// side-by-side publish: the upgrade gets its name back, and the copy, a
// visible library file, its own; it is never quarantined. The same when the
// service died right after that exchange.
func TestAnImportNeverHidesAPublishedCopy(t *testing.T) {
	for _, crashed := range []bool{false, true} {
		_, path, conv, orig := lib(t)
		verified := copyNow(conv)
		j := &memJournal{}
		s := &Swapper{Journal: j}
		var r Record
		var err error
		if crashed {
			importOver(t, path, "B upgraded release")
			if err := fsops.Exchange(conv, path); err != nil {
				t.Fatal(err)
			}
			open := Record{JobID: LaterReplaceJob("j1"), Op: OpReplace, Path: path, Converted: conv, Original: orig, NewFile: verified, State: StatePlanned}
			open.Retention, open.Quarantine = Names(path, open.JobID)
			r, err = s.Resume(open)
		} else {
			s.Hooks.BeforeExchange = func() { importOver(t, path, "B upgraded release") }
			r, err = s.Replace(LaterReplaceJob("j1"), path, conv, orig, verified)
		}
		if !errors.Is(err, ErrConflict) || !CopyStays(r) || j.last().State != StateConflict {
			t.Fatalf("crashed %v: want a conflict, got %v %+v", crashed, err, j.last())
		}
		if get(t, path) != "B upgraded release" || get(t, conv) != "A' converted" {
			t.Fatalf("crashed %v: the files are not back under their names", crashed)
		}
		gone(t, r.Retention)
		gone(t, r.Quarantine)
	}
}

// A restart that finds the original under its name and another file under the
// temp name moves nothing and never calls that file the copy.
func TestResumeWithAForeignFileAtTheTempName(t *testing.T) {
	_, path, conv, orig := lib(t)
	r := Record{JobID: "j1", Op: OpReplace, Path: path, Converted: conv, Original: orig, NewFile: copyNow(conv), State: StatePlanned}
	r.Retention, r.Quarantine = Names(path, "j1")
	importOver(t, conv, "X another file")
	out, err := (&Swapper{Journal: &memJournal{}}).Resume(r)
	if !errors.Is(err, ErrConflict) || out.State != StateConflict || !CopyLost(out) {
		t.Fatalf("want a conflict, got %v %+v", err, out)
	}
	if get(t, path) != "A original" || get(t, conv) != "X another file" {
		t.Fatal("a file was touched")
	}
}

func TestResumeAfterCrashBetweenExchangeAndParking(t *testing.T) {
	_, path, conv, orig := lib(t)
	newID, _ := fsops.Identify(conv)
	if err := fsops.Exchange(conv, path); err != nil { // the step that happened before the crash
		t.Fatal(err)
	}
	r := Record{JobID: "j1", Path: path, Converted: conv, Original: orig, NewFile: newID, State: StatePlanned}
	r.Retention, r.Quarantine = Names(path, "j1")
	j := &memJournal{}
	out, err := (&Swapper{Journal: j}).Resume(r)
	if err != nil {
		t.Fatal(err)
	}
	if get(t, path) != "A' converted" || get(t, out.Retention) != "A original" || j.last().State != StateDone {
		t.Fatal("resume did not finish the job")
	}
}

// The original was parked, the folder sync of the final save failed, and
// another program then imported over the film or renamed it away: the restart
// touches nothing, ends the job and says where the original is parked.
func TestResumeAfterAnUnsavedParkingNamesTheHeldOriginal(t *testing.T) {
	for name, tc := range map[string]struct {
		strike func(t *testing.T, path string)
		why    string
	}{
		"imported over": {func(t *testing.T, path string) { importOver(t, path, "B upgraded release") }, CopyOverwritten},
		"renamed away": {func(t *testing.T, path string) {
			if err := os.Rename(path, path+".moved"); err != nil {
				t.Fatal(err)
			}
		}, CopyUnread},
	} {
		t.Run(name, func(t *testing.T) {
			_, path, conv, orig := lib(t)
			j := &memJournal{}
			s := &Swapper{Journal: j}
			prev := syncDir
			t.Cleanup(func() { syncDir = prev })
			syncDir = func(string) error { return os.ErrDeadlineExceeded }
			open, err := s.Replace("j1", path, conv, orig, copyNow(conv))
			if !errors.Is(err, os.ErrDeadlineExceeded) || open.State != StateExchanged || j.last().State != StateExchanged {
				t.Fatalf("%v %+v", err, open)
			}
			syncDir = prev
			tc.strike(t, path)

			r, err := s.Resume(j.last())
			if !errors.Is(err, ErrConflict) || j.last().State != StateConflict || !strings.HasPrefix(r.Note, tc.why) || !OriginalHeld(r) {
				t.Fatalf("want a conflict naming %s, got %v %+v", r.Retention, err, r)
			}
			if held, err := fsops.Identify(r.Retention); err != nil || !held.Same(orig) {
				t.Fatalf("the original is not at its held name: %v", err)
			}
			gone(t, conv)
			gone(t, r.Quarantine)
			if tc.why == CopyOverwritten {
				if get(t, path) != "B upgraded release" {
					t.Fatal("the import was touched")
				}
			} else if gone(t, path); get(t, path+".moved") != "A' converted" {
				t.Fatal("the moved film was touched")
			}
		})
	}
}

func TestResumeIsIdempotent(t *testing.T) {
	_, path, conv, orig := lib(t)
	j := &memJournal{}
	s := &Swapper{Journal: j}
	r, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if err != nil {
		t.Fatal(err)
	}
	r.State = StateExchanged // pretend the last journal write was lost
	if _, err := s.Resume(r); err != nil {
		t.Fatal(err)
	}
	if get(t, path) != "A' converted" || get(t, r.Retention) != "A original" {
		t.Fatal("second run changed files")
	}
}

func TestRetentionNameTakenDoesNotOverwrite(t *testing.T) {
	_, path, conv, orig := lib(t)
	ret, _ := Names(path, "j1")
	put(t, ret, "someone else's file")
	s := &Swapper{Journal: &memJournal{}}
	_, err := s.Replace("j1", path, conv, orig, copyNow(conv))
	if err == nil {
		t.Fatal("must report that the original could not be parked")
	}
	if get(t, ret) != "someone else's file" || get(t, conv) != "A original" {
		t.Fatal("a file was overwritten or the original lost")
	}
}

func TestKeepBothNeverOverwrites(t *testing.T) {
	dir, path, conv, _ := lib(t)
	sib := filepath.Join(dir, "Film (2020) - compatible.mkv")
	put(t, sib, "already here")
	if _, err := KeepBoth(conv, sib); !errors.Is(err, fsops.ErrExists) {
		t.Fatalf("want ErrExists, got %v", err)
	}
	if get(t, sib) != "already here" || get(t, path) != "A original" {
		t.Fatal("files changed")
	}
	sib2 := filepath.Join(dir, "Film (2020) - compatible2.mkv")
	if _, err := KeepBoth(conv, sib2); err != nil {
		t.Fatal(err)
	}
	if get(t, sib2) != "A' converted" {
		t.Fatal("sibling not published")
	}
}

// A/A'/B with a crash in the worst place: B was imported over the library
// name, the exchange put A' under the name and B behind the temp name, and
// the process died before it checked the displaced file. Resume must give B
// its name back and quarantine A'.
func TestResumeReversesAnUncheckedExchangeOfAnImportedFile(t *testing.T) {
	_, path, conv, orig := lib(t)
	newID, _ := fsops.Identify(conv)
	importOver(t, path, "B upgraded release")
	if err := fsops.Exchange(conv, path); err != nil { // the step before the crash
		t.Fatal(err)
	}
	r := Record{JobID: "j1", Op: OpReplace, Path: path, Converted: conv, Original: orig, NewFile: newID, State: StatePlanned}
	r.Retention, r.Quarantine = Names(path, "j1")
	j := &memJournal{}
	_, err := (&Swapper{Journal: j}).Resume(r)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if get(t, path) != "B upgraded release" || get(t, r.Quarantine) != "A' converted" {
		t.Fatal("B must be back under the name and A' in quarantine")
	}
	gone(t, conv)
	if j.last().State != StateConflict {
		t.Fatalf("state %s", j.last().State)
	}
}
