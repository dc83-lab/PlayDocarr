package fix

import (
	"context"
	"io"
	"os"
	"syscall"
)

// source is the original of a Job.HashOriginal job, watched from before the
// attempt's first read of it (docs/decisions/2026-12-23-later-replace-after-renumbering.md):
// its SHA-256 is worth something later only as that of the very bytes the copy
// was made from. So any change an fstat shows from the start until the hash is
// read, the change time included (a rewrite that put the modification time back
// moves it, and so does a link made or removed), leaves no hash. The fix goes on:
// without one a renumbered original is only never recognised.
type source struct {
	path  string
	start originalStamp
	logf  func(string, ...any)
}

// originalReader is what the whole read of an original reads; a test seam.
var originalReader = func(f *os.File) io.Reader { return f }

// watchSource is nil for a job that needs no hash, or whose original gives no
// stamp.
func (j Job) watchSource() *source {
	if !j.HashOriginal {
		return nil
	}
	s := &source{path: j.Original, logf: j.Logf}
	var err error
	if s.start, err = stampOf(j.Original); err != nil {
		s.void(err.Error())
		return nil
	}
	return s
}

func (s *source) void(why string) string {
	if s.logf != nil {
		s.logf("fix: %s: no SHA-256 of the original is kept (%s); should a reboot renumber its disk, the copy waits for a person", s.path, why)
	}
	return ""
}

// fullHash reads the original whole through one descriptor and returns its
// SHA-256, or "" when it cannot vouch for it. Only a stop is an error.
func (s *source) fullHash(ctx context.Context) (string, error) {
	if s == nil {
		return "", nil
	}
	f, err := os.OpenFile(s.path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return s.void(err.Error()), nil
	}
	defer f.Close()
	still := func() bool {
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			return false
		}
		now, err := stampOfInfo(fi)
		return err == nil && now == s.start
	}
	if !still() {
		return s.void("it changed while the copy was made"), nil
	}
	n := &countedReader{r: originalReader(f)}
	sum, err := hashStream(ctx, n)
	if cerr := ctx.Err(); cerr != nil {
		return "", cerr
	}
	switch at, serr := stampOf(s.path); {
	case err != nil:
		return s.void(err.Error()), nil
	case n.n != s.start.Size:
		return s.void("it could not be read to its end"), nil
	case !still(), serr != nil, at != s.start:
		return s.void("it changed while it was read"), nil
	}
	return sum, nil
}

type countedReader struct {
	r io.Reader
	n int64
}

func (c *countedReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
}
