package server

import (
	"net"
	"net/netip"
	"regexp"
	"sort"
	"strings"
)

// redactionNote is what a diagnostics document says about the free text it
// carries: which kinds of value were replaced, and with what.
const redactionNote = "Free text in this document was redacted before it was written: absolute paths " +
	"became <path>, IP addresses <ip>, URLs scheme://<host>, the media server's host name <host>, " +
	"any configured secret or stored token <secret>, and the title of a film the service worked on " +
	"or a device name given by the user <title>. Library paths, device names given by the user, " +
	"URLs and keys are never included."

// minSecretLen is the shortest secret value redact replaces. A one- or
// two-character "secret" would shred every sentence it occurs in, and is no
// secret anyone could lean on.
const minSecretLen = 4

var (
	// urlText is a URL with a scheme. Quotes and angle brackets end it, so a
	// URL quoted in a Go error ("Get \"http://…\": ") stops at its quote.
	urlText = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>` + "`" + `]*`)
	// ipv4Text and ipv6Text find address candidates; each is confirmed with
	// netip before it is replaced, so times ("12:30:45"), MAC addresses and
	// version strings stay as they are.
	ipv4Text = regexp.MustCompile(`(?:\d{1,3}\.){3}\d{1,3}`)
	ipv6Text = regexp.MustCompile(`(?:[0-9A-Fa-f]{0,4}:){2,7}(?:(?:\d{1,3}\.){3}\d{1,3}|[0-9A-Fa-f]{1,4})?(?:%[0-9A-Za-z_.-]+)?`)
	// fileExt is a file extension ending a path segment: ".mkv", ".m2ts".
	// It starts with a letter, so "2.5 hours" and "Vol.1" are not one.
	fileExt = regexp.MustCompile(`(\.[A-Za-z][A-Za-z0-9]{1,4})(?:$|[\s)\],])`)
	// endsWithExt says a stretch of text ends in a file name.
	endsWithExt = regexp.MustCompile(`\.[A-Za-z][A-Za-z0-9]{1,4}$`)
)

// redact removes what a stranger must never read from a line of free text
// (a fix's failure reason, an analysis error, a journal note) before it goes
// into a diagnostics document:
//   - any value in secrets that occurs verbatim → <secret>
//   - URLs → scheme://<host>
//   - absolute paths, Unix (/…) or Windows (X:\…, \\server\share…) → <path>
//   - IPv4 and IPv6 literals → <ip>
//   - each name in hosts (the media server's host name) → <host>
//
// Text with nothing to redact comes back byte-identical.
//
// A path opened by a quote runs to the last matching quote on its line. An
// unquoted path runs from its first separator up to a double quote, a
// backtick, an angle bracket, a line end or the end of the text — an
// apostrophe is part of a name ("The Painters' Club", "L'Été"); ", ", ": " and
// "; " end it too unless what follows still looks
// like part of a path (it holds a separator or ends in a file extension), so a
// title such as "Film: The Sequel (2003).mkv" goes whole. Spaces and brackets
// do not end a path — titles have both. When the last path segment carries a
// file extension the path ends there and the words after it stay; when it has
// none, the rest of the stretch goes with it, because a directory name with
// spaces cannot be told apart from the sentence that follows. Privacy wins
// over a readable reason.
func redact(text string, secrets []string, hosts []string) string {
	if text == "" {
		return text
	}
	text = redactSecrets(text, secrets)
	text = redactURLs(text)
	text = redactPaths(text)
	text = redactIPs(text)
	text = redactHosts(text, hosts)
	return text
}

// redactSecrets replaces every verbatim occurrence of a secret, longest
// first, in one pass, so a placeholder is never matched again.
func redactSecrets(text string, secrets []string) string {
	return replaceVerbatim(text, secrets, "<secret>")
}

// replaceVerbatim replaces every verbatim occurrence of a value of
// minSecretLen or more with placeholder, longest first, in one pass.
func replaceVerbatim(text string, values []string, placeholder string) string {
	var keep []string
	seen := map[string]bool{}
	for _, s := range values {
		if len(s) >= minSecretLen && !seen[s] && strings.Contains(text, s) {
			seen[s] = true
			keep = append(keep, s)
		}
	}
	if len(keep) == 0 {
		return text
	}
	sort.Slice(keep, func(i, j int) bool { return len(keep[i]) > len(keep[j]) })
	pairs := make([]string, 0, 2*len(keep))
	for _, s := range keep {
		pairs = append(pairs, s, placeholder)
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// redactURLs keeps a URL's scheme and drops the rest. Punctuation that ends a
// sentence after a URL stays in the text.
func redactURLs(text string) string {
	locs := urlText.FindAllStringIndex(text, -1)
	if locs == nil {
		return text
	}
	var b strings.Builder
	last := 0
	for _, l := range locs {
		start, end := l[0], l[1]
		for end > start && strings.IndexByte(".,;:)]}!?", text[end-1]) >= 0 {
			end--
		}
		scheme := text[start : strings.Index(text[start:], "://")+start]
		b.WriteString(text[last:start])
		b.WriteString(scheme)
		b.WriteString("://<host>")
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

// redactPaths replaces absolute Unix and Windows paths.
func redactPaths(text string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(text); {
		n := pathStartLen(text, i)
		if n == 0 {
			i++
			continue
		}
		end := quotedPathEnd(text, i)
		if end < 0 {
			end = pathEnd(text, i, n)
		}
		b.WriteString(text[last:i])
		b.WriteString("<path>")
		last, i = end, end
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// pathStartLen says whether an absolute path begins at text[i], and if so how
// many bytes its root takes ("/" = 1, "C:\" = 3, "\\" = 2); 0 when none does.
// A path begins at the start of the text or after a space, quote, bracket, ":" (as in "file:/…") or
// "=", so "and/or", "N/A", "16/9" and the "//" of a URL are left alone.
func pathStartLen(text string, i int) int {
	if i > 0 && !isPathLead(text[i-1]) {
		return 0
	}
	rest := text[i:]
	switch {
	case len(rest) >= 2 && rest[0] == '/' && rest[1] != '/' && !isSpaceByte(rest[1]) && rest[1] != '<':
		return 1
	case len(rest) >= 4 && isLetter(rest[0]) && rest[1] == ':' && (rest[2] == '\\' || rest[2] == '/') &&
		!isSpaceByte(rest[3]):
		return 3
	case len(rest) >= 3 && rest[0] == '\\' && rest[1] == '\\' && isWordByte(rest[2]):
		return 2
	}
	return 0
}

// quotedPathEnd: a path that opens right after a quote runs to the last
// matching quote on its line, so a quote inside a name ("The Ladies' Man",
// "L'Équipe", "Rock 'n' Roll") does not end it; -1 when the path is not
// quoted or its quote is not closed on the line. Two quoted paths on one line
// are redacted as one stretch: privacy wins over a readable reason.
func quotedPathEnd(text string, i int) int {
	if i == 0 || (text[i-1] != '\'' && text[i-1] != '"') {
		return -1
	}
	line := text[i:]
	if k := strings.IndexAny(line, "\r\n"); k >= 0 {
		line = line[:k]
	}
	k := strings.LastIndexByte(line, text[i-1])
	if k <= 0 {
		return -1
	}
	return i + k
}

// pathEnd finds where the path whose root is text[start:start+rootLen] ends.
func pathEnd(text string, start, rootLen int) int {
	stop := stretchEnd(text, start+rootLen)
	run := text[start:stop]
	lastSep := strings.LastIndexAny(run, `/\`)
	tail := run[lastSep+1:]
	if m := fileExt.FindAllStringSubmatchIndex(tail, -1); m != nil {
		return start + lastSep + 1 + m[len(m)-1][3]
	}
	return stop
}

// stretchEnd returns the end of the stretch of text a path starting at i may
// cover. A double quote, backtick, angle bracket, line end, the end of the
// text or the start of another absolute path after a space ends it; an
// apostrophe does not. Within that, ", ", ": " and
// "; " split it into pieces; the stretch runs to the end of the last piece
// that still looks like path (it holds a separator or ends in a file
// extension), or to the end of the first piece when no later one does.
func stretchEnd(text string, i int) int {
	end := i
	for end < len(text) && !isHardStop(text[end]) &&
		!(isSpaceByte(text[end]) && end+1 < len(text) && pathStartLen(text, end+1) > 0) {
		end++
	}
	stop := -1
	for k := i; ; {
		j := k
		for j < end && !isSoftStop(text, j) {
			j++
		}
		if stop < 0 {
			stop = j
		} else if piece := strings.TrimRight(text[k:j], " "); strings.ContainsAny(piece, `/\`) ||
			endsWithExt.MatchString(piece) {
			stop = j
		}
		if j >= end {
			return stop
		}
		k = j + 2
	}
}

func isHardStop(c byte) bool {
	return c == '"' || c == '`' || c == '\n' || c == '\r' || c == '<' || c == '>'
}

func isSoftStop(text string, i int) bool {
	return i+1 < len(text) && (text[i] == ',' || text[i] == ':' || text[i] == ';') && text[i+1] == ' '
}

// redactIPs replaces IPv6 then IPv4 literals that parse as addresses and are
// not part of a longer word or number.
func redactIPs(text string) string {
	text = replaceConfirmed(text, ipv6Text, func(s string) bool {
		if strings.Count(s, ":") < 2 {
			return false
		}
		_, err := netip.ParseAddr(s)
		return err == nil
	}, func(c byte) bool { return isWordByte(c) || c == ':' || c == '.' })
	text = replaceConfirmed(text, ipv4Text, func(s string) bool {
		a, err := netip.ParseAddr(s)
		return err == nil && a.Is4()
	}, func(c byte) bool { return isDigit(c) || c == '.' || isLetter(c) })
	return text
}

// replaceConfirmed replaces each match of re that ok accepts and that no
// glue byte touches on either side with "<ip>". A trailing "." before a non
// digit (the end of a sentence) is not glue.
func replaceConfirmed(text string, re *regexp.Regexp, ok func(string) bool, glue func(byte) bool) string {
	locs := re.FindAllStringIndex(text, -1)
	if locs == nil {
		return text
	}
	var b strings.Builder
	last, changed := 0, false
	for _, l := range locs {
		start, end := l[0], l[1]
		if start > 0 && glue(text[start-1]) {
			continue
		}
		if end < len(text) && glue(text[end]) &&
			(text[end] != '.' || (end+1 < len(text) && isDigit(text[end+1]))) {
			continue
		}
		if !ok(text[start:end]) {
			continue
		}
		b.WriteString(text[last:start])
		b.WriteString("<ip>")
		last, changed = end, true
	}
	if !changed {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// redactHosts replaces each host name, any case, where it stands as a name of
// its own (not inside a longer word or a placeholder).
func redactHosts(text string, hosts []string) string {
	for _, h := range hosts {
		h = bareHost(h)
		if h == "" {
			continue
		}
		re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(h))
		var b strings.Builder
		last := 0
		for _, l := range re.FindAllStringIndex(text, -1) {
			start, end := l[0], l[1]
			if start > 0 && (isHostByte(text[start-1]) || text[start-1] == '<') {
				continue
			}
			if end < len(text) && (isHostByte(text[end]) || text[end] == '>') {
				continue
			}
			b.WriteString(text[last:start])
			b.WriteString("<host>")
			last = end
		}
		if last > 0 {
			b.WriteString(text[last:])
			text = b.String()
		}
	}
	return text
}

// bareHost strips a port and IPv6 brackets from a configured host.
func bareHost(h string) string {
	h = strings.TrimSpace(h)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.Trim(h, "[]")
}

func isPathLead(c byte) bool {
	return isSpaceByte(c) || c == '"' || c == '\'' || c == '`' || c == '(' || c == '[' || c == '=' || c == ',' ||
		c == ':' // "file:/…", the form every ffmpeg and ffprobe call names its input in
}

func isSpaceByte(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
func isLetter(c byte) bool    { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool     { return c >= '0' && c <= '9' }
func isWordByte(c byte) bool  { return isLetter(c) || isDigit(c) || c == '_' }
func isHostByte(c byte) bool  { return isWordByte(c) || c == '-' }
