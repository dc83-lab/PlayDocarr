package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// laterPool is a pool's library that replaces through its disks, with a film that
// seeds while its fix runs. The disk is a second path to the library's folder, so
// what is renamed on one is seen on the other.
type laterPool struct {
	*rig
	sw    *fakeSwapper
	disk  string
	links uint64                                                          // what the disks say of the original
	found func(pool string, f fsops.MemberFile) (fsops.MemberFile, error) // edits what resolveMember answers
}

func newLaterPool(t *testing.T) *laterPool {
	t.Helper()
	r, sw, _, _, _ := poolRig(t, placement.WaitOneLink)
	p := &laterPool{rig: r, sw: sw, disk: filepath.Join(t.TempDir(), "disk1"), links: 2}
	r.ps.MemberDiskReplace = true
	if err := os.Symlink(r.root, p.disk); err != nil {
		t.Fatal(err)
	}
	r.memberLinks = func(string) (uint64, error) { return p.links, nil }
	resolveMember = func(_ context.Context, pool string, _ time.Duration) (fsops.MemberFile, error) {
		rel, err := filepath.Rel(r.root, pool)
		if err != nil {
			return fsops.MemberFile{}, err
		}
		id, err := statIdentity(pool)
		if err != nil {
			return fsops.MemberFile{}, err
		}
		f := fsops.MemberFile{Path: filepath.Join(p.disk, rel), Branch: p.disk, Member: id, Pool: id}
		f.Member.Token = "ab12"
		if p.found != nil {
			return p.found(pool, f)
		}
		return f, nil
	}
	sw.publish = func(rec swap.Record) (swap.Record, error) {
		full := rec.NewFile.FullHash
		got, err := publishOnDisk(rec)
		got.NewFile.Token, got.NewFile.FullHash = "ab12", full
		return got, err
	}
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		if j.Member == nil || j.Replace {
			return fix.Result{}, fmt.Errorf("not a side-by-side job on the disk: %+v", j)
		}
		publish := j.Publish
		j.Publish = func(job, partial, final string, v fsops.Identity) (bool, error) {
			v.FullHash = "full"
			return publish(job, partial, final, v)
		}
		if err := j.BeforeClaim(filepath.Join(filepath.Dir(j.Original), ".partial")); err != nil {
			return fix.Result{}, err
		}
		return verifiedRun(ctx, j)
	}
	return p
}

// besides runs the fix and answers its test; the copy then waits.
func (p *laterPool) besides(t *testing.T) (Record, Target) {
	t.Helper()
	rec, film := runOne(t, p.rig, StateDone)
	if _, err := p.w.Confirm(rec.ID); err != nil {
		t.Fatal(err)
	}
	return p.state(rec.ID), film
}

func (p *laterPool) turn() []string {
	p.clk.Advance(placement.LinkScanEvery)
	return p.w.laterReplaceTurn(context.Background())
}

// On a pool a film that seeds gets its copy on its own disk, journaled by the
// pool's names, and once seeding ends the exchange runs there. The library's own
// names are what the fix tells throughout, and the undo works.
func TestPoolReplaceAfterSeeding(t *testing.T) {
	p := newLaterPool(t)
	rec, film := p.besides(t)
	dir := filepath.Dir(film.ServerPath)
	sibling := filepath.Join(dir, "copy.mkv")
	onDisk := filepath.Join(p.disk, "A")
	if rec.Result.Sibling != sibling || rec.Result.Replaced || rec.LaterReplace == nil || rec.LaterReplace.Links != 2 || rec.PlacementNote != "" {
		t.Fatalf("%+v later %+v note %q", rec.Result, rec.LaterReplace, rec.PlacementNote)
	}
	if len(p.sw.beside) != 1 || p.sw.beside[0] != (swap.DiskFolder{Dir: onDisk, ID: fsops.DirIdentity{Device: 7, Inode: 8}}) {
		t.Fatalf("published in %+v", p.sw.beside)
	}
	pub, _, _ := p.journal.Job(rec.JobID())
	if pub.Path != sibling || filepath.Dir(pub.Converted) != dir || pub.Member != nil {
		t.Fatalf("journal %+v", pub)
	}

	if got := p.turn(); got != nil || p.state(rec.ID).LaterReplace.SingleLinkScans != 0 {
		t.Fatalf("replaced while it seeds: %v", got)
	}
	p.links = 1
	if got := p.turn(); got != nil {
		t.Fatalf("replaced after one quiet scan: %v", got)
	}
	if got := p.turn(); len(got) != 1 {
		t.Fatalf("not replaced: %+v", p.state(rec.ID).LaterReplace)
	}
	job := swap.LaterReplaceJob(rec.JobID())
	reps := p.sw.replaces()
	if len(reps) != 1 || reps[0].JobID != job || reps[0].Path != filepath.Join(onDisk, "A.mkv") || reps[0].Converted != filepath.Join(onDisk, "copy.mkv") ||
		reps[0].NewFile.Token != "ab12" || reps[0].NewFile.FullHash != "full" {
		t.Fatalf("exchange %+v", reps)
	}
	if want := (swap.MemberRoute{PoolDir: dir, Branch: p.disk, DirID: fsops.DirIdentity{Device: 7, Inode: 8}}); len(p.sw.routes) != 1 ||
		p.sw.routes[0].PoolDir != want.PoolDir || p.sw.routes[0].Branch != want.Branch || p.sw.routes[0].DirID != want.DirID ||
		p.sw.routes[0].PoolOriginal != rec.LaterReplace.Original {
		t.Fatalf("route %+v", p.sw.routes)
	}
	held, _ := swap.Names(film.ServerPath, job)
	res := p.state(rec.ID).Result
	if !res.Replaced || res.Sibling != film.ServerPath || res.HeldOriginal != held || res.Disk != p.disk || p.state(rec.ID).LaterReplace != nil {
		t.Fatalf("%+v", res)
	}
	if readFile(t, film.ServerPath) != "the verified copy" || len(readFile(t, held)) != 10 {
		t.Fatal("the files are not where a replace puts them")
	}
	if undone, u, err := p.w.Undo(rec.ID); err != nil || undone.State != StateUndone || u.Undoes != job {
		t.Fatalf("%v %+v", err, u)
	}
	if len(readFile(t, film.ServerPath)) != 10 {
		t.Fatal("the original is not back")
	}
}

// What cannot be proven safe: a finding no later scan would change stops the
// replace, one it may change is told and tried again. Either way both files stay.
func TestPoolReplaceAfterSeedingHeldBack(t *testing.T) {
	isCopy := func(pool string) bool { return filepath.Base(pool) == "copy.mkv" }
	for name, c := range map[string]struct {
		change func(p *laterPool)
		want   string
		final  bool
	}{
		"copy on another disk": {func(p *laterPool) {
			p.found = func(pool string, f fsops.MemberFile) (fsops.MemberFile, error) {
				if isCopy(pool) {
					f.Branch, f.Path = "/disks/2", "/disks/2/A/copy.mkv"
				}
				return f, nil
			}
		}, "only on one disk", true},
		"copy with a second name": {func(p *laterPool) {
			p.found = func(pool string, f fsops.MemberFile) (fsops.MemberFile, error) {
				if isCopy(pool) {
					f.Member.Links = 2
				}
				return f, nil
			}
		}, "2 names on its disk", true},
		"copy without its token": {func(p *laterPool) {
			p.found = func(_ string, f fsops.MemberFile) (fsops.MemberFile, error) { f.Member.Token = ""; return f, nil }
		}, "carries no mark", true},
		"opt-in turned off": {func(p *laterPool) {
			p.mu.Lock()
			p.ps.MemberDiskReplace = false
			p.mu.Unlock()
		}, "turned off for this library", true},
		"the disks no longer qualify": {func(p *laterPool) {
			p.mu.Lock()
			p.caps.Member = &fsops.MemberProbe{Reason: "a disk is not visible here"}
			p.mu.Unlock()
		}, "a disk is not visible here", false},
		"the disk is not certain": {func(p *laterPool) {
			p.found = func(string, fsops.MemberFile) (fsops.MemberFile, error) {
				return fsops.MemberFile{}, fmt.Errorf("%w: it is on 2 disks", fsops.ErrMemberUnresolved)
			}
		}, "it is on 2 disks", false},
		"another file meanwhile": {func(p *laterPool) {
			p.found = func(_ string, f fsops.MemberFile) (fsops.MemberFile, error) { f.Pool.Inode++; return f, nil }
		}, "changed while its disk was looked for", false},
		"the service holds the film open": {func(*laterPool) {
			ownHandles = func(string) []string { return []string{"/proc/self/fd/9"} }
		}, "still has the original open", false},
		"the disk cannot be entered": {func(p *laterPool) {
			p.sw.replace = nil
			p.w.cfg.Swapper = noDisk{p.sw}
		}, "could not start", false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newLaterPool(t)
			rec, film := p.besides(t)
			p.links = 1
			c.change(p)
			p.turn()
			if got := p.turn(); got != nil {
				t.Fatalf("replaced: %v", got)
			}
			lr := p.state(rec.ID).LaterReplace
			if lr == nil || (lr.Stopped != "") != c.final || !strings.Contains(lr.Stopped+lr.Note, c.want) {
				t.Fatalf("%+v", lr)
			}
			if len(p.sw.replaces()) != 0 || len(readFile(t, film.ServerPath)) != 10 || readFile(t, rec.Result.Sibling) != "the verified copy" {
				t.Fatal("a file was touched")
			}
			if c.final {
				return
			}
			// The reason goes away, and the next scan replaces.
			p.mu.Lock()
			p.caps.Member = &fsops.MemberProbe{Qualified: true}
			p.mu.Unlock()
			p.found = nil
			ownHandles = func(string) []string { return nil }
			p.w.cfg.Swapper = p.sw
			p.sw.replace = func(r swap.Record) (swap.Record, error) { r.Member = &p.sw.routes[0]; return exchangeOnDisk(r) }
			if got := p.turn(); len(got) != 1 {
				t.Fatalf("not replaced: %+v", p.state(rec.ID).LaterReplace)
			}
		})
	}
}

// noDisk is a swapper whose folder on the disk cannot be opened now.
type noDisk struct{ *fakeSwapper }

func (noDisk) ReplaceOnMember(string, string, string, fsops.Identity, fsops.Identity, swap.MemberRoute) (swap.Record, error) {
	return swap.Record{}, errors.New("no such directory")
}

// The disk is looked for only when the replace may happen at this scan: the
// proof waits a cache period of the pool and reads both files.
func TestPoolDiskIsLookedForOnlyWhenDue(t *testing.T) {
	p := newLaterPool(t)
	rec, _ := runOne(t, p.rig, StateDone)
	asked := 0
	p.found = func(_ string, f fsops.MemberFile) (fsops.MemberFile, error) { asked++; return f, nil }
	p.turn() // seeds
	p.links = 1
	p.turn() // first quiet scan
	p.turn() // due, but the test is not answered
	if asked != 0 {
		t.Fatalf("looked for %d times", asked)
	}
	if _, err := p.w.Confirm(rec.ID); err != nil {
		t.Fatal(err)
	}
	if got := p.turn(); len(got) != 1 || asked != 2 {
		t.Fatalf("%v, asked %d times", got, asked)
	}
}

// The service stopped after the exchange on the disk and before the fix was
// saved: the outcome the journal holds, in the disk's names, reaches the fix in
// the library's.
func TestPoolReplaceAfterSeedingCarriesTheJournaledOutcome(t *testing.T) {
	for _, state := range []swap.State{swap.StateDone, swap.StateExchanged, swap.StateConflict} {
		t.Run(string(state), func(t *testing.T) {
			p := newLaterPool(t)
			rec, film := p.besides(t)
			onDisk := filepath.Join(p.disk, "A")
			j := swap.Record{JobID: swap.LaterReplaceJob(rec.JobID()), Op: swap.OpReplace, Path: filepath.Join(onDisk, "A.mkv"),
				Converted: filepath.Join(onDisk, "copy.mkv"), State: state, Note: swap.FolderChanged, Untouched: state == swap.StateConflict,
				Member: &swap.MemberRoute{PoolDir: filepath.Dir(film.ServerPath), Branch: p.disk}}
			j.Retention, j.Quarantine = swap.Names(j.Path, j.JobID)
			got := p.state(rec.ID)
			applyLaterReplace(&got, j, nil)
			res := got.Result
			if state == swap.StateConflict { // nothing was renamed: the copy is where it was
				if got.State != StateDone || res.Replaced || res.Sibling != rec.Result.Sibling || got.LaterReplace == nil || got.LaterReplace.Stopped == "" {
					t.Fatalf("%s %+v %+v", got.State, res, got.LaterReplace)
				}
				return
			}
			if !res.Replaced || res.Sibling != film.ServerPath || res.Disk != p.disk {
				t.Fatalf("%+v", res)
			}
			if at := res.HeldOriginal + res.OriginalAt; filepath.Dir(at) != filepath.Dir(film.ServerPath) {
				t.Fatalf("the original is told at %q", at)
			}
		})
	}
}

// The service stopped right after a copy was published on the disk: the start
// recognises it by the pool's name, keeps its wait, and discards nothing.
func TestPoolCopyPublishedBeforeACrashIsKept(t *testing.T) {
	p := newLaterPool(t)
	var stored Record
	run := p.run
	p.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		publish := j.Publish
		j.Publish = func(job, partial, final string, v fsops.Identity) (bool, error) {
			recs, _ := p.store.Fixes()
			stored = recs[0]
			return publish(job, partial, final, v)
		}
		return run(ctx, j)
	}
	rec, film := runOne(t, p.rig, StateDone)
	dir := filepath.Dir(film.ServerPath)
	if c := stored.Candidate; c == nil || filepath.Dir(c.Sibling) != dir || filepath.Dir(c.Partial) != dir || stored.MemberPartial == nil {
		t.Fatalf("stored before the publish: %+v, %+v", stored.Candidate, stored.MemberPartial)
	}
	sibling := filepath.Join(dir, "copy.mkv")
	got, ok, _, err := p.w.publishedBeforeCrash(stored)
	if err != nil {
		t.Fatal(err)
	}
	if ok { // read on Linux only (fsops.IdentifyOwned)
		if got.State != StateDone || got.Result.Sibling != sibling || got.Result.Replaced || got.LaterReplace == nil {
			t.Fatalf("%+v", got.Result)
		}
	}
	if _, done := p.w.keepBothDone(rec.JobID()); !done {
		t.Fatal("the journal does not hold the copy as published, so its partial could be discarded")
	}
}

// A reboot or a new mount may number the original anew. It cannot be proven to
// be the same file then, and the reason must not say that it changed.
func TestReplaceAfterSeedingRenumberedOriginalStops(t *testing.T) {
	openGate(t)
	r, _, sw := replaceRig(t, placement.WaitOneLink)
	r.start()
	id, _ := r.waitsBeside("A")
	r.mu.Lock()
	r.identify = func(p string) (fsops.Identity, error) { at, err := statIdentity(p); at.Device++; return at, err }
	r.mu.Unlock()
	r.clk.Advance(placement.LinkScanEvery)
	r.w.laterReplaceTurn(context.Background())
	if lr := r.state(id).LaterReplace; lr == nil || !strings.Contains(lr.Stopped, "another file number") || len(sw.replaces()) != 0 {
		t.Fatalf("%+v", lr)
	}
}

// A reboot that renumbers the disk does not cost the undo of a waiting copy: its
// folder is found again through the pool, and only by the copy's own token.
func TestUndoFindsTheDiskFolderAgain(t *testing.T) {
	was := swap.DiskFolder{Dir: "/disks/1/A", ID: fsops.DirIdentity{Device: 7, Inode: 8}}
	now := fsops.DirIdentity{Device: 9, Inode: 8}
	size := fsops.Identity{Size: 5, SampleHash: "s", Token: "ab12"}
	for name, c := range map[string]struct {
		dir   fsops.DirIdentity // what the journaled folder is now
		token string            // of the copy the pool names
		err   error
		want  fsops.DirIdentity
	}{
		"unchanged":       {was.ID, "", errors.New("not asked"), was.ID},
		"renumbered":      {now, "ab12", nil, now},
		"another file":    {now, "cd34", nil, was.ID},
		"not on one disk": {now, "ab12", errors.New("on 2 disks"), was.ID},
	} {
		t.Run(name, func(t *testing.T) {
			r, d := resolveMember, identifyDir
			t.Cleanup(func() { resolveMember, identifyDir = r, d })
			identifyDir = func(string) (fsops.DirIdentity, error) { return c.dir, nil }
			resolveMember = func(context.Context, string, time.Duration) (fsops.MemberFile, error) {
				at := size
				at.Token = c.token
				return fsops.MemberFile{Path: "/disks/1/A/copy.mkv", Member: at}, c.err
			}
			got := diskFolderNow(swap.Record{Path: "/pool/A/copy.mkv", NewFile: size, Via: &was})
			if got.Dir != was.Dir || got.ID != c.want {
				t.Errorf("%+v", got)
			}
		})
	}
	if diskFolderNow(swap.Record{NewFile: size}) != nil {
		t.Error("a copy published through the pool got a disk folder")
	}
}
