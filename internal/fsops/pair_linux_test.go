//go:build linux

package fsops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// twoFiles is a film and its waiting copy in one folder, with what a journal
// holds of them: other numbers than they have, as after a reboot.
type twoFiles struct {
	t              *testing.T
	dir            string
	id             DirIdentity
	orig, cp       PairFile
	origAt, copyAt string
	whole          int // whole reads begun
}

const pairBytes = 8 << 20 // the samples are its first, middle and last MiB

func newTwoFiles(t *testing.T) *twoFiles {
	t.Helper()
	l := &twoFiles{t: t, dir: t.TempDir()}
	l.origAt, l.copyAt = filepath.Join(l.dir, "Film (2020).mkv"), filepath.Join(l.dir, "Film (2020) - compatible.mkv")
	for p, b := range map[string]byte{l.origAt: 'A', l.copyAt: 'C'} {
		if err := os.WriteFile(p, bytes.Repeat([]byte{b}, pairBytes), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tokenOn(t, l.copyAt)
	var err error
	if l.id, err = IdentifyDir(l.dir); err != nil {
		t.Fatal(err)
	}
	l.orig = PairFile{Base: filepath.Base(l.origAt), Journaled: l.journal(l.origAt)}
	l.cp = PairFile{Base: filepath.Base(l.copyAt), Journaled: l.journal(l.copyAt)}
	l.look()
	prevStep, prevReader := pairStep, pairReader
	pairReader = func(f *os.File) io.Reader { l.whole++; return f }
	t.Cleanup(func() { pairStep, pairReader = prevStep, prevReader })
	return l
}

func (l *twoFiles) journal(p string) Identity {
	l.t.Helper()
	id := l.identify(p)
	id.Device, id.Inode, id.FullHash = id.Device+7, id.Inode+7, fileSum(l.t, p)
	return id
}

func (l *twoFiles) identify(p string) Identity {
	l.t.Helper()
	id, err := Identify(p)
	if err != nil {
		l.t.Fatal(err)
	}
	return id
}

// look reads both names again, as the caller of OpenPair does right before it.
func (l *twoFiles) look() { l.orig.Live, l.cp.Live = l.identify(l.origAt), l.identify(l.copyAt) }

func (l *twoFiles) open() (*Pair, error) {
	p, err := OpenPair(l.dir, l.id, l.orig, l.cp)
	if err == nil {
		l.t.Cleanup(func() { p.Close() })
	}
	return p, err
}

func (l *twoFiles) proven() *Pair {
	l.t.Helper()
	p, err := l.open()
	if err == nil {
		err = p.Prove(context.Background())
	}
	if err != nil {
		l.t.Fatal(err)
	}
	return p
}

// holds: the library name begins with a, the copy's with c.
func (l *twoFiles) holds(a, c byte) {
	l.t.Helper()
	for p, want := range map[string]byte{l.origAt: a, l.copyAt: c} {
		if b, err := os.ReadFile(p); err != nil || b[0] != want {
			l.t.Fatalf("%s holds %q (%v), want %q", p, b[:1], err, want)
		}
	}
}

func fileSum(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// flip changes one byte in place and puts the modification time back.
func flip(t *testing.T, p string, at int64) {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{'!'}, at); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
}

func TestPairExchangesTheProvenFiles(t *testing.T) {
	l := newTwoFiles(t)
	p := l.proven()
	if o, c := p.Original(), p.Copy(); !o.Same(l.orig.Live) || !c.Same(l.cp.Live) || o.FullHash != l.orig.Journaled.FullHash ||
		c.FullHash != l.cp.Journaled.FullHash || c.Token != l.cp.Journaled.Token || l.whole != 2 {
		t.Fatalf("%+v %+v, %d whole reads", o, c, l.whole)
	}
	if err := p.Exchange(); err != nil {
		t.Fatal(err)
	}
	if err := p.Exchanged(); err != nil {
		t.Fatal(err)
	}
	l.holds('C', 'A')
	if err := p.Exchange(); !errors.Is(err, ErrNotProven) {
		t.Fatalf("exchanged twice: %v", err)
	}
	l.holds('C', 'A')
}

func TestPairNeedsTheWholeReadFirst(t *testing.T) {
	l := newTwoFiles(t)
	p, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Exchange(); !errors.Is(err, ErrNotProven) {
		t.Fatal(err)
	}
	l.holds('A', 'C')
}

// One byte outside the sampled windows, size and time kept: only the whole read
// sees it, on either file.
func TestPairRefusesAByteOutsideTheSamples(t *testing.T) {
	for _, which := range []string{"original", "copy"} {
		t.Run(which, func(t *testing.T) {
			l := newTwoFiles(t)
			at := l.origAt
			if which == "copy" {
				at = l.copyAt
			}
			flip(t, at, 2<<20)
			l.look()
			p, err := l.open()
			if err != nil {
				t.Fatalf("the samples were meant to miss it: %v", err)
			}
			if err := p.Prove(context.Background()); !errors.Is(err, ErrNotProven) || !strings.Contains(err.Error(), which) {
				t.Fatal(err)
			}
			if err := p.Exchange(); err == nil {
				t.Fatal("exchanged")
			}
			l.holds('A', 'C')
		})
	}
}

// What a glance can tell is refused before any whole read.
func TestPairPrefilter(t *testing.T) {
	for name, c := range map[string]struct {
		change func(l *twoFiles)
		want   error
	}{
		"no hash of the original": {func(l *twoFiles) { l.orig.Journaled.FullHash = "" }, ErrMismatch},
		"no hash of the copy":     {func(l *twoFiles) { l.cp.Journaled.FullHash = "" }, ErrMismatch},
		"a hash that is none":     {func(l *twoFiles) { l.orig.Journaled.FullHash = strings.Repeat("z", 64) }, ErrMismatch},
		"no token journaled":      {func(l *twoFiles) { l.cp.Journaled.Token = "" }, ErrMismatch},
		"another token":           {func(l *twoFiles) { l.cp.Journaled.Token = strings.Repeat("ab", 16) }, ErrNotProven},
		"token gone": {func(l *twoFiles) {
			if err := syscall.Removexattr(l.copyAt, TokenAttr); err != nil {
				l.t.Fatal(err)
			}
			l.look()
		}, ErrNotProven},
		"another time":           {func(l *twoFiles) { l.orig.Journaled.MTimeNanos++ }, ErrNotProven},
		"another size":           {func(l *twoFiles) { l.cp.Journaled.Size++ }, ErrNotProven},
		"another sample":         {func(l *twoFiles) { flip(l.t, l.origAt, 0); l.look() }, ErrNotProven},
		"no sample journaled":    {func(l *twoFiles) { l.orig.Journaled.SampleHash = "" }, ErrNotProven},
		"changed since the look": {func(l *twoFiles) { l.orig.Live.Inode++ }, ErrUnsettled},
		"one name":               {func(l *twoFiles) { l.cp.Base = l.orig.Base }, ErrMismatch},
		"another folder":         {func(l *twoFiles) { l.id.Inode++ }, ErrMismatch},
		"a symlink": {func(l *twoFiles) {
			if err := errors.Join(os.Rename(l.origAt, l.origAt+".x"), os.Symlink(l.origAt+".x", l.origAt)); err != nil {
				l.t.Fatal(err)
			}
		}, ErrMismatch},
		"a FIFO": {func(l *twoFiles) {
			if err := errors.Join(os.Remove(l.copyAt), syscall.Mkfifo(l.copyAt, 0o644)); err != nil {
				l.t.Fatal(err)
			}
		}, ErrMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			l := newTwoFiles(t)
			c.change(l)
			if _, err := l.open(); !errors.Is(err, c.want) || l.whole != 0 {
				t.Fatalf("%v, %d whole reads", err, l.whole)
			}
		})
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

func TestPairReadThatDoesNotEndWell(t *testing.T) {
	for name, c := range map[string]struct {
		read func(cancel func(), f *os.File) io.Reader
		want error
	}{
		"short": {func(_ func(), f *os.File) io.Reader { return io.LimitReader(f, pairBytes-1) }, ErrNotProven},
		"I/O error": {func(_ func(), f *os.File) io.Reader {
			return io.MultiReader(io.LimitReader(f, 3<<20), readerFunc(func([]byte) (int, error) { return 0, syscall.EIO }))
		}, syscall.EIO},
		"stopped": {func(cancel func(), f *os.File) io.Reader {
			return readerFunc(func(b []byte) (int, error) { cancel(); return f.Read(b) })
		}, context.Canceled},
	} {
		for _, second := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/original", true: "/copy"}[second], func(t *testing.T) {
				l := newTwoFiles(t)
				p, err := l.open()
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				pairReader = func(f *os.File) io.Reader {
					if (filepath.Base(f.Name()) == l.cp.Base) != second {
						return f
					}
					return c.read(cancel, f)
				}
				err = p.Prove(ctx)
				if !errors.Is(err, c.want) {
					t.Fatal(err)
				}
				if name == "short" && !strings.Contains(err.Error(), "of its") {
					t.Fatalf("not told by its length: %v", err)
				}
				if c.want == syscall.EIO && !errors.Is(p.Prove(ctx), ErrNotProven) {
					t.Fatal("a read error is not told as a lasting one")
				}
				if err := p.Exchange(); err == nil {
					t.Fatal("exchanged")
				}
				l.holds('A', 'C')
			})
		}
	}
}

// A rewrite that puts size and time back is told by the change time: of the file
// being read, of the first while the second is read, and after both.
func TestPairMutatedWhileItIsProven(t *testing.T) {
	for name, c := range map[string]struct {
		step string // "" = during the read of file
		file int
	}{
		"original during its read":        {"", pairOriginal},
		"copy during its read":            {"", pairCopy},
		"original while the copy is read": {"between", pairOriginal},
		"copy before its read":            {"between", pairCopy},
		"original after both":             {"read", pairOriginal},
		"copy after both":                 {"read", pairCopy},
	} {
		t.Run(name, func(t *testing.T) {
			l := newTwoFiles(t)
			at := []string{l.origAt, l.copyAt}[c.file]
			p, err := l.open()
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond) // past the kernel's timestamp step
			done := false
			change := func() {
				if !done {
					done = true
					flip(t, at, 2<<20)
				}
			}
			if c.step != "" {
				pairStep = func(s string) {
					if s == c.step {
						change()
					}
				}
			} else {
				pairReader = func(f *os.File) io.Reader {
					if filepath.Base(f.Name()) != filepath.Base(at) {
						return f
					}
					// The byte is changed once it was read, so the sum is right.
					return readerFunc(func(b []byte) (int, error) {
						n, err := f.Read(b)
						if pos, _ := f.Seek(0, io.SeekCurrent); pos > 2<<20 {
							change()
						}
						return n, err
					})
				}
			}
			if err := p.Prove(context.Background()); !errors.Is(err, ErrUnsettled) || !done {
				t.Fatalf("%v (changed %v)", err, done)
			}
			if err := p.Exchange(); err == nil {
				t.Fatal("exchanged")
			}
			l.holds('A', 'C')
		})
	}
}

// After the proof and before the exchange: nothing is renamed.
func TestPairChangedBeforeTheExchange(t *testing.T) {
	importB := func(l *twoFiles, p string) {
		if err := errors.Join(os.WriteFile(p+".b", bytes.Repeat([]byte{'B'}, pairBytes), 0o644), os.Rename(p+".b", p)); err != nil {
			l.t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		change       func(l *twoFiles)
		atOrig, atCp byte
	}{
		"another film at the library name": {func(l *twoFiles) { importB(l, l.origAt) }, 'B', 'C'},
		"another file at the copy's name":  {func(l *twoFiles) { importB(l, l.copyAt) }, 'A', 'B'},
		"the original rewritten":           {func(l *twoFiles) { flip(l.t, l.origAt, 2<<20) }, 'A', 'C'},
		"the copy rewritten":               {func(l *twoFiles) { flip(l.t, l.copyAt, 2<<20) }, 'A', 'C'},
	} {
		t.Run(name, func(t *testing.T) {
			l := newTwoFiles(t)
			p := l.proven()
			time.Sleep(20 * time.Millisecond)
			c.change(l)
			if err := p.Exchange(); !errors.Is(err, ErrUnsettled) {
				t.Fatal(err)
			}
			l.holds(c.atOrig, c.atCp)
		})
	}
	// The name alone, after both open files were found unchanged.
	for _, which := range []string{"original", "copy"} {
		t.Run("only the name of the "+which, func(t *testing.T) {
			l := newTwoFiles(t)
			p := l.proven()
			pairStep = func(s string) {
				if s == "still" {
					importB(l, map[string]string{"original": l.origAt, "copy": l.copyAt}[which])
				}
			}
			if err := p.Exchange(); !errors.Is(err, ErrUnsettled) || !strings.Contains(err.Error(), "the name") {
				t.Fatal(err)
			}
			if which == "original" {
				l.holds('B', 'C')
			} else {
				l.holds('A', 'B')
			}
		})
	}
	t.Run("another folder at the path", func(t *testing.T) {
		l := newTwoFiles(t)
		p := l.proven()
		moved := l.dir + ".moved"
		if err := errors.Join(os.Rename(l.dir, moved), os.Mkdir(l.dir, 0o755)); err != nil {
			t.Fatal(err)
		}
		if err := p.Exchange(); !errors.Is(err, ErrUnsettled) {
			t.Fatal(err)
		}
		l.origAt, l.copyAt = filepath.Join(moved, l.orig.Base), filepath.Join(moved, l.cp.Base)
		l.holds('A', 'C')
	})
}

// A name that changes hands between the last check and the exchange: the
// exchange runs, nothing is lost, and it is never said to be the right one.
func TestPairNameTakenAcrossTheExchange(t *testing.T) {
	for _, which := range []string{"original", "copy"} {
		t.Run(which, func(t *testing.T) {
			l := newTwoFiles(t)
			at := map[string]string{"original": l.origAt, "copy": l.copyAt}[which]
			p := l.proven()
			pairStep = func(s string) {
				if s == "checked" {
					if err := errors.Join(os.WriteFile(at+".b", bytes.Repeat([]byte{'B'}, pairBytes), 0o644), os.Rename(at, at+".was"), os.Rename(at+".b", at)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := p.Exchange(); err != nil {
				t.Fatal(err)
			}
			if err := p.Exchanged(); !errors.Is(err, ErrUnsettled) {
				t.Fatalf("certified: %v", err)
			}
			if which == "original" {
				l.holds('C', 'B')
			} else {
				l.holds('B', 'A')
			}
			if b, err := os.ReadFile(at + ".was"); err != nil || len(b) != pairBytes {
				t.Fatal("the file moved aside is gone")
			}
		})
	}
}
