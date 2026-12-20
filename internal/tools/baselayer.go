package tools

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"

	"github.com/dc83-lab/playdocarr/internal/hevc"
)

// BaseLayerDigest reads the first video stream of a file as an HEVC Annex B
// stream (ffmpeg stream copy, nothing decoded) and hashes its base layer:
// every NAL unit except Dolby Vision RPU and enhancement-layer units and
// framing (spec: a lossless profile 7 → 8.1 conversion leaves this digest
// unchanged). Original and copy must both go through this same extraction,
// so whatever ffmpeg inserts (parameter sets before key frames) is the same
// on both sides.
//
// A digest is returned only when ffmpeg read the whole stream and exited 0:
// a digest of half a film would compare unequal at best and is never
// handed out.
func (s *Set) BaseLayerDigest(ctx context.Context, mediaPath string) (hevc.Digest, error) {
	return s.digest(ctx, mediaPath, "base layer", hevc.BaseLayer)
}

// HDR10PlusDigest reads the first video stream of a file the same way as
// BaseLayerDigest and hashes everything in it except HDR10+ dynamic metadata
// messages, which it counts (hevc.WithoutHDR10Plus): an HDR10+ → HDR10 copy
// that changed nothing else has the original's digest and a count of 0.
func (s *Set) HDR10PlusDigest(ctx context.Context, mediaPath string) (hevc.Digest, error) {
	return s.digest(ctx, mediaPath, "picture stream", hevc.WithoutHDR10Plus)
}

// AnnexB reads one video stream of a file (absolute stream index, codec
// "h264" or "hevc" as ffprobe names it) as a raw Annex B stream (ffmpeg
// stream copy through the codec's mp4toannexb filter, nothing decoded) and
// hands it to fn. Any other codec is refused before ffmpeg starts. It returns
// nil only when fn returned nil and ffmpeg read the whole stream and exited 0;
// whatever fn leaves unread is drained, so ffmpeg is never cut short by it.
// The file is only read; ffmpeg runs at the lowest priority.
//
// Original and copy must both go through this same extraction, so whatever
// the filter inserts (parameter sets before key frames) is the same on both
// sides wherever the source framing allows it.
func (s *Set) AnnexB(ctx context.Context, mediaPath string, stream int, codec string, fn func(io.Reader) error) error {
	if _, err := ffmpegAnnexBArgs("/", stream, codec); err != nil {
		return err
	}
	what := fmt.Sprintf("%s stream %d", codec, stream)
	return s.readFFmpeg(ctx, mediaPath, what, func(media string) ([]string, error) {
		return ffmpegAnnexBArgs(media, stream, codec)
	}, fn)
}

// digest pipes ffmpeg's Annex B copy of the first video stream into hash and
// returns the digest only when ffmpeg read the whole stream and exited 0.
func (s *Set) digest(ctx context.Context, mediaPath, what string, hash func(io.Reader) (hevc.Digest, error)) (hevc.Digest, error) {
	var d hevc.Digest
	err := s.readFFmpeg(ctx, mediaPath, what, func(media string) ([]string, error) {
		return ffmpegExtractHEVCArgs(media), nil
	}, func(r io.Reader) error {
		var err error
		d, err = hash(r)
		return err
	})
	if err != nil {
		return hevc.Digest{}, err
	}
	return d, nil
}

// readFFmpeg runs ffmpeg with args(absolute media path), its stdout piped
// into read, and succeeds only when read returned nil and ffmpeg exited 0
// after writing everything (what read leaves unread is drained). what names
// the stream in errors.
func (s *Set) readFFmpeg(parent context.Context, mediaPath, what string, args func(media string) ([]string, error), read func(io.Reader) error) error {
	if s == nil || s.FFmpegPath == "" {
		return fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	media, err := filepath.Abs(mediaPath)
	if err != nil {
		return fmt.Errorf("media file: %w", err)
	}
	if err := regularFile(media); err != nil {
		return err
	}
	argv, err := args(media)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.FFmpegPath, argv...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := newTail()
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	if err := startLowPriority(cmd); err != nil {
		return &ToolError{Tool: FFmpeg, Err: err}
	}
	herr := read(stdout)
	if herr != nil {
		cancel() // stop ffmpeg; the stream is not one we can prove anything about
	}
	_, _ = io.Copy(io.Discard, stdout)
	werr := cmd.Wait()
	switch {
	case parent.Err() != nil:
		return fmt.Errorf("%s read cancelled: %w", what, parent.Err())
	case werr != nil && (herr == nil || exitedOnItsOwn(cmd)):
		// ffmpeg's own failure explains a short or empty stream better than
		// the parser's complaint about it.
		return &ToolError{Tool: FFmpeg, Err: werr, Stderr: stderr.String()}
	case herr != nil:
		return fmt.Errorf("%s of %s: %w", what, filepath.Base(media), herr)
	}
	return nil
}

// exitedOnItsOwn: the process ended with a failing exit status, not killed
// by a signal (which is how this package stops it). Wait reports the
// context's error whenever the context was cancelled, so the process state
// is what tells the two apart.
func exitedOnItsOwn(cmd *exec.Cmd) bool {
	st := cmd.ProcessState
	return st != nil && st.Exited() && !st.Success()
}
