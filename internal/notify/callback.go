package notify

import (
	"errors"
	"strings"
)

// MaxCallbackData is Telegram's limit on callback_data.
const MaxCallbackData = 64

// minOpaqueID keeps ids long enough that guessing one is hopeless.
const minOpaqueID = 16

// ErrBadCallback is returned for callback data this package did not make.
var ErrBadCallback = errors.New("notify: invalid callback data")

// EncodeCallback returns "v1:<verb>:<id>". The id must be base64url
// characters (as NewOpaqueID makes) — so never a path — and the whole
// string at most 64 bytes.
func EncodeCallback(verb Verb, id string) (string, error) {
	if !verb.valid() || !validOpaqueID(id) {
		return "", ErrBadCallback
	}
	s := "v1:" + string(verb) + ":" + id
	if len(s) > MaxCallbackData {
		return "", ErrBadCallback
	}
	return s, nil
}

// ParseCallback is the inverse of EncodeCallback; anything else is
// ErrBadCallback.
func ParseCallback(data string) (Verb, string, error) {
	if len(data) > MaxCallbackData {
		return "", "", ErrBadCallback
	}
	parts := strings.Split(data, ":")
	if len(parts) != 3 || parts[0] != "v1" {
		return "", "", ErrBadCallback
	}
	verb := Verb(parts[1])
	if !verb.valid() || !validOpaqueID(parts[2]) {
		return "", "", ErrBadCallback
	}
	return verb, parts[2], nil
}

func validOpaqueID(id string) bool {
	if len(id) < minOpaqueID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
