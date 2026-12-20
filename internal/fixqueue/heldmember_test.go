package fixqueue

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// memberFilm is a finished replace on a pool's disk: the copy and the held
// original lie in a folder of the disk, and the pool's folder shows both.
type memberFilm struct {
	t          *testing.T
	disk, pool string
	pub        swap.Record
	dirID      fsops.DirIdentity
	dirErr     error
	refuse     map[string]error // by pool name
}

func newMemberFilm(t *testing.T) *memberFilm {
	t.Helper()
	m := &memberFilm{t: t, disk: t.TempDir(), pool: t.TempDir(), dirID: fsops.DirIdentity{Device: 7, Inode: 9}, refuse: map[string]error{}}
	film := filepath.Join(m.disk, "Film.mkv")
	held, _ := swap.Names(film, "f1-1")
	m.pub = swap.Record{JobID: "f1-1", Op: swap.OpReplace, Path: film, Retention: held, State: swap.StateDone,
		Member: &swap.MemberRoute{PoolDir: m.pool, Branch: m.disk, DirID: m.dirID}}
	for _, p := range []string{film, held, swap.PoolName(m.pub, film), swap.PoolName(m.pub, held)} {
		if err := os.WriteFile(p, []byte("bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func (m *memberFilm) guard(poolName, memberName string) error {
	if swap.PoolName(m.pub, memberName) != poolName {
		m.t.Errorf("asked about %s and %s", poolName, memberName)
	}
	return m.refuse[poolName]
}

func (m *memberFilm) read() (purge.HeldRead, bool) {
	return memberHeld(m.pub, m.guard, func(dir string) (fsops.DirIdentity, error) {
		if dir != m.disk {
			m.t.Errorf("read the folder %s", dir)
		}
		return m.dirID, m.dirErr
	})
}

func (m *memberFilm) remove(names ...string) {
	m.t.Helper()
	for _, n := range names {
		if err := os.Remove(n); err != nil {
			m.t.Fatal(err)
		}
	}
}

// A name on another disk is told with both places and is never read as a
// superseded copy; what cannot be told is unknown.
func TestMemberHeldSaysWhichDiskHoldsEachName(t *testing.T) {
	m := newMemberFilm(t)
	if got, stop := m.read(); stop {
		t.Fatalf("both names in place: %+v", got)
	}
	film, held := m.pub.Path, m.pub.Retention

	for _, gone := range []bool{false, true} {
		for _, name := range []string{film, held} {
			m := newMemberFilm(t)
			name, other := filepath.Join(m.disk, filepath.Base(name)), m.pub.Path
			if name == other {
				other = m.pub.Retention
			}
			if gone {
				m.remove(name)
			}
			pool := swap.PoolName(m.pub, name)
			m.refuse[pool] = &fsops.BranchError{Name: pool, Reason: "mergerfs reports it on /disks/2"}
			got, stop := m.read()
			if !stop || !got.OtherDisk || got.Visible != purge.VisibleUnknown || got.Why != got.HeldMoved ||
				!strings.Contains(got.HeldMoved, pool+": mergerfs reports it on /disks/2") ||
				!strings.Contains(got.HeldMoved, swap.PoolName(m.pub, other)+" is on "+m.disk) {
				t.Errorf("%s moved (gone here: %v): %+v", name, gone, got)
			}
		}
	}

	for name, spoil := range map[string]func(m *memberFilm){
		"no answer": func(m *memberFilm) {
			m.refuse[swap.PoolName(m.pub, m.pub.Path)] = &fsops.BranchError{Reason: "no answer", Uncounted: true}
		},
		"the disk is not seen here": func(m *memberFilm) { m.remove(m.pub.Path, m.pub.Retention) },
		"another folder":            func(m *memberFilm) { m.dirID.Inode++ },
		"folder unreadable":         func(m *memberFilm) { m.dirErr = fs.ErrPermission },
	} {
		m := newMemberFilm(t)
		spoil(m)
		if got, stop := m.read(); !stop || got.OtherDisk || got.HeldMoved != "" || got.Visible != purge.VisibleUnknown || got.Why == "" {
			t.Errorf("%s: %+v", name, got)
		}
	}

	// Gone from the pool and the disk alike: judged by the disk, as ever.
	m = newMemberFilm(t)
	m.remove(m.pub.Path, swap.PoolName(m.pub, m.pub.Path))
	m.refuse[swap.PoolName(m.pub, m.pub.Path)] = errors.New("asked about a name nobody has")
	if got, stop := m.read(); stop {
		t.Errorf("the film is gone: %+v", got)
	}
}

// ontoDisk moves the journaled replace of rec to a member disk: its names are
// that disk's, the film's folder in the library is the pool's.
func (r *rig) ontoDisk(j *memJournal, rec Record, vis swap.Visibility) swap.Record {
	r.t.Helper()
	pub := j.get(rec.JobID())
	poolDir, disk := filepath.Dir(pub.Path), r.t.TempDir()
	for _, p := range []*string{&pub.Path, &pub.Retention} {
		on := filepath.Join(disk, filepath.Base(*p))
		if err := os.Link(*p, on); err != nil {
			r.t.Fatal(err)
		}
		*p = on
	}
	pub.Member = &swap.MemberRoute{PoolDir: poolDir, Branch: disk, Visibility: vis, PendingSince: pub.ExchangedAt}
	if vis == swap.VisibilityConfirmed {
		pub.Member.VisibleAt = pub.ExchangedAt.Add(time.Hour)
	}
	j.Save(pub)
	return pub
}

// A replace on a member disk belongs to the library of its pool folder: the
// purge list judges it there, and its undo and its replay after a restart run.
func TestMemberReplaceBelongsToThePoolsLibrary(t *testing.T) {
	r, j, sw, g := gateRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, _ := r.replacedOnDisk(j, "m1", func(x *Record) { x.DeviceID = "dev1" })
	g.confirm("dev1", true)
	pub := r.ontoDisk(j, rec, swap.VisibilityPending)

	// A play before the pool served the copy may have been of the old file.
	if hs, err := r.w.HeldCopies(); err != nil || len(hs) != 0 {
		t.Fatalf("held copies while pending: %+v, %v", hs, err)
	}
	if c := heldItem(t, r.w, pub.Retention); c.State != purge.Kept || !strings.HasPrefix(c.Reason, "pool visibility pending since") {
		t.Fatalf("pending: %s %q", c.State, c.Reason)
	}

	m := *pub.Member
	m.Visibility, m.VisibleAt = swap.VisibilityConfirmed, pub.ExchangedAt.Add(time.Hour)
	pub.Member = &m
	j.Save(pub)
	if hs, err := r.w.HeldCopies(); err != nil || len(hs) != 1 || !hs[0].ExchangedAt.Equal(m.VisibleAt) {
		t.Fatalf("held copies: %+v, %v", hs, err)
	}
	if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(m.VisibleAt)); !ok || err != nil {
		t.Fatalf("a sighting: %v, %v", ok, err)
	}
	if c := heldItem(t, r.w, pub.Retention); c.Reason != purge.HeldPurgeOff || c.Root != r.root || failing(t, c) != "" {
		t.Fatalf("confirmed: %s %q in %q, failing %q", c.State, c.Reason, c.Root, failing(t, c))
	}
	r.nothingPurged(sw, pub.Retention)

	// The undo, left open by a pool that did not answer, then resumed.
	sw.undo = func(u swap.Record) (swap.Record, error) { return u, errors.New("no answer") }
	if _, u, err := r.w.Undo(rec.ID); err == nil || errors.Is(err, ErrNotUndoable) || u.State != swap.StatePlanned {
		t.Fatalf("%v %+v", err, u)
	}
	open, _ := j.Unfinished()
	if len(open) != 1 {
		t.Fatalf("open: %+v", open)
	}
	u := open[0]
	u.Member = pub.Member
	j.Save(u)
	sw.resume = func(p swap.Record) (swap.Record, error) { p.State = swap.StateDone; return p, nil }
	if err := r.w.replay(); err != nil { // as the next start does
		t.Fatal(err)
	}
	if got := r.state(rec.ID); got.State != StateUndone {
		t.Fatalf("the fix is %s after the replay", got.State)
	}
}
