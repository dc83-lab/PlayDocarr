package tools

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// FrameHash decodes the picture of the first video stream shown at `at` and
// returns the SHA-256 of its decoded pixels, so an original and its copy can
// be compared picture for picture (pipeline decision, D3 check 6: equality
// instead of a "not black" floor, which a dark scene would fail). The file
// is only read; ffmpeg runs at idle priority.
func (s *Set) FrameHash(ctx context.Context, mediaPath string, at time.Duration) (string, error) {
	if s == nil || s.FFmpegPath == "" {
		return "", fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if at < 0 {
		return "", fmt.Errorf("frame position %v is before the start", at)
	}
	if err := absRegular(mediaPath); err != nil {
		return "", err
	}
	secs := strconv.FormatFloat(at.Seconds(), 'f', 6, 64)
	out, err := s.output(ctx, FFmpeg, s.FFmpegPath, ffmpegFrameHashArgs(mediaPath, secs))
	if err != nil {
		return "", err
	}
	return parseFrameHash(out)
}

// FramePreroll is how far before the requested picture PrerollFrameHash asks
// the demuxer to land. It is longer than the key-frame interval of ordinary
// encodes (x264's default is 250 frames, about 10 s).
const FramePreroll = 30 * time.Second

// PrerollFrameHash hashes, like FrameHash, the first picture of the first
// video stream whose presentation time is at or after `at` from the file's
// own start (ffprobe's format start_time), so a file and its copy in another
// container compare picture for picture. FrameHash is not enough there,
// measured with ffmpeg 9.1 on 2026-12-10: the MPEG-TS demuxer lands on the
// next key frame after a requested point, not the one before it (a later
// picture or none), and ffmpeg's own shift of the timestamps to zero moves an
// MPEG-TS file's first key-frame interval by up to a frame against its
// Matroska copy. So this primitive keeps the file's timestamps (-copyts),
// seeks the demuxer FramePreroll before the picture (or to the start), and
// lets the decoder walk forward to start + at. A demuxer that overshoots by
// more than the preroll yields a later picture, which a comparison with an
// indexed copy refuses: it can fail a correct copy, never pass a wrong one.
// Needs ffprobe for the start time. The file is only read; ffmpeg runs at
// idle priority.
func (s *Set) PrerollFrameHash(ctx context.Context, mediaPath string, at time.Duration) (string, error) {
	if s == nil || s.FFmpegPath == "" {
		return "", fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if at < 0 {
		return "", fmt.Errorf("frame position %v is before the start", at)
	}
	if err := absRegular(mediaPath); err != nil {
		return "", err
	}
	p, err := s.ProbeFile(ctx, mediaPath)
	if err != nil {
		return "", err
	}
	start, err := strconv.ParseFloat(p.Format.StartTime, 64)
	if err != nil || math.IsNaN(start) || math.IsInf(start, 0) {
		return "", fmt.Errorf("frame position: unreadable start time %q", p.Format.StartTime)
	}
	seek, until := preroll(start, at)
	out, err := s.output(ctx, FFmpeg, s.FFmpegPath, ffmpegPrerollFrameHashArgs(mediaPath, seek, until))
	if err != nil {
		return "", err
	}
	return parseFrameHash(out)
}

// preroll turns a position from the file's start into the demuxer's seek
// (FramePreroll earlier, never before the start; ffmpeg adds the start time
// itself) and the timestamp the decoder walks to (start + at, as -copyts
// keeps the file's own timestamps), in seconds.
func preroll(start float64, at time.Duration) (seek, until string) {
	return secondsArg(max(at-FramePreroll, 0).Seconds()), secondsArg(start + at.Seconds())
}

func secondsArg(secs float64) string { return strconv.FormatFloat(secs, 'f', 6, 64) }

// parseFrameHash reads ffmpeg's framehash output: comment lines, then exactly
// one line "stream, dts, pts, duration, size, hash".
func parseFrameHash(out string) (string, error) {
	var rows []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			rows = append(rows, l)
		}
	}
	if len(rows) != 1 {
		return "", fmt.Errorf("framehash: %d pictures decoded, want 1", len(rows))
	}
	f := strings.Split(rows[0], ",")
	h := strings.TrimSpace(f[len(f)-1])
	if len(f) != 6 || !sha256Hex.MatchString(h) {
		return "", fmt.Errorf("framehash: unreadable line %q", rows[0])
	}
	return h, nil
}

func absRegular(p string) error {
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("media file: %q is not an absolute path", p)
	}
	return regularFile(p)
}
