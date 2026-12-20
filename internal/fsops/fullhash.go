package fsops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
)

// hashBlock is how much HashStream reads at a time; a stop is seen between
// blocks.
const hashBlock = 1 << 20

// HashStream returns the hex SHA-256 (Identity.FullHash) of everything r
// yields, read in order to its end. A ctx that ends stops the read between
// blocks and returns ctx's error; any read error returns that error.
func HashStream(ctx context.Context, r io.Reader) (string, error) {
	h := sha256.New()
	buf := make([]byte, hashBlock)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := r.Read(buf)
		h.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}
