//go:build linux

package fsops

import (
	"os"
	"testing"
)

// A pool whose own exchange passes is never asked about its member disks.
func TestProbeSkipsMembersWhenPoolExchangePasses(t *testing.T) {
	reads := fakePool(t, "fuse.mergerfs", onDisk("disk1"))
	old := mountOf
	mountOf = func(dir string) (MountEntry, error) {
		return MountEntry{Root: "/", MountPoint: dir, FSType: "fuse.mergerfs"}, nil
	}
	t.Cleanup(func() { mountOf = old })
	c, err := Probe(t.TempDir())
	if err != nil || !c.ReplaceAllowed() || c.Member != nil || len(*reads) != 0 {
		t.Fatalf("%+v %v, reads %v", c, err, *reads)
	}
}

func TestProbeTokenLeavesNothingBehind(t *testing.T) {
	d := t.TempDir()
	if err := probeToken(d); err != nil {
		t.Logf("no user xattrs here: %v", err)
	}
	if left, _ := os.ReadDir(d); len(left) != 0 {
		t.Fatalf("%d entries left", len(left))
	}
}

func TestMountOfDirAgreesWithMountKind(t *testing.T) {
	d := t.TempDir()
	m, err := mountOfDir(d)
	_, fstype, err2 := MountKind(d)
	if err != nil || err2 != nil || m.FSType != fstype || m.MountPoint == "" {
		t.Fatalf("%+v %v; %q %v", m, err, fstype, err2)
	}
}
