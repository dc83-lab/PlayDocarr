package fixqueue

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// stubHandles answers for the service's own open files, and collects what was
// asked.
func stubHandles(t *testing.T, open func() []string) *[]string {
	t.Helper()
	var asked []string
	old := ownHandles
	ownHandles = func(p string) []string { asked = append(asked, p); return open() }
	t.Cleanup(func() { ownHandles = old })
	return &asked
}

// The service's own handle on the original through the pool holds the
// exchange: nothing is journaled, nothing moves; once it is closed the same
// publisher replaces on the disk, with the route handed on.
func TestMemberPublisherWaitsForOwnPoolHandles(t *testing.T) {
	openGate(t)
	r, j, sw := replaceRig(t, placement.ReplaceKeep)
	r.start()
	dir := t.TempDir()
	film, partial := filepath.Join(dir, "A.mkv"), filepath.Join(dir, ".A.mkv.a-1.dpd-partial")
	if err := errors.Join(os.WriteFile(film, []byte("original"), 0o644), os.WriteFile(partial, []byte("copy"), 0o644)); err != nil {
		t.Fatal(err)
	}
	handles := []string{"/proc/self/fd/9"}
	asked := stubHandles(t, func() []string { return handles })
	route := swap.MemberRoute{PoolDir: "/pool/films", Branch: dir, DirID: fsops.DirIdentity{Device: 1, Inode: 2}}
	publish := r.w.publishReplaceOnMember(fsops.Identity{Inode: 1}, "/pool/films/A.mkv", route)

	if _, err := publish("a-1", partial, film, fsops.Identity{Inode: 2}); !errors.Is(err, errPoolHandle) || !strings.Contains(err.Error(), "/fd/9") {
		t.Fatalf("published over an open handle: %v", err)
	}
	if recs, _ := j.Jobs(10, ""); len(recs) != 0 || len(sw.replaces()) != 0 || readFile(t, film) != "original" {
		t.Fatalf("journal %+v", recs)
	}
	handles = nil
	if _, err := publish("a-1", partial, film, fsops.Identity{Inode: 2}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, film) != "copy" || len(sw.routes) != 1 || sw.routes[0] != route {
		t.Fatalf("routes %+v", sw.routes)
	}
	if len(*asked) != 2 || (*asked)[0] != "/pool/films/A.mkv" {
		t.Fatalf("asked about %v", *asked)
	}
}

// An attempt held by the service's own handle goes back to the queue and runs
// again; it is not a failure.
func TestAttemptHeldByOwnPoolHandleRunsAgain(t *testing.T) {
	openGate(t)
	r, _, sw := replaceRig(t, placement.ReplaceKeep)
	held := true
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		if held {
			held = false
			return fix.Result{}, errors.Join(errPoolHandle, nil)
		}
		return verifiedRun(ctx, j)
	}
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("done", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
	if rec := r.state(r.mustOneID()); rec.Attempts != 2 || rec.Stops != 1 || len(sw.replaces()) != 1 {
		t.Fatalf("%+v", rec)
	}
}

// One that never lets go ends at the stop limit and says so, not playback or
// the work window.
func TestOwnPoolHandleIsNamedAtTheStopLimit(t *testing.T) {
	openGate(t)
	r, _, _ := replaceRig(t, placement.ReplaceKeep)
	r.run = func(context.Context, fix.Job) (fix.Result, error) { return fix.Result{}, errPoolHandle }
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("failed", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateFailed
	})
	if rec := r.state(r.mustOneID()); rec.Stops != MaxStops || rec.Error != stopLimitError(errPoolHandle.Error()) {
		t.Fatalf("%+v", rec)
	}
}

// A job whose folder on the disk changed under an earlier run may have
// exchanged: "nothing was overwritten" is not said of it.
func TestChangedMemberFolderIsNotCalledClean(t *testing.T) {
	rec := swap.Record{Op: swap.OpReplace, State: swap.StateConflict, Note: swap.FolderChanged + "; nothing was touched",
		Converted: "/disks/1/films/.A.partial"}
	if got := publishFailure(rec, nil); strings.Contains(got, "overwritten") || !strings.Contains(got, "did not end cleanly") {
		t.Fatal(got)
	}
	rec.Untouched = true
	if got := publishFailure(rec, nil); !strings.Contains(got, "Nothing in the library was overwritten") {
		t.Fatal(got)
	}
}

// The worker's journal hands the route back whole, as the store does.
func TestMemJournalKeepsTheMemberRoute(t *testing.T) {
	j := newMemJournal()
	m := swap.MemberRoute{PoolDir: "/pool/films", Branch: "/disks/1", Visibility: swap.VisibilityPending}
	j.Save(swap.Record{JobID: "a-1", State: swap.StateExchanged, Member: &m})
	if un, _ := j.Unfinished(); len(un) != 1 || un[0].Member == nil || *un[0].Member != m {
		t.Fatalf("%+v", un)
	}
}
