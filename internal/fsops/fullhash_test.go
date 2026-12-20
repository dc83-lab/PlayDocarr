package fsops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

func TestHashStreamIsTheSHA256OfEveryByte(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), hashBlock/8+3) // more than one block, not a multiple of it
	sum := sha256.Sum256(data)
	got, err := HashStream(context.Background(), bytes.NewReader(data))
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("got %q %v, want %x", got, err, sum)
	}
	empty := sha256.Sum256(nil)
	if got, err := HashStream(context.Background(), bytes.NewReader(nil)); err != nil || got != hex.EncodeToString(empty[:]) {
		t.Fatalf("empty: %q %v", got, err)
	}
}

type failAfter struct {
	r   io.Reader
	err error
}

func (f *failAfter) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, f.err
	}
	return n, err
}

func TestHashStreamReturnsAReadErrorAndAStop(t *testing.T) {
	bad := errors.New("input/output error")
	if got, err := HashStream(context.Background(), &failAfter{bytes.NewReader([]byte("abc")), bad}); !errors.Is(err, bad) || got != "" {
		t.Fatalf("read error: %q %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := HashStream(ctx, bytes.NewReader([]byte("abc"))); !errors.Is(err, context.Canceled) || got != "" {
		t.Fatalf("stopped: %q %v", got, err)
	}
}
