package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Container is a container format Remux can write.
type Container string

// The containers Remux writes. Anything else is refused.
const (
	ContainerMatroska Container = "matroska"
	ContainerMP4      Container = "mp4"
)

// muxerArgs returns the container's fixed ffmpeg muxer arguments; false for a
// container Remux does not write.
func (c Container) muxerArgs() ([]string, bool) {
	switch c {
	case ContainerMatroska:
		return ffmpegMatroskaMuxer(), true
	case ContainerMP4:
		return ffmpegMP4Muxer(), true
	}
	return nil, false
}

// RemuxSpec names one remux. Both paths must be clean and absolute.
type RemuxSpec struct {
	In        string    // the source file; only ever read
	Out       string    // an existing, empty file the caller claimed
	Container Container // what Out is written as
}

// RemuxResult reports a finished remux. Messages is the tail of what ffmpeg
// printed (warnings included); a clean exit is not a verified copy.
type RemuxResult struct {
	Messages string
}

// ErrRemuxRefused means the source holds a stream the target container cannot
// carry by copy; nothing was run.
var ErrRemuxRefused = errors.New("remux refused")

func (r RemuxSpec) check() error {
	for name, p := range map[string]string{"input": r.In, "output": r.Out} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("remux: %s path %q is not a clean absolute path", name, p)
		}
	}
	if r.In == r.Out {
		return fmt.Errorf("remux: input and output are the same path")
	}
	if _, ok := r.Container.muxerArgs(); !ok {
		return fmt.Errorf("remux: unknown container %q", r.Container)
	}
	if err := regularFile(r.In); err != nil {
		return err
	}
	fi, err := os.Lstat(r.Out)
	if err != nil {
		return fmt.Errorf("remux: output: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != 0 {
		return fmt.Errorf("remux: output %s must be the empty file the job claimed", r.Out)
	}
	if in, err := os.Stat(r.In); err == nil && os.SameFile(in, fi) {
		return fmt.Errorf("remux: input and output are the same file")
	}
	return nil
}

// mp4Refusal names the first stream of p that MP4 cannot carry by stream
// copy: an attachment (fonts and other files a Matroska source carries), a
// video stream with a Dolby Vision configuration record (ffmpeg's MP4 muxer
// writes no dvcC/dvvC without -strict unofficial), or a subtitle in any codec
// but mov_text (SRT, ASS, PGS, VobSub…). nil when every
// stream can be carried as far as this check knows; ffmpeg still fails on a
// stream the muxer rejects.
func mp4Refusal(p Probe) error {
	for _, st := range p.Streams {
		switch {
		case st.CodecType == "attachment":
			return fmt.Errorf("%w: stream %d is an attachment (%s), which MP4 cannot carry", ErrRemuxRefused, st.Index, codecOrUnknown(st.CodecName))
		case st.CodecType == "video" && hasDoviConfig(st):
			return fmt.Errorf("%w: stream %d carries a Dolby Vision configuration record, which ffmpeg's MP4 muxer does not write by default", ErrRemuxRefused, st.Index)
		case st.CodecType == "subtitle" && st.CodecName != "mov_text":
			return fmt.Errorf("%w: stream %d is a %s subtitle, which MP4 cannot carry by copy (only mov_text)", ErrRemuxRefused, st.Index, codecOrUnknown(st.CodecName))
		}
	}
	return nil
}

func hasDoviConfig(s Stream) bool {
	_, ok := s.DoviConfig()
	return ok
}

func codecOrUnknown(c string) string {
	if c == "" {
		return "unknown codec"
	}
	return c
}

// Remux rewrites In into Out as another container with every stream copied,
// none re-encoded:
//
//	ffmpeg -i In -map 0 -c copy -map_metadata 0 -map_chapters 0 -f <container> Out
//
// In is only ever read; Out must be the empty file the caller claimed and is
// written in place. Remux never removes Out: on a failure it is left to the
// caller that claimed it, which discards it by its own rule (in the library,
// fix.Claim.Discard: only while it is still that file with one name, the
// owner's exception to the no-overwrite invariant). A clean exit that wrote
// nothing is an error; a missing ffmpeg is ErrToolMissing. For MP4 the
// source is probed first (ffprobe is needed) and a stream MP4 cannot carry by
// copy is refused with ErrRemuxRefused before ffmpeg runs. ffmpeg runs at the
// lowest CPU and I/O priority. A clean exit is not a verified copy: the
// caller proves every stream identical.
func (s *Set) Remux(ctx context.Context, r RemuxSpec) (res RemuxResult, err error) {
	if s == nil || s.FFmpegPath == "" {
		return res, fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if r.Container == ContainerMP4 && s.FFprobePath == "" {
		return res, fmt.Errorf("%s: %w", FFprobe, ErrToolMissing)
	}
	if err := r.check(); err != nil {
		return res, err
	}
	if r.Container == ContainerMP4 {
		p, err := s.ProbeFile(ctx, r.In)
		if err != nil {
			return res, err
		}
		if err := mp4Refusal(p); err != nil {
			return res, err
		}
	}
	muxer, _ := r.Container.muxerArgs()
	msgs, err := s.writeClaimed(ctx, "remux", r.Out, ffmpegRemuxArgs(r.In, r.Out, muxer))
	if err != nil {
		return res, err
	}
	return RemuxResult{Messages: msgs}, nil
}
