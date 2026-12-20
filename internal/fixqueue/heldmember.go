package fixqueue

import (
	"path/filepath"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// memberHeld decides, for a replace pub that ran on a member disk of a mergerfs
// pool, whether its two names may be judged by what is on that disk. stop false:
// the pool serves them from there, or a name is gone from the disk and the pool
// alike. Otherwise the returned read is the answer, never "not the copy", which
// would be recorded on the fix for good: a name on another disk, or on several
// (a mover, a balancer, an upgrade written elsewhere), is OtherDisk with where
// each name is; a pool that gives no answer, or a disk whose folder is not the
// one the job ran in (not mounted here, say), is unknown and read again by the
// next plan. guard is fsops.PoolGuard and folder fsops.IdentifyDir.
func memberHeld(pub swap.Record, guard func(poolName, memberName string) error,
	folder func(dir string) (fsops.DirIdentity, error)) (_ purge.HeldRead, stop bool) {
	unknown := func(why string) (purge.HeldRead, bool) { return purge.HeldRead{Why: why}, true }
	var names []string
	absent := ""
	for _, name := range []string{pub.Retention, pub.Path} {
		here, err := lexists(name)
		if err != nil {
			return unknown(name + " could not be read on its disk (" + err.Error() + ")")
		}
		if !here {
			inPool, err := lexists(swap.PoolName(pub, name))
			if err != nil {
				return unknown(swap.PoolName(pub, name) + " could not be read through the pool (" + err.Error() + ")")
			}
			if !inPool {
				continue
			}
			absent = name
		}
		names = append(names, name)
	}
	why, moved := swap.PoolPlaces(pub, guard, names...)
	switch {
	case moved:
		return purge.HeldRead{HeldMoved: why, Why: why, OtherDisk: true}, true
	case why != "":
		return unknown(why)
	case absent != "":
		return unknown("the pool has " + swap.PoolName(pub, absent) + " on " + pub.Member.Branch + ", but it is not there for this service")
	}
	id, err := folder(filepath.Dir(pub.Path))
	switch {
	case err != nil:
		return unknown("the film's folder on the disk could not be read (" + err.Error() + ")")
	case id != pub.Member.DirID:
		return unknown(swap.FolderChanged)
	}
	return purge.HeldRead{}, false
}
