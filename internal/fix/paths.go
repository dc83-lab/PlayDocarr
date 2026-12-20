// Package fix runs one fix of one file: where its files live while it runs,
// whether there is room for it, and (in later files) the steps from the
// original to a verified copy published next to it. The paths follow the
// pipeline decision (docs/decisions/2026-11-21-conversion-pipeline.md, D2):
// the intermediate stream on the scratch disk, the finished copy written in
// the target folder under a hidden temporary name, verified there, and
// published from that same folder without moving data.
package fix

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// PartialSuffix ends every unpublished copy's name. It is not a media
// extension, so a media server scanning the folder has no reason to import
// it (to be measured per server; spec §2.13).
const PartialSuffix = ".dpd-partial"

// maxName is the longest file name (in bytes) common filesystems accept.
const maxName = 255

// ErrBadName means a label or job id would make an unsafe file name.
var ErrBadName = errors.New("fix: unsafe name")

// ValidJobID: 1 to 32 characters of a-z, 0-9 and '-'. Job ids go into file
// names, so nothing else is allowed.
func ValidJobID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// SiblingPath is where a side-by-side copy is published, by the media kind
// of the original (diagnose.KindMovie, KindEpisode, or "" when the server did
// not say):
//
//   - a movie, or an unknown kind: `<folder>/<folder name> - <label><ext>`,
//     the multi-version naming that Jellyfin, Emby and Plex group under one
//     title — on Jellyfin only when the original's name is eligible too, which
//     `<folder> [Remux-2160p]…` is not
//     (docs/measurements/2026-11-20-keep-both-next-to-the-original.md);
//   - an episode: `<folder>/<original's name without extension> - <label><ext>`,
//     so the copy keeps the episode id a season folder's naming depends on
//     (docs/measurements/2026-12-06-jellyfin-12-version-grouping.md).
//
// A fix record journaled before kinds were recorded has no kind and keeps
// the movie form, so a resumed job finds the copy name it started with.
func SiblingPath(original, kind, label, ext string) (string, error) {
	if err := safePart(label); err != nil {
		return "", fmt.Errorf("label: %w", err)
	}
	if ext != "" && (!strings.HasPrefix(ext, ".") || safePart(ext[1:]) != nil) {
		return "", fmt.Errorf("extension %q: %w", ext, ErrBadName)
	}
	dir := filepath.Dir(filepath.Clean(original))
	folder := filepath.Base(dir)
	if folder == "/" || folder == "." {
		return "", fmt.Errorf("%s is not inside a title folder: %w", original, ErrBadName)
	}
	stem := folder
	if kind == diagnose.KindEpisode {
		base := filepath.Base(filepath.Clean(original))
		stem = strings.TrimSuffix(base, filepath.Ext(base))
		if err := safePart(stem); err != nil {
			return "", fmt.Errorf("the episode's file name: %w", err)
		}
	}
	name := stem + " - " + label + ext
	if len(name) > maxName {
		return "", fmt.Errorf("the copy's name would be %d bytes, more than %d: %w", len(name), maxName, ErrBadName)
	}
	if name == filepath.Base(original) {
		return "", fmt.Errorf("the copy would take the original's name: %w", ErrBadName)
	}
	return filepath.Join(dir, name), nil
}

// PartialPath is the hidden name the copy is written under, in the same
// folder as its final name: `.<name>.<job>.dpd-partial`, with <name> cut at
// its end (on a character boundary) when the whole would not fit. jobID names
// one attempt, so a retry never gets a name an earlier attempt used.
func PartialPath(final, jobID string) (string, error) {
	if !ValidJobID(jobID) {
		return "", fmt.Errorf("job id %q: %w", jobID, ErrBadName)
	}
	dir, name := filepath.Split(filepath.Clean(final))
	tail := "." + jobID + PartialSuffix
	room := maxName - 1 - len(tail)
	if len(name) > room {
		name = truncate(name, room)
	}
	return filepath.Join(dir, "."+name+tail), nil
}

// ScratchDir is the job's private folder on the scratch disk.
func ScratchDir(scratchRoot, jobID string) (string, error) {
	if !ValidJobID(jobID) {
		return "", fmt.Errorf("job id %q: %w", jobID, ErrBadName)
	}
	return filepath.Join(scratchRoot, "dpd-job-"+jobID), nil
}

func safePart(s string) error {
	switch {
	case s == "", strings.TrimSpace(s) != s:
		return fmt.Errorf("empty or padded with spaces: %w", ErrBadName)
	case strings.HasPrefix(s, "."):
		return fmt.Errorf("starts with a dot: %w", ErrBadName)
	case strings.ContainsAny(s, "/\\\x00"), !utf8.ValidString(s):
		return fmt.Errorf("contains a path separator or an invalid character: %w", ErrBadName)
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("contains a control character: %w", ErrBadName)
		}
	}
	return nil
}

// truncate keeps at most n bytes of s without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
