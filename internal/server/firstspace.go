package server

import (
	"fmt"
	"slices"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// cardSpace weighs a batch of fixes against the free space of the filesystems
// they write to. Fixes run one at a time, so a filesystem needs every copy that
// stays plus the largest working space of one film. An original a purge would
// delete later is never counted as free.
type cardSpace struct {
	ws      work.Settings
	disks   []cardDisk
	byRoot  map[string]int // library root → its place in disks
	dev     map[string]uint64
	scratch int // -1: no scratch folder is configured
	scrDev  uint64
	// unread is why the space of a library root, or of the scratch folder, is
	// not known, by path.
	unread  map[string]string
	scrPath string
}

type cardDisk struct {
	fix.Disk
	roots []string
	path  string
	floor int64
}

func (s *Server) newCardSpace(ws work.Settings) *cardSpace {
	c := &cardSpace{ws: ws, byRoot: map[string]int{}, dev: map[string]uint64{}, scratch: -1,
		unread: map[string]string{}, scrPath: s.cfg.ScratchDir}
	read := s.cfg.Disk
	if read == nil {
		read = fix.DiskOf
	}
	place := func(path string) (int, uint64, bool) {
		d, err := read(path)
		if err != nil {
			c.unread[path] = fmt.Sprintf("%s: %v", path, err)
			return 0, 0, false
		}
		// Two datasets or subvolumes of one pool have their own device numbers
		// and the same free space: they are counted once too.
		i := slices.IndexFunc(c.disks, func(x cardDisk) bool { return x.Dev == d.Dev || x.Free == d.Free })
		if i < 0 {
			i = len(c.disks)
			c.disks = append(c.disks, cardDisk{Disk: d, path: path})
		}
		c.disks[i].Free = min(c.disks[i].Free, d.Free)
		return i, d.Dev, true
	}
	for _, root := range s.libraryRoots() {
		if i, dev, ok := place(root); ok {
			c.byRoot[root], c.dev[root] = i, dev
			c.disks[i].roots = append(c.disks[i].roots, root)
		}
	}
	if s.cfg.ScratchDir != "" {
		if i, dev, ok := place(s.cfg.ScratchDir); ok {
			c.scratch, c.scrDev = i, dev
		}
	}
	return c
}

func (c *cardSpace) floorAt(root string, floor int64) {
	if i, ok := c.byRoot[root]; ok {
		c.disks[i].floor = max(c.disks[i].floor, floor)
	}
}

// diskOf names the filesystem of a library root.
func (c *cardSpace) diskOf(root string) string {
	if i, ok := c.byRoot[root]; ok {
		return c.disks[i].path
	}
	return root
}

// needOf is what the fix of it needs. Without a scratch folder to look at, the
// working space is counted on the library's own filesystem.
func (c *cardSpace) needOf(it plans.Item, root string, hist fixqueue.History) fixqueue.SpaceNeed {
	one := c.scratch < 0 || c.dev[root] == c.scrDev
	return fixqueue.NeedOf(it.Remedy, it.AnalysedSize, one, c.ws.ScratchReserve, hist)
}

// filmNeed is the most one film's fix uses on its library's filesystem.
func (c *cardSpace) filmNeed(f cardFilm) int64 {
	if i, ok := c.byRoot[f.root]; ok && i == c.scratch {
		return f.need.Library + f.need.Scratch
	}
	return f.need.Library
}

// of is what the batch needs on each filesystem it writes to.
func (c *cardSpace) of(batch []cardFilm) []firstSpace {
	keep, work, used := make([]int64, len(c.disks)), make([]int64, len(c.disks)), make([]bool, len(c.disks))
	for _, f := range batch {
		i, ok := c.byRoot[f.root]
		if !ok {
			continue // unknown says so
		}
		used[i] = true
		keep[i] += f.need.Keeps
		work[i] = max(work[i], c.filmNeed(f)-f.need.Keeps)
		if c.scratch >= 0 && c.scratch != i && f.need.Scratch > 0 {
			used[c.scratch] = true
			work[c.scratch] = max(work[c.scratch], f.need.Scratch)
		}
	}
	out := []firstSpace{}
	for i, d := range c.disks {
		if !used[i] {
			continue
		}
		e := firstSpace{Root: d.path, Roots: append([]string{}, d.roots...), Scratch: i == c.scratch, FreeBytes: d.Free,
			FloorBytes: d.floor, NeedBytes: keep[i] + work[i]}
		if room := max(d.Free-d.floor, 0); e.NeedBytes > room {
			// The floor counts in what is missing.
			e.ShortBytes = e.NeedBytes - (d.Free - d.floor)
		}
		out = append(out, e)
	}
	return out
}

func (c *cardSpace) fits(batch []cardFilm) bool {
	return c.unknown(batch) == "" && shortOf(c.of(batch)) == 0
}

// unknown is why the space a batch needs cannot be judged, "" when it can. A
// library it does not write to is not asked about.
func (c *cardSpace) unknown(batch []cardFilm) string {
	for _, f := range batch {
		if why := c.unread[f.root]; why != "" {
			return why
		}
	}
	if len(batch) > 0 {
		return c.unread[c.scrPath]
	}
	return ""
}

func shortOf(space []firstSpace) int64 {
	var n int64
	for _, d := range space {
		n += d.ShortBytes
	}
	return n
}
