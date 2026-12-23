package purge

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// The converted file of an undone replace goes after the retention period, and
// only while the film's name holds the original (or a later replace's copy).
func TestUndoneReplaceGoesOnlyWhileTheFilmIsWhole(t *testing.T) {
	later := fsops.Identity{Device: 9, Inode: 99, Size: 77}
	cases := map[string]struct {
		change func(s *scene, u *swap.Record)
		want   State
		reason string
		film   fsops.Identity
	}{
		"every rule passes": {nil, Eligible, "undone more than", origID},
		"within the period": {func(s *scene, _ *swap.Record) { s.in.Now = t0.Add(time.Hour) }, Waiting, "after the undo", origID},
		"another file under the film's name": {func(s *scene, _ *swap.Record) {
			s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleNotCopy, Links: 1} }
		}, NeedsPerson, "does not hold the original", origID},
		"not readable": {func(s *scene, _ *swap.Record) { s.in.ReadHeld = nil }, Waiting, "reads it again", origID},
		"renumbered": {func(s *scene, _ *swap.Record) {
			s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleRenumbered, Links: 1} }
		}, Kept, "new numbers", origID},
		"a second name": {func(s *scene, _ *swap.Record) {
			s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleCopy, Links: 2} }
		}, Kept, "another name", origID},
		"links unknown": {func(s *scene, _ *swap.Record) {
			s.in.ReadHeld = func(swap.Record) HeldRead { return HeldRead{Visible: VisibleCopy} }
		}, Waiting, "link count", origID},
		"the fix not recorded as undone": {func(s *scene, _ *swap.Record) { s.in.Fixes[0].State = FixDone }, Waiting, "not recorded as undone", fsops.Identity{}},
		"no time of the undo": {func(_ *scene, u *swap.Record) { u.UpdatedAt = time.Time{} },
			NeedsPerson, "no time of this undo", origID},
		"no fix record": {func(s *scene, _ *swap.Record) { s.in.Fixes = nil }, NeedsPerson, "no fix record", fsops.Identity{}},
		"a name not the service's": {func(_ *scene, u *swap.Record) { u.Quarantine = "/lib/Film (2020)/.other.mkv.dpd-undone-x" },
			Kept, "not the one the service derives", fsops.Identity{}},
		"the pool has not shown the original yet": {func(_ *scene, u *swap.Record) {
			u.Member = &swap.MemberRoute{PoolDir: "/lib/Film (2020)", Visibility: swap.VisibilityPending}
		}, Waiting, "the pool was not seen", origID},
		"the pool shows the original": {func(_ *scene, u *swap.Record) {
			u.Member = &swap.MemberRoute{PoolDir: "/lib/Film (2020)", Visibility: swap.VisibilityConfirmed, VisibleAt: t0.Add(time.Hour)}
		}, Eligible, "undone more than", origID},
		"fixed again since": {func(s *scene, _ *swap.Record) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f3-1", Op: swap.OpReplace, Path: source, NewFile: later,
				State: swap.StateDone, ExchangedAt: t0.Add(2 * time.Hour), UpdatedAt: t0.Add(2 * time.Hour)})
		}, Eligible, "undone more than", later},
		"fixed again before the pool showed the original": {func(s *scene, u *swap.Record) {
			u.Member = &swap.MemberRoute{PoolDir: "/lib/Film (2020)", Visibility: swap.VisibilitySuperseded}
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f3-1", Op: swap.OpReplace, Path: source, NewFile: later,
				State: swap.StateDone, ExchangedAt: t0.Add(2 * time.Hour), UpdatedAt: t0.Add(2 * time.Hour)})
		}, NeedsPerson, "held another file before", later},
		"a later job on the film ended in conflict": {func(s *scene, _ *swap.Record) {
			s.in.Journal = append(s.in.Journal, swap.Record{JobID: "f3-1", Op: swap.OpReplace, Path: source,
				State: swap.StateConflict, UpdatedAt: t0.Add(2 * time.Hour)})
		}, NeedsPerson, "conflict", origID},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, rep := replaceScene(t)
			u := swap.Record{JobID: "f2-1-undo-a", Op: swap.OpUndoReplace, Undoes: rep.JobID, Path: source,
				Retention: rep.Retention, Quarantine: swap.UndoneName(source, rep.JobID), Original: origID, NewFile: copyID,
				State: swap.StateDone, UpdatedAt: t0} // an undo journals no exchange time
			s.in.Fixes = []Fix{{ID: "f2", State: FixUndone, JobID: rep.JobID, UndoneAt: t0}}
			if tc.change != nil {
				tc.change(s, &u)
			}
			s.in.Journal = append(s.in.Journal, u)
			s.disk[u.Quarantine] = true
			var got *Candidate
			for _, c := range plan(t, s.in) {
				if c.Kind == swap.PurgeUndoneReplace {
					c := c
					got = &c
				}
			}
			if got == nil {
				t.Fatal("not listed")
			}
			if got.State != tc.want || !strings.Contains(got.Reason, tc.reason) || got.VisibleIdentity != tc.film {
				t.Errorf("%s %q, film %+v", got.State, got.Reason, got.VisibleIdentity)
			}
		})
	}
}
