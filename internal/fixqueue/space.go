package fixqueue

// Free space for the queue as a whole (docs/decisions/2026-12-22-new-user-journey.md):
// fixes run while the next one fits above the floor, and the rest waits for
// room instead of failing one by one. Only what is free now counts: an
// original that a later purge would delete never does.

import (
	"fmt"
	"math"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// addedTrackRoom is what an added audio track is counted as before the film's
// length is read: 640 kb/s for four and a half hours, rounded up.
const addedTrackRoom = 1_500_000_000

// SpaceNeed is what the fix of one file needs. Library is the most it uses on
// the library's filesystem while it runs, Scratch the same on a separate
// scratch filesystem (0 when they are one), and Keeps what stays on the
// library's filesystem after it: the copy, beside the original or in its place
// while the original is held.
type SpaceNeed struct{ Library, Scratch, Keeps int64 }

// NeedOf is the space the fix of a file of size bytes by remedy needs, by the
// same rule the job checks before it writes (fix.Space). oneFS says that scratch
// and the library share a filesystem.
func NeedOf(remedy string, size int64, oneFS bool, reserve float64, hist History) SpaceNeed {
	s := fix.Space{FileSize: size, Original: size, SameFS: oneFS, Reserve: reserve}
	switch {
	case remedy == RemedySRTSidecar:
		s.FileSize, s.Original = fix.SRTMaxBytes, fix.SRTMaxBytes
	case Additive(remedy):
		s.FileSize += addedTrackRoom
	}
	if l, ok := hist.For(remedy); ok {
		s.Learned, s.LearnedFixes = l.PeakFactor, l.Fixes
	}
	n := SpaceNeed{Keeps: int64(math.Ceil(float64(s.FileSize) * fix.CopyShare))}
	n.Library, n.Scratch = s.Need()
	n.Library = max(n.Library, n.Keeps)
	return n
}

// FloorOf is what must stay free on a library's filesystem.
func FloorOf(ws work.Settings, ps placement.Settings) int64 {
	return max(ws.LibraryFloorBytes, ps.FloorBytes)
}

// roomCheck answers, for one turn of the queue, whether a queued fix has room
// now. Each filesystem is read once a turn.
type roomCheck struct {
	w     *Worker
	ws    work.Settings
	hist  History
	disks map[string]diskRead
	floor map[string]int64
}

type diskRead struct {
	fix.Disk
	err error
}

func (w *Worker) roomCheck(ws work.Settings, recs []Record) *roomCheck {
	return &roomCheck{w: w, ws: ws, hist: LearnHistory(recs), disks: map[string]diskRead{}, floor: map[string]int64{}}
}

func (c *roomCheck) disk(path string) diskRead {
	d, ok := c.disks[path]
	if !ok {
		d.Disk, d.err = c.w.cfg.Disk(path)
		c.disks[path] = d
	}
	return d
}

// short is why rec has no room now, "" when it has. What cannot be read is not
// judged here: the job checks again in the film's own folder before it writes.
func (c *roomCheck) short(rec Record) string {
	w := c.w
	if w.cfg.Disk == nil {
		return ""
	}
	root, ok := w.fixRoot[rec.ID]
	if !ok {
		local, err := w.cfg.Locate(rec.ServerPath)
		if err != nil {
			return ""
		}
		if root, ok = rootOf(local, w.cfg.Roots); !ok {
			return ""
		}
		if w.fixRoot == nil {
			w.fixRoot = map[string]string{}
		}
		w.fixRoot[rec.ID] = root
	}
	floor, ok := c.floor[root]
	if !ok {
		ps, err := w.cfg.Placement(root)
		if err != nil {
			return ""
		}
		floor = FloorOf(c.ws, ps)
		c.floor[root] = floor
	}
	lib, scr := c.disk(root), c.disk(w.cfg.Scratch)
	if lib.err != nil || scr.err != nil {
		return ""
	}
	one := lib.Dev == scr.Dev
	need := NeedOf(rec.Remedy, rec.AnalysedSize, one, c.ws.ScratchReserve, c.hist)
	libFree, scrFree := lib.Free, scr.Free
	// Compared as floats: a huge floor must not wrap around.
	lacks := func(free, need, floor int64) bool { return float64(free) < float64(need)+float64(floor) }
	if !lacks(libFree, need.Library, floor) && !lacks(scrFree, need.Scratch, 0) {
		return ""
	}
	// What this fix's stopped attempt kept is its own.
	kept := fix.KeptBytes(w.cfg.Scratch, rec.ID)
	scrFree += kept
	if one {
		libFree += kept
	}
	switch {
	case lacks(libFree, need.Library, floor):
		return fmt.Sprintf("the next file needs %s on the library disk with %s left free, and %s is free; it starts when there is room",
			gb(need.Library), gb(floor), gb(libFree))
	case lacks(scrFree, need.Scratch, 0):
		return fmt.Sprintf("the next file needs %s of working space on the scratch disk, and %s is free; it starts when there is room",
			gb(need.Scratch), gb(scrFree))
	}
	return ""
}
