//go:build linux && acceptance

// The member leg of the acceptance suite: replace on a mergerfs pool through
// the disk that holds the file (docs/decisions/2026-12-18-replace-via-member-disk.md,
// condition 9). Nothing is stood in for: a real pool over real disks, the
// production checks, and files that other programs write through the pool.
//
//	PLAYDOCARR_ACCEPT_EXPECT=member
//	PLAYDOCARR_ACCEPT_POOL        the library folder through the pool
//	PLAYDOCARR_ACCEPT_MEMBERS     the same folder on each disk of the pool, separated
//	                       by colons; two disks or more
//	PLAYDOCARR_ACCEPT_WRONG_POOL  a second pool, one of whose branches is a plain
//	                       folder of the root filesystem, not a disk
//
// All are required: a release-blocking leg must not pass by skipping. The pool
// must create files path-preserving (category.create=epmfs), so that what the
// suite writes through it lands on the disk that has the film's folder.
package swap_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

const (
	envPool      = "PLAYDOCARR_ACCEPT_POOL"
	envMembers   = "PLAYDOCARR_ACCEPT_MEMBERS"
	envWrongPool = "PLAYDOCARR_ACCEPT_WRONG_POOL"
)

// staleVersion is the mergerfs on which new readers were measured to get the
// old bytes while an old handle is open
// (docs/measurements/2026-12-18-mergerfs-open-handle-stale-read.md). There the
// suite must see it too, or its held-reader case proves nothing.
const staleVersion = "2.42.0"

type memberEnv struct {
	pool  string            // the library folder through the pool
	libs  []string          // the same folder on each disk
	disks []string          // the disks' top folders, in the order of libs
	facts fsops.MemberProbe // what the probe said
	wrong string
}

func setupMember(t *testing.T) env {
	t.Helper()
	m := &memberEnv{pool: os.Getenv(envPool), wrong: os.Getenv(envWrongPool)}
	m.libs = filepath.SplitList(os.Getenv(envMembers))
	if m.pool == "" || m.wrong == "" || len(m.libs) < 2 {
		t.Fatalf("the member leg needs %s, %s (two folders or more) and %s", envPool, envMembers, envWrongPool)
	}
	caps, err := fsops.Probe(m.pool)
	if err != nil {
		t.Fatalf("probe %s: %v", m.pool, err)
	}
	probe := reportProbe(t, caps, false)
	if !caps.ReplaceViaMember() {
		t.Fatalf("replace through the member disks was expected to be available here; probe: %s", probe)
	}
	m.facts = *caps.Member
	for _, lib := range m.libs {
		i := slices.IndexFunc(m.facts.Branches, func(b fsops.MemberBranch) bool {
			return strings.HasPrefix(lib+"/", b.Path+"/")
		})
		if i < 0 {
			t.Fatalf("%s is on no disk of the pool; probe: %s", lib, probe)
		}
		m.disks = append(m.disks, m.facts.Branches[i].Path)
	}
	disk, err := fsops.Probe(m.libs[0])
	if err != nil {
		t.Fatalf("probe %s: %v", m.libs[0], err)
	}
	return env{root: m.libs[0], caps: disk, probe: probe, expect: "member", member: m,
		linkKeepsIdentity: disk.LinkNoReplace && measureLinkIdentity(t, m.libs[0])}
}

func (e env) memberSuite(t *testing.T) {
	t.Run("end-to-end", e.memberEndToEnd)
	t.Run("import-before-exchange", e.memberImportBeforeExchange)
	t.Run("import-at-exchange", e.memberImportAtExchange)
	t.Run("import-after-exchange", e.replaceImportAfterExchange)
	t.Run("copy-swapped-before-exchange", e.replaceCopySwappedBeforeExchange)
	t.Run("copy-swapped-at-exchange", e.memberCopySwappedAtExchange)
	t.Run("undo/end-to-end", e.memberUndoEndToEnd)
	t.Run("undo/import-before-exchange", e.undoReplaceImportBeforeExchange)
	t.Run("undo/import-at-exchange", e.memberUndoImportAtExchange)
	t.Run("fix-queue/exchange-publish", e.fixQueueExchangePublish)
	t.Run("fix-queue/replace-after-seeding", e.memberReplaceAfterSeeding)
	t.Run("renumbered-after-seeding", e.renumberedSuite)
	t.Run("fix-queue/import-at-the-copys-name", e.memberBesideImport)
	t.Run("undo-side-by-side", e.memberUndoBeside)
	t.Run("held-reader", e.memberHeldReader)
	t.Run("stress", e.memberStress)
	t.Run("partial", e.memberPartial)
	t.Run("wrong-bind", e.memberWrongBind)
	t.Run("shadow", e.memberShadow)
	t.Run("mover", e.memberMover)
	for _, cc := range slices.Concat(replaceCrashes, memberPurgeCrashes, memberBesideCrashes) {
		t.Run("crash/"+cc.name(), func(t *testing.T) { e.runCrash(t, cc) })
	}
	t.Run("pool-still-answers", e.poolStillAnswers)
}

// --- one film on one disk of the pool ---------------------------------------

// onMember is what a case on the member leg has beside its folder on the disk
// (libCase.dir).
type onMember struct {
	env   *memberEnv
	route swap.MemberRoute
	other string // the film's folder on another disk; made by whoever moves a file there
	away  files  // what that folder must hold
}

// copyVerified is copyNow with the full SHA-256 a verification journals.
func copyVerified(p string) fsops.Identity {
	id := copyNow(p)
	if b, err := os.ReadFile(p); err == nil {
		id.FullHash = digest(b)
	}
	return id
}

// tokened gives the file at p its provenance token, as a claim does.
func tokened(t *testing.T, p string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := fsops.WriteToken(f); err != nil {
		t.Fatal(err)
	}
}

// plan ties the film to its disk the way the fix queue does.
func plan(t *testing.T, poolName string) (fsops.MemberFile, swap.MemberRoute) {
	t.Helper()
	mf, err := fsops.ResolveMember(context.Background(), poolName, 0)
	// The case was just written on the disk; a pool that caches attributes may
	// still show a reader's earlier look at it.
	for end := time.Now().Add(5 * time.Second); err != nil && time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		mf, err = fsops.ResolveMember(context.Background(), poolName, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	id, err := fsops.IdentifyDir(filepath.Dir(mf.Path))
	if err != nil {
		t.Fatal(err)
	}
	return mf, swap.MemberRoute{PoolDir: filepath.Dir(poolName), Branch: mf.Branch, DirID: id, PoolOriginal: mf.Pool}
}

// placeOnMember ties a fresh case, written on the first disk, to the pool.
func (c *libCase) placeOnMember(e env) {
	c.t.Helper()
	tokened(c.t, c.temp)
	base := filepath.Base(c.dir)
	mf, route := plan(c.t, filepath.Join(e.member.pool, base, filepath.Base(c.name)))
	if mf.Path != c.name || mf.Branch != e.member.disks[0] {
		c.t.Fatalf("the film at %s was resolved to %s on %s", c.name, mf.Path, mf.Branch)
	}
	c.orig = mf.Member
	c.on = &onMember{env: e.member, route: route, other: filepath.Join(e.member.libs[1], base)}
	c.t.Cleanup(func() { _ = os.RemoveAll(c.on.other) })
}

// checkPool holds the rest of the pool to its picture: the other disk has what
// the case put there and nothing else, and the pool lists both disks' names.
func (c *libCase) checkPool(want files) {
	c.t.Helper()
	names := maps.Clone(want)
	if len(c.on.away) > 0 {
		if got := contents(c.t, c.on.other); render(got) != render(c.on.away) {
			c.t.Fatalf("on the other disk\n got: %s\nwant: %s", render(got), render(c.on.away))
		}
		maps.Copy(names, c.on.away)
	} else if _, err := os.Lstat(c.on.other); !errors.Is(err, os.ErrNotExist) {
		c.t.Fatalf("the film's folder appeared on the other disk (%v)", err)
	}
	ents, err := os.ReadDir(c.on.route.PoolDir)
	if err != nil {
		c.t.Fatal(err)
	}
	var got []string
	for _, de := range ents {
		got = append(got, de.Name())
	}
	slices.Sort(got)
	if exp := slices.Sorted(maps.Keys(names)); !slices.Equal(got, exp) {
		c.t.Fatalf("the pool lists\n got: %q\nwant: %q", got, exp)
	}
}

// importWentElsewhere: the pool gave the importer's file under name to the
// disk the film is not on.
func (c *libCase) importWentElsewhere(name string) bool {
	if c.on == nil {
		return false
	}
	_, err := os.Lstat(filepath.Join(c.on.other, filepath.Base(name)))
	return err == nil
}

// importedElsewhere is want where the pool gave the importer's new file to the
// other disk (category.create=mfs picks the emptiest one): B is expected there
// and no longer on the film's disk. A replace then found its film gone and
// exchanged nothing, so its copy keeps the temp name instead of a set-aside one.
func (c *libCase) importedElsewhere(want files) files {
	out := maps.Clone(want)
	for name, l := range want {
		if l != "B" {
			continue
		}
		if !c.importWentElsewhere(name) {
			continue
		}
		delete(out, name)
		if c.on.away == nil {
			c.on.away = files{}
		}
		c.on.away[name] = l
		if q := filepath.Base(c.quarantine); name == filepath.Base(c.name) && out[q] == "A'" {
			if _, err := os.Lstat(c.quarantine); errors.Is(err, os.ErrNotExist) {
				delete(out, q)
				out[filepath.Base(c.temp)] = "A'"
			}
		}
	}
	return out
}

// confirm asks, as the idle watcher does, until the pool is seen to serve what
// r put under the film's name. Until then r must say pending.
func (c *libCase) confirm(r swap.Record) swap.Record {
	c.t.Helper()
	if r.Member == nil || r.Member.Visibility != swap.VisibilityPending || !r.Member.VisibleAt.IsZero() {
		c.t.Fatalf("job %s does not wait for the pool after its exchange: %+v", r.JobID, r.Member)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		var err error
		if r, err = c.swapper().ConfirmVisible(context.Background(), r); err != nil {
			c.t.Fatal(err)
		}
		if r.Member.Visibility == swap.VisibilityConfirmed {
			if r.Member.VisibleAt.IsZero() {
				c.t.Fatal("confirmed without a time")
			}
			return r
		}
		// After a full read that did not match, the next one is an hour away.
		if !r.Member.VisibleReadAt.IsZero() || time.Now().After(deadline) {
			c.t.Fatalf("the pool was not seen to serve the file of job %s: %s", r.JobID, r.Member.VisibleNote)
		}
	}
}

// heldOf is the held original of the finished replace r, as the purge plan
// lists it.
func heldOf(r swap.Record, kind swap.PurgeKind) swap.PurgeCandidate {
	return swap.PurgeCandidate{Kind: kind, Job: r.JobID, Path: r.Retention, Identity: r.Original,
		Visible: r.Path, VisibleIdentity: r.NewFile, Member: r.Member}
}

func (c *libCase) purge(id string, r swap.Record) {
	c.t.Helper()
	// The kind the planner makes on a pool's disk: it reads the copy through the
	// pool whole before the unlink.
	defer swap.HeldOriginalPurgeForAcceptance()()
	p, err := c.swapper().Purge(id, heldOf(r, swap.PurgeHeldOriginal))
	if err != nil || !swap.PurgeRemoved(p) {
		c.t.Fatalf("purge: %v %+v", err, p)
	}
}

func (c *libCase) copyOnly() files { return c.want(c.name, "A'") }

// onceBeforeExchange is the atomic exchange with act run right before the first.
func onceBeforeExchange(act func()) func(a, b string) error {
	done := false
	return func(a, b string) error {
		if !done {
			done = true
			act()
		}
		return fsops.Exchange(a, b)
	}
}

// importAtExchange makes another program put B under name, through the pool,
// after the last check and before the exchange.
func (c *libCase) importAtExchange(s *swap.Swapper, name string) {
	s.SetExchangeForAcceptance(onceBeforeExchange(func() {
		if err := importOver(c.library(name), contentB); err != nil {
			c.t.Fatal(err)
		}
	}))
}

// --- replace and undo -------------------------------------------------------

func (e env) memberEndToEnd(t *testing.T) {
	c := e.newCase(t)
	r := c.doReplace()
	if r.State != swap.StateDone {
		t.Fatalf("state %s", r.State)
	}
	c.check(c.replaced())
	r = c.confirm(r)
	if b, err := os.ReadFile(c.library(c.name)); err != nil || label(b) != "A'" {
		t.Fatalf("confirmed, but the pool reads %s (%v)", label(b), err)
	}
	c.purge("p1", r)
	c.check(c.copyOnly())
	c.noUnfinished()
}

// B arrives before the last check: that check sees it and nothing is renamed,
// so the copy keeps its temp name.
func (e env) memberImportBeforeExchange(t *testing.T) {
	c := e.newCase(t)
	s := c.swapper()
	s.Hooks.BeforeExchange = func() {
		if err := importOver(c.library(c.name), contentB); err != nil {
			t.Fatal(err)
		}
	}
	r, err := c.replace(s, "j1", c.temp, c.orig)
	if c.importWentElsewhere(c.name) {
		// B came to another disk: the job may not run there at all.
		if err == nil || r.State != swap.StateRefused || !r.Untouched || !strings.Contains(r.Note, swap.NotOnItsDisk) {
			t.Fatalf("%v %+v", err, r)
		}
	} else {
		wantErr(t, err, swap.ErrConflict)
		if r.State != swap.StateConflict || !r.Untouched {
			t.Fatalf("%+v", r)
		}
	}
	c.check(c.want(c.name, "B", c.temp, "A'"))
	c.noUnfinished()
}

// The A/A'/B case: B lands between the last check and the exchange. It must
// end under the library name byte for byte, the copy set aside.
func (e env) memberImportAtExchange(t *testing.T) {
	c := e.newCase(t)
	s := c.swapper()
	c.importAtExchange(s, c.name)
	r, err := c.replace(s, "j1", c.temp, c.orig)
	wantErr(t, err, swap.ErrConflict)
	if r.State != swap.StateConflict {
		t.Fatalf("state %s", r.State)
	}
	c.check(c.want(c.name, "B", c.quarantine, "A'"))
	c.noUnfinished()
}

func (e env) memberCopySwappedAtExchange(t *testing.T) {
	c := e.newCase(t)
	s := c.swapper()
	c.importAtExchange(s, c.temp)
	_, err := c.replace(s, "j1", c.temp, c.orig)
	wantErr(t, err, swap.ErrConflict)
	c.check(c.want(c.name, "A", c.temp, "B"))
	c.noUnfinished()
}

func (e env) memberUndoEndToEnd(t *testing.T) {
	c := e.newCase(t)
	u, err := c.swapper().UndoReplace("u1", c.doReplace())
	if err != nil || u.State != swap.StateDone {
		t.Fatalf("undo: %v %+v", err, u)
	}
	c.check(c.undone())
	c.confirm(u) // the pool must come back to the original
	if b, err := os.ReadFile(c.library(c.name)); err != nil || label(b) != "A" {
		t.Fatalf("confirmed, but the pool reads %s (%v)", label(b), err)
	}
	c.noUnfinished()
}

func (e env) memberUndoImportAtExchange(t *testing.T) {
	c := e.newCase(t)
	done := c.doReplace()
	s := c.swapper()
	c.importAtExchange(s, c.name)
	_, err := s.UndoReplace("u1", done)
	wantErr(t, err, swap.ErrConflict)
	c.check(c.want(c.name, "B", c.retention, "A"))
	c.noUnfinished()
}

// publishBeside publishes the copy beside the original on its disk, by the
// pool's names, as the fix queue does for a film that still seeds.
func (c *libCase) publishBeside(s *swap.Swapper, job string) (swap.Record, error) {
	return s.PublishSiblingOnDisk(job, c.library(c.temp), c.library(c.sibling), copyVerified(c.temp).FullHash,
		swap.DiskFolder{Dir: c.dir, ID: c.on.route.DirID})
}

func (c *libCase) besidePublished() files { return c.want(c.name, "A", c.sibling, "A'") }

// The copy is published on the original's disk while a torrent's link holds the
// original: one name there, seen by the pool under the identity journaled. Once
// the link is gone both files are found through the pool again, on one disk, and
// the exchange runs; its purge and its undo follow.
func (e env) memberReplaceAfterSeeding(t *testing.T) {
	for _, undo := range []bool{false, true} {
		c := e.newCase(t)
		seed := c.seedLink(e.root)
		pub, err := c.publishBeside(c.swapper(), fixQueueJob)
		if err != nil || pub.State != swap.StateDone || pub.Member != nil || pub.Path != c.library(c.sibling) {
			t.Fatalf("side by side: %v %+v", err, pub)
		}
		c.check(c.besidePublished())
		if now, err := fsops.Identify(pub.Path); err != nil || !now.Same(pub.NewFile) || now.Token != pub.NewFile.Token || now.Token == "" {
			t.Fatalf("the pool shows %+v (%v), journaled %+v", now, err, pub.NewFile)
		}

		if err := os.Remove(seed); err != nil {
			t.Fatal(err)
		}
		orig, route := plan(t, c.library(c.name))
		cp, _ := plan(t, pub.Path)
		if cp.Branch != orig.Branch || cp.Path != c.sibling || cp.Member.Links != 1 || cp.Member.Token != pub.NewFile.Token {
			t.Fatalf("the copy is %+v, the original on %s", cp, orig.Branch)
		}
		verified := cp.Member
		verified.FullHash = pub.NewFile.FullHash
		later := swap.LaterReplaceJob(fixQueueJob)
		held, _ := swap.Names(c.name, later)
		done, err := c.swapper().ReplaceOnMember(later, orig.Path, cp.Path, orig.Member, verified, route)
		if err != nil || done.State != swap.StateDone || done.Retention != held {
			t.Fatalf("replace after seeding: %v %+v", err, done)
		}
		c.check(c.want(c.name, "A'", held, "A"))
		done = c.confirm(done)
		if undo {
			u, err := c.swapper().UndoReplace(later+"-undo-x", done)
			if err != nil || u.State != swap.StateDone {
				t.Fatalf("undo: %v %+v", err, u)
			}
			c.check(c.want(c.name, "A", swap.UndoneName(c.name, later), "A'"))
		} else {
			c.purge("p1", done)
			c.check(c.copyOnly())
		}
		c.noUnfinished()
	}
}

// Another program puts B under the copy's name first: B stays, and so does the
// copy under its temp name.
func (e env) memberBesideImport(t *testing.T) {
	c := e.newCase(t)
	if err := os.WriteFile(c.sibling, contentB, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := c.publishBeside(c.swapper(), "j1")
	wantErr(t, err, swap.ErrConflict)
	c.check(c.want(c.name, "A", c.sibling, "B", c.temp, "A'"))
	c.noUnfinished()
}

// The undo of a copy still beside its original hides it by a rename on the same
// disk; the pool then shows the hidden name under the identity journaled, which
// is what its purge compares, and the purge removes it through the pool.
func (e env) memberUndoBeside(t *testing.T) {
	c := e.newCase(t)
	pub, err := c.publishBeside(c.swapper(), "j1")
	if err != nil {
		t.Fatal(err)
	}
	u, err := c.swapper().UndoKeepBoth("u1", pub, c.library(c.name))
	if err != nil || u.State != swap.StateDone {
		t.Fatalf("undo: %v %+v", err, u)
	}
	c.check(c.want(c.name, "A", c.undoneSibling, "A'"))
	if now, err := fsops.Identify(u.Quarantine); err != nil || !now.Same(u.NewFile) {
		t.Fatalf("the pool shows %+v (%v), journaled %+v", now, err, u.NewFile)
	}
	p, err := c.swapper().Purge("p1", swap.PurgeCandidate{Kind: swap.PurgeUndoneCopy, Job: "j1", Path: u.Quarantine, Identity: u.NewFile})
	if err != nil || !swap.PurgeRemoved(p) {
		t.Fatalf("purge: %v %+v", err, p)
	}
	c.check(c.want(c.name, "A"))
	c.noUnfinished()
}

// memberBesideCrashes: the publish beside the original on its disk, killed at
// each point. The restart finishes it by the same rename, one name each.
var memberBesideCrashes = []crashCase{
	{swap.OpKeepBoth, "journal:planned:before", false, 0, nil, untouchedP},
	{swap.OpKeepBoth, "journal:planned:after", false, 1, nil, picture((*libCase).besidePublished)},
	{swap.OpKeepBoth, "journal:done:before", false, 1, nil, picture((*libCase).besidePublished)},
	{swap.OpKeepBoth, "journal:done:after", false, 0, nil, picture((*libCase).besidePublished)},
}

// --- (a) a program holds the old file open through the pool -----------------

func (e env) memberHeldReader(t *testing.T) {
	c := e.newCase(t)
	pool := c.library(c.name)
	reader, err := os.Open(pool)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := io.ReadFull(reader, make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	r := c.doReplace()
	period, err := fsops.PoolCachePeriod(pool)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(r.Member.PendingSince.Add(period + 500*time.Millisecond)))

	if id, err := fsops.Identify(pool); err != nil || id.Token != r.NewFile.Token {
		t.Fatalf("a new reader does not see the copy's token: %q, want %q (%v)", id.Token, r.NewFile.Token, err)
	}
	b, err := os.ReadFile(pool)
	if err != nil {
		t.Fatal(err)
	}
	if label(b) == "A'" {
		// Nothing to hold back: the pool already serves the copy.
		version := e.member.facts.Pool.Version
		if strings.Contains(version, staleVersion) {
			t.Fatalf("mergerfs %s was measured to keep new readers on the old bytes here; this case proved nothing", version)
		}
		t.Logf("HELD READER NOT STALE: mergerfs %s gives new readers the copy while an old handle is open", version)
	} else {
		t.Logf("a new reader gets %s while an old handle is open", label(b))
		if r, err = c.swapper().ConfirmVisible(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		if r.Member.Visibility != swap.VisibilityPending || !r.Member.VisibleAt.IsZero() || r.Member.VisibleNote == "" {
			t.Fatalf("the new token was taken for the new bytes: %+v", r.Member)
		}
		p, err := c.swapper().Purge("p1", heldOf(r, swap.PurgeReleasedOriginal))
		wantErr(t, err, swap.ErrPurgeRefused)
		if p.State != swap.StateRefused {
			t.Fatalf("state %s", p.State)
		}
		// Even a record that says confirmed does not let a held original go:
		// the purge reads the copy through the pool once more.
		restore := swap.HeldOriginalPurgeForAcceptance()
		defer restore()
		said := *r.Member
		said.Visibility, said.VisibleAt = swap.VisibilityConfirmed, time.Now()
		forged := r
		forged.Member = &said
		_, err = c.swapper().Purge("p2", heldOf(forged, swap.PurgeHeldOriginal))
		wantErr(t, err, swap.ErrPurgeRefused)
	}
	c.check(c.replaced())
	if _, err := reader.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(reader); err == nil && label(b) != "A" && e.member.facts.Pool.CacheFiles != "off" {
		// The pool's page cache is shared by every handle of the name.
		t.Logf("HELD READER SEES THE COPY: cache.files=%s", e.member.facts.Pool.CacheFiles)
	} else if err != nil || label(b) != "A" {
		t.Fatalf("the program that held the film open now reads %s (%v)", label(b), err)
	}

	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	r = c.confirm(r)
	if b, err := os.ReadFile(pool); err != nil || label(b) != "A'" {
		t.Fatalf("confirmed, but a new reader gets %s (%v)", label(b), err)
	}
	c.purge("p3", r)
	c.check(c.copyOnly())
	c.noUnfinished()
}

// --- (b) exchange and purge under load on the pool --------------------------

// poolLoad opens, reads, stats and lists everything in the library through the
// pool, again and again, like a media server's scan.
type poolLoad struct {
	lib  string
	stop atomic.Bool
	wg   sync.WaitGroup
	ops  atomic.Int64

	gate  sync.RWMutex // read-held while a film is open
	quiet string       // a film folder not to open files in; guarded by gate

	mu    sync.Mutex
	dead  error          // the pool's process went away
	other map[string]int // any other unexpected error, counted
}

func (l *poolLoad) note(err error) {
	if err == nil {
		l.ops.Add(1)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case errors.Is(err, syscall.ENOTCONN), errors.Is(err, syscall.ECONNABORTED):
		l.dead = err
		l.stop.Store(true)
	case !errors.Is(err, os.ErrNotExist): // names come and go
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		l.other[err.Error()]++
	}
}

func (l *poolLoad) read(dir, name string, buf []byte) {
	l.gate.RLock()
	defer l.gate.RUnlock()
	if dir == l.quiet {
		return
	}
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		l.note(err)
		return
	}
	defer f.Close()
	for _, off := range []int64{0, 1 << 20, 3 << 20} {
		if _, err := f.ReadAt(buf, off); err != io.EOF {
			l.note(err)
		}
	}
}

func (l *poolLoad) run() {
	defer l.wg.Done()
	buf := make([]byte, 64<<10)
	for !l.stop.Load() {
		dirs, err := os.ReadDir(l.lib)
		l.note(err)
		for _, d := range dirs {
			dir := filepath.Join(l.lib, d.Name())
			names, err := os.ReadDir(dir)
			l.note(err)
			for _, n := range names {
				_, err := os.Stat(filepath.Join(dir, n.Name()))
				l.note(err)
				l.read(dir, n.Name(), buf)
			}
		}
	}
}

// keepOff lets every open handle go and opens no file in dir from now on; ""
// opens all again.
func (l *poolLoad) keepOff(dir string) {
	l.gate.Lock()
	l.quiet = dir
	l.gate.Unlock()
}

func (e env) memberStress(t *testing.T) {
	l := &poolLoad{lib: e.member.pool, other: map[string]int{}}
	for range 6 {
		l.wg.Add(1)
		go l.run()
	}
	end := sync.OnceFunc(func() { l.stop.Store(true); l.wg.Wait() })
	defer end()
	for range 12 {
		c := e.newCase(t)
		r := c.doReplace()
		c.check(c.replaced())
		// Readers that take turns could keep the old file open for good, so they
		// leave this one film alone until the pool is seen to serve the copy; the
		// purge runs under the full load again.
		l.keepOff(c.on.route.PoolDir)
		r = c.confirm(r)
		l.keepOff("")
		c.purge("p1", r)
		c.check(c.copyOnly())
		c.noUnfinished()
	}
	end()
	if l.dead != nil {
		t.Fatalf("the pool went away under load: %v", l.dead)
	}
	t.Logf("%d reads of the pool under load; other errors: %v", l.ops.Load(), l.other)
	if l.ops.Load() == 0 {
		t.Fatal("there was no load")
	}
	e.poolStillAnswers(t)
}

func (e env) poolStillAnswers(t *testing.T) {
	caps, err := fsops.Probe(e.member.pool)
	if err != nil || !caps.ReplaceViaMember() || caps.Member.Pool.Version != e.member.facts.Pool.Version {
		t.Fatalf("the pool does not answer as at the start: %v %+v", err, caps.Member)
	}
}

// --- (c) an unfinished partial is removed only when everything holds --------

func (e env) memberPartial(t *testing.T) {
	// claimed is a case with the partial an interrupted attempt left.
	claimed := func(t *testing.T) (*libCase, fix.MemberPartial) {
		c := e.newCase(t)
		p, err := fix.PartialPath(c.name, fixQueueJob)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(c.temp, p); err != nil {
			t.Fatal(err)
		}
		return c, fix.MemberPartial{Path: p, Pool: c.library(p), Dir: c.on.route.DirID}
	}
	left := func(t *testing.T, p fix.MemberPartial, why error) {
		t.Helper()
		removed, err := fix.DiscardMemberLeftover(p)
		var stays *fix.PartialLeftError
		if removed || !errors.As(err, &stays) || stays.Path != p.Path || !errors.Is(err, why) {
			t.Fatalf("removed %v, want a refusal for %v, got %v", removed, why, err)
		}
	}
	t.Run("removed-when-all-holds", func(t *testing.T) {
		c, p := claimed(t)
		if removed, err := fix.DiscardMemberLeftover(p); err != nil || !removed {
			t.Fatalf("%v %v", removed, err)
		}
		c.check(c.want(c.name, "A"))
	})
	t.Run("stays-when-on-two-disks", func(t *testing.T) {
		c, p := claimed(t)
		c.putAway(p.Path, contentB, "B")
		left(t, p, fsops.ErrBranches)
		c.check(c.want(c.name, "A", p.Path, "A'"))
	})
	t.Run("stays-when-it-has-a-second-name", func(t *testing.T) {
		c, p := claimed(t)
		if err := os.Link(p.Path, c.sibling); err != nil {
			t.Fatal(err)
		}
		left(t, p, fix.ErrClaimChanged)
		c.check(c.want(c.name, "A", p.Path, "A'", c.sibling, "A'"))
	})
	t.Run("stays-when-the-folder-is-another", func(t *testing.T) {
		c, p := claimed(t)
		moved := c.dir + ".moved"
		t.Cleanup(func() { _ = os.RemoveAll(moved) })
		if err := errors.Join(os.Rename(c.dir, moved), os.Mkdir(c.dir, 0o755)); err != nil {
			t.Fatal(err)
		}
		write(t, p.Path, contentB)
		left(t, p, fsops.ErrMismatch)
		c.check(c.want(p.Path, "B"))
		if got, want := render(contents(t, moved)), render(c.want(c.name, "A", p.Path, "A'")); got != want {
			t.Fatalf("in the moved folder\n got: %s\nwant: %s", got, want)
		}
	})
}

// --- a branch that is not a disk --------------------------------------------

func (e env) memberWrongBind(t *testing.T) {
	caps, err := fsops.Probe(e.member.wrong)
	if err != nil {
		t.Fatal(err)
	}
	if caps.ReplaceViaMember() || caps.Member == nil {
		t.Fatalf("a pool with a branch on the root filesystem qualified: %+v", caps.Member)
	}
	if !slices.ContainsFunc(caps.Member.Branches, func(b fsops.MemberBranch) bool {
		return !b.Qualified && strings.Contains(b.Reason, "-v "+b.Path+":"+b.Path)
	}) {
		t.Fatalf("no branch says which mount to add: %+v", caps.Member.Branches)
	}
	dir, err := os.MkdirTemp(e.member.wrong, "case-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	film := filepath.Join(dir, "Sample Title (2001).mkv")
	write(t, film, contentA)
	if mf, err := fsops.ResolveMember(context.Background(), film, 0); !errors.Is(err, fsops.ErrMemberUnresolved) {
		t.Fatalf("a film of that pool was resolved to %+v (%v)", mf, err)
	}
}

// --- files on another disk, or on two ---------------------------------------

// putAway writes a file under p's name in the film's folder on the other disk.
func (c *libCase) putAway(p string, b []byte, label string) {
	c.t.Helper()
	if err := os.MkdirAll(c.on.other, 0o755); err != nil {
		c.t.Fatal(err)
	}
	write(c.t, filepath.Join(c.on.other, filepath.Base(p)), b)
	if c.on.away == nil {
		c.on.away = files{}
	}
	c.on.away[filepath.Base(p)] = label
}

// moveAway is a balancer's act: p goes to the other disk, with its time.
func (c *libCase) moveAway(p string) {
	c.t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		c.t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		c.t.Fatal(err)
	}
	c.putAway(p, b, label(b))
	if err := os.Chtimes(filepath.Join(c.on.other, filepath.Base(p)), fi.ModTime(), fi.ModTime()); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		c.t.Fatal(err)
	}
}

// namesBothDisks: a person must be told where each file is.
func (c *libCase) namesBothDisks(note string) {
	c.t.Helper()
	for _, part := range []string{swap.NotOnItsDisk, c.on.env.disks[0], c.on.env.disks[1]} {
		if !strings.Contains(note, part) {
			c.t.Fatalf("the note does not say which disk holds each file (no %q): %s", part, note)
		}
	}
}

// refusedBeforeExchange runs a replace while act happens between the plan and
// the exchange: refused, nothing renamed, the job closed.
func (c *libCase) refusedBeforeExchange(act func()) {
	c.t.Helper()
	s := c.swapper()
	s.Hooks.BeforeExchange = act
	r, err := c.replace(s, "j1", c.temp, c.orig)
	if err == nil || r.State != swap.StateRefused || !r.Untouched {
		c.t.Fatalf("%v %+v", err, r)
	}
	c.namesBothDisks(r.Note)
	c.noUnfinished()
}

// undoAndPurgeConflict: after the exchange a file of the job is not where the
// job put it; both refuse for a person, and say where each file is.
func (c *libCase) undoAndPurgeConflict(r swap.Record) {
	c.t.Helper()
	u, err := c.swapper().UndoReplace("u1", r)
	wantErr(c.t, err, swap.ErrConflict)
	c.namesBothDisks(u.Note)
	p, err := c.swapper().Purge("p1", heldOf(r, swap.PurgeReleasedOriginal))
	wantErr(c.t, err, swap.ErrConflict)
	c.namesBothDisks(p.Note)
	c.noUnfinished()
}

func (e env) memberShadow(t *testing.T) {
	t.Run("before-the-plan", func(t *testing.T) {
		c := e.newCase(t)
		c.putAway(c.name, contentA, "A")
		_, err := fsops.ResolveMember(context.Background(), c.library(c.name), 0)
		wantErr(t, err, fsops.ErrMemberUnresolved)
		for _, d := range e.member.disks[:2] {
			if !strings.Contains(err.Error(), d) {
				t.Fatalf("the refusal does not name %s: %v", d, err)
			}
		}
		c.check(c.untouched())
	})
	t.Run("before-the-exchange", func(t *testing.T) {
		c := e.newCase(t)
		c.refusedBeforeExchange(func() { c.putAway(c.name, contentA, "A") })
		c.check(c.untouched())
	})
	t.Run("after-the-exchange", func(t *testing.T) {
		c := e.newCase(t)
		r := c.confirm(c.doReplace())
		c.putAway(c.name, contentA, "A")
		c.undoAndPurgeConflict(r)
		c.check(c.replaced())
	})
}

func (e env) memberMover(t *testing.T) {
	t.Run("original-before-the-exchange", func(t *testing.T) {
		c := e.newCase(t)
		c.refusedBeforeExchange(func() { c.moveAway(c.name) })
		c.check(c.want(c.temp, "A'"))

		// Within one cache period of the move the pool may still answer with the
		// film's old inode, and ResolveMember rightly refuses a changing answer
		// (seen on mergerfs 2.40.2): let what the kernel cached expire first.
		period, err := fsops.PoolCachePeriod(c.library(c.name))
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(period + 200*time.Millisecond)

		// Planned again, the film is found on its new disk and replaced there.
		mf, route := plan(t, c.library(c.name))
		moved := filepath.Join(c.on.other, filepath.Base(c.name))
		if mf.Path != moved || mf.Branch != e.member.disks[1] {
			t.Fatalf("planned again on %s at %s", mf.Branch, mf.Path)
		}
		again := filepath.Join(c.on.other, ".Sample Title (2001).mkv.dpd-tmp-j2")
		write(t, again, contentA2)
		tokened(t, again)
		r, err := c.swapper().ReplaceOnMember("j2", mf.Path, again, mf.Member, copyVerified(again), route)
		if err != nil || r.State != swap.StateDone {
			t.Fatalf("%v %+v", err, r)
		}
		c.on.away = c.want(moved, "A'", r.Retention, "A")
		c.check(c.want(c.temp, "A'"))
		c.confirm(r)
		c.noUnfinished()
	})
	t.Run("held-original-after-the-exchange", func(t *testing.T) {
		c := e.newCase(t)
		r := c.confirm(c.doReplace())
		c.moveAway(c.retention)
		c.undoAndPurgeConflict(r)
		c.check(c.want(c.name, "A'"))
	})
	t.Run("copy-after-the-exchange", func(t *testing.T) {
		c := e.newCase(t)
		r := c.confirm(c.doReplace())
		c.moveAway(c.name)
		c.undoAndPurgeConflict(r)
		c.check(c.want(c.retention, "A"))
	})
}

// --- crash recovery of the purge --------------------------------------------

// memberPurgeCrashes: a purge killed before its unlink is refused by the
// restart, which never unlinks; killed after it, the restart finds it done.
var memberPurgeCrashes = []crashCase{
	{swap.OpPurge, "journal:planned:before", false, 0, nil, replacedP},
	{swap.OpPurge, "journal:planned:after", false, 1, swap.ErrPurgeRefused, replacedP},
	{swap.OpPurge, "hook:before-purge-unlink", false, 1, swap.ErrPurgeRefused, replacedP},
	{swap.OpPurge, "journal:done:before", false, 1, nil, picture((*libCase).copyOnly)},
	{swap.OpPurge, "journal:done:after", false, 0, nil, picture((*libCase).copyOnly)},
}
