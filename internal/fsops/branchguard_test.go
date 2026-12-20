package fsops

import (
	"errors"
	"strings"
	"syscall"
	"testing"
)

const sampleMountinfo = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
30 22 0:40 / /srv/member-a rw,relatime shared:5 - xfs /dev/sdb1 rw
31 22 0:41 / /srv/member-b rw,relatime shared:6 - xfs /dev/sdc1 rw
40 22 0:50 / /srv/pool rw,relatime shared:9 - fuse.mergerfs pool rw,user_id=0,group_id=0
41 40 0:42 / /srv/pool/scratch rw,relatime shared:10 - ext4 /dev/sdd1 rw
50 22 0:50 /Movies /srv/movies rw,relatime shared:9 - fuse.mergerfs pool rw
51 22 0:40 /TV /srv/pool/tv-bind rw,relatime - xfs /dev/sdb1 rw
60 22 0:60 / /mnt/My\040Media rw master:3 optional:4 - ext4 /dev/sde1 rw
61 22 0:61 / /srv/union rw - fuse.shfs shfs rw
62 22 0:62 / /mnt/back\134slash rw - btrfs /dev/sdf1 rw
70 22 0:70 / /mnt/stack rw - ext4 /dev/sdg1 rw
71 22 0:71 / /mnt/stack rw - fuse.mergerfs top rw
`

func TestParseMountinfo(t *testing.T) {
	es, err := ParseMountinfo(strings.NewReader(sampleMountinfo))
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 12 {
		t.Fatalf("got %d entries, want 12", len(es))
	}
	e := es[3]
	if e.ID != 40 || e.Parent != 22 || e.MountPoint != "/srv/pool" || e.FSType != "fuse.mergerfs" || e.Source != "pool" || e.Root != "/" {
		t.Fatalf("pool entry: %+v", e)
	}
	if es[7].MountPoint != "/mnt/My Media" || es[7].FSType != "ext4" {
		t.Fatalf("escaped space and optional fields: %+v", es[7])
	}
	if es[9].MountPoint != `/mnt/back\slash` {
		t.Fatalf("escaped backslash: %q", es[9].MountPoint)
	}
	if es[5].Root != "/Movies" || es[5].MountPoint != "/srv/movies" {
		t.Fatalf("bind mount: %+v", es[5])
	}
}

func TestParseMountinfoRefusesMalformed(t *testing.T) {
	for name, in := range map[string]string{
		"empty":         "",
		"no separator":  "22 1 8:1 / / rw,relatime shared:1 ext4 /dev/sda1 rw\n",
		"no type":       "22 1 8:1 / / rw -\n",
		"bad id":        "x 1 8:1 / / rw - ext4 /dev/sda1 rw\n",
		"bad escape":    `22 1 8:1 / /mnt/a\04 rw - ext4 /dev/sda1 rw` + "\n",
		"relative path": "22 1 8:1 / mnt rw - ext4 /dev/sda1 rw\n",
		"short":         "22 1 8:1 /\n",
	} {
		if _, err := ParseMountinfo(strings.NewReader(in)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestMountForPath(t *testing.T) {
	es, err := ParseMountinfo(strings.NewReader(sampleMountinfo))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]struct {
		id     int
		fstype string
	}{
		"/":                               {22, "ext4"},
		"/home/a":                         {22, "ext4"},
		"/srv/pool":                       {40, "fuse.mergerfs"},
		"/srv/pool/Movies/A/film.mkv":     {40, "fuse.mergerfs"},
		"/srv/poolside/x":                 {22, "ext4"}, // a prefix of the name, not of the folder
		"/srv/pool/scratch/x":             {41, "ext4"}, // nested mount wins
		"/srv/pool/tv-bind/S01/e.mkv":     {51, "xfs"},  // a bind of a member disk inside the pool
		"/srv/movies/A/film.mkv":          {50, "fuse.mergerfs"},
		"/mnt/My Media/Film/film.mkv":     {60, "ext4"},
		"/srv/union/Movies/A/film.mkv":    {61, "fuse.shfs"},
		`/mnt/back\slash/a`:               {62, "btrfs"},
		"/mnt/stack/a":                    {71, "fuse.mergerfs"}, // the later of two mounts on one point
		"/srv/member-a/Movies/A/film.mkv": {30, "xfs"},
	} {
		e, ok := MountForPath(es, path)
		if !ok || e.ID != want.id || e.FSType != want.fstype {
			t.Errorf("%s: got %d %s (ok %v), want %d %s", path, e.ID, e.FSType, ok, want.id, want.fstype)
		}
	}
	if _, ok := MountForPath(es[1:2], "/home"); ok {
		t.Error("a path under no mount was found")
	}
	if e, ok := MountByID(es, 61); !ok || e.FSType != "fuse.shfs" {
		t.Errorf("by id: %+v %v", e, ok)
	}
	if _, ok := MountByID(es, 999); ok {
		t.Error("an unknown id was found")
	}
}

func TestUnionKindOf(t *testing.T) {
	for fstype, want := range map[string]UnionKind{
		"fuse.mergerfs": UnionMergerfs,
		"fuse.shfs":     UnionUncountable,
		"fuse.sshfs":    UnionUncountable,
		"fuse":          UnionUncountable,
		"fuseblk":       UnionNone,
		"ext4":          UnionNone,
		"xfs":           UnionNone,
		"zfs":           UnionNone,
		"nfs4":          UnionNone,
	} {
		if got := UnionKindOf(fstype); got != want {
			t.Errorf("%s: got %v, want %v", fstype, got, want)
		}
	}
	if !UnionNone.RebindAllowed() || !UnionMergerfs.RebindAllowed() || UnionUncountable.RebindAllowed() {
		t.Error("rebind must be off on an uncountable union only")
	}
}

func TestParseAllPaths(t *testing.T) {
	got := parseAllPaths([]byte("/srv/member-a/a/f.mkv\x00/srv/member-b/a/f.mkv\x00"))
	if len(got) != 2 || got[0] != "/srv/member-a/a/f.mkv" || got[1] != "/srv/member-b/a/f.mkv" {
		t.Fatalf("got %q", got)
	}
	if got := parseAllPaths([]byte("/srv/member-a/a/f.mkv")); len(got) != 1 {
		t.Fatalf("no trailing NUL: %q", got)
	}
	if got := parseAllPaths(nil); len(got) != 0 {
		t.Fatalf("empty: %q", got)
	}
}

func fakeAllPaths(m map[string][]string, err error) (func(string) ([]string, error), *[]string) {
	var asked []string
	return func(name string) ([]string, error) {
		asked = append(asked, name)
		if err != nil {
			return nil, err
		}
		return m[name], nil
	}, &asked
}

func TestCheckBranches(t *testing.T) {
	vis, hid := "/srv/pool/Movies/A/film.mkv", "/srv/pool/Movies/A/.film.dpd-1.mkv"
	one := map[string][]string{
		vis: {"/srv/member-a/Movies/A/film.mkv"},
		hid: {"/srv/member-a/Movies/A/.film.dpd-1.mkv"},
	}
	cases := []struct {
		name  string
		kind  UnionKind
		names []string
		paths map[string][]string
		err   error
		ok    bool
	}{
		{"one path", UnionMergerfs, []string{vis}, one, nil, true},
		{"link pair on one member", UnionMergerfs, []string{vis, hid}, one, nil, true},
		{"two paths", UnionMergerfs, []string{vis}, map[string][]string{
			vis: {"/srv/member-a/Movies/A/film.mkv", "/srv/member-b/Movies/A/film.mkv"}}, nil, false},
		{"no path", UnionMergerfs, []string{vis}, map[string][]string{}, nil, false},
		{"no xattr", UnionMergerfs, []string{vis}, nil, syscall.ENODATA, false},
		{"xattrs off", UnionMergerfs, []string{vis}, nil, syscall.ENOTSUP, false},
		{"xattrs not implemented", UnionMergerfs, []string{vis}, nil, syscall.ENOSYS, false},
		{"link pair on two members", UnionMergerfs, []string{vis, hid}, map[string][]string{
			vis: {"/srv/member-a/Movies/A/film.mkv"},
			hid: {"/srv/member-b/Movies/A/.film.dpd-1.mkv"}}, nil, false},
		{"pair, second on two members", UnionMergerfs, []string{vis, hid}, map[string][]string{
			vis: {"/srv/member-a/Movies/A/film.mkv"},
			hid: {"/srv/member-a/Movies/A/.film.dpd-1.mkv", "/srv/member-b/Movies/A/.film.dpd-1.mkv"}}, nil, false},
		{"no names", UnionMergerfs, nil, one, nil, false},
		{"plain filesystem", UnionNone, []string{vis}, nil, errors.New("never asked"), true},
		{"uncountable union", UnionUncountable, []string{vis}, nil, errors.New("never asked"), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, asked := fakeAllPaths(c.paths, c.err)
			err := checkBranches(c.kind, c.names, f)
			if c.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !c.ok {
				var be *BranchError
				if !errors.Is(err, ErrBranches) || !errors.As(err, &be) {
					t.Fatalf("want a BranchError, got %v", err)
				}
			}
			if c.kind != UnionMergerfs && len(*asked) != 0 {
				t.Fatalf("asked mergerfs on a %v filesystem", c.kind)
			}
		})
	}
}

// A refusal tells an answer it could not get from a count that was wrong.
func TestBranchesUncounted(t *testing.T) {
	vis := "/srv/pool/Movies/A/film.mkv"
	for name, c := range map[string]struct {
		paths     map[string][]string
		err       error
		uncounted bool
	}{
		"no xattr":    {nil, syscall.ENODATA, true},
		"xattrs off":  {nil, syscall.ENOTSUP, true},
		"read error":  {nil, errors.New("i/o error"), true},
		"empty":       {map[string][]string{}, nil, true},
		"two members": {map[string][]string{vis: {"/srv/member-a/f", "/srv/member-b/f"}}, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := fakeAllPaths(c.paths, c.err)
			err := checkBranches(UnionMergerfs, []string{vis}, f)
			if !errors.Is(err, ErrBranches) || BranchesUncounted(err) != c.uncounted {
				t.Fatalf("err %v, uncounted %v, want %v", err, BranchesUncounted(err), c.uncounted)
			}
		})
	}
	if BranchesUncounted(errors.New("other")) || BranchesUncounted(nil) {
		t.Fatal("an error that is no branch refusal counts as uncounted")
	}
}
