package fixqueue

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
)

// run1 runs the built worker until the test ends.
func (r *rig) run1(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.w.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; r.w.WaitRescans() })
}

type testDisk struct {
	mu   sync.Mutex
	free int64
	err  error
}

func (d *testDisk) set(free int64, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.free, d.err = free, err
}

func (d *testDisk) read(string) (fix.Disk, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fix.Disk{Dev: 1, Free: d.free}, d.err
}

// The queue runs in waves that fit: a film without room above the floor waits
// while a smaller one behind it runs, it is not failed, and it starts when
// there is room.
func TestAFixWithoutRoomWaitsAndASmallerOneRuns(t *testing.T) {
	r := newRig(t)
	r.ws.LibraryFloorBytes = 1000
	r.ps.FloorBytes = 0
	d := &testDisk{free: 1100}
	r.build()
	r.w.cfg.Disk = d.read
	big, small := r.film("Big", 400), r.film("Small", 10)
	for _, tg := range []Target{big, small} {
		if _, err := r.w.EnqueueBatch("plan-"+tg.Title, tg.Title, false, []Target{tg}); err != nil {
			t.Fatal(err)
		}
	}
	r.run1(t)
	r.until("the small film done and the big one waiting", func() bool {
		return r.stateOf("Small") == StateDone && r.waitingFor(WaitSpace)()
	})
	if got := r.stateOf("Big"); got != StateQueued || r.jobCount() != 1 {
		t.Fatalf("the big film is %s after %d jobs", got, r.jobCount())
	}
	if w := r.w.Status().Waiting; !strings.Contains(w.Detail, "starts when there is room") {
		t.Errorf("the wait says %q", w.Detail)
	}
	d.set(1700, nil) // 400 × 1.75 above the floor
	r.until("the big film done", func() bool { return r.stateOf("Big") == StateDone })
}

// Free space that cannot be read stops nothing here: the job checks it itself.
func TestUnreadFreeSpaceLeavesTheCheckToTheJob(t *testing.T) {
	r := newRig(t)
	r.build()
	r.w.cfg.Disk = (&testDisk{err: errors.New("input/output error")}).read
	r.enqueue(r.film("A", 10))
	r.run1(t)
	r.until("done", func() bool { return r.stateOf("A") == StateDone })
}

// NeedOf asks for what the job's own check does, never less.
func TestNeedOfIsTheJobsOwnRule(t *testing.T) {
	for _, one := range []bool{true, false} {
		for _, remedy := range []string{RemedyP7MELToP81, RemedySRTSidecar} {
			const size = int64(40e9)
			n := NeedOf(remedy, size, one, 1.75, History{})
			s := fix.Space{FileSize: size, Original: size, SameFS: one, Reserve: 1.75, Floor: 50e9,
				TargetFree: n.Library + 50e9, ScratchFree: n.Scratch}
			if remedy == RemedySRTSidecar {
				s.FileSize, s.Original = fix.SRTMaxBytes, fix.SRTMaxBytes
			}
			if err := s.Check(); err != nil {
				t.Errorf("%s one=%v: %v", remedy, one, err)
			}
			s.TargetFree -= 2
			if err := s.Check(); err == nil {
				t.Errorf("%s one=%v: the job would do with less than %+v", remedy, one, n)
			}
			if n.Keeps <= 0 || n.Keeps > n.Library {
				t.Errorf("keeps %+v", n)
			}
		}
	}
	if with, without := NeedOf(RemedyAddEAC3Track, 1e9, true, 1.75, History{}), NeedOf(RemedyP7MELToP81, 1e9, true, 1.75, History{}); with.Library <= without.Library {
		t.Errorf("an added track takes no room: %+v", with)
	}
}

// The automatic purge goes only as far as the consent does: an earlier consent
// removes undone copies and leaves held originals, none removes neither.
func TestAutoPurgeActsAsFarAsTheConsentGoes(t *testing.T) {
	for name, tc := range map[string]struct {
		covers       PurgeConsent
		undone, held bool
	}{
		"everything":         {PurgeConsent{UndoneCopies: true, HeldOriginals: true}, true, true},
		"undone copies only": {PurgeConsent{UndoneCopies: true}, true, false},
		"not in force":       {PurgeConsent{}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, j, _, g := gateRig(t)
			r.w.cfg.PurgeConsent = func(ps placement.Settings) PurgeConsent {
				c := tc.covers
				c.Since = *ps.AutoPurgeSince
				return c
			}
			withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
			hidden, _ := r.undoneOnDisk(j, "u", 5, false)
			_, held := r.replacedOnDisk(j, "h", func(rec *Record) {
				rec.DeviceID, rec.SeenDirect = "tv", &CopySighting{At: r.clk.Now()}
			})
			g.confirm("tv", true)
			r.clk.Advance(15 * day)
			for i := 0; i < 8; i++ {
				r.turn()
			}
			if present(t, hidden) == tc.undone || present(t, held) == tc.held {
				t.Errorf("the undone copy is there: %v, the held original: %v", present(t, hidden), present(t, held))
			}
		})
	}
}

// The original of a test film stays while nobody answered the test, though its
// kind is confirmed and the copy was seen playing: neither the automatic purge
// nor a person's run takes it. The answer releases it.
func TestATestFilmsOriginalWaitsForTheAnswer(t *testing.T) {
	r, j, sw, g := gateRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "t", func(rec *Record) {
		rec.Canary, rec.DeviceID, rec.SeenDirect = true, "tv", &CopySighting{At: r.clk.Now()}
	})
	g.confirm("tv", true)
	if c := heldItem(t, r.w, held); c.State != purge.Waiting || c.Reason != purge.TestNotAnswered || failing(t, c) != purge.RuleKinds {
		t.Fatalf("an open test: %+v", c)
	}
	r.nothingPurged(sw, held)
	if _, err := r.w.ConfirmBy(rec.ID, CanaryByOwner); err != nil {
		t.Fatal(err)
	}
	if c := heldItem(t, r.w, held); c.State != purge.Eligible {
		t.Fatalf("answered: %+v", c)
	}
	r.purgedOnly(sw, held)
}

// What a stopped attempt of the fix kept in scratch is its own room.
func TestAFixCountsItsOwnKeptFilesAsRoom(t *testing.T) {
	r := newRig(t)
	r.ws.LibraryFloorBytes, r.ps.FloorBytes = 1000, 0
	d := &testDisk{free: 1100}
	r.build()
	r.w.cfg.Disk = d.read
	r.enqueue(r.film("A", 100)) // needs 175 above the floor
	recs, _ := r.store.Fixes()
	if why := r.w.roomCheck(r.ws, recs).short(recs[0]); why == "" {
		t.Fatal("100 bytes are room for 175")
	}
	dir := r.keptFolder(recs[0].ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x"), make([]byte, 80), 0o644); err != nil {
		t.Fatal(err)
	}
	if why := r.w.roomCheck(r.ws, recs).short(recs[0]); why != "" {
		t.Errorf("with 80 bytes of its own: %s", why)
	}
}
