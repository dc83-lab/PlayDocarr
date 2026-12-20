package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MinMKVMergeMajor is the oldest mkvmerge the conversion accepts: 90.0 fixed
// a rare HEVC picture-order bug, and older releases wrote no Dolby Vision
// record for some streams (pipeline decision, 2026-11-21, D1).
const MinMKVMergeMajor = 90

// ErrToolTooOld means the tool runs but is older than the conversion needs.
var ErrToolTooOld = errors.New("tool version too old")

// MuxSpec names the inputs of one mux. Every path must be absolute.
type MuxSpec struct {
	Video      string // the converted raw HEVC stream
	Timestamps string // timestamps v2 file for that stream, one line per picture
	Original   string // the source Matroska file: every other track comes from it
	Out        string // an existing, empty file the caller claimed
	// The original video track's metadata, carried over to the new track.
	Language string // ISO 639-2 or BCP 47; empty leaves it unset
	Name     string
	Default  bool
	// DefaultDuration is the original video track's default duration in
	// nanoseconds (VideoDefaultDuration); 0 when it declares none. The copy
	// gets the same value, not the one mkvmerge derives from Timestamps.
	DefaultDuration int64
	// Colour is the original video track's colour description and HDR10
	// static metadata (HDRStaticOf), written into the new track's header;
	// the zero value writes nothing and leaves what mkvmerge reads from the
	// stream.
	Colour HDRStatic
}

// MuxResult reports a finished mux. Warnings means mkvmerge exited with
// status 1, "the file might be ok or not": it counts only if verification
// passes. Messages is the tail of what mkvmerge printed.
type MuxResult struct {
	Warnings bool
	Messages string
}

var languageRe = regexp.MustCompile(`^[A-Za-z]{2,8}(-[A-Za-z0-9]{1,8})*$`)

func (m MuxSpec) check() error {
	for name, p := range map[string]string{"video": m.Video, "timestamps": m.Timestamps, "original": m.Original, "output": m.Out} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("mux: %s path %q is not a clean absolute path", name, p)
		}
	}
	if m.DefaultDuration < 0 {
		return fmt.Errorf("mux: default duration %d is negative", m.DefaultDuration)
	}
	if m.Language != "" && !languageRe.MatchString(m.Language) {
		return fmt.Errorf("mux: language %q is not a language tag", m.Language)
	}
	if !utf8.ValidString(m.Name) || strings.ContainsFunc(m.Name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("mux: track name contains a control character")
	}
	for _, p := range []string{m.Video, m.Timestamps, m.Original} {
		if err := regularFile(p); err != nil {
			return err
		}
	}
	fi, err := os.Lstat(m.Out)
	if err != nil {
		return fmt.Errorf("mux: output: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != 0 {
		return fmt.Errorf("mux: output %s must be the empty file the job claimed", m.Out)
	}
	return nil
}

// Mux writes the converted copy with mkvmerge. The caller owns Out: it must
// exist, be empty and be re-checked as the claimed file after Mux returns.
// Mux never removes or renames anything. An exit status of 2 or more, a
// cancelled context or a tool older than MinMKVMergeMajor is an error. After
// mkvmerge, mkvpropedit sets the copy's video default duration to
// DefaultDuration in place; its failure is an error too.
func (s *Set) Mux(ctx context.Context, m MuxSpec) (MuxResult, error) {
	if s == nil || s.MKVMergePath == "" {
		return MuxResult{}, fmt.Errorf("%s: %w", MKVMerge, ErrToolMissing)
	}
	if s.MKVPropEditPath == "" {
		return MuxResult{}, fmt.Errorf("%s: %w", MKVPropEdit, ErrToolMissing)
	}
	if err := m.check(); err != nil {
		return MuxResult{}, err
	}
	if err := s.checkMKVMergeVersion(ctx); err != nil {
		return MuxResult{}, err
	}
	cmd := exec.CommandContext(ctx, s.MKVMergePath, mkvmergeMuxArgs(muxArgs{
		out: m.Out, timestamps: m.Timestamps, video: m.Video, original: m.Original,
		language: m.Language, name: m.Name, isDefault: m.Default, colour: m.Colour,
	})...)
	msgs := newTail() // mkvmerge prints warnings and errors on stdout
	cmd.Stdout = msgs
	cmd.Stderr = msgs
	cmd.WaitDelay = waitDelay
	if err := startLowPriority(cmd); err != nil {
		return MuxResult{}, &ToolError{Tool: MKVMerge, Err: err}
	}
	err := cmd.Wait()
	if cerr := ctx.Err(); cerr != nil {
		return MuxResult{}, fmt.Errorf("mux cancelled: %w", cerr)
	}
	var exit *exec.ExitError
	var res MuxResult
	switch {
	case err == nil:
		res = MuxResult{Messages: msgs.String()}
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		res = MuxResult{Warnings: true, Messages: msgs.String()}
	default:
		return MuxResult{}, &ToolError{Tool: MKVMerge, Err: err, Stderr: msgs.String()}
	}
	if err := s.setVideoDefaultDuration(ctx, m.Out, m.DefaultDuration); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return MuxResult{}, fmt.Errorf("mux cancelled: %w", cerr)
		}
		return MuxResult{}, err
	}
	return res, nil
}

func (s *Set) checkMKVMergeVersion(ctx context.Context) error {
	out, err := s.output(ctx, MKVMerge, s.MKVMergePath, mkvmergeVersionArgs())
	if err != nil {
		return err
	}
	major, err := MKVMergeMajor(out)
	if err != nil {
		return &ToolError{Tool: MKVMerge, Err: err}
	}
	if major < MinMKVMergeMajor {
		return fmt.Errorf("%s %d is older than %d: %w", MKVMerge, major, MinMKVMergeMajor, ErrToolTooOld)
	}
	return nil
}

var mkvmergeVersionRe = regexp.MustCompile(`(?m)^mkvmerge v(\d+)\.\d+`)

// MKVMergeMajor reads the major version from `mkvmerge --version` output,
// e.g. "mkvmerge v103.0 ('…') 64-bit" → 103.
func MKVMergeMajor(versionOutput string) (int, error) {
	m := mkvmergeVersionRe.FindStringSubmatch(strings.TrimPrefix(versionOutput, "\ufeff"))
	if m == nil {
		return 0, fmt.Errorf("unrecognised version output %q", firstLine(versionOutput))
	}
	return strconv.Atoi(m[1])
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	if len(l) > 80 {
		l = l[:80]
	}
	return l
}
