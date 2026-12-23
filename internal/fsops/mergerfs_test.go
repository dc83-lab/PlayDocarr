package fsops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseMergerfsBranchesModes(t *testing.T) {
	got, err := parseMergerfsBranches("/disks/1=RW:/disks/2/=RO,4G:/disks/a=b=NC,1234")
	want := []MergerfsBranch{{"/disks/1", "RW"}, {"/disks/2", "RO"}, {"/disks/a=b", "NC"}}
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}
	for _, bad := range []string{"", "/disks/1", "/disks/1=", "/disks/1=rw", "/disks/1=XX", "disks/1=RW",
		"/disks/1=RW:", "/disks/a:b=RW", "/disks/1=RW:/disks/1/=RW"} {
		if got, err := parseMergerfsBranches(bad); err == nil {
			t.Errorf("%q was read as %v", bad, got)
		}
	}
}

func TestCachePeriodIsTheLongerCacheTime(t *testing.T) {
	if p := (MergerfsFacts{CacheAttr: 1, CacheEntry: 30}).CachePeriod(); p != 30*time.Second {
		t.Fatal(p)
	}
	if p := (MergerfsFacts{CacheAttr: 5}).CachePeriod(); p != 5*time.Second {
		t.Fatal(p)
	}
}

// poolRig is a simulated mergerfs pool over two real folders.
type poolRig struct {
	root        string // the library folder on the pool
	disks       [2]string
	attrs       map[string]string // control file settings
	mounts      []MountEntry
	caps        map[string]Capabilities // by disk; full support by default
	token       error
	probeErr    map[string]error // by folder: its trial cannot run
	exchangeErr error            // how the pool's own exchange trial ended
	probed      []string         // folders a trial ran in
	asked       []string         // files whose attributes were read
}

func newPoolRig(t *testing.T) *poolRig {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &poolRig{root: filepath.Join(top, "pool", "films"), caps: map[string]Capabilities{},
		exchangeErr: fmt.Errorf("%w: exchange: invalid argument", ErrUnsupported)}
	r.disks = [2]string{filepath.Join(top, "disk1"), filepath.Join(top, "disk2")}
	for _, d := range []string{r.root, filepath.Join(r.disks[0], "films"), r.disks[1]} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.attrs = map[string]string{"version": "2.42.0", "cache.files": "off", "cache.writeback": "false", "cache.attr": "1",
		"cache.entry": "2", "inodecalc": "hybrid-hash", "branches": r.disks[0] + "=RW:" + r.disks[1] + "=RW"}
	r.mounts = []MountEntry{{MountPoint: "/", Root: "/", FSType: "overlay"},
		{MountPoint: filepath.Join(top, "pool"), Root: "/", FSType: "fuse.mergerfs"},
		{MountPoint: r.disks[0], Root: "/", FSType: "xfs"}, {MountPoint: r.disks[1], Root: "/", FSType: "ext4"}}
	for _, d := range r.disks {
		r.caps[d] = Capabilities{Exchange: true, MoveNoReplace: true, LinkNoReplace: true}
	}
	return r
}

func (r *poolRig) run() *MemberProbe {
	return probeMembersWith(memberDeps{
		mountOf: func(dir string) (MountEntry, error) {
			m, ok := MountForPath(r.mounts, dir)
			if !ok {
				return m, errors.New("no mount")
			}
			return m, nil
		},
		getAttr: func(path, attr string) ([]byte, error) {
			r.asked = append(r.asked, path)
			v, ok := r.attrs[strings.TrimPrefix(attr, "user.mergerfs.")]
			if !ok {
				return nil, errors.New("no data available")
			}
			return []byte(v), nil
		},
		probe: func(dir string) (Capabilities, error) {
			r.probed = append(r.probed, dir)
			if err := r.probeErr[dir]; err != nil {
				return Capabilities{}, err
			}
			for d, c := range r.caps {
				if underMount(dir, d) {
					return c, nil
				}
			}
			return Capabilities{}, errors.New("not a disk")
		},
		token: func(string) error { return r.token },
	}, r.root, r.exchangeErr)
}

// refused checks that the pool does not qualify, that the pool's or a disk's
// reason holds want, and that trials ran only when tried is set.
func (r *poolRig) refused(t *testing.T, want string, tried bool) *MemberProbe {
	t.Helper()
	p := r.run()
	if p == nil || p.Qualified || p.Reason == "" {
		t.Fatalf("want a refusal with a reason: %+v", p)
	}
	all := p.Reason
	for _, b := range p.Branches {
		all += "\n" + b.Reason
	}
	if !strings.Contains(all, want) {
		t.Fatalf("missing %q in:\n%s", want, all)
	}
	if (len(r.probed) > 0) != tried {
		t.Fatalf("trials ran in %v", r.probed)
	}
	if (Capabilities{LinkNoReplace: true, Member: p}).ReplaceViaMember() {
		t.Fatal("offered although not qualified")
	}
	return p
}

func TestProbeMembersQualifiesTwoRWBranches(t *testing.T) {
	r := newPoolRig(t)
	p := r.run()
	if p == nil || !p.Qualified || p.Reason != "" || len(p.Branches) != 2 || !p.Branches[0].Qualified || !p.Branches[1].Qualified {
		t.Fatalf("%+v", p)
	}
	if p.Pool.Version != "2.42.0" || p.Pool.InodeCalc != "hybrid-hash" || p.Pool.CachePeriod() != 2*time.Second || p.Branches[0].FSType != "xfs" {
		t.Fatalf("%+v", p)
	}
	// The trial runs in the library's folder, or the nearest parent a disk has.
	if want := []string{filepath.Join(r.disks[0], "films"), r.disks[1]}; fmt.Sprint(r.probed) != fmt.Sprint(want) {
		t.Fatalf("trials in %v, want %v", r.probed, want)
	}
	if want := filepath.Join(filepath.Dir(r.root), ".mergerfs"); r.asked[0] != want {
		t.Fatalf("asked %s, want %s", r.asked[0], want)
	}
	if !(Capabilities{LinkNoReplace: true, Member: p}).ReplaceViaMember() {
		t.Fatal("not offered")
	}
}

func TestProbeMembersRefusesWritebackCache(t *testing.T) {
	r := newPoolRig(t)
	r.attrs["cache.writeback"] = "true"
	r.refused(t, "cache.writeback=true", false)
}

func TestProbeMembersRefusesROAndNCBranch(t *testing.T) {
	for _, mode := range []string{"RO", "NC"} {
		r := newPoolRig(t)
		r.attrs["branches"] = r.disks[0] + "=RW:" + r.disks[1] + "=" + mode
		p := r.refused(t, "mode "+mode, false)
		if p.Branches[0].Qualified || p.Branches[0].Reason == "" {
			t.Fatalf("an untried disk must not read as passed: %+v", p.Branches[0])
		}
	}
}

func TestProbeMembersRefusesBranchOnContainerRoot(t *testing.T) {
	r := newPoolRig(t)
	r.mounts = r.mounts[:3] // the second disk is not mounted: its path is a folder on the container's root
	r.refused(t, "-v "+r.disks[1]+":"+r.disks[1], false)
}

func TestProbeMembersRefusesInvisibleBranch(t *testing.T) {
	r := newPoolRig(t)
	if err := os.Remove(r.disks[1]); err != nil {
		t.Fatal(err)
	}
	r.refused(t, "-v "+r.disks[1]+":"+r.disks[1], false)
}

func TestProbeMembersRefusesUnsuitableDisks(t *testing.T) {
	for _, c := range []struct {
		fstype   string
		readOnly bool
		want     string
	}{
		{"xfs", true, "read-only"},
		{"fuseblk", false, "FUSE"},
		{"nfs4", false, "network"},
		{"overlay", false, "overlay"},
	} {
		r := newPoolRig(t)
		r.mounts[3].FSType, r.mounts[3].ReadOnly = c.fstype, c.readOnly
		r.refused(t, c.want, false)
	}
}

func TestProbeMembersRefusesAMountInsideABranch(t *testing.T) {
	r := newPoolRig(t)
	inner := filepath.Join(r.disks[0], "films")
	r.mounts = append(r.mounts, MountEntry{MountPoint: inner, Root: "/", FSType: "ext4"})
	p := r.refused(t, "mounted inside it", true)
	if p.Branches[0].Qualified {
		t.Fatalf("%+v", p.Branches[0])
	}
	for _, d := range r.probed {
		if d == inner {
			t.Fatal("a trial ran on the mount inside the branch")
		}
	}
}

func TestProbeMembersRefusesUnreadableControlFile(t *testing.T) {
	for _, key := range []string{"version", "cache.files", "cache.writeback", "cache.attr", "cache.entry", "inodecalc", "branches"} {
		r := newPoolRig(t)
		delete(r.attrs, key)
		r.refused(t, key, false)
	}
	r := newPoolRig(t)
	r.attrs["cache.attr"] = "soon"
	r.refused(t, "not a number", false)

	// A bind mount of a pool subfolder has no control file at its top.
	r = newPoolRig(t)
	r.attrs, r.mounts[1].Root = nil, "/media"
	r.refused(t, "mount the whole pool", false)
}

func TestProbeMembersRefusesShfs(t *testing.T) {
	for _, fstype := range []string{"fuse.shfs", "fuse", "fuse.mergerfs2", "ext4"} {
		r := newPoolRig(t)
		r.mounts[1].FSType = fstype
		if p := r.run(); p != nil || len(r.asked) != 0 || len(r.probed) != 0 {
			t.Fatalf("%s: %+v", fstype, p)
		}
	}
}

func TestProbeMembersRefusesFailedTrials(t *testing.T) {
	r := newPoolRig(t)
	r.caps[r.disks[1]] = Capabilities{LinkNoReplace: true, ExchangeError: "refused by the disk"}
	if p := r.refused(t, "refused by the disk", true); !p.Branches[0].Qualified || p.Branches[1].Qualified {
		t.Fatalf("%+v", p.Branches)
	}
	r = newPoolRig(t)
	r.caps[r.disks[1]] = Capabilities{Exchange: true}
	r.refused(t, "park the original", true)
	r = newPoolRig(t)
	r.token = errors.New("operation not supported")
	r.refused(t, "extended attributes", true)
}

// The pool's own reason, the only one the page shows, names the disk and says
// what to do about a disk that has no folder of the library yet.
func TestProbeMembersNamesTheDiskAndTheMissingFolder(t *testing.T) {
	denied := fmt.Errorf("probe: cannot create scratch directory: %w", &fs.PathError{Op: "mkdir", Path: "x", Err: fs.ErrPermission})
	r := newPoolRig(t)
	r.probeErr = map[string]error{r.disks[1]: denied}
	p := r.refused(t, "", true)
	for _, want := range []string{"1 of 2 disks", r.disks[1] + ": the library has no folder", "create " + filepath.Join(r.disks[1], "films")} {
		if !strings.Contains(p.Reason, want) {
			t.Errorf("no %q in %q", want, p.Reason)
		}
	}
	if strings.Contains(p.Reason, r.disks[0]) {
		t.Errorf("names the good disk: %q", p.Reason)
	}
	// The library's own folder, not writable: that is said, not a missing folder.
	r = newPoolRig(t)
	own := filepath.Join(r.disks[0], "films")
	r.probeErr = map[string]error{own: denied}
	if p := r.refused(t, "", true); !strings.Contains(p.Reason, "the trial in "+own) || strings.Contains(p.Reason, "no folder") {
		t.Errorf("%q", p.Reason)
	}
}

func TestProbeMembersRefusesAnUnclearPoolAnswer(t *testing.T) {
	r := newPoolRig(t)
	r.exchangeErr = errors.New("exchange: input/output error")
	r.refused(t, "input/output error", false)
}

func TestOrdinaryReplaceWinsWhenPoolExchangePasses(t *testing.T) {
	c := Capabilities{Exchange: true, LinkNoReplace: true, Member: &MemberProbe{Qualified: true}}
	if !c.ReplaceAllowed() || c.ReplaceViaMember() {
		t.Fatalf("%+v", c)
	}
}

func TestParseMountinfoReadOnly(t *testing.T) {
	es, err := ParseMountinfo(strings.NewReader("1 0 8:1 / /a rw,noatime - xfs /dev/a rw\n" +
		"2 0 8:2 / /b ro,noatime shared:1 - xfs /dev/b rw\n3 0 8:3 / /c rw - xfs /dev/c ro,noquota\n" +
		"4 0 8:4 / /d rw - ext4 /dev/d rw,errors=remount-ro\n"))
	if err != nil || es[0].ReadOnly || !es[1].ReadOnly || !es[2].ReadOnly || es[3].ReadOnly {
		t.Fatalf("%+v %v", es, err)
	}
}
