//go:build linux

package swap

// A replace after seeding of renumbered files, on real files: a file is given
// another number the way a filesystem would, by a new inode with the same
// content, times and token.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

type waitingLib struct {
	t                  *testing.T
	dir, path, sibling string
	pub                Record
	from               fsops.Identity // the original as the attempt read it, with its hash
	j                  *memJournal
	s                  *Swapper
	audited            []RebindNote
	route              *MemberRoute
	places             error // what the pool answers of each name
}

const (
	filmA = "A original"
	copyC = "A' converted"
)

func sumOf(t *testing.T, p string) string {
	h := sha256.Sum256([]byte(get(t, p)))
	return hex.EncodeToString(h[:])
}

// newWaitingLib has a film and its copy published to wait beside it; member
// makes the exchange run as on a pool's disk.
func newWaitingLib(t *testing.T, member bool) *waitingLib {
	t.Helper()
	dir, path, conv, orig := lib(t)
	withToken(t, conv)
	l := &waitingLib{t: t, dir: dir, path: path, sibling: filepath.Join(dir, sibName), from: orig, j: &memJournal{}}
	l.from.FullHash = sumOf(t, path)
	l.s = &Swapper{Journal: l.j, Audit: func(n RebindNote) error { l.audited = append(l.audited, n); return nil },
		poolGuard: func(string, string) error { return l.places }}
	var err error
	if l.pub, err = l.s.PublishWaiting(Waiting{JobID: "a1", Converted: conv, Sibling: l.sibling, FullHash: sumOf(t, conv), MadeFrom: l.from}); err != nil {
		t.Fatal(err)
	}
	if l.pub.State != StateDone || l.pub.MadeFrom == nil || *l.pub.MadeFrom != l.from || l.pub.NewFile.Token == "" {
		t.Fatalf("published %+v", l.pub)
	}
	if member {
		id, err := fsops.IdentifyDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		l.route = &MemberRoute{PoolDir: "/pool/films", Branch: dir, DirID: id, PoolOriginal: fsops.Identity{Size: 1}}
	}
	return l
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
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	tmp := p + ".renumber"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if was.Token != "" {
		raw, err := hex.DecodeString(was.Token)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Setxattr(tmp, fsops.TokenAttr, raw, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Chtimes(tmp, fi.ModTime(), fi.ModTime()), os.Rename(tmp, p)); err != nil {
		t.Fatal(err)
	}
	now, err := fsops.Identify(p)
	if err != nil || now.Same(was) || fsops.RenumberedWhy(was, now) != "" {
		t.Fatalf("not renumbered: %+v -> %+v (%v)", was, now, err)
	}
}

func (l *waitingLib) q() Renumbered {
	l.t.Helper()
	o, c := l.id(l.path), l.id(l.sibling)
	return Renumbered{JobID: LaterReplaceJob("a1"), Path: l.path, Converted: l.sibling, Route: l.route,
		Original: RenumberedFile{Name: l.path, Journaled: *l.pub.MadeFrom, Live: o, OnDisk: o},
		Copy:     RenumberedFile{Name: l.sibling, Journaled: l.pub.NewFile, Live: c, OnDisk: c}}
}

func (l *waitingLib) id(p string) fsops.Identity {
	l.t.Helper()
	id, err := fsops.Identify(p)
	if err != nil {
		l.t.Fatal(err)
	}
	return id
}

func (l *waitingLib) prove() *Proof {
	l.t.Helper()
	p, err := l.s.ProveRenumbered(context.Background(), l.q())
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { p.Close() })
	return p.(*Proof)
}

// holds compares the whole folder.
func (l *waitingLib) holds(want map[string]string) {
	l.t.Helper()
	ents, err := os.ReadDir(l.dir)
	if err != nil {
		l.t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range ents {
		got[filepath.Join(l.dir, e.Name())] = get(l.t, filepath.Join(l.dir, e.Name()))
	}
	if len(got) != len(want) {
		l.t.Fatalf("got %q, want %q", got, want)
	}
	for p, b := range want {
		if got[p] != b {
			l.t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func (l *waitingLib) beside() {
	l.t.Helper()
	l.holds(map[string]string{l.path: filmA, l.sibling: copyC})
}

func (l *waitingLib) last() Record { return l.j.recs[len(l.j.recs)-1] }

func TestRenumberedReplaceUndoAndPurge(t *testing.T) {
	for _, member := range []bool{false, true} {
		for name, which := range map[string][2]bool{"original": {true, false}, "copy": {false, true}, "both": {true, true}} {
			t.Run(name+map[bool]string{false: "/plain", true: "/pool's disk"}[member], func(t *testing.T) {
				l := newWaitingLib(t, member)
				notes := 0
				if which[0] {
					reinode(t, l.path)
					notes++
				}
				if which[1] {
					reinode(t, l.sibling)
					notes++
				}
				orig, cp := l.id(l.path), l.id(l.sibling)
				p := l.prove()
				before := len(l.j.recs)
				r, err := p.Replace()
				if err != nil || r.State != StateDone {
					t.Fatalf("%v %+v", err, r)
				}
				l.holds(map[string]string{l.path: copyC, r.Retention: filmA})
				if !r.Original.Same(orig) || !r.NewFile.Same(cp) || r.NewFile.FullHash != l.pub.NewFile.FullHash || r.Original.FullHash != l.from.FullHash ||
					r.Renumbered == nil || r.Renumbered.Original != l.from || r.Renumbered.NewFile != l.pub.NewFile || r.Renumbered.Reason == "" ||
					(r.Member != nil) != member || r.ExchangedAt.IsZero() {
					t.Fatalf("%+v", r)
				}
				// Everything was durable before anything moved.
				plan := l.j.recs[before]
				if plan.State != StatePlanned || plan.Renumbered == nil || len(plan.Rebinds) != notes || !plan.Original.Same(orig) {
					t.Fatalf("planned %+v", plan)
				}
				if len(r.Rebinds) != 2*notes || r.Rebinds[notes].Outcome != "exchanged" || len(l.audited) != 2*notes {
					t.Fatalf("notes %+v", r.Rebinds)
				}
				for _, n := range r.Rebinds {
					if n.Journaled.Inode == n.Live.Inode || n.Live.Inode == 0 {
						t.Fatalf("note %+v", n)
					}
				}

				// The purge keeps its own rule: only on the numbers journaled now.
				c := PurgeCandidate{Kind: PurgeReleasedOriginal, Job: r.JobID, Path: r.Retention, Identity: l.from,
					Visible: l.path, VisibleIdentity: r.NewFile, Member: poolSaw(r.Member)}
				if which[0] {
					if got, err := l.s.Purge("p0", c); err == nil {
						t.Fatalf("purged on the old numbers: %+v", got)
					}
					l.holds(map[string]string{l.path: copyC, r.Retention: filmA})
				}
				u, err := l.s.UndoReplace("u1", r)
				if err != nil || u.State != StateDone {
					t.Fatalf("undo: %v %+v", err, u)
				}
				l.holds(map[string]string{l.path: filmA, u.Quarantine: copyC})
			})
		}
	}
}

func TestRenumberedHeldOriginalIsPurgedLikeAnyOther(t *testing.T) {
	for _, member := range []bool{false, true} {
		l := newWaitingLib(t, member)
		reinode(t, l.path)
		reinode(t, l.sibling)
		r, err := l.prove().Replace()
		if err != nil {
			t.Fatal(err)
		}
		p, err := l.s.Purge("p1", PurgeCandidate{Kind: PurgeReleasedOriginal, Job: r.JobID, Path: r.Retention, Identity: r.Original,
			Visible: l.path, VisibleIdentity: r.NewFile, Member: poolSaw(r.Member)})
		if err != nil || p.State != StateDone {
			t.Fatalf("%v %+v", err, p)
		}
		l.holds(map[string]string{l.path: copyC})
	}
}

// What is refused without a journal entry and without a rename.
func TestRenumberedNotProven(t *testing.T) {
	for name, c := range map[string]struct {
		change func(l *waitingLib)
		edit   func(q *Renumbered)
		final  bool
	}{
		"a legacy publication":       {nil, func(q *Renumbered) { q.Original.Journaled.FullHash = "" }, true},
		"no hash of the copy":        {nil, func(q *Renumbered) { q.Copy.Journaled.FullHash = "" }, true},
		"another original's hash":    {nil, func(q *Renumbered) { q.Original.Journaled.FullHash = q.Copy.Journaled.FullHash }, true},
		"no token":                   {nil, func(q *Renumbered) { q.Copy.Journaled.Token = "" }, true},
		"another time":               {nil, func(q *Renumbered) { q.Copy.Journaled.MTimeNanos++ }, true},
		"the disk's file is another": {nil, func(q *Renumbered) { q.Original.OnDisk.Size++ }, true},
		"nothing renumbered":         {nil, func(q *Renumbered) { q.Original.Journaled, q.Copy.Journaled = q.Original.Live, q.Copy.Live }, false},
		"not after seeding":          {nil, func(q *Renumbered) { q.JobID = "a1" }, false},
		"no audit":                   {func(l *waitingLib) { l.s.Audit = nil }, nil, false},
		"another folder":             {nil, func(q *Renumbered) { q.Converted = "/elsewhere/x.mkv" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newWaitingLib(t, false)
			reinode(t, l.path)
			if c.change != nil {
				c.change(l)
			}
			q, n := l.q(), len(l.j.recs)
			if c.edit != nil {
				c.edit(&q)
			}
			p, err := l.s.ProveRenumbered(context.Background(), q)
			if err == nil || p != nil || errors.Is(err, fsops.ErrNotProven) != c.final || len(l.j.recs) != n || len(l.audited) != 0 {
				t.Fatalf("%v %v, %d records", p, err, len(l.j.recs))
			}
			l.beside()
		})
	}
	t.Run("stopped", func(t *testing.T) {
		l := newWaitingLib(t, false)
		reinode(t, l.path)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if p, err := l.s.ProveRenumbered(ctx, l.q()); p != nil || !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		l.beside()
	})
}

// raced is a pair whose names change hands inside the exchange itself.
type raced struct {
	heldPair
	exchange func() error
}

func (r raced) Exchange() error { return r.exchange() }

// Before the exchange another file takes a name: nothing is renamed by the
// service. Across it: what is where is said, and nothing is exchanged back.
func TestRenumberedNameTaken(t *testing.T) {
	for name, c := range map[string]struct {
		run    func(l *waitingLib, p *Proof)
		state  State
		want   func(l *waitingLib, r Record) map[string]string
		away   bool // the record says where the original is
		copyAt bool // the copy is known to hold the film's name
	}{
		"library name before": {func(l *waitingLib, p *Proof) { importOver(l.t, l.path, "B upgrade") }, StateConflict,
			func(l *waitingLib, _ Record) map[string]string {
				return map[string]string{l.path: "B upgrade", l.sibling: copyC}
			}, false, false},
		"library name in the last moment": {func(l *waitingLib, p *Proof) {
			l.s.Hooks.BeforeExchange = func() { importOver(l.t, l.path, "B upgrade") }
			p.s = l.s
		}, StateRefused, func(l *waitingLib, _ Record) map[string]string {
			return map[string]string{l.path: "B upgrade", l.sibling: copyC}
		}, false, false},
		"library name across": {func(l *waitingLib, p *Proof) {
			in := p.pair
			p.pair = raced{in, func() error { importOver(l.t, l.path, "B upgrade"); return fsops.Exchange(l.sibling, l.path) }}
		}, StateConflict, func(l *waitingLib, _ Record) map[string]string {
			return map[string]string{l.path: copyC, l.sibling: "B upgrade"}
		}, true, true},
		"copy's name across": {func(l *waitingLib, p *Proof) {
			in := p.pair
			p.pair = raced{in, func() error { importOver(l.t, l.sibling, "B other"); return fsops.Exchange(l.sibling, l.path) }}
		}, StateConflict, func(l *waitingLib, _ Record) map[string]string {
			return map[string]string{l.path: "B other", l.sibling: filmA}
		}, true, false},
		"library name right after": {func(l *waitingLib, p *Proof) {
			l.s.Hooks.AfterExchange = func() { importOver(l.t, l.path, "B upgrade") }
			p.s = l.s
		}, StateConflict, func(l *waitingLib, _ Record) map[string]string {
			return map[string]string{l.path: "B upgrade", l.sibling: filmA}
		}, true, false},
		"put back by another program": {func(l *waitingLib, p *Proof) {
			l.s.Hooks.AfterExchange = func() {
				if err := fsops.Exchange(l.sibling, l.path); err != nil {
					l.t.Fatal(err)
				}
			}
			p.s = l.s
		}, StateConflict, func(l *waitingLib, _ Record) map[string]string {
			return map[string]string{l.path: filmA, l.sibling: copyC}
		}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newWaitingLib(t, false)
			reinode(t, l.path)
			p := l.prove()
			c.run(l, p)
			r, err := p.Replace()
			if err == nil || r.State != c.state || l.last().State != c.state {
				t.Fatalf("%v %s %s", err, r.State, r.Note)
			}
			l.holds(c.want(l, r))
			if (r.OriginalAt != "" || r.OriginalUnsure) != c.away || CopyPublished(r) != c.copyAt || ProofPending(r) != (c.state == StateRefused) {
				t.Fatalf("%+v", r)
			}
			// A start leaves a closed job alone.
			if again, _ := l.s.Resume(r); again.State != r.State {
				t.Fatalf("%+v", again)
			}
			l.holds(c.want(l, r))
		})
	}
}

// stopHere ends the process, as far as the swapper can tell.
type stopHere struct{}

// crash runs f and lets go of a stopHere it panics with.
func crash(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if v := recover(); v != (stopHere{}) {
			t.Fatalf("did not stop: %v", v)
		}
	}()
	f()
}

// A stop before the exchange: both files stay, the job is no outcome, and it
// runs only on a new proof. A stop after it: finished, and never exchanged again.
// Each once more with the disk renumbered by the reboot in between.
func TestRenumberedCrash(t *testing.T) {
	for _, member := range []bool{false, true} {
		for _, again := range []bool{false, true} {
			name := map[bool]string{false: "plain", true: "pool's disk"}[member] + map[bool]string{false: "", true: "/renumbered again"}[again]
			t.Run("before/"+name, func(t *testing.T) {
				l := newWaitingLib(t, member)
				reinode(t, l.path)
				p := l.prove()
				l.s.Hooks.BeforeExchange = func() { panic(stopHere{}) }
				p.s = l.s
				crash(t, func() { _, _ = p.Replace() })
				p.Close()
				l.s.Hooks = Hooks{}
				if again {
					reinode(t, l.path)
					reinode(t, l.sibling)
				}
				open := l.last()
				if open.State != StatePlanned {
					t.Fatalf("%+v", open)
				}
				r, err := l.s.Resume(open)
				if err == nil || !ProofPending(r) || !ProofPending(l.last()) || !r.Untouched {
					t.Fatalf("%v %+v", err, r)
				}
				l.beside()

				q := l.q()
				q.Earlier = r.Rebinds
				p2, err := l.s.ProveRenumbered(context.Background(), q)
				if err != nil {
					t.Fatal(err)
				}
				defer p2.Close()
				done, err := p2.Replace()
				if err != nil || done.State != StateDone || len(done.Rebinds) <= len(r.Rebinds) {
					t.Fatalf("%v %+v", err, done)
				}
				l.holds(map[string]string{l.path: copyC, done.Retention: filmA})
			})
			t.Run("after/"+name, func(t *testing.T) {
				l := newWaitingLib(t, member)
				reinode(t, l.path)
				p := l.prove()
				l.s.Hooks.AfterExchange = func() { panic(stopHere{}) }
				p.s = l.s
				crash(t, func() { _, _ = p.Replace() })
				p.Close()
				l.s.Hooks = Hooks{}
				l.s.exchangeNames = func(string, string) error { t.Error("exchanged again"); return nil }
				if again {
					reinode(t, l.path)
					reinode(t, l.sibling)
				}
				r, err := l.s.Resume(l.last())
				if again { // not certain any more: said, and left to a person
					if err == nil || r.State != StateConflict || !CopyPublished(r) || r.OriginalAt != l.sibling || !r.OriginalUnsure {
						t.Fatalf("%v %+v", err, r)
					}
					l.holds(map[string]string{l.path: copyC, l.sibling: filmA})
					return
				}
				if err != nil || r.State != StateDone || r.ExchangedAt.IsZero() {
					t.Fatalf("%v %+v", err, r)
				}
				l.holds(map[string]string{l.path: copyC, r.Retention: filmA})
			})
		}
	}
}

// Another program put both files back after an exchange the journal knows of.
func TestRenumberedExchangeIsNeverRepeated(t *testing.T) {
	l := newWaitingLib(t, false)
	reinode(t, l.path)
	r := Record{JobID: LaterReplaceJob("a1"), Op: OpReplace, Path: l.path, Converted: l.sibling, Original: l.id(l.path), NewFile: l.id(l.sibling),
		State: StateExchanged, Renumbered: &RenumberedEvidence{Original: l.from}}
	r.Retention, r.Quarantine = Names(r.Path, r.JobID)
	got, err := l.s.Resume(r)
	if err == nil || got.State != StateConflict || ProofPending(got) {
		t.Fatalf("%v %+v", err, got)
	}
	l.beside()
}

// Without its plan and notes durable nothing moves.
func TestRenumberedNeedsItsJournal(t *testing.T) {
	l := newWaitingLib(t, false)
	reinode(t, l.path)
	p := l.prove()
	s := *l.s
	s.Journal = journalFunc(func(Record) error { return errors.New("disk full") })
	p.s = &s
	if _, err := p.Replace(); err == nil {
		t.Fatal("replaced")
	}
	l.beside()
	s.Journal, s.Audit = l.j, func(RebindNote) error { return errors.New("no log") }
	n := len(l.j.recs)
	if r, err := p.Replace(); err == nil || r.JobID != "" || len(l.j.recs) != n {
		t.Fatalf("%v %+v", err, r)
	}
	l.beside()
}

// The pool must still serve both names from the disk right before the exchange.
func TestRenumberedPoolPlacesAreAskedAgain(t *testing.T) {
	l := newWaitingLib(t, true)
	reinode(t, l.path)
	p := l.prove()
	l.places = errors.New("it is on 2 disks")
	r, err := p.Replace()
	if err == nil || !ProofPending(r) || !strings.Contains(r.Note, "2 disks") {
		t.Fatalf("%v %+v", err, r)
	}
	l.beside()
}

// Bytes outside the samples: the proof fails on the file itself.
func TestRenumberedOneByte(t *testing.T) {
	for _, which := range []string{"original", "copy"} {
		t.Run(which, func(t *testing.T) {
			l := newWaitingLib(t, false)
			big := map[string]string{l.path: strings.Repeat("A", 8<<20), l.sibling: strings.Repeat("C", 8<<20)}
			for p, b := range big {
				f, err := os.OpenFile(p, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = f.WriteString(b)
				f.Close()
			}
			tok := l.pub.NewFile.Token
			from := l.id(l.path)
			from.FullHash = sumOf(t, l.path)
			l.pub.MadeFrom, l.pub.NewFile = &from, l.id(l.sibling)
			l.pub.NewFile.FullHash = sumOf(t, l.sibling)
			if l.pub.NewFile.Token != tok {
				t.Fatal("the token is gone")
			}
			at := map[string]string{"original": l.path, "copy": l.sibling}[which]
			fi, _ := os.Stat(at)
			b := bytes.Clone([]byte(big[at]))
			b[2<<20] = '!'
			f, err := os.OpenFile(at, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.Write(b)
			f.Close()
			if err := os.Chtimes(at, fi.ModTime(), fi.ModTime()); err != nil {
				t.Fatal(err)
			}
			reinode(t, l.path)
			if _, err := l.s.ProveRenumbered(context.Background(), l.q()); !errors.Is(err, fsops.ErrNotProven) || !strings.Contains(err.Error(), "read whole") {
				t.Fatal(err)
			}
		})
	}
}

// poolSaw is seenByPool, or no route.
func poolSaw(m *MemberRoute) *MemberRoute {
	if m == nil {
		return nil
	}
	return seenByPool(m)
}
