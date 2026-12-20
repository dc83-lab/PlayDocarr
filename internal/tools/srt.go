package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// srtSourceCodecs are the subtitle codecs ExtractSRT converts, as ffprobe
// names them: ASS, and SSA (most demuxers report an SSA track as "ass";
// "ssa" is the older codec id some still use).
var srtSourceCodecs = map[string]bool{"ass": true, "ssa": true}

// ErrExtractSRTRefused means the stream ExtractSRT was asked to convert is not
// an ASS/SSA subtitle; nothing was run.
var ErrExtractSRTRefused = errors.New("srt extraction refused")

// ExtractSRTResult reports a finished conversion. Messages is the tail of what
// ffmpeg printed; a clean exit is not a verified conversion.
type ExtractSRTResult struct {
	Messages string
}

// ffmpegExtractSRTArgs is ExtractSRT's one argument list. For stream 3:
//
//	-nostdin -hide_banner -y -i file:In -map 0:3 -c:s srt -f srt file:Out
//
// Only the named stream is mapped. -f srt is given because Out is a partial
// whose name does not end in .srt. What ffmpeg's srt encoder writes (seen on
// 2026-12-11 with the Homebrew ffmpeg, srt_real_test.go): one cue per
// dialogue event in time order, overlapping events kept as overlapping cues;
// italic and bold spans as <i>/<b>; each event wrapped in a <font> tag naming
// its style's face, size and colour; a style's top alignment as a leading
// {\an8} (the one ASS tag SRT players read); \N as a line break; an empty
// event as a cue holding only its <font> tags. Positions (\pos), karaoke and
// the rest of the override tags are dropped.
func ffmpegExtractSRTArgs(absIn string, stream int, absOut string) []string {
	return []string{
		"-nostdin", "-hide_banner", "-y",
		"-i", "file:" + absIn,
		"-map", "0:" + strconv.Itoa(stream),
		"-c:s", "srt",
		"-f", "srt",
		"file:" + absOut,
	}
}

// checkExtractSRT refuses unclean or relative paths, the same path or file on
// both sides, a source that is not a regular file and an output that is not
// the empty file the caller claimed.
func checkExtractSRT(in string, stream int, out string) error {
	for name, p := range map[string]string{"input": in, "output": out} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("extract srt: %s path %q is not a clean absolute path", name, p)
		}
	}
	if in == out {
		return errors.New("extract srt: input and output are the same path")
	}
	if stream < 0 {
		return fmt.Errorf("extract srt: stream index %d is negative", stream)
	}
	if err := regularFile(in); err != nil {
		return err
	}
	fi, err := os.Lstat(out)
	if err != nil {
		return fmt.Errorf("extract srt: output: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != 0 {
		return fmt.Errorf("extract srt: output %s must be the empty file the job claimed", out)
	}
	if ifi, err := os.Stat(in); err == nil && os.SameFile(ifi, fi) {
		return errors.New("extract srt: input and output are the same file")
	}
	return nil
}

// srtRefusal is nil when p's stream at index is an ASS/SSA subtitle, and
// ErrExtractSRTRefused naming what it is otherwise.
func srtRefusal(p Probe, index int) error {
	for _, st := range p.Streams {
		if st.Index != index {
			continue
		}
		if st.CodecType != "subtitle" || !srtSourceCodecs[st.CodecName] {
			return fmt.Errorf("%w: stream %d is %s %s, not an ASS/SSA subtitle", ErrExtractSRTRefused, index, st.CodecType, codecOrUnknown(st.CodecName))
		}
		return nil
	}
	return fmt.Errorf("%w: the file has no stream %d", ErrExtractSRTRefused, index)
}

// ExtractSRT converts In's ASS/SSA subtitle stream (absolute stream index) to
// SRT in Out (argument list: ffmpegExtractSRTArgs). The source is probed
// first (ffprobe is needed) and a stream that is not an ASS/SSA subtitle is
// refused with ErrExtractSRTRefused before ffmpeg runs. In is only ever read;
// Out must be the empty file the caller claimed and is written in place.
// ExtractSRT never removes Out: on a failure it is left to the caller that
// claimed it, as with Remux. A clean exit that wrote nothing is an error (a
// track with no dialogue at all therefore fails here); a missing tool is
// ErrToolMissing. ffmpeg runs at the lowest CPU and I/O priority. A clean
// exit is not a verified conversion: the caller compares the cues with the
// source's events.
func (s *Set) ExtractSRT(ctx context.Context, in string, stream int, out string) (ExtractSRTResult, error) {
	if s == nil || s.FFmpegPath == "" {
		return ExtractSRTResult{}, fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if s.FFprobePath == "" {
		return ExtractSRTResult{}, fmt.Errorf("%s: %w", FFprobe, ErrToolMissing)
	}
	if err := checkExtractSRT(in, stream, out); err != nil {
		return ExtractSRTResult{}, err
	}
	p, err := s.ProbeFile(ctx, in)
	if err != nil {
		return ExtractSRTResult{}, err
	}
	if err := srtRefusal(p, stream); err != nil {
		return ExtractSRTResult{}, err
	}
	msgs, err := s.writeClaimed(ctx, "extract srt", out, ffmpegExtractSRTArgs(in, stream, out))
	if err != nil {
		return ExtractSRTResult{}, err
	}
	return ExtractSRTResult{Messages: msgs}, nil
}
