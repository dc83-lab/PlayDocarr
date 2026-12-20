// Package agentview is the one projection of the service's answers that an
// agent sees. Every agent operation builds its response from these types, so
// the boundary is in one place: ids, enumerated codes, sizes, counts and
// dates go out; a media title only as untrusted_title and a media server's
// player name only as untrusted_player, both control-stripped and capped;
// a path of any kind, a track tag, subtitle text, a symptom's note and a
// media server's own reason sentence never do.
package agentview

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxUntrusted is the longest untrusted_title or untrusted_player, in runes.
const MaxUntrusted = 120

// ellipsis ends a value that was cut to MaxUntrusted.
const ellipsis = "…"

// Untrusted makes a string that came from media metadata safe to hand to an
// agent as data: invalid UTF-8, control characters, format characters (bidi
// overrides and isolates, zero-width joiners, tag characters, the byte-order
// mark), private-use and surrogate code points are removed; a run of any
// kind of space or line break becomes one plain space;
// the result is trimmed and capped at MaxUntrusted runes, the last one an
// ellipsis when it was cut. It does not make the text true — the field name
// says so to the agent.
func Untrusted(s string) string {
	var b strings.Builder
	b.Grow(min(len(s), MaxUntrusted*4))
	space := false
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == utf8.RuneError && size <= 1:
			continue
		case unicode.IsSpace(r) || unicode.In(r, unicode.Zl, unicode.Zp):
			space = b.Len() > 0
			continue
		case dropped(r):
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if utf8.RuneCountInString(out) <= MaxUntrusted {
		return out
	}
	n := 0
	for i := range out {
		if n == MaxUntrusted-1 {
			return strings.TrimRight(out[:i], " ") + ellipsis
		}
		n++
	}
	return out
}

// dropped: runes that carry no visible text of their own and can reorder,
// hide or smuggle text.
func dropped(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp) ||
		r == unicode.ReplacementChar
}

// Code passes a value that should be an enumerated code (a codec, a range
// type, a state the service or a media server names) and turns anything else
// into "other": a code is 1 to 64 ASCII letters, digits, '_', '-' or '.', and
// is returned in lower case.
func Code(s string) string {
	if s == "" {
		return ""
	}
	if len(s) > 64 {
		return Other
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return Other
		}
	}
	return strings.ToLower(s)
}

// Other is the code of anything the projection does not recognise.
const Other = "other"

// Language passes a track's language only when it is a plain language code
// (two or three letters, an optional region or script subtag), never free
// text a tag might carry; anything else is dropped.
func Language(s string) string {
	main, sub, has := strings.Cut(s, "-")
	if !letters(main, 2, 3) || has && !alnum(sub, 2, 8) {
		return ""
	}
	return strings.ToLower(s)
}

func letters(s string, lo, hi int) bool {
	if len(s) < lo || len(s) > hi {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i] | 0x20; c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

func alnum(s string, lo, hi int) bool {
	if len(s) < lo || len(s) > hi {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
