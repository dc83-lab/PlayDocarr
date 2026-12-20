package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ConvertedGlob matches the intermediate streams ConvertToP81 writes
// (filepath.Match syntax), for the start-up cleanup of a scratch directory.
const ConvertedGlob = "dpd-*.p81.hevc"

// HDR10Glob matches the intermediate streams RemoveHDR10Plus writes
// (filepath.Match syntax), for the same cleanup.
const HDR10Glob = "dpd-*.hdr10.hevc"

// ErrOutputExists is returned when the output path is already taken.
var ErrOutputExists = errors.New("output already exists")

// ConvertToP81 rewrites the first video stream of a Dolby Vision profile 7
// file as a raw profile 8.1 HEVC stream:
//
//	ffmpeg (first video stream, copied) | dovi_tool -m 2 convert --discard → outPath
//
// The media file is only ever read. outPath must not exist; it is claimed
// with O_EXCL before the tools start, so two jobs can never write one file,
// and it is removed on every failure. A clean exit is not a verified result:
// the caller proves the base layer and the timing before anything is muxed.
// Children run at the lowest CPU and I/O priority the OS offers.
func (s *Set) ConvertToP81(ctx context.Context, mediaPath, outPath string) error {
	if s == nil || s.FFmpegPath == "" {
		return fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if s.DoviToolPath == "" {
		return fmt.Errorf("%s: %w", DoviTool, ErrToolMissing)
	}
	return s.pipeToClaimed(ctx, mediaPath, outPath, DoviTool, s.DoviToolPath, doviConvertP81Args)
}

// RemoveHDR10Plus rewrites the first video stream of an HDR10+ file as a raw
// HEVC stream without its HDR10+ dynamic metadata:
//
//	ffmpeg (first video stream, copied) | hdr10plus_tool remove → outPath
//
// The contract is ConvertToP81's: the media file is only ever read, outPath
// is claimed with O_EXCL and removed on every failure, a clean exit that
// wrote nothing is an error, and children run at the lowest priority. A clean
// exit is not a verified result: the caller proves that only HDR10+ messages
// were dropped before anything is muxed.
func (s *Set) RemoveHDR10Plus(ctx context.Context, mediaPath, outPath string) error {
	if s == nil || s.FFmpegPath == "" {
		return fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if s.HDR10PlusToolPath == "" {
		return fmt.Errorf("%s: %w", HDR10PlusTool, ErrToolMissing)
	}
	return s.pipeToClaimed(ctx, mediaPath, outPath, HDR10PlusTool, s.HDR10PlusToolPath, hdr10plusRemoveArgs)
}

// pipeToClaimed claims outPath with O_EXCL, runs ffmpeg | tool with
// args(outPath) and checks that the tool wrote a non-empty stream. On any
// failure the claimed file is removed. Callers have checked that both tools
// were found.
func (s *Set) pipeToClaimed(ctx context.Context, mediaPath, outPath, tool, toolPath string, args func(string) []string) (err error) {
	media, err := filepath.Abs(mediaPath)
	if err != nil {
		return fmt.Errorf("media file: %w", err)
	}
	if err := regularFile(media); err != nil {
		return err
	}
	out, err := filepath.Abs(outPath)
	if err != nil {
		return fmt.Errorf("output: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s: %w", out, ErrOutputExists)
	}
	if err != nil {
		return fmt.Errorf("output: %w", err)
	}
	f.Close()
	defer func() {
		if err != nil {
			os.Remove(out) // our own claimed file, never a library path
		}
	}()

	if err := s.hevcPipe(ctx, "conversion", media, tool, toolPath, args(out)); err != nil {
		return err
	}
	fi, err := os.Stat(out)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return &ToolError{Tool: tool, Err: errors.New("exited cleanly but wrote no stream")}
	}
	return nil
}
