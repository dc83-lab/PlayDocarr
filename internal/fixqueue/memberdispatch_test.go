package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// poolCaps is a pool's root that refused the exchange and whose disks the probe
// qualified.
func poolCaps() fsops.Capabilities {
	return fsops.Capabilities{LinkNoReplace: true, Member: &fsops.MemberProbe{Qualified: true}}
}

// fakePin stands in for a pinned folder (Linux only).
type fakePin struct {
	dir string
	id  fsops.DirIdentity
}

func (p fakePin) Path(base string) string { return filepath.Join(p.dir, base) }
func (p fakePin) ID() fsops.DirIdentity   { return p.id }
func (fakePin) Recheck() error            { return nil }

// poolRig is replaceRig on such a root. Its library folder plays the pool and a
// second folder the disk: the seams find the film on that disk, and the fake
// swapper journals the route it was given. asked and unpinned count the calls.
func poolRig(t *testing.T, p placement.Preset) (r *rig, sw *fakeSwapper, disk string, asked, unpinned *int) {
	t.Helper()
	openGate(t)
	r, _, sw = replaceRig(t, p)
	r.caps = poolCaps()
	disk = t.TempDir()
	asked, unpinned = new(int), new(int)
	stubHandles(t, func() []string { return nil })
	oldResolve, oldIdentify, oldPin := resolveMember, identifyDir, pinFolder
	t.Cleanup(func() { resolveMember, identifyDir, pinFolder = oldResolve, oldIdentify, oldPin })
	resolveMember = func(_ context.Context, pool string, _ time.Duration) (fsops.MemberFile, error) {
		*asked++
		rel, err := filepath.Rel(r.root, pool)
		if err != nil {
			return fsops.MemberFile{}, err
		}
		on := filepath.Join(disk, rel)
		if err := errors.Join(os.MkdirAll(filepath.Dir(on), 0o755), os.WriteFile(on, []byte("the original"), 0o644)); err != nil {
			return fsops.MemberFile{}, err
		}
		member, err1 := statIdentity(on)
		through, err2 := statIdentity(pool)
		return fsops.MemberFile{Path: on, Branch: disk, Member: member, Pool: through}, errors.Join(err1, err2)
	}
	identifyDir = func(string) (fsops.DirIdentity, error) { return fsops.DirIdentity{Device: 7, Inode: 8}, nil }
	pinFolder = func(dir string, id fsops.DirIdentity) (fix.PinnedFolder, func() error, error) {
		return fakePin{dir, id}, func() error { *unpinned++; return nil }, nil
	}
	sw.replace = func(rec swap.Record) (swap.Record, error) {
		if n := len(sw.routes); n > 0 {
			m := sw.routes[n-1]
			rec.Member = &m
		}
		return exchangeOnDisk(rec)
	}
	return r, sw, disk, asked, unpinned
}

func runOne(t *testing.T, r *rig, want State) (Record, Target) {
	t.Helper()
	r.start()
	film := r.film("A", 10)
	if res := r.enqueue(film); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	id := r.mustOneID()
	r.until(string(want), func() bool { return r.state(id).State == want })
	return r.state(id), film
}

// With the owner's opt-in a pool's library replaces on the disk that holds the
// film: the job runs there, the route names the pool's folder and the disk, and
// what the fix tells is the library's own names, with the disk beside them.
func TestDispatchMemberRouteOnlyWithOptIn(t *testing.T) {
	r, sw, disk, _, unpinned := poolRig(t, placement.ReplaceKeep)
	r.ps.MemberDiskReplace = true
	rec, film := runOne(t, r, StateDone)

	on := filepath.Join(disk, "A", "A.mkv")
	r.mu.Lock()
	job := r.jobs[0]
	r.mu.Unlock()
	if !job.Replace || job.Original != on || job.Member == nil || job.Member.PoolOriginal != film.ServerPath {
		t.Fatalf("job %+v", job)
	}
	if len(sw.routes) != 1 || sw.routes[0].Branch != disk || sw.routes[0].PoolDir != filepath.Dir(film.ServerPath) ||
		sw.routes[0].DirID != (fsops.DirIdentity{Device: 7, Inode: 8}) {
		t.Fatalf("routes %+v", sw.routes)
	}
	if readFile(t, on) != "the verified copy" || *unpinned != 1 {
		t.Fatalf("on the disk %q, folder let go %d times", readFile(t, on), *unpinned)
	}
	res := rec.Result
	if res == nil || !res.Replaced || res.Sibling != film.ServerPath || res.Disk != disk || rec.PlacementNote != "" ||
		filepath.Dir(res.HeldOriginal) != filepath.Dir(film.ServerPath) {
		t.Fatalf("result %+v note %q", res, rec.PlacementNote)
	}
}

// An ordinary root never takes the disk route, opt-in or not.
func TestDispatchOrdinaryRootKeepsItsOwnExchange(t *testing.T) {
	r, sw, _, asked, _ := poolRig(t, placement.ReplaceKeep)
	r.ps.MemberDiskReplace = true
	r.caps = fsops.Capabilities{Exchange: true, MoveNoReplace: true, LinkNoReplace: true}
	rec, film := runOne(t, r, StateDone)
	if *asked != 0 || len(sw.routes) != 0 || len(sw.replaces()) != 1 || rec.Result.Sibling != film.ServerPath || rec.Result.Disk != "" {
		t.Fatalf("asked %d routes %+v result %+v", *asked, sw.routes, rec.Result)
	}
}

// With the opt-in off, or with a preset the disks cannot serve yet, the copy goes
// side by side for good and the fix says why.
func TestDispatchOptInOffPublishesSideBySideWithReason(t *testing.T) {
	for name, c := range map[string]struct {
		preset placement.Preset
		optIn  bool
		why    string
	}{
		"opt-in off":            {placement.ReplaceKeep, false, placement.MemberOptInOff},
		"opt-in off, one link":  {placement.WaitOneLink, false, placement.MemberOptInOff},
		"later replace not yet": {placement.WaitOneLink, true, placement.MemberNoLaterReplace},
	} {
		t.Run(name, func(t *testing.T) {
			r, sw, _, asked, _ := poolRig(t, c.preset)
			r.ps.MemberDiskReplace = c.optIn
			rec, film := runOne(t, r, StateDone)
			if rec.PlacementNote != c.why || rec.LaterReplace != nil || rec.Result.Replaced || rec.Result.Sibling == film.ServerPath {
				t.Fatalf("note %q later %+v result %+v", rec.PlacementNote, rec.LaterReplace, rec.Result)
			}
			if len(sw.replaces()) != 0 || *asked != 0 || len(readFile(t, film.ServerPath)) != 10 {
				t.Fatal("the original was touched, or the disk was looked for")
			}
			// Nothing is said of deleting an original that stays.
			if note, err := r.w.LossyOriginalNote(film.ServerPath); err != nil || note != "" {
				t.Fatalf("%q %v", note, err)
			}
		})
	}
}

// The disks' mounts are taken away after the opt-in was turned off: new fixes
// still go side by side. With the opt-in on, such a pool is refused.
func TestDispatchOnAPoolWhoseDisksNoLongerQualify(t *testing.T) {
	for _, optIn := range []bool{false, true} {
		t.Run(fmt.Sprintf("opt-in %v", optIn), func(t *testing.T) {
			r, sw, _, asked, _ := poolRig(t, placement.ReplaceKeep)
			r.caps.Member = &fsops.MemberProbe{Reason: "the pool's disk /disks/1 is not visible here"}
			r.ps.MemberDiskReplace = optIn
			if optIn {
				r.start()
				if res := r.enqueue(r.film("A", 10)); res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseFilesystem {
					t.Fatalf("%+v", res)
				}
				return
			}
			rec, film := runOne(t, r, StateDone)
			if rec.PlacementNote != placement.MemberOptInOff || rec.Result.Replaced || rec.Result.Sibling == film.ServerPath ||
				len(sw.replaces()) != 0 || *asked != 0 {
				t.Fatalf("note %q result %+v", rec.PlacementNote, rec.Result)
			}
			if note, err := r.w.LossyOriginalNote(film.ServerPath); err != nil || note != "" {
				t.Fatalf("%q %v", note, err)
			}
		})
	}
}

// The fix says where its partial is on the disk, and how the pool names it,
// before anything is written: after a crash only that sends the leftover
// through the pool's guard (requeueInterrupted).
func TestAMemberAttemptStoresItsPartialBeforeItIsWritten(t *testing.T) {
	r, _, disk, _, _ := poolRig(t, placement.ReplaceKeep)
	r.ps.MemberDiskReplace = true
	var stored Record
	var partial string
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		partial = filepath.Join(filepath.Dir(j.Original), ".A.mkv."+j.ID+".dpd-partial")
		if err := j.BeforeClaim(partial); err != nil {
			return fix.Result{}, err
		}
		recs, err := r.store.Fixes()
		if err != nil || len(recs) != 1 {
			return fix.Result{}, fmt.Errorf("%d fixes: %v", len(recs), err)
		}
		stored = recs[0]
		return verifiedRun(ctx, j)
	}
	_, film := runOne(t, r, StateDone)
	want := fix.MemberPartial{Path: partial, Pool: filepath.Join(filepath.Dir(film.ServerPath), filepath.Base(partial)),
		Dir: fsops.DirIdentity{Device: 7, Inode: 8}}
	if !strings.HasPrefix(partial, disk) || stored.Partial != partial || stored.MemberPartial == nil || *stored.MemberPartial != want {
		t.Fatalf("partial %q member %+v, want %+v", stored.Partial, stored.MemberPartial, want)
	}
}

// A film that cannot be tied to one disk is refused with the reason; no job runs
// and nothing is written.
func TestUnresolvedFileRefusedUntouched(t *testing.T) {
	for _, step := range []string{"resolve", "identify", "pin"} {
		t.Run(step, func(t *testing.T) {
			r, sw, _, _, _ := poolRig(t, placement.ReplaceKeep)
			r.ps.MemberDiskReplace = true
			boom := errors.New("the file is on two disks")
			switch step {
			case "resolve":
				resolveMember = func(context.Context, string, time.Duration) (fsops.MemberFile, error) {
					return fsops.MemberFile{}, boom
				}
			case "identify":
				identifyDir = func(string) (fsops.DirIdentity, error) { return fsops.DirIdentity{}, boom }
			case "pin":
				pinFolder = func(string, fsops.DirIdentity) (fix.PinnedFolder, func() error, error) { return nil, nil, boom }
			}
			rec, film := runOne(t, r, StateRefused)
			if !strings.Contains(rec.Reason, "left untouched") || !strings.Contains(rec.Reason, boom.Error()) {
				t.Fatalf("reason %q", rec.Reason)
			}
			entries, err := os.ReadDir(filepath.Dir(film.ServerPath))
			if err != nil || len(entries) != 1 || len(readFile(t, film.ServerPath)) != 10 || r.jobCount() != 0 || len(sw.replaces()) != 0 {
				t.Fatalf("entries %v jobs %d (%v)", entries, r.jobCount(), err)
			}
		})
	}
}

// The gate decides before any of it.
func TestDispatchMemberRouteStaysShutWithoutTheGate(t *testing.T) {
	r, sw, _, asked, _ := poolRig(t, placement.ReplaceKeep)
	replaceGateForTests = false
	r.ps.MemberDiskReplace = true
	r.start()
	if res := r.enqueue(r.film("A", 10)); res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefusePreset {
		t.Fatalf("%+v", res)
	}
	if *asked != 0 || len(sw.replaces()) != 0 {
		t.Fatal("the disk route ran behind the shut gate")
	}
}

// A copy waiting to replace its original once seeding ends is still stopped on a
// pool that can replace only through its disks, opt-in or not.
func TestLaterReplaceStillRefusedOnMemberOnlyRoot(t *testing.T) {
	r, id, turn, _ := laterRig(t)
	if err := os.Remove(filepath.Join(r.scratch, "torrent-A.mkv")); err != nil { // seeding ended: one link
		t.Fatal(err)
	}
	r.mu.Lock()
	r.caps = poolCaps()
	r.ps.MemberDiskReplace = true
	r.mu.Unlock()
	turn()
	if got := turn(); len(got) != 0 {
		t.Fatalf("replaced: %v", got)
	}
	rec := r.state(id)
	if rec.LaterReplace == nil || !strings.Contains(rec.LaterReplace.Stopped, "refused the trial exchange") || rec.Result.Replaced {
		t.Fatalf("%+v", rec.LaterReplace)
	}
}
