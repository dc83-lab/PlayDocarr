package fixqueue

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

var (
	hashA = strings.Repeat("a", 64)
	hashC = strings.Repeat("c", 64)
)

// rebooted is a film whose copy waits, published with the evidence, and a disk
// that a test can renumber.
type rebooted struct {
	*rig
	sw         *fakeSwapper
	id         string
	film, copy string
	job        string
	orig, cp   uint64 // added to the numbers of each file since the publish
	alter      func(p string, id *fsops.Identity)
	asked      []fix.Job
}

func (b *rebooted) read(p string) (fsops.Identity, error) {
	id, err := statIdentity(p)
	if err != nil {
		return id, err
	}
	id.SampleHash = "sample"
	b.mu.Lock()
	defer b.mu.Unlock()
	if filepath.Base(p) == "copy.mkv" {
		id.Token = "ab12"
		id.Device += b.cp
	} else {
		id.Device += b.orig
	}
	if b.alter != nil {
		b.alter(p, &id)
	}
	return id, nil
}

// newRebooted runs the fix of a film that seeds; hash is what the attempt read
// of the original ("" = nothing vouches for it).
func newRebooted(t *testing.T, hash string) *rebooted {
	t.Helper()
	openGate(t)
	r, _, sw := replaceRig(t, placement.WaitOneLink)
	b := &rebooted{rig: r, sw: sw}
	r.identify = b.read
	b.evidence(hash)
	r.start()
	id, film := r.waitsBeside("A")
	b.settle(t, id, film)
	return b
}

// evidence makes the runner hand over what fix.Run would, and the swapper
// journal the copy as it would.
func (b *rebooted) evidence(hash string) {
	run := b.run
	b.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		b.asked = append(b.asked, j)
		before, publish := j.BeforePublish, j.Publish
		j.BeforePublish = func(c fix.Candidate) error {
			if j.HashOriginal {
				c.OriginalHash = hash
			}
			return before(c)
		}
		j.Publish = func(job, partial, final string, v fsops.Identity) (bool, error) {
			v.FullHash = hashC
			return publish(job, partial, final, v)
		}
		return run(ctx, j)
	}
	publish := b.sw.publish
	b.sw.publish = func(rec swap.Record) (swap.Record, error) {
		got, err := publish(rec)
		if err == nil {
			full := rec.NewFile.FullHash
			got.NewFile, err = b.read(got.Path)
			got.NewFile.FullHash = full
		}
		return got, err
	}
}

func (b *rebooted) settle(t *testing.T, id string, film Target) {
	t.Helper()
	if _, err := b.w.Confirm(id); err != nil {
		t.Fatal(err)
	}
	b.id, b.film = id, film.ServerPath
	b.copy = b.state(id).Result.Sibling
	b.job = swap.LaterReplaceJob(b.state(id).JobID())
}

func (b *rebooted) renumber(orig, cp uint64) {
	b.mu.Lock()
	b.orig, b.cp = orig, cp
	b.mu.Unlock()
}

func (b *rebooted) turn() []string {
	b.clk.Advance(placement.LinkScanEvery)
	return b.w.laterReplaceTurn(context.Background())
}

func (b *rebooted) wait() *LaterReplace { return b.state(b.id).LaterReplace }

func (b *rebooted) beside(t *testing.T) {
	t.Helper()
	if len(readFile(t, b.film)) != 10 || readFile(t, b.copy) != "the verified copy" || len(b.sw.replaces()) != 0 {
		t.Fatal("a file was touched")
	}
	if b.w.proofRootNow() != "" {
		t.Fatal("the library is still held for the read")
	}
	b.sw.mu.Lock()
	defer b.sw.mu.Unlock()
	if passed := b.sw.closed; b.sw.prove == nil && passed != len(b.sw.proven) {
		t.Fatalf("%d of %d proofs let go", passed, len(b.sw.proven))
	}
}

// Either file or both renumbered: read whole once the replace is due, and
// replaced on that. The journal keeps the first evidence.
func TestLaterReplaceAfterARenumbering(t *testing.T) {
	for name, n := range map[string][2]uint64{"original": {1, 0}, "copy": {0, 1}, "both": {1, 1}} {
		t.Run(name, func(t *testing.T) {
			b := newRebooted(t, hashA)
			pub, _, _ := b.journal.Job(b.state(b.id).JobID())
			if len(b.asked) != 1 || !b.asked[0].HashOriginal || pub.MadeFrom == nil || pub.MadeFrom.FullHash != hashA || !pub.MadeFrom.Same(b.wait().Original) {
				t.Fatalf("published %+v", pub)
			}
			b.renumber(n[0], n[1])
			if got := b.turn(); got != nil || len(b.sw.proven) != 0 || b.wait().Stopped != "" {
				t.Fatalf("read before it was due: %v %+v", got, b.wait())
			}
			if got := b.turn(); len(got) != 1 {
				t.Fatalf("not replaced: %+v", b.wait())
			}
			q := b.sw.proven[0]
			if len(b.sw.proven) != 1 || q.JobID != b.job || q.Path != b.film || q.Converted != b.copy || q.Route != nil ||
				q.Original.Journaled != *pub.MadeFrom || q.Copy.Journaled != pub.NewFile || q.Original.Live.Device != pub.MadeFrom.Device+n[0] ||
				q.Copy.Live.Device != pub.NewFile.Device+n[1] || q.Original.OnDisk != q.Original.Live {
				t.Fatalf("asked %+v", b.sw.proven)
			}
			res := b.state(b.id).Result
			if !res.Replaced || res.HeldOriginal == "" || b.wait() != nil || b.sw.closed != 1 || b.w.proofRootNow() != "" {
				t.Fatalf("%+v, closed %d", res, b.sw.closed)
			}
			if u, _, err := b.w.Undo(b.id); err != nil || u.State != StateUndone || len(readFile(t, b.film)) != 10 {
				t.Fatalf("undo: %v", err)
			}
		})
	}
}

// The ordinary case pays nothing: no hash is asked of a fix whose copy does not
// wait, and none of files whose numbers stand.
func TestNoWholeReadWithoutARenumbering(t *testing.T) {
	b := newRebooted(t, hashA)
	b.turn()
	if got := b.turn(); len(got) != 1 || len(b.sw.proven) != 0 {
		t.Fatalf("%v, %d whole reads", got, len(b.sw.proven))
	}
	openGate(t)
	r, _, sw := replaceRig(t, placement.WaitOneLink)
	at := &rebooted{rig: r, sw: sw}
	at.evidence(hashA)
	r.start()
	r.enqueue(r.film("B", 10)) // not seeding: replaced at once
	r.until("done", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	if len(at.asked) != 1 || at.asked[0].HashOriginal || !at.asked[0].Replace {
		t.Fatalf("asked %+v", at.asked)
	}
}

// What the evidence cannot carry stops the replace, and nothing is read whole.
func TestRenumberedWithoutTheEvidenceStaysStrict(t *testing.T) {
	for name, c := range map[string]struct {
		hash   string
		change func(b *rebooted)
		want   string
	}{
		"a publication without the hash":    {"", func(*rebooted) {}, "does not hold the original's full SHA-256"},
		"only the copy renumbered, no hash": {"", func(b *rebooted) { b.orig, b.cp = 0, 1 }, "does not hold the original's full SHA-256"},
		"the copy's token gone": {hashA, func(b *rebooted) {
			b.cp = 1
			b.alter = func(p string, id *fsops.Identity) {
				if p == b.copy {
					id.Token = ""
				}
			}
		}, "is not the file that was published"},
		"the copy changed": {hashA, func(b *rebooted) {
			b.alter = func(p string, id *fsops.Identity) {
				if p == b.copy {
					id.MTimeNanos++
				}
			}
		}, "is not the file that was published"},
		"the original changed": {hashA, func(b *rebooted) {
			b.alter = func(p string, id *fsops.Identity) {
				if p == b.film {
					id.SampleHash = "other"
				}
			}
		}, "the original changed"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newRebooted(t, c.hash)
			b.mu.Lock()
			b.orig = 1
			c.change(b)
			b.mu.Unlock()
			b.turn()
			b.turn()
			b.turn()
			if lr := b.wait(); lr == nil || !strings.Contains(lr.Stopped, c.want) || len(b.sw.proven) != 0 {
				t.Fatalf("%+v, %d whole reads", lr, len(b.sw.proven))
			}
			b.beside(t)
		})
	}
}

// How a read ends: a file that is not the journaled one stops the replace; a
// read without an answer is tried again, a few times.
func TestProofThatFails(t *testing.T) {
	t.Run("not the same bytes", func(t *testing.T) {
		b := newRebooted(t, hashA)
		b.renumber(1, 0)
		b.sw.prove = func(context.Context, swap.Renumbered) error {
			return fmt.Errorf("%w: its SHA-256 is another", fsops.ErrNotProven)
		}
		b.turn()
		b.turn()
		b.turn()
		if lr := b.wait(); !strings.Contains(lr.Stopped, "SHA-256 is another") || lr.StoppedAt.IsZero() || len(b.sw.proven) != 1 {
			t.Fatalf("%+v, %d reads", lr, len(b.sw.proven))
		}
		b.beside(t)
	})
	t.Run("without an answer", func(t *testing.T) {
		b := newRebooted(t, hashA)
		b.renumber(1, 0)
		b.sw.prove = func(context.Context, swap.Renumbered) error { return fsops.ErrUnsettled }
		b.turn()
		for n := 1; n <= maxFailedProofs+2; n++ {
			b.turn()
			lr := b.wait()
			if stopped := lr.Stopped != ""; stopped != (n >= maxFailedProofs) || lr.FailedProofs != min(n, maxFailedProofs) || len(b.sw.proven) != min(n, maxFailedProofs) {
				t.Fatalf("try %d: %+v, %d reads", n, lr, len(b.sw.proven))
			}
		}
		b.beside(t)
	})
	t.Run("changed after the read", func(t *testing.T) {
		b := newRebooted(t, hashA)
		b.renumber(1, 0)
		b.turn()
		b.sw.prove = func(context.Context, swap.Renumbered) error { b.renumber(2, 0); return nil }
		if got := b.turn(); got != nil || !strings.Contains(b.wait().Note, "changed since") {
			t.Fatalf("%v %+v", got, b.wait())
		}
		b.beside(t)
	})
}

// Playback, a blackout or a stop ends the read; the lock is free meanwhile, no
// fix starts on the library, and a stopped read costs no try.
func TestProofIsStopped(t *testing.T) {
	for name, c := range map[string]struct {
		stop func(b *rebooted, end context.CancelFunc)
		want string
	}{
		"playback":    {func(b *rebooted, _ context.CancelFunc) { b.playing.Store(true) }, "play"},
		"the service": {func(_ *rebooted, end context.CancelFunc) { end() }, "the service is stopping"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newRebooted(t, hashA)
			b.renumber(1, 0)
			b.turn()
			ctx, end := context.WithCancel(context.Background())
			defer end()
			reading := make(chan struct{})
			b.sw.prove = func(ctx context.Context, _ swap.Renumbered) error { close(reading); <-ctx.Done(); return ctx.Err() }
			b.clk.Advance(placement.LinkScanEvery)
			done := make(chan []string)
			go func() { done <- b.w.laterReplaceTurn(ctx) }()
			<-reading
			free := make(chan string)
			go func() { free <- b.w.proofRootNow() }() // takes the worker's lock
			select {
			case root := <-free:
				if root != b.root {
					t.Errorf("held %q for the read", root)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the read holds the worker's lock")
			}
			c.stop(b, end)
			var got []string
			for ended := false; !ended; {
				b.clk.Advance(b.w.cfg.CheckEvery)
				select {
				case got = <-done:
					ended = true
				case <-time.After(2 * time.Millisecond):
				}
			}
			lr := b.wait()
			if got != nil || lr.Stopped != "" || lr.FailedProofs != 0 || !strings.Contains(lr.Note, c.want) {
				t.Fatalf("%v %+v", got, lr)
			}
			b.beside(t)
			// Next time it is read again from the start.
			b.playing.Store(false)
			b.sw.prove = nil
			if got := b.turn(); len(got) != 1 || len(b.sw.proven) != 2 {
				t.Fatalf("not replaced: %+v", b.wait())
			}
		})
	}
}

// Everything asked before the read is asked again after it.
func TestAfterTheProofEverythingIsAskedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		meanwhile func(b *rebooted)
		want      string
	}{
		"something plays": {func(b *rebooted) { b.playing.Store(true) }, "when nothing plays"},
		"it seeds again": {func(b *rebooted) {
			b.w.cfg.Seeding = func(context.Context, seeding.File) seeding.Answer {
				return seeding.Answer{State: seeding.Seeding, Source: seeding.SourceQBittorrent, Reason: "qBittorrent seeds it again"}
			}
		}, "seeds it again"},
		"a link again": {func(b *rebooted) { b.memberLinks = func(string) (uint64, error) { return 2, nil } }, "still has 2 links"},
		"no longer replaces": {func(b *rebooted) {
			b.mu.Lock()
			b.ps.Preset = placement.SideBySide
			b.mu.Unlock()
		}, "no longer replaces"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newRebooted(t, hashA)
			b.renumber(1, 1)
			b.turn()
			b.sw.prove = func(context.Context, swap.Renumbered) error { c.meanwhile(b); return nil }
			if got := b.turn(); got != nil {
				t.Fatal("replaced")
			}
			if lr := b.wait(); !strings.Contains(lr.Note+lr.Stopped, c.want) {
				t.Fatalf("%+v", lr)
			}
			b.beside(t)
			if b.sw.closed != 1 {
				t.Fatal("the proof was not let go")
			}
		})
	}
}

// No fix starts on a library while a film of it is read whole.
func TestNoFixStartsDuringTheProof(t *testing.T) {
	b := newRebooted(t, hashA)
	b.renumber(1, 0)
	b.turn()
	b.sw.prove = func(context.Context, swap.Renumbered) error {
		b.enqueue(b.film2("B"))
		b.until("held", func() bool {
			w := b.w.Status().Waiting
			return w != nil && w.Reason == WaitPurgeReading && strings.Contains(w.Detail, "read whole")
		})
		return nil
	}
	if got := b.turn(); len(got) != 1 {
		t.Fatalf("not replaced: %+v", b.wait())
	}
	b.until("the other film's turn", func() bool {
		recs, _ := b.store.Fixes()
		for _, r := range recs {
			if r.ID != b.id && r.State == StateDone {
				return true
			}
		}
		return false
	})
}

func (b *rebooted) film2(name string) Target { return b.rig.film(name, 10) }

// A try that stopped before its exchange is no outcome: it is counted and made
// again, with its notes, and a person's delete is not held up by it.
func TestProofPendingIsTriedAgain(t *testing.T) {
	b := newRebooted(t, hashA)
	b.renumber(1, 0)
	b.turn()
	pending := func(r swap.Record) (swap.Record, error) {
		r.State, r.Untouched, r.Renumbered = swap.StateRefused, true, &swap.RenumberedEvidence{}
		r.Note, r.Rebinds = swap.ProofAgain+" (stopped)", []swap.RebindNote{{JobID: r.JobID, Step: "first"}}
		return r, errors.New("stopped")
	}
	b.sw.replace = pending
	if got := b.turn(); got != nil {
		t.Fatal("replaced")
	}
	if lr := b.wait(); lr.Stopped != "" || lr.FailedProofs != 1 || !strings.Contains(lr.Note, swap.ProofAgain) {
		t.Fatalf("%+v", lr)
	}
	b.sw.replace = nil
	if got := b.turn(); len(got) != 1 {
		t.Fatalf("not tried again: %+v", b.wait())
	}
	if e := b.sw.proven[1].Earlier; len(e) != 1 || e[0].Step != "first" {
		t.Fatalf("the notes of the first try are lost: %+v", e)
	}

	// A start that finds it so leaves the wait as it is.
	rec := Record{State: StateDone, Result: &fix.Result{Sibling: "/l/copy.mkv"}, LaterReplace: &LaterReplace{}}
	r, _ := pending(swap.Record{JobID: "x-1-replace", Op: swap.OpReplace})
	applyLaterReplace(&rec, r, nil)
	if rec.State != StateDone || rec.LaterReplace.Stopped != "" || rec.LaterReplace.FailedProofs != 1 || rec.Result.Replaced {
		t.Fatalf("%+v", rec.LaterReplace)
	}
}

// newRebootedPool is newRebooted on a pool's library; the disk has a number of its
// own for every file.
func newRebootedPool(t *testing.T) (*laterPool, *rebooted, Record) {
	t.Helper()
	p := newLaterPool(t)
	b := &rebooted{rig: p.rig, sw: p.sw}
	p.rig.identify = b.read
	inner := p.run
	p.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		before := j.BeforePublish
		j.BeforePublish = func(c fix.Candidate) error { c.OriginalHash = hashA; return before(c) }
		return inner(ctx, j)
	}
	p.sw.publish = func(rec swap.Record) (swap.Record, error) {
		got, err := publishOnDisk(rec)
		got.NewFile, _ = b.read(got.Path)
		got.NewFile.FullHash = hashC
		return got, err
	}
	resolve := resolveMember
	resolveMember = func(ctx context.Context, pool string, d time.Duration) (fsops.MemberFile, error) {
		f, err := resolve(ctx, pool, d)
		if err != nil {
			return f, err
		}
		if f.Pool, err = b.read(pool); err != nil {
			return f, err
		}
		f.Member = f.Pool
		f.Member.Device = 99
		return f, nil
	}
	rec, film := p.besides(t)
	b.id, b.film, b.copy = rec.ID, film.ServerPath, rec.Result.Sibling
	p.links = 1
	return p, b, rec
}

// On a pool both files are read on the one disk that holds them, against the
// evidence journaled through the pool, and the exchange runs there.
func TestPoolReplaceAfterARenumbering(t *testing.T) {
	p, b, rec := newRebootedPool(t)
	b.renumber(1, 1)
	p.turn()
	if got := p.turn(); len(got) != 1 {
		t.Fatalf("not replaced: %+v", p.state(rec.ID).LaterReplace)
	}
	q := p.sw.proven[0]
	onDisk := filepath.Join(p.disk, "A")
	if q.Path != filepath.Join(onDisk, "A.mkv") || q.Converted != filepath.Join(onDisk, "copy.mkv") || q.Original.Name != b.film ||
		q.Route == nil || q.Route.Branch != p.disk || !q.Route.PoolOriginal.Same(q.Original.Live) || q.Original.OnDisk.Device != 99 ||
		q.Original.Journaled.FullHash != hashA || q.Copy.Journaled.FullHash != hashC {
		t.Fatalf("%+v", q)
	}
	if res := p.state(rec.ID).Result; len(p.sw.routes) != 1 || !res.Replaced || res.Disk != p.disk {
		t.Fatalf("%+v", res)
	}
}

// Where the pool has the files is not certain, or not one disk: nothing is read.
func TestPoolFilesOnNoOneDiskAreNotRead(t *testing.T) {
	for name, found := range map[string]func(string, fsops.MemberFile) (fsops.MemberFile, error){
		"two disks": func(pool string, f fsops.MemberFile) (fsops.MemberFile, error) {
			if filepath.Base(pool) == "copy.mkv" {
				f.Branch, f.Path = "/disks/2", "/disks/2/A/copy.mkv"
			}
			return f, nil
		},
		"not certain": func(string, fsops.MemberFile) (fsops.MemberFile, error) {
			return fsops.MemberFile{}, fmt.Errorf("%w: it is on 2 disks", fsops.ErrMemberUnresolved)
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, b, _ := newRebootedPool(t)
			b.renumber(1, 1)
			p.found = found
			p.turn()
			if got := p.turn(); got != nil || len(p.sw.proven) != 0 {
				t.Fatalf("%v, %d whole reads", got, len(p.sw.proven))
			}
			b.beside(t)
		})
	}
}

// In a blackout (a backup, a parity check) no whole read begins.
func TestNoProofInABlackout(t *testing.T) {
	b := newRebooted(t, hashA)
	b.renumber(1, 0)
	b.turn()
	now := b.clk.Now().Add(placement.LinkScanEvery)
	b.mu.Lock()
	b.ws.Blackouts = []work.Blackout{{Start: now.Add(-time.Hour).Format("15:04"), End: now.Add(time.Hour).Format("15:04")}}
	b.mu.Unlock()
	if got := b.turn(); got != nil || len(b.sw.proven) != 0 || b.wait().FailedProofs != 0 || !strings.Contains(b.wait().Note, "not done now") {
		t.Fatalf("%v %+v", got, b.wait())
	}
	b.beside(t)
}

// A filesystem that no longer passes the trial exchange: nothing is read.
func TestNoProofWhereNoReplaceIsPossible(t *testing.T) {
	b := newRebooted(t, hashA)
	b.renumber(1, 0)
	b.turn()
	b.mu.Lock()
	b.caps = fsops.Capabilities{MoveNoReplace: true, LinkNoReplace: true}
	b.mu.Unlock()
	b.turn()
	if len(b.sw.proven) != 0 {
		t.Fatal("read whole")
	}
	b.beside(t)
}
