package fsops

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// The provenance token (docs/decisions/2026-12-16-file-identity-across-reboots.md).
//
// Every copy the service makes gets 32 random bytes in the extended attribute
// TokenAttr when its partial is claimed, read back through the same
// descriptor. The attribute stays on the file (one inode) through the
// muxer's write, the publish and an undo, and is read into Identity.Token
// whenever the file is identified, so the journaled NewFile carries it. A
// rebind then requires the live attribute to equal a journaled non-empty
// token: a renumbered file is recognised only when the very bytes the
// service wrote are still on it. An empty journaled token (copies made
// before, roots without extended attributes) adds no check.
//
// The token is evidence of provenance, not a secret and not a proof against a
// process that copies files with their attributes.

// TokenAttr is the extended attribute that carries a copy's token.
const TokenAttr = "user.dpd.token"

// tokenBytes is the token's length on disk; the journal holds it as hex.
const tokenBytes = 32

// ErrTokenReadBack means the token was written but reading it back did not
// return the same bytes; the claim goes on without a token.
var ErrTokenReadBack = errors.New("fsops: the provenance token did not read back as written")

// tokenRand is the token's source of randomness; a test seam.
var tokenRand io.Reader = rand.Reader

// writeToken makes a fresh token, stores it with set, reads it back with get
// and returns its hex. Any error, or bytes that read back differently,
// returns "" and the error: the caller goes on without a token.
func writeToken(set func([]byte) error, get func() ([]byte, error)) (string, error) {
	tok := make([]byte, tokenBytes)
	if _, err := io.ReadFull(tokenRand, tok); err != nil {
		return "", fmt.Errorf("fsops: provenance token: %w", err)
	}
	if err := set(tok); err != nil {
		return "", err
	}
	back, err := get()
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrTokenReadBack, err)
	}
	if !bytes.Equal(back, tok) {
		return "", ErrTokenReadBack
	}
	return hex.EncodeToString(tok), nil
}

// tokenOf turns an attribute value read from a file into Identity.Token: its
// hex, or "" when there is none. A value of the wrong length is kept as read,
// so that it can never equal a journaled token.
func tokenOf(v []byte, err error) string {
	if err != nil || len(v) == 0 {
		return ""
	}
	return hex.EncodeToString(v)
}

// tokenCheck is the rebind's provenance rule: a journaled non-empty token
// must equal the live one. It returns why not, or "".
func tokenCheck(journaled, live string) string {
	switch {
	case journaled == "":
		return ""
	case live == "":
		return "the file carries no provenance token (" + TokenAttr + "), the journal holds one"
	case live != journaled:
		return "the file's provenance token (" + TokenAttr + ") is not the journaled one"
	}
	return ""
}
