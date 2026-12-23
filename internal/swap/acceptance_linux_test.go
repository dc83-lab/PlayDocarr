//go:build linux && acceptance

// Acceptance suite for the no-overwrite invariant, run on a real filesystem.
//
// The unit tests beside this file prove the logic on whatever filesystem holds
// the test's temp directory. This suite runs the same publications, undos,
// concurrent-importer interleaves and crashes inside a directory chosen by the
// operator, so that each filesystem the product claims to support (and the
// pooled ones it refuses) is tested for what it really does.
//
//	PLAYDOCARR_ACCEPT_DIR      directory on the filesystem under test (required, else skip)
//	PLAYDOCARR_ACCEPT_EXPECT   ""      run what fsops.Probe says is available, skip the rest
//	                    work    replace must be available; fail if the probe disagrees
//	                    refuse  negative control: replace must be refused, keep-both
//	                            must still work where no-replace rename or link does.
//	                            If the probe says replace works after all, the
//	                            positive suite runs instead and must pass.
//	                    member  replace through the member disks of a mergerfs pool
//	                            (acceptance_member_linux_test.go names the
//	                            variables it needs instead of PLAYDOCARR_ACCEPT_DIR)
//	PLAYDOCARR_ACCEPT_PROBE_OUT file to write the probe result to (JSON), for CI summaries
//
// Every case checks the directory by content hash: which of A (original), A'
// (conversion) and B (a concurrent import) sits under which name, and that no
// other file appeared or vanished.
//
//	go test -tags acceptance -run '^TestAcceptance$' -v ./internal/swap
package swap_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

const (
	envDir      = "PLAYDOCARR_ACCEPT_DIR"
	envExpect   = "PLAYDOCARR_ACCEPT_EXPECT"
	envProbeOut = "PLAYDOCARR_ACCEPT_PROBE_OUT"
	envCrashJob = "PLAYDOCARR_ACCEPT_CRASH_JOB" // set only in the crash helper subprocess
)

// Sizes above 3 MiB make the identity's sampled hash read three windows, as
// it does on real media files; distinct sizes keep the three apart.
var (
	contentA  = blob("A original", 4<<20+3)
	contentA2 = blob("A' converted", 3<<20+7)
	contentB  = blob("B upgraded release", 5<<20+11)
	labels    = map[string]string{digest(contentA): "A", digest(contentA2): "A'", digest(contentB): "B"}
)

func blob(seed string, n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8(sha256.Sum256([]byte(seed))).Read(b)
	return b
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestMain(m *testing.M) {
	if job := os.Getenv(envCrashJob); job != "" {
		crashHelper(job)
		os.Exit(3) // the crash point was never reached
	}
	os.Exit(m.Run())
}

type env struct {
	root   string
	caps   fsops.Capabilities
	probe  string
	expect string
	// linkKeepsIdentity: a second name made by link(2) reports the same
	// identity as the first. Some FUSE pools (mergerfs 2.33) give each name
	// its own inode number; there keep-both re-reads the identity under the
	// published name and journals that one, so undo and recovery of that
	// keep-both finish as on any other root.
	linkKeepsIdentity bool
	// member is set on the member leg: root and caps are then those of the
	// library's folder on the first disk, and every replace takes that route.
	member *memberEnv
}

type probeReport struct {
	fsops.Capabilities
	ReplaceAllowed    bool `json:"replace_allowed"`
	ReplaceViaMember  bool `json:"replace_via_member"`
	KeepBothAllowed   bool `json:"keep_both_allowed"`
	LinkKeepsIdentity bool `json:"link_keeps_identity"` // measured by this suite, not by fsops.Probe
}

// measureLinkIdentity links a scratch file and compares the identities of
// its two names.
func measureLinkIdentity(t *testing.T, root string) bool {
	t.Helper()
	dir, err := os.MkdirTemp(root, "link-identity-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) // holds only the two scratch names below
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	write(t, a, contentA2)
	before, err := fsops.Identify(a)
	if err != nil {
		t.Fatal(err)
	}
	if fsops.LinkNoReplace(a, b) != nil {
		return false
	}
	after, err := fsops.Identify(b)
	return err == nil && after.Same(before)
}

// linkRouteLosesIdentity: keep-both here goes by link and the linked name
// does not keep the identity. The product then journals the identity read
// under the published name; the suite only reports the measured fact.
func (e env) linkRouteLosesIdentity() bool { return !e.caps.MoveNoReplace && !e.linkKeepsIdentity }

func setup(t *testing.T) env {
	if os.Getenv(envExpect) == "member" {
		return setupMember(t)
	}
	root := os.Getenv(envDir)
	if root == "" {
		t.Skip("set " + envDir + " to a directory on the filesystem under test")
	}
	expect := os.Getenv(envExpect)
	switch expect {
	case "", "work", "refuse":
	default:
		t.Fatalf("%s=%q: want empty, work, refuse or member", envExpect, expect)
	}
	caps, err := fsops.Probe(root)
	if err != nil {
		t.Fatalf("probe %s: %v", root, err)
	}
	linkID := caps.LinkNoReplace && measureLinkIdentity(t, root)
	e := env{root: root, caps: caps, probe: reportProbe(t, caps, linkID), expect: expect, linkKeepsIdentity: linkID}
	if e.linkRouteLosesIdentity() && caps.LinkNoReplace {
		t.Logf("LINK LOSES IDENTITY: keep-both publishes by link here, and the linked name does not report the identity of the first name; keep-both journals the identity read under the published name")
	}
	return e
}

// reportProbe logs the probe's answer, writes it to PLAYDOCARR_ACCEPT_PROBE_OUT when
// that is set, and returns it as JSON.
func reportProbe(t *testing.T, caps fsops.Capabilities, linkID bool) string {
	t.Helper()
	b, err := json.Marshal(probeReport{caps, caps.ReplaceAllowed(), caps.ReplaceViaMember(), caps.KeepBothAllowed(), linkID})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("probe: %s", b)
	if out := os.Getenv(envProbeOut); out != "" {
		if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return string(b)
}

func TestAcceptance(t *testing.T) {
	e := setup(t)
	if e.member != nil {
		e.memberSuite(t)
		return
	}
	switch {
	case e.expect == "work" && !e.caps.ReplaceAllowed():
		t.Fatalf("replace was expected to be available here; probe: %s", e.probe)
	case e.expect == "refuse" && e.caps.ReplaceAllowed():
		t.Logf("NEGATIVE CONTROL INVERTED: the probe says replace works on this filesystem; running the positive suite to hold the probe to its word")
	}

	t.Run("replace", func(t *testing.T) {
		if !e.caps.ReplaceAllowed() {
			if e.expect == "refuse" {
				e.replaceRefused(t)
				return
			}
			t.Skipf("replace is not available on this filesystem; probe: %s", e.probe)
		}
		t.Run("end-to-end", e.replaceEndToEnd)
		t.Run("import-before-exchange", e.replaceImportBeforeExchange)
		t.Run("import-after-exchange", e.replaceImportAfterExchange)
		t.Run("copy-swapped-before-exchange", e.replaceCopySwappedBeforeExchange)
		t.Run("undo/end-to-end", e.undoReplaceEndToEnd)
		t.Run("undo/import-before-exchange", e.undoReplaceImportBeforeExchange)
		t.Run("fix-queue/exchange-publish", e.fixQueueExchangePublish)
		t.Run("fix-queue/replace-after-seeding", e.fixQueueReplaceAfterSeeding)
		t.Run("renumbered-after-seeding", e.renumberedSuite)
		if e.caps.MoveNoReplace { // the fix queue offers "Delete original" only there
			t.Run("fix-queue/delete-original", e.fixQueueDeleteOriginal)
		}
		for _, cc := range replaceCrashes {
			t.Run("crash/"+cc.name(), func(t *testing.T) { e.runCrash(t, cc) })
		}
	})

	t.Run("keep-both", func(t *testing.T) {
		if !e.caps.KeepBothAllowed() {
			e.keepBothRefused(t)
			return
		}
		t.Run("end-to-end", e.keepBothEndToEnd)
		t.Run("sibling-taken", e.keepBothSiblingTaken)
		t.Run("undo/end-to-end", e.undoKeepBothEndToEnd)
		if e.caps.MoveNoReplace {
			t.Run("undo/import-before-move", e.undoKeepBothImportBeforeMove)
		}
		for _, cc := range keepBothCrashes {
			if cc.op == swap.OpUndoKeepBoth && !e.caps.MoveNoReplace {
				continue // the link-only route has its own crash points below
			}
			t.Run("crash/"+cc.name(), func(t *testing.T) { e.runCrash(t, cc) })
		}
		if !e.caps.MoveNoReplace && e.linkKeepsIdentity {
			for _, cc := range linkOnlyUndoCrashes {
				t.Run("crash/link-only/"+cc.name(), func(t *testing.T) { e.runCrash(t, cc) })
			}
		}
	})
}

// --- one library folder per case -------------------------------------------

type libCase struct {
	t                         *testing.T
	dir, name, temp, sibling  string
	db                        string
	st                        *store.Store
	orig                      fsops.Identity
	retention, quarantine     string
	undoneName, undoneSibling string
	on                        *onMember // the member leg only
}

func (e env) newCase(t *testing.T) *libCase {
	t.Helper()
	dir, err := os.MkdirTemp(e.root, "case-")
	if err != nil {
		t.Fatal(err)
	}
	// The case folder holds only files this test created.
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	c := &libCase{t: t, dir: dir,
		name:    filepath.Join(dir, "Sample Title (2001).mkv"),
		temp:    filepath.Join(dir, ".Sample Title (2001).mkv.dpd-tmp-j1"),
		sibling: filepath.Join(dir, "Sample Title (2001) - compatible.mkv"),
		db:      filepath.Join(t.TempDir(), "dpd.db"),
	}
	c.retention, c.quarantine = swap.Names(c.name, "j1")
	c.undoneName, c.undoneSibling = swap.UndoneName(c.name, "j1"), swap.UndoneName(c.sibling, "j1")
	write(t, c.name, contentA)
	write(t, c.temp, contentA2)
	if e.member != nil {
		c.placeOnMember(e)
	} else if c.orig, err = fsops.Identify(c.name); err != nil {
		t.Fatal(err)
	}
	c.open()
	t.Cleanup(func() { c.close() })
	return c
}

func (c *libCase) open() {
	st, err := store.Open(c.db)
	if err != nil {
		c.t.Fatal(err)
	}
	c.st = st
}

func (c *libCase) close() {
	if c.st != nil {
		_ = c.st.Close()
		c.st = nil
	}
}

// replace publishes temp under the case's name: on the pool's disk on the
// member leg, by the ordinary exchange otherwise.
func (c *libCase) replace(s *swap.Swapper, job, temp string, orig fsops.Identity) (swap.Record, error) {
	if c.on != nil {
		return s.ReplaceOnMember(job, c.name, temp, orig, copyVerified(temp), c.on.route)
	}
	return s.Replace(job, c.name, temp, orig, copyNow(temp))
}

// library is the name another program knows the case's file p by: the pool's
// on the member leg, p itself otherwise.
func (c *libCase) library(p string) string {
	if c.on != nil {
		return filepath.Join(c.on.route.PoolDir, filepath.Base(p))
	}
	return p
}

func (c *libCase) swapper() *swap.Swapper { return &swap.Swapper{Journal: c.st} }

func write(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// importOver is a download manager's own act: write a file beside the name
// and rename it over the name. It is the concurrent actor, not the product.
func importOver(name string, b []byte) error {
	in := filepath.Join(filepath.Dir(name), "incoming")
	if err := os.WriteFile(in, b, 0o644); err != nil {
		return err
	}
	return os.Rename(in, name)
}

// files maps base names to content labels: what the case expects on disk.
type files map[string]string

func (c *libCase) want(pairs ...string) files {
	f := files{}
	for i := 0; i < len(pairs); i += 2 {
		f[filepath.Base(pairs[i])] = pairs[i+1]
	}
	return f
}

// check compares every regular file in the case folder, by content hash,
// with want. A missing, extra or changed file fails the case.
func (c *libCase) check(want files) {
	c.t.Helper()
	if c.on != nil {
		want = c.importedElsewhere(want)
	}
	if got := contents(c.t, c.dir); render(got) != render(want) {
		c.t.Fatalf("folder contents\n got: %s\nwant: %s", render(got), render(want))
	}
	if c.on != nil {
		c.checkPool(want)
	}
}

// contents labels every file in dir by its content.
func contents(t *testing.T, dir string) files {
	t.Helper()
	got := files{}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range ents {
		if !de.Type().IsRegular() {
			t.Errorf("unexpected non-regular entry %q", de.Name())
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, de.Name()))
		if err != nil {
			t.Fatal(err)
		}
		got[de.Name()] = label(b)
	}
	return got
}

func label(b []byte) string {
	if l, ok := labels[digest(b)]; ok {
		return l
	}
	return "unknown content " + digest(b)[:12]
}

func render(f files) string {
	var s []string
	for k, v := range f {
		s = append(s, fmt.Sprintf("%q=%s", k, v))
	}
	sort.Strings(s)
	return strings.Join(s, " ")
}

// noUnfinished asserts the journal holds no job a restart would resume.
func (c *libCase) noUnfinished() {
	c.t.Helper()
	recs, err := c.st.Unfinished()
	if err != nil {
		c.t.Fatal(err)
	}
	if len(recs) != 0 {
		c.t.Fatalf("journal still has %d unfinished job(s): %+v", len(recs), recs)
	}
}

// copyNow is the identity of the copy at p as its verification would have
// recorded it: read now, just before Replace. A read that fails gives the
// zero identity, which Replace never matches.
func copyNow(p string) fsops.Identity {
	id, _ := fsops.Identify(p)
	return id
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if want == nil && err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want != nil && !errors.Is(err, want) {
		t.Fatalf("want %v, got %v", want, err)
	}
}

// Expected pictures, per case.
func (c *libCase) untouched() files { return c.want(c.name, "A", c.temp, "A'") }
func (c *libCase) replaced() files  { return c.want(c.name, "A'", c.retention, "A") }
func (c *libCase) undone() files    { return c.want(c.name, "A", c.undoneName, "A'") }

// published is the keep-both result; the link route leaves the temp name as
// a second name of the published file.
func (c *libCase) published(caps fsops.Capabilities) files {
	if caps.MoveNoReplace {
		return c.want(c.name, "A", c.sibling, "A'")
	}
	return c.want(c.name, "A", c.sibling, "A'", c.temp, "A'")
}

// unlinked is the link-only undo of a keep-both: the sibling's visible name is
// gone, the temp name still holds the copy.
func (c *libCase) unlinked() files { return c.want(c.name, "A", c.temp, "A'") }

func (c *libCase) siblingHidden(caps fsops.Capabilities) files {
	f := c.published(caps)
	delete(f, filepath.Base(c.sibling))
	f[filepath.Base(c.undoneSibling)] = "A'"
	return f
}

func (c *libCase) doReplace() swap.Record {
	c.t.Helper()
	r, err := c.replace(c.swapper(), "j1", c.temp, c.orig)
	if err != nil {
		c.t.Fatalf("replace: %v", err)
	}
	return r
}

func (c *libCase) doPublish() swap.Record {
	c.t.Helper()
	r, err := c.swapper().PublishSibling("j1", c.temp, c.sibling, "")
	if err != nil {
		c.t.Fatalf("keep-both: %v", err)
	}
	return r
}

// --- replace ---------------------------------------------------------------

func (e env) replaceEndToEnd(t *testing.T) {
	c := e.newCase(t)
	r := c.doReplace()
	if r.State != swap.StateDone {
		t.Fatalf("state %s", r.State)
	}
	c.check(c.replaced())
	c.noUnfinished()
}

// The A/A'/B case: B is renamed over the library name after the job checked
// A and before it exchanges. B must stay under the name byte for byte, A'
// must survive, the job must report a conflict.
func (e env) replaceImportBeforeExchange(t *testing.T) {
	c := e.newCase(t)
	s := c.swapper()
	s.Hooks.BeforeExchange = func() {
		if err := importOver(c.library(c.name), contentB); err != nil {
			t.Fatal(err)
		}
	}
	r, err := c.replace(s, "j1", c.temp, c.orig)
	wantErr(t, err, swap.ErrConflict)
	if r.State != swap.StateConflict {
		t.Fatalf("state %s", r.State)
	}
	c.check(c.want(c.name, "B", c.quarantine, "A'"))
	c.noUnfinished()
}

// B arrives right after the exchange and replaces A' (the importer's act).
// The original must still be parked.
func (e env) replaceImportAfterExchange(t *testing.T) {
	c := e.newCase(t)
	s := c.swapper()
	s.Hooks.AfterExchange = func() {
		if err := importOver(c.library(c.name), contentB); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.replace(s, "j1", c.temp, c.orig); err != nil {
		t.Fatal(err)
	}
	c.check(c.want(c.name, "B", c.retention, "A"))
	c.noUnfinished()
}

// B is renamed over the copy's temp name after the job checked A' and before
// it exchanges. B must not be published: A is back under the library name, B
// keeps the temp name, the job reports a conflict.
func (e env) replaceCopySwappedBeforeExchange(t *testing.T) {
	c := e.newCase(t)
	s := c.swapper()
	s.Hooks.BeforeExchange = func() {
		if err := importOver(c.library(c.temp), contentB); err != nil {
			t.Fatal(err)
		}
	}
	r, err := c.replace(s, "j1", c.temp, c.orig)
	if c.importWentElsewhere(c.temp) {
		if err == nil || r.State != swap.StateRefused || !strings.Contains(r.Note, swap.NotOnItsDisk) {
			t.Fatalf("%v %+v", err, r)
		}
	} else {
		wantErr(t, err, swap.ErrConflict)
		if r.State != swap.StateConflict {
			t.Fatalf("state %s", r.State)
		}
	}
	c.check(c.want(c.name, "A", c.temp, "B"))
	c.noUnfinished()
}

func (e env) undoReplaceEndToEnd(t *testing.T) {
	c := e.newCase(t)
	done := c.doReplace()
	r, err := c.swapper().UndoReplace("u1", done)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != swap.StateDone {
		t.Fatalf("state %s", r.State)
	}
	c.check(c.undone())
	c.noUnfinished()
}

func (e env) undoReplaceImportBeforeExchange(t *testing.T) {
	c := e.newCase(t)
	done := c.doReplace()
	s := c.swapper()
	s.Hooks.BeforeExchange = func() {
		if err := importOver(c.library(c.name), contentB); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.UndoReplace("u1", done)
	wantErr(t, err, swap.ErrConflict)
	c.check(c.want(c.name, "B", c.retention, "A"))
	c.noUnfinished()
}

// --- the fix queue's replace publications -----------------------------------

// fixQueueJob is a fix attempt's job id as the fix queue writes it.
const fixQueueJob = "a1b2c3-1"

// seedLink gives the original a second name outside the case folder, as a
// torrent client's hard link would, and returns it.
func (c *libCase) seedLink(root string) string {
	c.t.Helper()
	dir, err := os.MkdirTemp(root, "seed-")
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := filepath.Join(dir, "torrent.mkv")
	if err := os.Link(c.name, p); err != nil {
		c.t.Fatalf("link: %v", err)
	}
	return p
}

// stillSeeds checks that the torrent's name still holds the original's bytes
// and is the held original itself (one file, two names).
func (c *libCase) stillSeeds(seed, held string) {
	c.t.Helper()
	b, err := os.ReadFile(seed)
	if err != nil || labels[digest(b)] != "A" {
		c.t.Fatalf("the torrent's name no longer holds the original: %v", err)
	}
	a, errA := os.Stat(seed)
	h, errH := os.Stat(held)
	if errA != nil || errH != nil || !os.SameFile(a, h) {
		c.t.Fatalf("the torrent's name and the held original %s are not one file: %v %v", held, errA, errH)
	}
}

// The fix queue's replace (`replace, keep seeding`): the verified copy, at the
// partial name the fix writes, takes the original's name by the journaled
// exchange while a torrent's link keeps the original's bytes; the held
// original is that same file. The undo puts it back under its name.
func (e env) fixQueueExchangePublish(t *testing.T) {
	c := e.newCase(t)
	partial, err := fix.PartialPath(c.name, fixQueueJob)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(c.temp, partial); err != nil { // the test's setup: the fix wrote the copy here
		t.Fatal(err)
	}
	seed := c.seedLink(e.root)
	orig, err := fsops.Identify(c.name)
	if err != nil {
		t.Fatal(err)
	}
	held, _ := swap.Names(c.name, fixQueueJob)
	done, err := c.replace(c.swapper(), fixQueueJob, partial, orig)
	if err != nil || done.State != swap.StateDone || done.Retention != held {
		t.Fatalf("replace: %v %+v", err, done)
	}
	if e.caps.MoveNoReplace {
		c.check(c.want(c.name, "A'", held, "A"))
	} else { // parked by link: the partial name stays a second name of the original
		c.check(c.want(c.name, "A'", held, "A", partial, "A"))
	}
	c.stillSeeds(seed, held)
	c.noUnfinished()

	u, err := c.swapper().UndoReplace(fixQueueJob+"-undo-x", done)
	if err != nil || u.State != swap.StateDone {
		t.Fatalf("undo: %v %+v", err, u)
	}
	undone := swap.UndoneName(c.name, fixQueueJob)
	if e.caps.MoveNoReplace {
		c.check(c.want(c.name, "A", undone, "A'"))
	} else {
		c.check(c.want(c.name, "A", partial, "A", held, "A'", undone, "A'"))
	}
	if b, err := os.ReadFile(seed); err != nil || labels[digest(b)] != "A" {
		t.Fatalf("the torrent's name changed: %v", err)
	}
	c.noUnfinished()
}

// Copy now, replace after seeding (`wait for one link`): the copy is
// published side by side while the original is linked; once seeding ended
// the side-by-side copy takes the original's name by the journaled exchange
// under swap.LaterReplaceJob, and the undo of that exchange restores it.
func (e env) fixQueueReplaceAfterSeeding(t *testing.T) {
	c := e.newCase(t)
	partial, err := fix.PartialPath(c.sibling, fixQueueJob)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(c.temp, partial); err != nil {
		t.Fatal(err)
	}
	seed := c.seedLink(e.root)
	orig, err := fsops.Identify(c.name)
	if err != nil {
		t.Fatal(err)
	}
	if orig.Links != 2 {
		t.Fatalf("the original reports %d links with a torrent's link beside it", orig.Links)
	}
	pub, err := c.swapper().PublishSibling(fixQueueJob, partial, c.sibling, "")
	if err != nil || pub.State != swap.StateDone {
		t.Fatalf("side by side: %v %+v", err, pub)
	}
	link := !e.caps.MoveNoReplace // the link route keeps the partial as the copy's second name
	side := c.want(c.name, "A", c.sibling, "A'")
	if link {
		side[filepath.Base(partial)] = "A'"
	}
	c.check(side)

	// Seeding ends: the torrent's link goes, the original is at one link.
	if err := os.Remove(seed); err != nil {
		t.Fatal(err)
	}
	if now, err := fsops.Identify(c.name); err != nil || now.Links != 1 || !now.Same(orig) {
		t.Fatalf("after seeding: %+v %v", now, err)
	}
	later := swap.LaterReplaceJob(fixQueueJob)
	held, _ := swap.Names(c.name, later)
	done, err := c.swapper().Replace(later, c.name, c.sibling, orig, copyNow(c.sibling))
	if err != nil || done.State != swap.StateDone {
		t.Fatalf("replace after seeding: %v %+v", err, done)
	}
	replaced := c.want(c.name, "A'", held, "A")
	if link {
		replaced[filepath.Base(partial)] = "A'"
		replaced[filepath.Base(c.sibling)] = "A" // parked by link: the sibling name stays a second name of the original
	}
	c.check(replaced)
	c.noUnfinished()

	u, err := c.swapper().UndoReplace(later+"-undo-x", done)
	if err != nil || u.State != swap.StateDone {
		t.Fatalf("undo: %v %+v", err, u)
	}
	undone := swap.UndoneName(c.name, later)
	back := c.want(c.name, "A", undone, "A'")
	if link {
		back[filepath.Base(partial)] = "A'"
		back[filepath.Base(c.sibling)] = "A"
		back[filepath.Base(held)] = "A'"
	}
	c.check(back)
	c.noUnfinished()
}

// "Delete original" on a film kept as both: the side-by-side copy takes the
// original's name by the journaled exchange under swap.LaterReplaceJob, and
// the purge removes the held original (kind released_original) through the
// checked unlink. Only the copy remains, under the original's name. A held
// original that still has a torrent's link is delayed, never removed.
func (e env) fixQueueDeleteOriginal(t *testing.T) {
	c := e.newCase(t)
	partial, err := fix.PartialPath(c.sibling, fixQueueJob)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(c.temp, partial); err != nil {
		t.Fatal(err)
	}
	if _, err := c.swapper().PublishSibling(fixQueueJob, partial, c.sibling, ""); err != nil {
		t.Fatalf("side by side: %v", err)
	}
	c.check(c.want(c.name, "A", c.sibling, "A'"))
	orig, err := fsops.Identify(c.name)
	if err != nil {
		t.Fatal(err)
	}
	later := swap.LaterReplaceJob(fixQueueJob)
	held, _ := swap.Names(c.name, later)
	done, err := c.swapper().Replace(later, c.name, c.sibling, orig, copyNow(c.sibling))
	if err != nil || done.State != swap.StateDone || done.Retention != held {
		t.Fatalf("exchange: %v %+v", err, done)
	}
	c.check(c.want(c.name, "A'", held, "A"))

	// A link that appeared meanwhile only delays the removal.
	seed := filepath.Join(e.root, filepath.Base(c.dir)+"-seed.mkv")
	if err := os.Link(held, seed); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(seed) })
	cand := swap.PurgeCandidate{Kind: swap.PurgeReleasedOriginal, Job: later, Path: held, Identity: orig,
		Visible: c.name, VisibleIdentity: done.NewFile}
	if _, err := c.swapper().Purge(later+"-purge-a", cand); !errors.Is(err, swap.ErrPurgeDelayed) {
		t.Fatalf("a linked original was not delayed: %v", err)
	}
	c.check(c.want(c.name, "A'", held, "A"))
	if err := os.Remove(seed); err != nil {
		t.Fatal(err)
	}

	r, err := c.swapper().Purge(later+"-purge-b", cand)
	if err != nil || r.State != swap.StateDone || !swap.PurgeRemoved(r) {
		t.Fatalf("purge: %v %+v", err, r)
	}
	c.check(c.want(c.name, "A'"))
	c.noUnfinished()
}

// replaceRefused is the negative control: on a filesystem the probe says
// cannot replace, the product must not offer replace, and the swap itself
// must refuse without moving anything.
func (e env) replaceRefused(t *testing.T) {
	if e.caps.ReplaceAllowed() {
		t.Fatal("unreachable: replace is allowed")
	}
	if e.caps.Exchange {
		t.Logf("exchange works but a no-replace move does not; Capabilities.ReplaceAllowed() is false, so replace is not offered here")
		return
	}
	c := e.newCase(t)
	r, err := c.swapper().Replace("j1", c.name, c.temp, c.orig, copyNow(c.temp))
	wantErr(t, err, fsops.ErrUnsupported)
	if r.State != swap.StateRefused {
		t.Fatalf("a refused replace must be journaled as refused, got %s", r.State)
	}
	c.check(c.untouched())
	c.noUnfinished()
}

// --- keep-both -------------------------------------------------------------

func (e env) keepBothEndToEnd(t *testing.T) {
	c := e.newCase(t)
	r := c.doPublish()
	if r.State != swap.StateDone {
		t.Fatalf("state %s", r.State)
	}
	c.check(c.published(e.caps))
	c.noUnfinished()
}

func (e env) keepBothSiblingTaken(t *testing.T) {
	c := e.newCase(t)
	write(t, c.sibling, contentB)
	_, err := c.swapper().PublishSibling("j1", c.temp, c.sibling, "")
	wantErr(t, err, swap.ErrConflict)
	c.check(c.want(c.name, "A", c.temp, "A'", c.sibling, "B"))
	c.noUnfinished()
}

func (e env) undoKeepBothEndToEnd(t *testing.T) {
	c := e.newCase(t)
	done := c.doPublish()
	r, err := c.swapper().UndoKeepBoth("u1", done, c.name)
	if !e.caps.MoveNoReplace {
		if e.linkKeepsIdentity {
			// The link-only exception: the visible name is unlinked, the temp
			// name keeps the copy until the retention purge.
			if err != nil || r.State != swap.StateDone {
				t.Fatalf("link-only undo: %s %v", r.State, err)
			}
			c.check(c.unlinked())
			c.noUnfinished()
			return
		}
		// Refused: the linked name got its own inode, so the two names are
		// not provably one file and the exception does not apply.
		wantErr(t, err, swap.ErrNoReplaceUnavailable)
		if r.State != swap.StateRefused {
			t.Fatalf("state %s", r.State)
		}
		c.check(c.published(e.caps))
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	c.check(c.siblingHidden(e.caps))
	c.noUnfinished()
}

// B is renamed over the sibling's name after the undo checked it and before
// the move. B must end under the sibling's name.
func (e env) undoKeepBothImportBeforeMove(t *testing.T) {
	c := e.newCase(t)
	done := c.doPublish()
	s := c.swapper()
	s.Hooks.BeforeMove = func() {
		if err := importOver(c.sibling, contentB); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.UndoKeepBoth("u1", done, c.name)
	wantErr(t, err, swap.ErrConflict)
	c.check(c.want(c.name, "A", c.sibling, "B"))
	c.noUnfinished()
}

// keepBothRefused: neither a no-replace rename nor link works here, so a
// sibling cannot be published safely; the attempt must move nothing.
func (e env) keepBothRefused(t *testing.T) {
	c := e.newCase(t)
	if _, err := c.swapper().PublishSibling("j1", c.temp, c.sibling, ""); err == nil {
		t.Fatal("keep-both must fail where neither no-replace rename nor link works")
	}
	c.check(c.untouched())
}

// --- crash recovery --------------------------------------------------------

// A crash case runs one operation in a subprocess that kills itself with
// SIGKILL at point, then resumes from the store in this process.
//
// Points: "journal:<state>:before|after" dies around the durable write of
// that journal state (before = the step ran, its record never landed);
// "hook:<name>" dies inside the Swapper hook of that name (before-exchange,
// after-exchange, before-move, after-move). With concurrent set, B is renamed
// over the library name (the sibling for an undo of keep-both) in the hook
// where a real importer could strike: before-exchange, or before-move for an
// undo of keep-both. "hook:after-move" with an import is the crash between
// the hide move and its identity check, which leaves B under the hidden name.
type crashCase struct {
	op         swap.Op
	point      string
	concurrent bool
	unfinished int   // jobs the store must hold after the crash
	err        error // what Resume must return
	want       func(c *libCase, caps fsops.Capabilities) files
}

func (cc crashCase) name() string {
	n := string(cc.op) + "/" + strings.ReplaceAll(cc.point, ":", "-")
	if cc.concurrent {
		n += "/with-import"
	}
	return n
}

func picture(f func(c *libCase) files) func(*libCase, fsops.Capabilities) files {
	return func(c *libCase, _ fsops.Capabilities) files { return f(c) }
}

var (
	replacedP   = picture((*libCase).replaced)
	untouchedP  = picture((*libCase).untouched)
	undoneP     = picture((*libCase).undone)
	importedP   = picture(func(c *libCase) files { return c.want(c.name, "B", c.quarantine, "A'") })
	undoImportP = picture(func(c *libCase) files { return c.want(c.name, "B", c.retention, "A") })
	sibImportP  = picture(func(c *libCase) files { return c.want(c.name, "A", c.sibling, "B") })
	publishedP  = func(c *libCase, caps fsops.Capabilities) files { return c.published(caps) }
	hiddenP     = func(c *libCase, caps fsops.Capabilities) files { return c.siblingHidden(caps) }
)

var replaceCrashes = []crashCase{
	{swap.OpReplace, "journal:planned:before", false, 0, nil, untouchedP},
	{swap.OpReplace, "journal:planned:after", false, 1, nil, replacedP},
	{swap.OpReplace, "hook:before-exchange", false, 1, nil, replacedP},
	{swap.OpReplace, "hook:after-exchange", false, 1, nil, replacedP},
	{swap.OpReplace, "journal:exchanged:before", false, 1, nil, replacedP},
	{swap.OpReplace, "journal:exchanged:after", false, 1, nil, replacedP},
	{swap.OpReplace, "journal:done:before", false, 1, nil, replacedP},
	{swap.OpReplace, "journal:done:after", false, 0, nil, replacedP},
	{swap.OpReplace, "hook:before-exchange", true, 1, swap.ErrConflict, importedP},
	{swap.OpReplace, "hook:after-exchange", true, 1, swap.ErrConflict, importedP},
	{swap.OpReplace, "journal:conflict:before", true, 1, swap.ErrConflict, importedP},
	{swap.OpReplace, "journal:conflict:after", true, 0, nil, importedP},

	{swap.OpUndoReplace, "journal:planned:before", false, 0, nil, replacedP},
	{swap.OpUndoReplace, "journal:planned:after", false, 1, nil, undoneP},
	{swap.OpUndoReplace, "hook:before-exchange", false, 1, nil, undoneP},
	{swap.OpUndoReplace, "hook:after-exchange", false, 1, nil, undoneP},
	{swap.OpUndoReplace, "journal:exchanged:before", false, 1, nil, undoneP},
	{swap.OpUndoReplace, "journal:exchanged:after", false, 1, nil, undoneP},
	{swap.OpUndoReplace, "hook:before-move", false, 1, nil, undoneP},
	{swap.OpUndoReplace, "journal:done:before", false, 1, nil, undoneP},
	{swap.OpUndoReplace, "journal:done:after", false, 0, nil, undoneP},
	{swap.OpUndoReplace, "hook:before-exchange", true, 1, swap.ErrConflict, undoImportP},
	{swap.OpUndoReplace, "hook:after-exchange", true, 1, swap.ErrConflict, undoImportP},
	{swap.OpUndoReplace, "journal:conflict:before", true, 1, swap.ErrConflict, undoImportP},
	{swap.OpUndoReplace, "journal:conflict:after", true, 0, nil, undoImportP},
}

var keepBothCrashes = []crashCase{
	{swap.OpKeepBoth, "journal:planned:before", false, 0, nil, untouchedP},
	{swap.OpKeepBoth, "journal:planned:after", false, 1, nil, publishedP},
	{swap.OpKeepBoth, "journal:done:before", false, 1, nil, publishedP},
	{swap.OpKeepBoth, "journal:done:after", false, 0, nil, publishedP},

	{swap.OpUndoKeepBoth, "journal:planned:before", false, 0, nil, publishedP},
	{swap.OpUndoKeepBoth, "journal:planned:after", false, 1, nil, hiddenP},
	{swap.OpUndoKeepBoth, "hook:before-move", false, 1, nil, hiddenP},
	{swap.OpUndoKeepBoth, "hook:after-move", false, 1, nil, hiddenP},
	{swap.OpUndoKeepBoth, "journal:done:before", false, 1, nil, hiddenP},
	{swap.OpUndoKeepBoth, "journal:done:after", false, 0, nil, hiddenP},
	{swap.OpUndoKeepBoth, "hook:before-move", true, 1, swap.ErrConflict, sibImportP},
	{swap.OpUndoKeepBoth, "hook:after-move", true, 1, swap.ErrConflict, sibImportP},
	{swap.OpUndoKeepBoth, "journal:conflict:before", true, 1, swap.ErrConflict, sibImportP},
	{swap.OpUndoKeepBoth, "journal:conflict:after", true, 0, nil, sibImportP},
}

// linkOnlyUndoCrashes: the undo of a keep-both where only link(2) published
// it. A crash before the unlink, between the journaled check and the unlink,
// and after the unlink before the final write all end with the visible name
// gone and the temp name holding the copy, and nothing is unlinked twice.
var linkOnlyUndoCrashes = []crashCase{
	{swap.OpUndoKeepBoth, "journal:planned:before", false, 0, nil, publishedP},
	{swap.OpUndoKeepBoth, "journal:planned:after", false, 1, nil, unlinkedP},
	{swap.OpUndoKeepBoth, "journal:unlinking:before", false, 1, nil, unlinkedP},
	{swap.OpUndoKeepBoth, "journal:unlinking:after", false, 1, nil, unlinkedP},
	{swap.OpUndoKeepBoth, "hook:before-unlink", false, 1, nil, unlinkedP},
	{swap.OpUndoKeepBoth, "journal:done:before", false, 1, nil, unlinkedP},
	{swap.OpUndoKeepBoth, "journal:done:after", false, 0, nil, unlinkedP},
}

var unlinkedP = picture((*libCase).unlinked)

// crashJob is what the parent hands the helper subprocess.
type crashJob struct {
	Op         swap.Op        `json:"op"`
	Point      string         `json:"point"`
	Concurrent bool           `json:"concurrent"`
	DB         string         `json:"db"`
	Name       string         `json:"name"`
	Temp       string         `json:"temp"`
	Sibling    string         `json:"sibling"`
	Original   fsops.Identity `json:"original"`
	Done       swap.Record    `json:"done"`
	// Route, on the member leg, makes the replace run on the pool's disk.
	Route *swap.MemberRoute `json:"route,omitempty"`
}

func (e env) runCrash(t *testing.T, cc crashCase) {
	c := e.newCase(t)
	job := crashJob{Op: cc.op, Point: cc.point, Concurrent: cc.concurrent, DB: c.db,
		Name: c.name, Temp: c.temp, Sibling: c.sibling, Original: c.orig}
	switch cc.op {
	case swap.OpUndoReplace:
		job.Done = c.doReplace()
	case swap.OpUndoKeepBoth:
		job.Done = c.doPublish()
	case swap.OpPurge:
		job.Done = c.confirm(c.doReplace())
	}
	if c.on != nil {
		job.Route = &c.on.route
	}
	spec, _ := json.Marshal(job)
	c.close() // the helper writes the journal; reopen after it died

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), envCrashJob+"="+string(spec))
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("helper did not crash at %s (err %v):\n%s", cc.point, err, out)
	}
	if cc.concurrent && cc.point == "hook:after-exchange" && ee.ExitCode() == 3 && c.importWentElsewhere(c.name) {
		// No exchange, so no crash after one: the job ended in a conflict.
		c.open()
		c.noUnfinished()
		c.check(cc.want(c, e.caps))
		return
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("helper did not die by SIGKILL at %s (%v):\n%s", cc.point, err, out)
	}

	// The restart: open the store, resume whatever is unfinished.
	c.open()
	recs, err := c.st.Unfinished()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != cc.unfinished {
		t.Fatalf("store holds %d unfinished job(s) after the crash, want %d: %+v", len(recs), cc.unfinished, recs)
	}
	for _, r := range recs {
		out, err := c.swapper().Resume(r)
		wantErr(t, err, cc.err)
		t.Logf("resumed %s from %s: %s %s", r.JobID, r.State, out.State, out.Note)
		if c.on != nil && out.State == swap.StateDone && cc.op != swap.OpPurge && cc.op != swap.OpKeepBoth {
			c.confirm(out) // the restart finished it, and the pool comes to serve it
		}
	}
	c.noUnfinished()
	c.check(cc.want(c, e.caps))
}

// killingJournal dies around the durable write of one journal state.
type killingJournal struct {
	inner swap.Journal
	state swap.State
	after bool
}

func (k killingJournal) Save(r swap.Record) error {
	if r.State == k.state && !k.after {
		die()
	}
	err := k.inner.Save(r)
	if r.State == k.state && k.after && err == nil {
		die()
	}
	return err
}

func die() {
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

// crashHelper runs in the subprocess. It returns only if the crash point was
// never reached, which the parent reports as a failure.
func crashHelper(spec string) {
	var j crashJob
	if err := json.Unmarshal([]byte(spec), &j); err != nil {
		fmt.Fprintln(os.Stderr, "crash helper:", err)
		os.Exit(2)
	}
	st, err := store.Open(j.DB)
	if err != nil {
		fmt.Fprintln(os.Stderr, "crash helper:", err)
		os.Exit(2)
	}
	s := &swap.Swapper{Journal: st}
	if kind, rest, _ := strings.Cut(j.Point, ":"); kind == "journal" {
		state, when, _ := strings.Cut(rest, ":")
		s.Journal = killingJournal{inner: st, state: swap.State(state), after: when == "after"}
	}
	importHook, target := "before-exchange", j.Name
	if j.Op == swap.OpUndoKeepBoth {
		importHook, target = "before-move", j.Sibling
	}
	importNow := func() {
		if err := importOver(target, contentB); err != nil {
			fmt.Fprintln(os.Stderr, "crash helper: import:", err)
			os.Exit(2)
		}
	}
	if j.Route != nil {
		target = filepath.Join(j.Route.PoolDir, filepath.Base(j.Name))
		if j.Concurrent && j.Point != "hook:before-exchange" {
			// On a member disk both files are read again after the hook, so an
			// import that the exchange meets must come after that read.
			importHook = ""
			s.SetExchangeForAcceptance(onceBeforeExchange(importNow))
		}
	}
	hook := func(name string) func() {
		return func() {
			if j.Concurrent && name == importHook {
				importNow()
			}
			if j.Point == "hook:"+name {
				die()
			}
		}
	}
	s.Hooks = swap.Hooks{
		BeforeExchange:    hook("before-exchange"),
		AfterExchange:     hook("after-exchange"),
		BeforeMove:        hook("before-move"),
		AfterMove:         hook("after-move"),
		BeforeUnlink:      hook("before-unlink"),
		BeforePurgeUnlink: hook("before-purge-unlink"),
	}
	var r swap.Record
	switch j.Op {
	case swap.OpReplace:
		if j.Route != nil {
			r, err = s.ReplaceOnMember("j1", j.Name, j.Temp, j.Original, copyVerified(j.Temp), *j.Route)
		} else {
			r, err = s.Replace("j1", j.Name, j.Temp, j.Original, copyNow(j.Temp))
		}
	case swap.OpKeepBoth:
		if j.Route != nil {
			inPool := func(p string) string { return filepath.Join(j.Route.PoolDir, filepath.Base(p)) }
			r, err = s.PublishSiblingOnDisk("j1", inPool(j.Temp), inPool(j.Sibling), copyVerified(j.Temp).FullHash,
				swap.DiskFolder{Dir: filepath.Dir(j.Name), ID: j.Route.DirID})
		} else {
			r, err = s.PublishSibling("j1", j.Temp, j.Sibling, "")
		}
	case swap.OpUndoReplace:
		r, err = s.UndoReplace("u1", j.Done)
	case swap.OpUndoKeepBoth:
		r, err = s.UndoKeepBoth("u1", j.Done, j.Name)
	case swap.OpPurge:
		r, err = s.Purge("p1", heldOf(j.Done, swap.PurgeReleasedOriginal))
	}
	fmt.Fprintf(os.Stderr, "crash point %s was never reached; job ended %s (%v)\n", j.Point, r.State, err)
}
