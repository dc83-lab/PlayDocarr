//go:build linux && acceptance

package swap_test

// The replace after seeding of files that got other numbers since the copy was
// published (docs/decisions/2026-12-23-later-replace-after-renumbering.md), on
// the real filesystem: a new inode with the same content, times and token stands
// in for the reboot. On the member leg the evidence is the pool's and the
// exchange the disk's.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

func (e env) renumberedSuite(t *testing.T) {
	for name, which := range map[string][2]bool{"original": {true, false}, "copy": {false, true}, "both": {true, true}} {
		t.Run(name, func(t *testing.T) { e.renumberedReplace(t, which[0], which[1]) })
	}
	t.Run("one-byte", e.renumberedOneByte)
	t.Run("import-before-exchange", e.renumberedImport)
	for _, point := range []string{"journal:planned:before", "journal:planned:after", "hook:before-exchange", "hook:after-exchange",
		"journal:exchanged:before", "journal:exchanged:after", "journal:done:before", "journal:done:after"} {
		t.Run("crash/"+strings.ReplaceAll(point, ":", "-"), func(t *testing.T) { e.renumberedCrash(t, point) })
	}
	if e.member != nil {
		t.Run("shadow", e.renumberedShadow)
		t.Run("never-through-the-pool", e.renumberedThroughThePool)
	}
}

// waiting publishes the case's copy to wait, as the fix queue does.
func (c *libCase) waiting() swap.Record {
	c.t.Helper()
	if c.on == nil {
		tokened(c.t, c.temp)
	}
	from, err := fsops.Identify(c.library(c.name))
	if err != nil {
		c.t.Fatal(err)
	}
	from.FullHash = digest(contentA)
	w := swap.Waiting{JobID: fixQueueJob, Converted: c.library(c.temp), Sibling: c.library(c.sibling), FullHash: digest(contentA2), MadeFrom: from}
	if c.on != nil {
		w.On = &swap.DiskFolder{Dir: c.dir, ID: c.on.route.DirID}
	}
	pub, err := c.swapper().PublishWaiting(w)
	if err != nil || pub.State != swap.StateDone || pub.MadeFrom == nil || pub.NewFile.Token == "" {
		c.t.Fatalf("side by side: %v %+v", err, pub)
	}
	if _, err := os.Lstat(c.temp); err == nil {
		c.t.Skip("this filesystem publishes by link, and then no replace is offered")
	}
	c.check(c.besidePublished())
	return pub
}

// reinode gives the file at p another inode and changes nothing else.
func reinode(t *testing.T, p string) {
	t.Helper()
	was := copyNow(p)
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(filepath.Dir(p), ".reinode")
	write(t, tmp, b)
	if was.Token != "" {
		raw, err := hex.DecodeString(was.Token)
		if err == nil {
			err = syscall.Setxattr(tmp, fsops.TokenAttr, raw, 0)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Chtimes(tmp, fi.ModTime(), fi.ModTime()), os.Rename(tmp, p)); err != nil {
		t.Fatal(err)
	}
	if now := copyNow(p); now.Same(was) || fsops.RenumberedWhy(was, now) != "" {
		t.Fatalf("not renumbered: %+v -> %+v", was, now)
	}
}

// renumbered describes the exchange the way the fix queue does: the evidence
// from the publication, both files as they are now, and on a pool their disk.
func (c *libCase) renumbered(pub swap.Record) swap.Renumbered {
	c.t.Helper()
	q := swap.Renumbered{JobID: swap.LaterReplaceJob(fixQueueJob), Path: c.name, Converted: c.sibling,
		Original: swap.RenumberedFile{Name: c.library(c.name), Journaled: *pub.MadeFrom},
		Copy:     swap.RenumberedFile{Name: pub.Path, Journaled: pub.NewFile}}
	if c.on != nil {
		orig, route := plan(c.t, q.Original.Name)
		cp, _ := plan(c.t, q.Copy.Name)
		if orig.Path != c.name || cp.Path != c.sibling {
			c.t.Fatalf("found at %s and %s", orig.Path, cp.Path)
		}
		q.Original.Live, q.Original.OnDisk, q.Copy.Live, q.Copy.OnDisk, q.Route = orig.Pool, orig.Member, cp.Pool, cp.Member, &route
		return q
	}
	q.Original.Live, q.Copy.Live = copyNow(c.name), copyNow(c.sibling)
	q.Original.OnDisk, q.Copy.OnDisk = q.Original.Live, q.Copy.Live
	return q
}

func (c *libCase) auditing() *swap.Swapper {
	s := c.swapper()
	s.Audit = func(swap.RebindNote) error { return nil }
	return s
}

func (c *libCase) prove(s *swap.Swapper, q swap.Renumbered) swap.Proven {
	c.t.Helper()
	p, err := s.ProveRenumbered(context.Background(), q)
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _ = p.Close() })
	return p
}

func (e env) renumberedReplace(t *testing.T, original, cp bool) {
	for _, undo := range []bool{true, false} {
		c := e.newCase(t)
		pub := c.waiting()
		if original {
			reinode(t, c.name)
		}
		if cp {
			reinode(t, c.sibling)
		}
		q := c.renumbered(pub)
		p := c.prove(c.auditing(), q)
		r, err := p.Replace()
		if err != nil || r.State != swap.StateDone {
			t.Fatalf("%v %+v", err, r)
		}
		_ = p.Close()
		if r.Renumbered == nil || r.Renumbered.Original != *pub.MadeFrom || !r.Original.Same(q.Original.OnDisk) || !r.NewFile.Same(q.Copy.OnDisk) || len(r.Rebinds) == 0 {
			t.Fatalf("journaled %+v", r)
		}
		held, _ := swap.Names(c.name, r.JobID)
		c.check(c.want(c.name, "A'", held, "A"))
		if c.on != nil {
			r = c.confirm(r)
		}
		if undo {
			u, err := c.swapper().UndoReplace(r.JobID+"-undo-x", r)
			if err != nil || u.State != swap.StateDone {
				t.Fatalf("undo: %v %+v", err, u)
			}
			c.check(c.want(c.name, "A", swap.UndoneName(c.name, r.JobID), "A'"))
		} else {
			pr, err := c.swapper().Purge("p1", heldOf(r, swap.PurgeReleasedOriginal))
			if err != nil || !swap.PurgeRemoved(pr) {
				t.Fatalf("purge: %v %+v", err, pr)
			}
			c.check(c.copyOnly())
		}
		c.noUnfinished()
	}
}

// One byte outside the sampled windows, size and time kept, in either file.
func (e env) renumberedOneByte(t *testing.T) {
	for _, original := range []bool{true, false} {
		c := e.newCase(t)
		pub := c.waiting()
		at := c.sibling
		if original {
			at = c.name
		}
		b, err := os.ReadFile(at)
		if err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(at)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(at, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Between the first window and the middle one: in the copy, 3 MiB and 7
		// bytes, that gap is 3 bytes.
		const off = 1<<20 + 1
		_, err = f.WriteAt([]byte{b[off] ^ 1}, off)
		if err := errors.Join(err, f.Close(), os.Chtimes(at, fi.ModTime(), fi.ModTime())); err != nil {
			t.Fatal(err)
		}
		reinode(t, at)
		p, err := c.auditing().ProveRenumbered(context.Background(), c.renumbered(pub))
		if p != nil || !errors.Is(err, fsops.ErrNotProven) || !strings.Contains(err.Error(), "read whole") {
			t.Fatalf("original %v: %v", original, err)
		}
		if now, err := os.ReadFile(at); err != nil || len(now) != len(b) || now[off] == b[off] {
			t.Fatal("the changed file was touched")
		}
		c.noUnfinished()
	}
}

// Another film takes the name after the proof: nothing is exchanged.
func (e env) renumberedImport(t *testing.T) {
	c := e.newCase(t)
	pub := c.waiting()
	reinode(t, c.name)
	s := c.auditing()
	s.Hooks.BeforeExchange = func() { // on the film's own disk
		if err := importOver(c.name, contentB); err != nil {
			t.Fatal(err)
		}
	}
	r, err := c.prove(s, c.renumbered(pub)).Replace()
	if err == nil || r.State == swap.StateDone || !r.Untouched {
		t.Fatalf("%v %+v", err, r)
	}
	c.check(c.want(c.name, "B", c.sibling, "A'"))
	c.noUnfinished()
}

// The name appears on a second disk after the proof: the pool is asked again
// right before the exchange, and nothing is renamed.
func (e env) renumberedShadow(t *testing.T) {
	c := e.newCase(t)
	pub := c.waiting()
	reinode(t, c.name)
	p := c.prove(c.auditing(), c.renumbered(pub))
	c.putAway(c.name, contentA, "A")
	r, err := p.Replace()
	if err == nil || !swap.ProofPending(r) {
		t.Fatalf("%v %+v", err, r)
	}
	c.namesBothDisks(r.Note)
	c.check(c.besidePublished())
	c.noUnfinished()
}

// The proof is made on a disk, never through the pool's own mount.
func (e env) renumberedThroughThePool(t *testing.T) {
	c := e.newCase(t)
	pub := c.waiting()
	reinode(t, c.name)
	q := c.renumbered(pub)
	q.Path, q.Converted, q.Original.OnDisk, q.Copy.OnDisk, q.Route = q.Original.Name, q.Copy.Name, q.Original.Live, q.Copy.Live, nil
	if p, err := c.auditing().ProveRenumbered(context.Background(), q); p != nil || err == nil || !strings.Contains(err.Error(), "mergerfs") {
		t.Fatalf("%v", err)
	}
	c.check(c.besidePublished())
}

// envCrashRenumbered carries a crash of the renumbered replace to the helper.
const envCrashRenumbered = "PLAYDOCARR_ACCEPT_CRASH_RENUMBERED"

type renumberedJob struct {
	Point, DB string
	Q         swap.Renumbered
}

// The service is killed around every step. Before the exchange both files stay
// and only a new proof exchanges them; after it the restart finishes the job.
func (e env) renumberedCrash(t *testing.T, point string) {
	c := e.newCase(t)
	pub := c.waiting()
	reinode(t, c.name)
	q := c.renumbered(pub)
	spec, err := json.Marshal(renumberedJob{Point: point, DB: c.db, Q: q})
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRenumberedCrashHelper$")
	cmd.Env = append(os.Environ(), envCrashRenumbered+"="+string(spec))
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("the helper did not crash: %v\n%s", err, out)
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("the helper did not die by SIGKILL (%v):\n%s", err, out)
	}
	c.open()
	held, _ := swap.Names(c.name, q.JobID)
	exchanged := c.want(c.name, "A'", held, "A")
	again := func() {
		r, err := c.prove(c.auditing(), c.renumbered(pub)).Replace()
		if err != nil || r.State != swap.StateDone {
			t.Fatalf("a new proof: %v %+v", err, r)
		}
		c.check(exchanged)
		c.noUnfinished()
	}
	recs, err := c.st.Unfinished()
	if err != nil {
		t.Fatal(err)
	}
	switch point {
	case "journal:planned:before":
		if len(recs) != 0 {
			t.Fatalf("%+v", recs)
		}
		c.check(c.besidePublished())
		again()
		return
	case "journal:done:after":
		if len(recs) != 0 {
			t.Fatalf("%+v", recs)
		}
		c.check(exchanged)
		return
	}
	if len(recs) != 1 {
		t.Fatalf("%d unfinished jobs: %+v", len(recs), recs)
	}
	r, err := c.auditing().Resume(recs[0])
	t.Logf("resumed from %s: %s %s", recs[0].State, r.State, r.Note)
	c.noUnfinished()
	if point == "journal:planned:after" || point == "hook:before-exchange" {
		if err == nil || !swap.ProofPending(r) {
			t.Fatalf("%v %+v", err, r)
		}
		c.check(c.besidePublished())
		again()
		return
	}
	if err != nil || r.State != swap.StateDone {
		t.Fatalf("%v %+v", err, r)
	}
	c.check(exchanged)
}

// TestRenumberedCrashHelper is the process renumberedCrash kills.
func TestRenumberedCrashHelper(t *testing.T) {
	spec := os.Getenv(envCrashRenumbered)
	if spec == "" {
		t.Skip("run by the crash cases")
	}
	var j renumberedJob
	if err := json.Unmarshal([]byte(spec), &j); err != nil {
		t.Fatal(err)
	}
	c := &libCase{t: t, db: j.DB}
	c.open()
	s := c.auditing()
	kind, rest, _ := strings.Cut(j.Point, ":")
	state, when, _ := strings.Cut(rest, ":")
	switch {
	case kind == "journal":
		s.Journal = killingJournal{inner: c.st, state: swap.State(state), after: when == "after"}
	case rest == "before-exchange":
		s.Hooks.BeforeExchange = die
	case rest == "after-exchange":
		s.Hooks.AfterExchange = die
	}
	r, err := c.prove(s, j.Q).Replace()
	t.Fatalf("crash point %s was never reached; the job ended %s (%v)", j.Point, r.State, err)
}
