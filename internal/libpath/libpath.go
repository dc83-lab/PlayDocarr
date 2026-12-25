// Package libpath turns a path the media server reports into a file this
// machine may read. The media server names files as *it* sees them (its own
// mount points, possibly another operating system); PLAYDOCARR_PATH_MAP translates
// those prefixes, and Resolve then accepts the result only if it is a regular
// file under one of the operator's library roots. Nothing here opens, creates
// or changes a file.
package libpath

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// EnvPathMap names the environment variable that holds the path map.
const EnvPathMap = "PLAYDOCARR_PATH_MAP"

// Mapping is one server_prefix=local_prefix entry.
type Mapping struct {
	Server string `json:"server"`
	Local  string `json:"local"`
}

// PathMap translates media-server paths to local ones. The zero value maps
// every path to itself.
type PathMap struct {
	entries []Mapping // longest server prefix first
}

// ParsePathMap reads the PLAYDOCARR_PATH_MAP syntax: entries separated by ";", each
// "server_prefix=local_prefix", split at the first "=". Blank entries are
// ignored; an empty string is the identity map. The local prefix must be
// absolute — the result is a path on this machine.
func ParsePathMap(s string) (PathMap, error) {
	var m PathMap
	for _, raw := range strings.Split(s, ";") {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		srv, loc, ok := strings.Cut(e, "=")
		if !ok || srv == "" || loc == "" {
			return PathMap{}, fmt.Errorf("%s: entry %q is not server_prefix=local_prefix", EnvPathMap, e)
		}
		if !filepath.IsAbs(loc) {
			return PathMap{}, fmt.Errorf("%s: local prefix %q is not an absolute path", EnvPathMap, loc)
		}
		m.entries = append(m.entries, Mapping{Server: srv, Local: loc})
	}
	sort.SliceStable(m.entries, func(i, j int) bool {
		return len(m.entries[i].Server) > len(m.entries[j].Server)
	})
	return m, nil
}

// NewPathMap is the map of these entries, for prefixes a program found itself:
// unlike the text form they may hold any character.
func NewPathMap(entries []Mapping) PathMap {
	m := PathMap{entries: append([]Mapping(nil), entries...)}
	sort.SliceStable(m.entries, func(i, j int) bool {
		return len(m.entries[i].Server) > len(m.entries[j].Server)
	})
	return m
}

// Entries returns the mappings, longest server prefix first.
func (m PathMap) Entries() []Mapping { return append([]Mapping(nil), m.entries...) }

// Map translates a reported path. The longest server prefix that matches on a
// path-separator boundary wins ("/media" matches "/media/a" but not
// "/media2/a"); with no match the path is returned unchanged. When the server
// prefix uses backslashes (a Windows media server) the rest of the path is
// converted to forward slashes. Map does not clean the path: ".." segments
// survive so that Resolve can refuse them.
func (m PathMap) Map(p string) string {
	for _, e := range m.entries {
		rest, ok := cutPrefix(p, e.Server)
		if !ok {
			continue
		}
		if strings.Contains(e.Server, `\`) {
			rest = strings.ReplaceAll(rest, `\`, "/")
		}
		rest = strings.TrimLeft(rest, "/")
		if rest == "" {
			return e.Local
		}
		return strings.TrimRight(e.Local, "/") + "/" + rest
	}
	return p
}

// cutPrefix reports whether prefix matches p on a separator boundary and
// returns what follows it.
func cutPrefix(p, prefix string) (string, bool) {
	if !strings.HasPrefix(p, prefix) {
		return "", false
	}
	rest := p[len(prefix):]
	if rest == "" || isSep(prefix[len(prefix)-1]) || isSep(rest[0]) {
		return rest, true
	}
	return "", false
}

func isSep(c byte) bool { return c == '/' || c == '\\' }

// Refusal codes. Each Refusal carries one of these and a sentence the API can
// show as is.
const (
	CodeNoRoots      = "no_library_roots"
	CodeNotUnderRoot = "not_under_library_root"
	CodeNotFound     = "not_found"
	CodeNotRegular   = "not_a_regular_file"
)

const (
	notUnderRoot = "not under a configured library root"
	notFoundHere = "file not found here"
	notReached   = "file cannot be reached here: "
)

// NotHere reports that a refusal's reason, as a record keeps it, is about where
// the file is: other path settings or a mount may cure it.
func NotHere(reason string) bool {
	return reason == notUnderRoot || reason == notFoundHere || strings.HasPrefix(reason, notReached)
}

// Refusal is why a path may not be read.
type Refusal struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

func (r *Refusal) Error() string { return r.Reason }

func refuse(code, reason string) error { return &Refusal{Code: code, Reason: reason} }

// AsRefusal returns the Refusal inside err, if any.
func AsRefusal(err error) (*Refusal, bool) {
	var r *Refusal
	ok := errors.As(err, &r)
	return r, ok
}

// Resolve accepts a local path only if it is absolute, has no ".." segment,
// exists, and — with every symlink followed — is a regular file under one of
// roots (roots are themselves resolved, so a root that is a symlink works).
// It returns the fully resolved path, which is what a reader should open.
// Every other outcome is a *Refusal. Empty entries in roots are ignored; no
// usable root at all is a refusal, not "anything goes".
func Resolve(local string, roots []string) (string, error) {
	type root struct{ raw, real string }
	var rs []root
	for _, r := range roots {
		if r == "" || !filepath.IsAbs(r) {
			continue
		}
		c := filepath.Clean(r)
		real, err := filepath.EvalSymlinks(c)
		if err != nil {
			real = "" // a root that does not exist here holds no files
		}
		rs = append(rs, root{raw: c, real: real})
	}
	if len(rs) == 0 {
		return "", refuse(CodeNoRoots, "no library root is configured (PLAYDOCARR_LIBRARY_ROOTS)")
	}
	notUnder := refuse(CodeNotUnderRoot, notUnderRoot)
	if !filepath.IsAbs(local) || hasDotDot(local) {
		return "", notUnder
	}
	clean := filepath.Clean(local)
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		// Nothing to follow: judge by the path as written, so a path the
		// map sent somewhere else entirely says so instead of "not found".
		lexical := false
		for _, r := range rs {
			if within(clean, r.raw) || (r.real != "" && within(clean, r.real)) {
				lexical = true
				break
			}
		}
		switch {
		case !lexical:
			return "", notUnder
		case errors.Is(err, fs.ErrNotExist):
			return "", refuse(CodeNotFound, notFoundHere)
		default:
			return "", refuse(CodeNotFound, notReached+err.Error())
		}
	}
	inside := false
	for _, r := range rs {
		if r.real != "" && within(real, r.real) {
			inside = true
			break
		}
	}
	if !inside {
		return "", notUnder // outside every root, directly or through a symlink
	}
	fi, err := os.Stat(real)
	if errors.Is(err, fs.ErrNotExist) {
		return "", refuse(CodeNotFound, notFoundHere)
	}
	if err != nil {
		return "", refuse(CodeNotFound, notReached+err.Error())
	}
	if !fi.Mode().IsRegular() {
		return "", refuse(CodeNotRegular, "not a regular file")
	}
	return real, nil
}

// Canonical is the form under which a local path is compared with the paths
// Resolve answers: cleaned, with every symlink followed — so a library root
// reached through a symlink compares equal to its target. When the file is
// not there, its directory is resolved and the name kept; when that is not
// there either, the path is only cleaned. It reads metadata only.
func Canonical(p string) string {
	if p == "" {
		return ""
	}
	c := filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(c); err == nil {
		return real
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(c)); err == nil {
		return filepath.Join(dir, filepath.Base(c))
	}
	return c
}

// within reports whether p lies strictly below dir. Both must be clean.
func within(p, dir string) bool {
	if dir == string(filepath.Separator) {
		return p != dir && strings.HasPrefix(p, dir)
	}
	return strings.HasPrefix(p, dir+string(filepath.Separator))
}

func hasDotDot(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}
