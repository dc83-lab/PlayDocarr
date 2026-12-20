package fixqueue

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// heldOnDisk reads what the planner needs of a held original
// (purge.HeldRead): whether the film's library name pub.Path still holds the
// copy the exchange journaled, and the held name's link count.
//
// The library name is read with one lstat first: device, inode, size and
// modification time equal to the journaled copy's are the copy (the
// automatic purge's look builds a plan every CheckEvery, so it reads no data
// then; the purge's own unlink reads the copy again). Anything else is
// measured (fsops.Identify): the same identity is the copy; the journaled
// content under new device or inode numbers (fsops.Rebind, or size, mtime and
// sampled hash equal where Rebind cannot tell) is renumbered: not another
// file, so nothing is recorded, but the original is kept, since the purge
// never deletes after a renumbering; a name that is gone, not a regular file
// or another file is not the copy. A read that fails is unknown: the
// original stays and nothing is recorded. The held name is lstat'ed too: a
// device or inode number other than the journaled original's keeps it
// (HeldMoved).
//
// After a replace on a pool's member disk both names are read on that disk, so
// the link count is the one fsops.MemberLinks would report, and only while the
// pool serves them from there (memberHeld).
func heldOnDisk(pub swap.Record) purge.HeldRead { return heldRead(pub, fsops.PoolGuard) }

// heldRead is heldOnDisk with guard answering for the pool.
func heldRead(pub swap.Record, guard func(poolName, memberName string) error) purge.HeldRead {
	if pub.Member != nil {
		if off, stop := memberHeld(pub, guard, fsops.IdentifyDir); stop {
			return off
		}
	}
	out := purge.HeldRead{}
	if fi, err := os.Lstat(pub.Retention); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			out.Links = int(st.Nlink)
			if o := pub.Original; o != (fsops.Identity{}) && (uint64(st.Dev) != o.Device || uint64(st.Ino) != o.Inode) {
				out.HeldMoved = "the held name " + pub.Retention + " no longer has the device and inode numbers the exchange journaled"
			}
		}
	}
	want := pub.NewFile
	if want == (fsops.Identity{}) {
		out.Why = "the journal holds no identity of the copy at " + pub.Path
		return out
	}
	fi, err := os.Lstat(pub.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.Visible, out.Why = purge.VisibleNotCopy, "the film's library name "+pub.Path+" is gone"
		return out
	case err != nil:
		out.Why = "the film's library name " + pub.Path + " could not be read (" + err.Error() + ")"
		return out
	case !fi.Mode().IsRegular():
		out.Visible, out.Why = purge.VisibleNotCopy, "the film's library name "+pub.Path+" is not a regular file"
		return out
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && uint64(st.Dev) == want.Device && uint64(st.Ino) == want.Inode &&
		fi.Size() == want.Size && fi.ModTime().UnixNano() == want.MTimeNanos {
		out.Visible = purge.VisibleCopy
		return out
	}
	at, err := fsops.Identify(pub.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.Visible, out.Why = purge.VisibleNotCopy, "the film's library name "+pub.Path+" is gone"
		return out
	case err != nil:
		out.Why = "the film's library name " + pub.Path + " could not be read (" + err.Error() + ")"
		return out
	case at.Same(want):
		out.Visible = purge.VisibleCopy
		return out
	}
	if _, ok, why := fsops.Rebind(want, pub.Path); ok {
		out.Visible, out.Why = purge.VisibleRenumbered, "the film's library name "+pub.Path+" holds the copy under numbers a reboot changed"
		return out
	} else if at.Size == want.Size && at.MTimeNanos == want.MTimeNanos && at.SampleHash == want.SampleHash {
		// The journaled content under a new device or inode number that
		// this filesystem cannot recognise as renumbered: not proof of
		// another file, so nothing is recorded; the original stays.
		out.Visible = purge.VisibleRenumbered
		out.Why = "the film's library name " + pub.Path + " holds the copy's content under new numbers that cannot be recognised here (" + why + ")"
		return out
	}
	out.Visible, out.Why = purge.VisibleNotCopy, "the film's library name "+pub.Path+" holds another file"
	return out
}
