package purge

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// memberScene is passingScene with the replace run on a member disk of the
// pool /lib is on, and seen through it two days after the exchange.
func memberScene(t *testing.T) (*scene, *swap.Record) {
	t.Helper()
	s, _ := passingScene(t)
	rep := &s.in.Journal[0]
	s.disk = map[string]bool{}
	poolDir := filepath.Dir(source)
	for _, p := range []*string{&rep.Path, &rep.Retention} {
		s.disk[*p] = true // through the pool
		*p = "/disks/1" + strings.TrimPrefix(*p, root)
		s.disk[*p] = true
	}
	rep.Member = &swap.MemberRoute{PoolDir: poolDir, Branch: "/disks/1", Visibility: swap.VisibilityConfirmed,
		PendingSince: t0, VisibleAt: t0.Add(2 * day)}
	return s, rep
}

// The clock of a held original on a member disk starts when the pool was seen
// to serve the copy, never at the exchange, and does not run while that is
// pending.
func TestMemberHeldOriginalClockStartsWhenThePoolServesTheCopy(t *testing.T) {
	purgeOn(t)
	s, rep := memberScene(t)
	c := one(t, plan(t, s.in))
	if c.State != Eligible || c.Root != root || !c.Since.Equal(t0.Add(2*day)) || !c.EligibleAt.Equal(t0.Add(16*day)) {
		t.Fatalf("got %+v", c)
	}
	if c.PoolName() != filepath.Join(filepath.Dir(source), filepath.Base(rep.Retention)) || c.Swap().Member != rep.Member {
		t.Errorf("pool name %s, route %+v", c.PoolName(), c.Swap().Member)
	}
	s.in.Now = t0.Add(15 * day) // 14 days after the exchange, 13 after it was seen
	if c := one(t, plan(t, s.in)); c.State != Waiting || !strings.Contains(c.Reason, "after the pool was seen") {
		t.Errorf("before the period: %+v", c)
	}

	s.in.Now, s.in.Explain = t0.Add(400*day), true
	rep.Member.Visibility, rep.Member.VisibleAt, rep.Member.VisibleNote = swap.VisibilityPending, time.Time{}, "a program may hold the old file"
	c = one(t, plan(t, s.in))
	if c.State != Waiting || !strings.HasPrefix(c.Reason, "pool visibility pending since 2026-12-01") ||
		!strings.Contains(c.Reason, "may hold the old file") || !c.EligibleAt.IsZero() || !c.Since.IsZero() {
		t.Errorf("pending: %+v", c)
	}
	if !slices.Contains(c.Held.Actions, ActWait) {
		t.Errorf("actions %v", c.Held.Actions)
	}

	// Another file took the name before that: the clock never starts, and
	// waiting does not help.
	rep.Member.Visibility = swap.VisibilitySuperseded
	c = one(t, plan(t, s.in))
	if c.State != NeedsPerson || !strings.Contains(c.Reason, "never started") || slices.Contains(c.Held.Actions, ActWait) {
		t.Errorf("superseded: %+v", c)
	}
}

// The original held by a replace after seeding on a pool's disk follows the same
// clock, and belongs to the fix whose side-by-side copy, journaled by the pool's
// names, took its place.
func TestMemberHeldOriginalOfAReplaceAfterSeeding(t *testing.T) {
	purgeOn(t)
	s, rep := memberScene(t)
	pub := pubRec(t)
	delete(s.disk, rep.Retention)
	delete(s.disk, swap.PoolName(*rep, rep.Retention))
	rep.JobID = swap.LaterReplaceJob(pub.JobID)
	rep.Converted = filepath.Join(filepath.Dir(rep.Path), filepath.Base(pub.Path))
	rep.Retention, rep.Quarantine = swap.Names(rep.Path, rep.JobID)
	s.disk[rep.Retention], s.disk[swap.PoolName(*rep, rep.Retention)] = true, true
	s.in.Fixes[0].ID, s.in.Fixes[0].JobID = "f1", pub.JobID
	s.in.Journal = append([]swap.Record{pub}, s.in.Journal...)
	c := one(t, plan(t, s.in))
	if c.Kind != swap.PurgeHeldOriginal || c.State != Eligible || c.FixID != s.in.Fixes[0].ID || !c.EligibleAt.Equal(t0.Add(16*day)) ||
		c.PoolName() != filepath.Join(filepath.Dir(source), filepath.Base(rep.Retention)) {
		t.Fatalf("got %+v", c)
	}
}

// A name on another disk of the pool is for a person, with where it is; it is
// neither gone nor a superseded copy, and not called a renumbering.
func TestMemberHeldOriginalOnAnotherDisk(t *testing.T) {
	purgeOn(t)
	const where = "/lib/Film (2020)/Film (2020).mkv: mergerfs reports it on /disks/2"
	for _, gone := range []bool{false, true} {
		s, rep := memberScene(t)
		s.in.Explain, s.in.Fixes[0].SeenDirectPlay = true, false
		s.disk[rep.Retention] = !gone
		s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{HeldMoved: where, Why: where, OtherDisk: true} }
		c := one(t, plan(t, s.in))
		if c.State != NeedsPerson || !strings.HasPrefix(c.Reason, where) || c.MarkSupersededUnseen || strings.Contains(c.Reason, "reboot") {
			t.Errorf("gone here %v: %+v", gone, c)
		}
		i := slices.IndexFunc(c.Held.Checks, func(k HeldCheck) bool { return k.Rule == RuleIdentity })
		if k := c.Held.Checks[i]; k.OK || k.Why != where || !slices.Equal(c.Held.Actions, []string{ActLookAtFile}) {
			t.Errorf("gone here %v: %+v, actions %v", gone, k, c.Held.Actions)
		}
	}
}

// A name gone from its disk is gone only when the pool does not have it.
func TestMemberNameGoneFromItsDisk(t *testing.T) {
	s, rep := memberScene(t)
	s.disk[rep.Retention] = false
	if c := one(t, plan(t, s.in)); c.State != NeedsPerson || !strings.HasPrefix(c.Reason, swap.NotOnItsDisk) {
		t.Errorf("the pool still has it: %+v", c)
	}
	s.disk[swap.PoolName(*rep, rep.Retention)] = false
	if c := one(t, plan(t, s.in)); c.State != Gone {
		t.Errorf("nowhere: %+v", c)
	}
}
