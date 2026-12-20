package swap

// Whether a mergerfs pool already serves what a job put under the library name
// on one of its disks (docs/decisions/2026-12-18-replace-via-member-disk.md,
// condition 6). While any program holds the old file open through the pool, new
// readers get the old bytes although the name, the inode and the token already
// look new (docs/measurements/2026-12-18-mergerfs-open-handle-stale-read.md), so
// only the content read through the pool answers it.

import (
	"context"
	"errors"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// VisibleReadEvery is the least time between two full reads of one file
// through the pool.
const VisibleReadEvery = time.Hour

// ReadHeld reports whether the latest full read through the pool is too
// recent, at now, for another one.
func (m *MemberRoute) ReadHeld(now time.Time) bool {
	return !m.VisibleReadAt.IsZero() && now.Before(m.VisibleReadAt.Add(VisibleReadEvery))
}

// VisibilityOpen reports whether r put a file under a library name on a pool's
// disk that the pool has not been seen to serve yet: a replace's copy, or the
// original an undo put back.
func VisibilityOpen(r Record) bool {
	return r.Member != nil && r.Member.Visibility == VisibilityPending && (exchangedNow(r) || undoneNow(r))
}

// ConfirmVisible asks once whether the pool serves what the finished job r put
// under the library name, and journals the answer on r: confirmed with the time
// (once, for good), superseded when the name on the disk holds another file (for
// good too: this job's file is not what a player gets any more), or still pending
// with the reason. A record that is not a
// finished job with an open visibility comes back as it is, and so does one
// within a cache period of the pool of its exchange or within VisibleReadEvery
// of its last full read.
//
// Confirmed needs the film's name on the disk to hold the job's file, and the
// pool, through a descriptor opened for this call, to show its token, its
// sampled hash and then its full SHA-256. A copy's hash is the journaled one; an
// original never had one, so it is read on the disk first. Either full read
// starts only after the sample matched, and is journaled before it starts.
//
// Only Record.Member changes: UpdatedAt, which other rules count from, stays.
// Nothing in the library is written. The error is ctx's, when it ended first,
// or the journal's.
func (s *Swapper) ConfirmVisible(ctx context.Context, r Record) (Record, error) {
	if !VisibilityOpen(r) || r.State != StateDone || r.Member.ReadHeld(s.now()) {
		return r, nil
	}
	poolName := PoolName(r, r.Path)
	period := fsops.PoolCachePeriod
	if s.poolCachePeriod != nil {
		period = s.poolCachePeriod
	}
	wait, err := period(poolName)
	if err != nil {
		return s.stillPending(r, "the pool's settings could not be read: "+err.Error())
	}
	if s.now().Before(r.Member.PendingSince.Add(wait)) {
		return r, nil
	}

	on, unpin, err := s.onMember(r.Member, r.Path)
	if err != nil {
		return s.stillPending(r, "the film's folder on the disk could not be opened: "+err.Error())
	}
	defer unpin()
	undo := r.Op == OpUndoReplace
	want := r.NewFile
	if undo {
		want = r.Original
	}
	live, err := on.identifyHiddenName(r.Path)
	switch {
	case err != nil:
		return s.stillPending(r, "the film's file on the disk could not be read: "+err.Error())
	case !live.Same(want):
		m := *r.Member
		m.Visibility, m.VisibleNote = VisibilitySuperseded, "the film's name on the disk no longer holds the file this job put there"
		r.Member = &m
		return r, s.Journal.Save(r)
	}
	if undo {
		want = live // with its token, if it has one
	}

	var saveErr error
	full := func() (string, error) {
		if !undo && want.FullHash == "" {
			return "", errors.New("the journal holds none of the copy")
		}
		m := *r.Member
		m.VisibleReadAt = s.now()
		r.Member = &m
		if saveErr = s.Journal.Save(r); saveErr != nil {
			return "", saveErr // unjournaled, the next call could read again at once
		}
		if undo {
			return on.hashName(ctx, r.Path, live)
		}
		return want.FullHash, nil
	}
	shows := fsops.PoolShowsFile
	if s.poolShows != nil {
		shows = s.poolShows
	}
	ok, why := shows(ctx, poolName, r.Path, want, full)
	switch {
	case saveErr != nil:
		return r, saveErr
	case !ok && ctx.Err() != nil:
		return r, ctx.Err() // stopped: nothing was learned
	case !ok:
		return s.stillPending(r, why)
	}
	m := *r.Member
	m.Visibility, m.VisibleAt, m.VisibleNote = VisibilityConfirmed, s.now(), ""
	r.Member = &m
	return r, s.Journal.Save(r)
}

// stillPending journals why the pool was not seen to serve the file, when that
// is news.
func (s *Swapper) stillPending(r Record, why string) (Record, error) {
	if r.Member.VisibleNote == why {
		return r, nil
	}
	m := *r.Member
	m.VisibleNote = why
	r.Member = &m
	return r, s.Journal.Save(r)
}
