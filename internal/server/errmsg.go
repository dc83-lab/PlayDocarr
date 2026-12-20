package server

import (
	"net/http"
	"regexp"
	"strings"
)

// codePrefixes are the "word: " prefixes Go errors in this module start
// with: every package name, and the few component names some packages use
// for their own errors (fixqueue's "fixes:" and "journal:", the tools'
// "mux:", "remux:" and "framehash:", database/sql's "sql:"). A person reading
// an error answer learns nothing from them; the log keeps them.
// errmsg_test.go checks that every package under internal/ is listed.
var codePrefixes = map[string]bool{
	"agentview": true, "analysis": true, "arr": true, "avc": true, "diagnose": true, "dovi": true, "emby": true,
	"fix": true, "fixqueue": true, "fsops": true, "grouping": true, "hevc": true, "jellyfin": true,
	"lane": true, "libpath": true, "livetest": true, "mediaserver": true, "notify": true, "placement": true, "plans": true,
	"players": true, "plex": true, "profilereport": true, "purge": true, "qbit": true, "seeding": true, "server": true, "share": true, "store": true,
	"swap": true, "tools": true, "verify": true, "words": true, "work": true,
	"fixes": true, "journal": true, "mux": true, "remux": true, "framehash": true, "notifier": true, "sql": true,
}

// transportText finds the start of what Go's HTTP client and network stack
// write about a failed connection: `Get "http://host:8096/…": `, `dial tcp
// 10.0.0.2:8096`, `lookup host on 127.0.0.11:53`, `tls: …`, `x509: …`. It
// names addresses, ports and full URLs (a query can carry a key), and means
// little to a reader.
var transportText = regexp.MustCompile(`\b(?:Get|Post|Put|Patch|Delete|Head|Options) "[^"]*": ` +
	`|\b(?:dial|read|write) (?:tcp|udp|unix)[46]?\b|\blookup \S+(?: on \S+)?: |\bnet/http: |\btls: |\bx509: ` +
	`|\bhttp: server gave HTTP response to HTTPS client`)

// transportCause says in plain words what a failed connection's own text
// means.
func transportCause(t string) string {
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(t, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("connection refused"):
		return "the server refused the connection"
	case has("no such host", "server misbehaving"):
		return "the address was not found"
	case has("deadline exceeded", "timeout", "Timeout"):
		return "the server did not answer in time"
	case has("x509:", "tls:", "HTTP response to HTTPS client"):
		return "the secure (https) connection failed"
	case has("network is unreachable", "no route to host", "host is down"):
		return "the address cannot be reached from here"
	case has("connection reset", "broken pipe", "EOF"):
		return "the connection was cut off"
	}
	return "the connection failed"
}

// clientMessage is the one boundary between an error and the person who
// reads it in an answer: Go package prefixes go ("fixqueue: plans: no such
// plan" reads "no such plan"), and a failed connection's transport text is
// replaced by what it means ("…: dial tcp 10.0.0.2:8096: connect: connection
// refused" reads "…: the server refused the connection"). Nothing else
// changes. The full error stays in the log (writeJSON).
func clientMessage(msg string) string {
	if loc := transportText.FindStringIndex(msg); loc != nil {
		head := strings.TrimRight(strings.TrimSpace(msg[:loc[0]]), ":")
		cause := transportCause(msg[loc[0]:])
		if head == "" {
			msg = cause
		} else {
			msg = head + ": " + cause
		}
	}
	out := stripCodePrefixes(msg)
	if strings.TrimSpace(out) == "" {
		return "something went wrong; the service's log has the details"
	}
	return out
}

// stripCodePrefixes drops a code prefix at the start of the message and at
// the start of each part after ": " (a wrapped error's own prefix).
func stripCodePrefixes(s string) string {
	var b strings.Builder
	for {
		if w, rest, ok := strings.Cut(s, ": "); ok && codePrefixes[w] {
			s = rest
			continue
		}
		i := strings.Index(s, ": ")
		if i < 0 {
			b.WriteString(s)
			return strings.TrimSuffix(b.String(), ": ")
		}
		b.WriteString(s[:i+2])
		s = s[i+2:]
	}
}

// cleanErrorBody passes an error answer's "message" through clientMessage
// and reports the original when it changed.
func cleanErrorBody(v any) (orig string, changed bool) {
	switch m := v.(type) {
	case map[string]string:
		if msg, ok := m["message"]; ok {
			if c := clientMessage(msg); c != msg {
				m["message"] = c
				return msg, true
			}
		}
	case map[string]any:
		if msg, ok := m["message"].(string); ok {
			if c := clientMessage(msg); c != msg {
				m["message"] = c
				return msg, true
			}
		}
	}
	return "", false
}

// logErrorAnswer writes the full text of an error answer whose message was
// cleaned to the service's log, through the request's audit writer.
func logErrorAnswer(w http.ResponseWriter, code int, v any, orig string) {
	for {
		if a, ok := w.(*auditWriter); ok {
			if a.logf != nil {
				kind := ""
				switch m := v.(type) {
				case map[string]string:
					kind = m["error"]
				case map[string]any:
					kind, _ = m["error"].(string)
				}
				a.logf("%s answered %d %s: %s", a.req, code, kind, orig)
			}
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}
