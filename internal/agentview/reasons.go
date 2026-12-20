package agentview

import (
	"strings"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// reasonCodes maps a media server's reason for not playing a file directly to
// an enumerated code. Both forms the service holds are keys, folded by fold:
// the server's own name (Jellyfin and Emby: "VideoRangeTypeNotSupported") and
// the plain words a report shows for it ("HDR type not supported"). The code
// is the server name in snake case: video_range_type_not_supported.
var reasonCodes = func() map[string]string {
	m := map[string]string{}
	for name, words := range diagnose.ReasonNames() {
		code := snake(name)
		m[fold(name)] = code
		m[fold(words)] = code
	}
	return m
}()

// ReasonCode maps one reason, as a media server or a report gave it, to its
// code; a reason it does not know — a sentence a server wrote, a new name —
// becomes "other", never the text itself.
func ReasonCode(reason string) string {
	if c, ok := reasonCodes[fold(reason)]; ok {
		return c
	}
	return Other
}

// ReasonCodes maps a list of reasons, keeping the first of each code.
func ReasonCodes(reasons []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range reasons {
		c := ReasonCode(r)
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// KnownReasonCodes lists every code ReasonCode can return, "other" included,
// for schemas and tests.
func KnownReasonCodes() []string {
	seen := map[string]bool{Other: true}
	out := []string{Other}
	for _, c := range reasonCodes {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// fold keeps letters and digits in lower case, so "VideoCodecNotSupported",
// "video_codec_not_supported" and "Video codec not supported" meet.
func fold(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// snake turns a CamelCase name into snake_case.
func snake(name string) string {
	var b strings.Builder
	for i, r := range name {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}
