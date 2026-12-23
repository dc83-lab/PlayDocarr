//go:build linux && acceptance

package fixqueue

// The fix queue over a real mergerfs pool: the worker's whole way from a queued
// film to the exchange on the disk that holds it, with the replace gate opened
// by this package's test hook and the library's opt-in on. Only the media tools
// are stood in for. The variables are those of the member leg in
// internal/swap/acceptance_member_linux_test.go.

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

const acceptCopy = "the verified copy of the film"

// acceptRun stands in for fix.Run on a pool's disk: the partial is stored, then
// claimed through the pinned folder with its token, then published with the
// identity and the full hash its verification read.
func acceptRun(ctx context.Context, j fix.Job) (fix.Result, error) {
	res := fix.Result{Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}
	if j.Member == nil {
		return res, errors.New("the job does not run on the pool's disk")
	}
	final := j.Original
	if !j.Replace {
		final = filepath.Join(filepath.Dir(j.Original), "A - direct play.mkv")
	}
	partial, err := fix.PartialPath(final, j.ID)
	if err != nil {
		return res, err
	}
	if err := j.BeforeClaim(partial); err != nil {
		return res, err
	}
	f, err := os.OpenFile(j.Member.Pin.Path(filepath.Base(partial)), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return res, err
	}
	_, werr := f.WriteString(acceptCopy)
	_, terr := fsops.WriteToken(f)
	if err := errors.Join(werr, terr, f.Close()); err != nil {
		return res, err
	}
	verified, err := fsops.Identify(partial)
	if err != nil {
		return res, err
	}
	if verified.FullHash, err = fsops.HashOwned(ctx, partial, verified); err != nil {
		return res, err
	}
	c := fix.Candidate{Sibling: final, Partial: partial, Report: res.Report}
	if j.HashOriginal {
		id, err := fsops.Identify(j.Original)
		if err != nil {
			return res, err
		}
		if c.OriginalHash, err = fsops.HashOwned(ctx, j.Original, id); err != nil {
			return res, err
		}
	}
	if err := j.BeforePublish(c); err != nil {
		return res, err
	}
	if _, err := j.Publish(j.ID, partial, final, verified); err != nil {
		return res, err
	}
	res.Sibling, res.Replaced = final, j.Replace
	return res, nil
}

// acceptMemberRig is a worker whose library is a fresh folder on the pool.
func acceptMemberRig(t *testing.T) (r *rig, j *memJournal, libs []string) {
	t.Helper()
	pool := os.Getenv("PLAYDOCARR_ACCEPT_POOL")
	libs = filepath.SplitList(os.Getenv("PLAYDOCARR_ACCEPT_MEMBERS"))
	if os.Getenv("PLAYDOCARR_ACCEPT_EXPECT") != "member" {
		t.Skip("set PLAYDOCARR_ACCEPT_EXPECT=member, PLAYDOCARR_ACCEPT_POOL and PLAYDOCARR_ACCEPT_MEMBERS")
	}
	if pool == "" || len(libs) < 2 {
		t.Fatal("the member leg needs PLAYDOCARR_ACCEPT_POOL and PLAYDOCARR_ACCEPT_MEMBERS (two folders or more)")
	}
	openGate(t)
	r, j, _ = replaceRig(t, placement.ReplaceKeep)
	root, err := os.MkdirTemp(pool, "queue-")
	if err != nil {
		t.Fatal(err)
	}
	for i, lib := range libs {
		libs[i] = filepath.Join(lib, filepath.Base(root))
	}
	t.Cleanup(func() {
		for _, lib := range libs {
			_ = os.RemoveAll(lib)
		}
	})
	caps, err := fsops.Probe(root)
	if err != nil || !caps.ReplaceViaMember() {
		t.Fatalf("the pool does not qualify: %v %+v", err, caps.Member)
	}
	r.root, r.caps, r.run, r.identify = root, caps, acceptRun, fsops.Identify
	r.swapper = &swap.Swapper{Journal: j, Audit: func(swap.RebindNote) error { return nil }}
	r.ps.MemberDiskReplace = true
	return r, j, libs
}

// settled waits for the attempt to end. The worker finds the disk in real time
// (one cache period of the pool), so its clock stands still meanwhile: moving it
// would close the working window.
func (r *rig) settled(id string) Record {
	r.t.Helper()
	r.until("the attempt starts", func() bool { return r.state(id).State != StateQueued })
	for deadline := time.Now().Add(time.Minute); r.state(id).State == StateRunning; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("the attempt does not end: %+v", r.state(id))
		}
	}
	return r.state(id)
}

// diskWith is the library folder on the one disk that holds rel.
func diskWith(t *testing.T, libs []string, rel string) (with, without string) {
	t.Helper()
	for _, lib := range libs {
		if _, err := os.Stat(filepath.Join(lib, rel)); err == nil && with == "" {
			with = lib
		} else {
			without = lib
		}
	}
	if with == "" || without == "" {
		t.Fatalf("%s is not on one disk of %v", rel, libs)
	}
	return with, without
}

func TestAcceptanceMember(t *testing.T) {
	const rel = "A/A.mkv"
	t.Run("replaced-on-its-disk", func(t *testing.T) {
		r, j, libs := acceptMemberRig(t)
		r.start()
		film := r.film("A", 10)
		lib, _ := diskWith(t, libs, rel)
		if res := r.enqueue(film); res.Queued != 1 {
			t.Fatalf("%+v", res)
		}
		id := r.mustOneID()
		rec := r.settled(id)
		if rec.State != StateDone || rec.Result == nil || !rec.Result.Replaced || rec.Result.Sibling != film.ServerPath ||
			!strings.HasPrefix(lib+"/", rec.Result.Disk+"/") || rec.Result.Disk == "" {
			t.Fatalf("%+v result %+v", rec, rec.Result)
		}
		if got := readFile(t, filepath.Join(lib, rel)); got != acceptCopy {
			t.Fatalf("on the disk the film is %q", got)
		}
		held := filepath.Join(lib, "A", filepath.Base(rec.Result.HeldOriginal))
		if got := readFile(t, held); got != string(make([]byte, 10)) {
			t.Fatalf("the held original is %q", got)
		}
		done, ok, err := j.Job(rec.JobID())
		if err != nil || !ok || done.State != swap.StateDone || done.Member == nil || done.Member.Visibility != swap.VisibilityPending {
			t.Fatalf("journal %+v (%v)", done, err)
		}
	})
	t.Run("seeding-beside-then-replaced-on-its-disk", func(t *testing.T) { acceptLaterReplace(t, rel, false) })
	t.Run("seeding-beside-then-renumbered-and-replaced", func(t *testing.T) { acceptLaterReplace(t, rel, true) })
	t.Run("on-two-disks-is-refused-untouched", func(t *testing.T) {
		r, j, libs := acceptMemberRig(t)
		r.start()
		film := r.film("A", 10)
		lib, other := diskWith(t, libs, rel)
		shadow := filepath.Join(other, rel)
		if err := errors.Join(os.MkdirAll(filepath.Dir(shadow), 0o755), os.WriteFile(shadow, make([]byte, 10), 0o644)); err != nil {
			t.Fatal(err)
		}
		if res := r.enqueue(film); res.Queued != 1 {
			t.Fatalf("%+v", res)
		}
		rec := r.settled(r.mustOneID())
		if rec.State != StateRefused || !strings.Contains(rec.Reason, "left untouched") {
			t.Fatalf("%s: %s", rec.State, rec.Reason)
		}
		for _, l := range []string{lib, other} {
			ents, err := os.ReadDir(filepath.Join(l, "A"))
			if err != nil || len(ents) != 1 || readFile(t, filepath.Join(l, rel)) != string(make([]byte, 10)) {
				t.Fatalf("%s: %v (%v)", l, ents, err)
			}
		}
		if recs, _ := j.Jobs(10, ""); len(recs) != 0 || r.jobCount() != 0 {
			t.Fatalf("something ran: %d jobs, journal %+v", r.jobCount(), recs)
		}
	})
}

// acceptLaterReplace: the copy waits beside a seeding film and replaces it once
// the torrent is gone; renumbered gives both files other numbers meanwhile.
func acceptLaterReplace(t *testing.T, rel string, renumbered bool) {
	r, j, libs := acceptMemberRig(t)
	r.ps.Preset = placement.WaitOneLink
	r.memberLinks = fsops.MemberLinks
	r.start()
	film := r.film("A", 10)
	lib, _ := diskWith(t, libs, rel)
	seed := filepath.Join(lib, "torrent.mkv")
	if err := os.Link(filepath.Join(lib, rel), seed); err != nil {
		t.Fatal(err)
	}
	if res := r.enqueue(film); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	id := r.mustOneID()
	rec := r.settled(id)
	if rec.State != StateDone || rec.LaterReplace == nil || rec.Result.Replaced || filepath.Dir(rec.Result.Sibling) != filepath.Dir(film.ServerPath) {
		t.Fatalf("%+v result %+v", rec, rec.Result)
	}
	copyAt := filepath.Join(lib, "A", filepath.Base(rec.Result.Sibling))
	if at, err := fsops.Identify(copyAt); err != nil || at.Links != 1 || readFile(t, copyAt) != acceptCopy {
		t.Fatalf("the copy is not alone on the film's disk: %+v (%v)", at, err)
	}
	if _, err := r.w.Confirm(id); err != nil {
		t.Fatal(err)
	}
	turn := func() []string {
		r.clk.Advance(placement.LinkScanEvery)
		return r.w.laterReplaceTurn(context.Background())
	}
	if got := turn(); got != nil {
		t.Fatalf("replaced while it seeds: %v", got)
	}
	if err := os.Remove(seed); err != nil {
		t.Fatal(err)
	}
	if renumbered { // what a reboot can do to a pool's disk: other numbers, the same files
		reinode(t, filepath.Join(lib, rel))
		reinode(t, copyAt)
		time.Sleep(2 * time.Second) // the pool's attribute cache
	}
	for i := 0; i < 5 && !r.state(id).Result.Replaced; i++ { // the pool may show the old count from its cache once
		turn()
		time.Sleep(time.Second)
	}
	rec = r.state(id)
	if !rec.Result.Replaced || rec.Result.Sibling != film.ServerPath || rec.LaterReplace != nil {
		t.Fatalf("result %+v later %+v", rec.Result, rec.LaterReplace)
	}
	if later, _, _ := j.Job(swap.LaterReplaceJob(rec.JobID())); (later.Renumbered != nil) != renumbered {
		t.Fatalf("proven by a whole read: %v, want %v", later.Renumbered != nil, renumbered)
	}
	held := filepath.Join(lib, "A", filepath.Base(rec.Result.HeldOriginal))
	if readFile(t, filepath.Join(lib, rel)) != acceptCopy || readFile(t, held) != string(make([]byte, 10)) {
		t.Fatal("the files are not where a replace puts them")
	}
	done, ok, err := j.Job(swap.LaterReplaceJob(rec.JobID()))
	if err != nil || !ok || done.State != swap.StateDone || done.Member == nil {
		t.Fatalf("journal %+v (%v)", done, err)
	}
}

// reinode gives the file at p another inode and changes nothing else.
func reinode(t *testing.T, p string) {
	t.Helper()
	was, err := fsops.Identify(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(filepath.Dir(p), ".reinode")
	if err := os.WriteFile(tmp, []byte(readFile(t, p)), 0o644); err != nil {
		t.Fatal(err)
	}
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
	if now, err := fsops.Identify(p); err != nil || now.Same(was) {
		t.Fatalf("not renumbered: %v", err)
	}
}
