package fsops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// memberRig is a simulated pool file and its copy on the first disk: two real
// files, with mergerfs's answers scripted. It runs on every platform.
type memberRig struct {
	*poolRig
	pool, member string
	paths        []string          // mergerfs's allpaths answer
	pathsErr     error             // or its failure
	tokens       map[string]string // by path
	onWait       func()
	waited       time.Duration
	opened       []*os.File
}

const rigBytes = "the film as it is on the disk"

func newMemberRig(t *testing.T) *memberRig {
	t.Helper()
	r := &memberRig{poolRig: newPoolRig(t), tokens: map[string]string{}}
	r.pool = filepath.Join(r.root, "a.mkv")
	r.member = filepath.Join(r.disks[0], "films", "a.mkv")
	r.paths = []string{r.member}
	r.put(t, r.pool, rigBytes)
	r.put(t, r.member, rigBytes)
	return r
}

// put writes a file with the one modification time both sides share.
func (r *memberRig) put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
		t.Fatal(err)
	}
}

// secondDisk is where the film would be on the other disk.
func (r *memberRig) secondDisk() string { return filepath.Join(r.disks[1], "films", "a.mkv") }

func (r *memberRig) ops() memberOps {
	return memberOps{
		mountOf: func(dir string) (MountEntry, error) {
			m, ok := MountForPath(r.mounts, dir)
			if !ok {
				return m, errors.New("no mount")
			}
			return m, nil
		},
		getAttr: func(path, attr string) ([]byte, error) {
			if attr == mergerfsAllPaths {
				return []byte(strings.Join(r.paths, "\x00")), r.pathsErr
			}
			v, ok := r.attrs[strings.TrimPrefix(attr, mergerfsAttrPrefix)]
			if !ok {
				return nil, errors.New("no data available")
			}
			return []byte(v), nil
		},
		open: func(path string) (*os.File, error) {
			f, err := os.Open(path)
			if err == nil {
				r.opened = append(r.opened, f)
			}
			return f, err
		},
		identify: func(f *os.File) (Identity, error) {
			fi, err := f.Stat()
			if err != nil {
				return Identity{}, err
			}
			st := fi.Sys().(*syscall.Stat_t)
			h, err := sampleHash(f, fi.Size())
			return Identity{Device: uint64(st.Dev), Inode: st.Ino, Size: fi.Size(), MTimeNanos: fi.ModTime().UnixNano(),
				SampleHash: h, Token: r.tokens[f.Name()]}, err
		},
		wait: func(ctx context.Context, d time.Duration) error {
			r.waited = d
			if r.onWait != nil {
				r.onWait()
			}
			return ctx.Err()
		},
	}
}

func (r *memberRig) allClosed(t *testing.T) {
	t.Helper()
	for _, f := range r.opened {
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("%s was left open", f.Name())
		}
	}
}

func (r *memberRig) unresolved(t *testing.T, want string) {
	t.Helper()
	got, err := r.ops().resolveMember(context.Background(), r.pool, time.Second)
	if !errors.Is(err, ErrMemberUnresolved) || !strings.Contains(err.Error(), want) || got != (MemberFile{}) {
		t.Fatalf("want a refusal holding %q, got %+v, %v", want, got, err)
	}
	r.allClosed(t)
}

func TestResolveMemberFindsTheOneDisk(t *testing.T) {
	r := newMemberRig(t)
	got, err := r.ops().resolveMember(context.Background(), r.pool, time.Second)
	if err != nil || got.Path != r.member || got.Branch != r.disks[0] {
		t.Fatalf("%+v, %v", got, err)
	}
	if got.Pool.Inode == got.Member.Inode || got.Pool.Inode == 0 || got.Member.Inode == 0 {
		t.Fatalf("each side keeps its own identity: %+v", got)
	}
	// The pool's own cache time (2 s) is longer than the one passed in.
	if r.waited != 2*time.Second || len(r.opened) != 2 {
		t.Fatalf("waited %v, opened %d files", r.waited, len(r.opened))
	}
	r.allClosed(t)
	if _, err := r.ops().resolveMember(context.Background(), r.pool, time.Minute); err != nil || r.waited != time.Minute {
		t.Fatalf("waited %v, %v", r.waited, err)
	}
}

func TestResolveMemberRefusesTwoBranches(t *testing.T) {
	r := newMemberRig(t)
	r.paths = append(r.paths, r.secondDisk())
	r.unresolved(t, "on "+r.disks[0]+", on "+r.disks[1])
	if len(r.opened) != 0 {
		t.Fatal("files were read although the pool named two disks")
	}
}

func TestResolveMemberRefusesSizeOrSampleMismatch(t *testing.T) {
	r := newMemberRig(t)
	r.put(t, r.member, rigBytes+"+")
	r.unresolved(t, "size")
	r = newMemberRig(t)
	r.put(t, r.member, strings.ToUpper(rigBytes))
	r.unresolved(t, "different content")
	r = newMemberRig(t)
	if err := os.Chtimes(r.member, time.Unix(1e9, 1000), time.Unix(1e9, 1000)); err != nil {
		t.Fatal(err)
	}
	r.unresolved(t, "modification times")
}

func TestResolveMemberRefusesUnstablePoolStat(t *testing.T) {
	r := newMemberRig(t)
	r.onWait = func() { r.put(t, r.pool, rigBytes+"+") }
	r.unresolved(t, "within one cache period")
	r = newMemberRig(t)
	r.onWait = func() { r.put(t, r.member, rigBytes+"+") }
	r.unresolved(t, "changed on the disk")
	r = newMemberRig(t)
	r.onWait = func() { r.paths = []string{r.secondDisk()} }
	r.unresolved(t, "holds it changed")
}

func TestResolveMemberRefusesUnclearPools(t *testing.T) {
	cases := []struct {
		want  string
		spoil func(r *memberRig)
	}{
		{"not on a mergerfs pool", func(r *memberRig) { r.mounts[1].FSType = "fuse.shfs" }},
		{"settings could not", func(r *memberRig) { delete(r.attrs, "branches") }},
		{"cache.writeback=true", func(r *memberRig) { r.attrs["cache.writeback"] = "true" }},
		{"mode RO", func(r *memberRig) { r.attrs["branches"] = r.disks[0] + "=RW:" + r.disks[1] + "=RO" }},
		{"did not say which disk", func(r *memberRig) { r.pathsErr = syscall.ENOTSUP }},
		{"named no disk", func(r *memberRig) { r.paths = nil }},
		{"not its place on any", func(r *memberRig) { r.paths = []string{filepath.Join(r.disks[0], "other", "a.mkv")} }},
		{"mounted inside", func(r *memberRig) {
			r.mounts = append(r.mounts, MountEntry{MountPoint: filepath.Dir(r.member), FSType: "xfs"})
		}},
		{"opened on the disk", func(r *memberRig) { os.Remove(r.member) }},
		{"opened through the pool", func(r *memberRig) { os.Remove(r.pool) }},
		{"through a symlink", func(r *memberRig) {
			dir := filepath.Dir(r.member)
			os.Rename(dir, dir+"-moved")
			os.Symlink(dir+"-moved", dir)
		}},
	}
	for _, c := range cases {
		t.Run(c.want, func(t *testing.T) {
			r := newMemberRig(t)
			c.spoil(r)
			r.unresolved(t, c.want)
		})
	}
}

func TestResolveMemberStopsWhileWaiting(t *testing.T) {
	r := newMemberRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.onWait = cancel
	if _, err := r.ops().resolveMember(ctx, r.pool, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	r.allClosed(t)
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestPoolGuardNamesOtherDisk(t *testing.T) {
	r := newMemberRig(t)
	if err := r.ops().poolGuard(r.pool, r.member); err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]string{{r.secondDisk()}, {r.member, r.secondDisk()}} {
		r.paths = paths
		err := r.ops().poolGuard(r.pool, r.member)
		if !errors.Is(err, ErrBranches) || BranchesUncounted(err) || !strings.Contains(err.Error(), "on "+r.disks[1]) {
			t.Fatalf("%v: %v", paths, err)
		}
	}
	for name, spoil := range map[string]func(r *memberRig){
		"read error":     func(r *memberRig) { r.pathsErr = syscall.EIO },
		"empty answer":   func(r *memberRig) { r.paths = nil },
		"another union":  func(r *memberRig) { r.mounts[1].FSType = "fuse.shfs" },
		"no mount table": func(r *memberRig) { r.mounts = nil },
	} {
		r := newMemberRig(t)
		spoil(r)
		if err := r.ops().poolGuard(r.pool, r.member); !BranchesUncounted(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// shownCopy is a rig whose pool serves the copy, and the copy's journaled
// identity.
func shownCopy(t *testing.T) (*memberRig, Identity) {
	t.Helper()
	r := newMemberRig(t)
	r.tokens[r.pool] = "copy-token"
	f, err := os.Open(r.member)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want, err := r.ops().identify(f)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(rigBytes))
	want.Token, want.FullHash = "copy-token", hex.EncodeToString(sum[:])
	return r, want
}

func TestPoolShowsTheCopy(t *testing.T) {
	r, want := shownCopy(t)
	for range 2 { // each attempt opens the pool file anew
		if ok, why := r.ops().poolShows(context.Background(), r.pool, r.member, want); !ok || why != "" {
			t.Fatal(ok, why)
		}
	}
	if len(r.opened) != 2 {
		t.Fatalf("opened %d times", len(r.opened))
	}
	r.allClosed(t)
}

func TestPoolShowsRefusesOldBytesWithNewToken(t *testing.T) {
	r, want := shownCopy(t)
	r.put(t, r.pool, strings.ToUpper(rigBytes)) // same size and mtime, the old file's bytes
	ok, why := r.ops().poolShows(context.Background(), r.pool, r.member, want)
	if ok || !strings.Contains(why, "other bytes") {
		t.Fatal(ok, why)
	}
	r.allClosed(t)
}

func TestPoolShowsRefusals(t *testing.T) {
	cases := []struct {
		reason string
		spoil  func(r *memberRig, want *Identity)
	}{
		{"token yet", func(r *memberRig, _ *Identity) { r.tokens[r.pool] = "" }},
		{"no token or full hash", func(_ *memberRig, want *Identity) { want.Token = "" }},
		{"no token or full hash", func(_ *memberRig, want *Identity) { want.FullHash = "" }},
		{"(full read)", func(_ *memberRig, want *Identity) { want.FullHash = strings.Repeat("0", 64) }},
		{"opened through", func(r *memberRig, _ *Identity) { os.Remove(r.pool) }},
		{"reports it on", func(r *memberRig, _ *Identity) { r.paths = []string{r.secondDisk()} }},
		{"did not say which", func(r *memberRig, _ *Identity) { r.pathsErr = syscall.EIO }},
	}
	for _, c := range cases {
		t.Run(c.reason, func(t *testing.T) {
			r, want := shownCopy(t)
			c.spoil(r, &want)
			ok, why := r.ops().poolShows(context.Background(), r.pool, r.member, want)
			if ok || !strings.Contains(why, c.reason) {
				t.Fatal(ok, why)
			}
			r.allClosed(t)
		})
	}
}

// The full hash is asked for only once the sample matched, and a file without a
// token (an original) is shown only while the pool shows none either.
func TestPoolShowsFileAsksForTheHashLast(t *testing.T) {
	r, want := shownCopy(t)
	sum := want.FullHash
	want.Token, want.FullHash = "", ""
	asked := 0
	full := func() (string, error) { asked++; return sum, nil }
	show := func() (bool, string) {
		return r.ops().poolShowsFile(context.Background(), r.pool, r.member, want, full)
	}
	if ok, why := show(); ok || !strings.Contains(why, "token") || asked != 0 {
		t.Fatal(ok, why, asked)
	}
	r.tokens[r.pool] = ""
	if ok, why := show(); !ok || asked != 1 {
		t.Fatal(ok, why, asked)
	}
	r.put(t, r.pool, strings.ToUpper(rigBytes))
	if ok, why := show(); ok || !strings.Contains(why, "other bytes") || asked != 1 {
		t.Fatal(ok, why, asked)
	}
	r.put(t, r.pool, rigBytes)
	for _, full = range []func() (string, error){
		func() (string, error) { return "", nil },
		func() (string, error) { return sum, errors.New("not read") },
	} {
		if ok, why := show(); ok || !strings.Contains(why, "not known") {
			t.Fatal(ok, why)
		}
	}
	r.allClosed(t)
}

func TestPoolCachePeriod(t *testing.T) {
	r := newMemberRig(t)
	if d, err := r.ops().poolCachePeriod(r.pool); err != nil || d != 2*time.Second {
		t.Fatal(d, err)
	}
	delete(r.attrs, "cache.attr")
	if _, err := r.ops().poolCachePeriod(r.pool); err == nil {
		t.Fatal("a setting that cannot be read gave a period")
	}
	r.mounts[1].FSType = "fuse.shfs"
	if _, err := r.ops().poolCachePeriod(r.pool); err == nil || !strings.Contains(err.Error(), "fuse.shfs") {
		t.Fatal(err)
	}
}

func TestPoolShowsRefusesAChangeDuringTheFullRead(t *testing.T) {
	for reason, change := range map[string]func(r *memberRig){
		"changed while": func(r *memberRig) { r.tokens[r.pool] = "other" },
		"reports it on": func(r *memberRig) { r.paths = []string{r.secondDisk()} },
	} {
		r, want := shownCopy(t)
		o := r.ops()
		identify := o.identify
		o.identify = func(f *os.File) (Identity, error) {
			id, err := identify(f)
			change(r) // from here on the pool answers differently
			return id, err
		}
		if ok, why := o.poolShows(context.Background(), r.pool, r.member, want); ok || !strings.Contains(why, reason) {
			t.Errorf("%s: %v %s", reason, ok, why)
		}
	}
}

func TestPoolShowsStops(t *testing.T) {
	r, want := shownCopy(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := r.ops()
	identify := o.identify
	o.identify = func(f *os.File) (Identity, error) {
		cancel()
		return identify(f)
	}
	if ok, why := o.poolShows(ctx, r.pool, r.member, want); ok || !strings.Contains(why, "stopped") {
		t.Fatal(ok, why)
	}
	r.allClosed(t)
}
