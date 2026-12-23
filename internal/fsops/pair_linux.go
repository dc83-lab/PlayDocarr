//go:build linux

package fsops

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// Pair holds an original and its copy open, in their one folder, from the proof
// of what they are to the exchange of their names: the folder is opened once and
// each file once, and everything the exchange is decided on is read through
// those three descriptors. It is used by one goroutine and closed by its opener.
type Pair struct {
	pin    *PinnedDir // shares the folder's descriptor
	files  [2]*pairFile
	proven bool
}

const (
	pairOriginal = 0
	pairCopy     = 1
)

type pairFile struct {
	PairFile
	what  string
	f     *os.File
	stamp pairStamp
	id    Identity // read through f; FullHash once proven
}

// pairStamp is one fstat. The change time is what tells a rewrite that put the
// size and the modification time back.
type pairStamp struct {
	dev, ino            uint64
	size, mtime, change int64
}

func stampFile(f *os.File) (pairStamp, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return pairStamp{}, err
	}
	return pairStamp{dev: uint64(st.Dev), ino: uint64(st.Ino), size: st.Size, mtime: st.Mtim.Nano(), change: st.Ctim.Nano()}, nil
}

func (a pairStamp) differs(b pairStamp) string {
	var d []string
	for _, f := range []struct {
		name string
		same bool
	}{{"device", a.dev == b.dev}, {"inode", a.ino == b.ino}, {"size", a.size == b.size},
		{"modification time", a.mtime == b.mtime}, {"change time", a.change == b.change}} {
		if !f.same {
			d = append(d, f.name)
		}
	}
	return strings.Join(d, ", ")
}

// Test seams: pairStep runs at the named points, pairReader is what a whole
// read reads.
var (
	pairStep   = func(string) {}
	pairReader = func(f *os.File) io.Reader { return f }
)

// OpenPair opens the folder dir, which must be the folder id on a plain
// filesystem (a pool is entered through the disk that holds both files), and in
// it the two files, never through a symlink, each a regular file that is its
// Live and, but for its numbers, its Journaled. It reads no file whole. An error
// that wraps ErrUnsettled or ErrMismatch means a name holds something else.
func OpenPair(dir string, id DirIdentity, original, cp PairFile) (*Pair, error) {
	if why := PairEvidence(original.Journaled, cp.Journaled); why != "" {
		return nil, mismatch(dir, "%s", why)
	}
	if original.Base == cp.Base {
		return nil, mismatch(dir, "the original and the copy are given as one name")
	}
	k, fstype, err := MountKind(dir)
	if err != nil {
		return nil, mismatch(dir, "the filesystem type is unknown (%v)", err)
	}
	if k != UnionNone {
		return nil, mismatch(dir, "two renumbered files are proven only on one disk, not on %s (%s)", fstype, k)
	}
	dfd, err := openRecordedDir(dir, id)
	if err != nil {
		return nil, err
	}
	p := &Pair{pin: &PinnedDir{dir: dir, id: id, fd: dfd}}
	for i, pf := range []PairFile{original, cp} {
		q := &pairFile{PairFile: pf, what: []string{"the original", "the copy"}[i]}
		if err := q.open(dfd, dir); err != nil {
			p.Close()
			return nil, err
		}
		p.files[i] = q
	}
	return p, nil
}

func (q *pairFile) open(dfd int, dir string) (err error) {
	if why := validKeepBase(q.Base); q.Base == "" || why != "" {
		return mismatch(q.Base, "%s", "not a name inside a folder")
	}
	if q.f, err = openOwned(dfd, dir, q.Base); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			q.f.Close()
		}
	}()
	if q.stamp, err = stampFile(q.f); err != nil {
		return fmt.Errorf("fstat %s in %s: %w", q.Base, dir, err)
	}
	if q.id, err = identifyFile(q.f); err != nil {
		return fmt.Errorf("identify %s in %s: %w", q.Base, dir, err)
	}
	if !q.id.Same(q.Live) {
		return fmt.Errorf("%w: %s %s is not the file read before (%s)", ErrUnsettled, q.what, q.Base, identityDiff(q.id, q.Live))
	}
	if why := RenumberedWhy(q.Journaled, q.id); why != "" {
		return fmt.Errorf("%w: %s %s: %s", ErrNotProven, q.what, q.Base, why)
	}
	return nil
}

// Prove reads both files whole, one after the other, and compares each with its
// journaled SHA-256. Neither may change in anything an fstat shows from before
// the first read until after the last. A ctx that ends stops the read between
// blocks and returns ctx's error.
func (p *Pair) Prove(ctx context.Context) error {
	p.proven = false
	for i, q := range p.files {
		if err := q.hash(ctx); err != nil {
			return err
		}
		if i == pairOriginal {
			pairStep("between")
		}
	}
	pairStep("read")
	for _, q := range p.files {
		if err := q.still(); err != nil {
			return err
		}
	}
	p.proven = true
	return nil
}

func (q *pairFile) hash(ctx context.Context) error {
	if err := q.still(); err != nil {
		return err
	}
	if _, err := q.f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("%w: reading %s %s whole: %w", ErrNotProven, q.what, q.Base, err)
	}
	n := &countReader{r: pairReader(q.f)}
	sum, err := HashStream(ctx, n)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("%w: reading %s %s whole: %w", ErrNotProven, q.what, q.Base, err)
	}
	if err := q.still(); err != nil {
		return err
	}
	if n.n != q.stamp.size {
		return fmt.Errorf("%w: %s %s gave %d of its %d bytes", ErrNotProven, q.what, q.Base, n.n, q.stamp.size)
	}
	if sum != q.Journaled.FullHash {
		return fmt.Errorf("%w: %s %s was read whole and its SHA-256 is not the journaled one", ErrNotProven, q.what, q.Base)
	}
	q.id.FullHash = sum
	return nil
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
}

// still: the open file is as it was when it was opened, the copy's token too.
func (q *pairFile) still() error {
	now, err := stampFile(q.f)
	if err != nil {
		return fmt.Errorf("%w: fstat of %s %s: %w", ErrUnsettled, q.what, q.Base, err)
	}
	if d := q.stamp.differs(now); d != "" {
		return fmt.Errorf("%w: %s %s (%s)", ErrUnsettled, q.what, q.Base, d)
	}
	if q.Journaled.Token != "" && readToken(int(q.f.Fd())) != q.Journaled.Token {
		return fmt.Errorf("%w: %s %s lost its provenance token", ErrUnsettled, q.what, q.Base)
	}
	return nil
}

// Original and Copy are the two files as proven: the numbers they have now,
// with the full SHA-256 read.
func (p *Pair) Original() Identity { return p.files[pairOriginal].id }
func (p *Pair) Copy() Identity     { return p.files[pairCopy].id }

// Pin is the pair's folder; it is good until Close.
func (p *Pair) Pin() *PinnedDir { return p.pin }

// Exchange exchanges the two names (RENAME_EXCHANGE, through the pair's own
// folder descriptor). Right before it, the folder's path still leads to the open
// folder, both open files are as they were proven, and each name, read without
// following a symlink, is its open file. When any of this fails, or Prove did not
// pass, it renames nothing. It exchanges once.
func (p *Pair) Exchange() error {
	if !p.proven {
		return fmt.Errorf("%w: the two files were not read whole", ErrNotProven)
	}
	p.proven = false
	if err := p.pin.Recheck(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsettled, err)
	}
	for _, q := range p.files {
		if err := q.still(); err != nil {
			return err
		}
	}
	pairStep("still")
	for _, q := range p.files {
		if err := p.names(q.Base, q); err != nil {
			return err
		}
	}
	pairStep("checked")
	err := exchangeAt(p.pin.fd, p.files[pairCopy].Base, p.files[pairOriginal].Base)
	return classify("exchange", err)
}

// names: the name base is the open file q.
func (p *Pair) names(base string, q *pairFile) error {
	at, regular, err := statName(p.pin.fd, base)
	switch {
	case err != nil:
		return fmt.Errorf("%w: lstat %s: %w", ErrUnsettled, base, err)
	case !regular:
		return fmt.Errorf("%w: %s is not a regular file any more", ErrUnsettled, base)
	}
	if d := sameStat(q.id, at); d != "" {
		return fmt.Errorf("%w: the name %s is not %s that was read (%s)", ErrUnsettled, base, q.what, d)
	}
	return nil
}

// Exchanged says whether, after Exchange, each name is the other's open file
// and both files still have their size and modification time (the exchange
// itself moves the change time). An error means it is not known what the
// exchange put where.
func (p *Pair) Exchanged() error {
	for _, q := range p.files {
		now, err := stampFile(q.f)
		if err != nil {
			return fmt.Errorf("%w: fstat of %s: %w", ErrUnsettled, q.what, err)
		}
		now.change = q.stamp.change
		if d := q.stamp.differs(now); d != "" {
			return fmt.Errorf("%w: %s (%s)", ErrUnsettled, q.what, d)
		}
	}
	if err := p.names(p.files[pairOriginal].Base, p.files[pairCopy]); err != nil {
		return err
	}
	return p.names(p.files[pairCopy].Base, p.files[pairOriginal])
}

// Close lets both files and the folder go; a second call does nothing.
func (p *Pair) Close() error {
	p.proven = false
	for _, q := range p.files {
		if q != nil {
			q.f.Close() // read only: nothing to lose
		}
	}
	return p.pin.Close()
}

func exchangeAt(dfd int, a, b string) error {
	x, err := syscall.BytePtrFromString(a)
	if err != nil {
		return err
	}
	y, err := syscall.BytePtrFromString(b)
	if err != nil {
		return err
	}
	if _, _, e := syscall.Syscall6(sysRenameat2, uintptr(dfd), uintptr(unsafe.Pointer(x)),
		uintptr(dfd), uintptr(unsafe.Pointer(y)), renameExchange, 0); e != 0 {
		return e
	}
	return nil
}
