package tools

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/dc83-lab/playdocarr/internal/hevc"
)

// DigestKind names the digest VideoPacketsDigest takes of the stream.
type DigestKind int

const (
	// DigestBaseLayer is BaseLayerDigest's (hevc.BaseLayer).
	DigestBaseLayer DigestKind = iota + 1
	// DigestPictureStream is HDR10PlusDigest's (hevc.WithoutHDR10Plus).
	DigestPictureStream
)

// hash returns the digest function of k and how errors name the stream.
func (k DigestKind) hash() (string, func(io.Reader) (hevc.Digest, error), error) {
	switch k {
	case DigestBaseLayer:
		return "base layer", hevc.BaseLayer, nil
	case DigestPictureStream:
		return "picture stream", hevc.WithoutHDR10Plus, nil
	}
	return "", nil, fmt.Errorf("unknown digest kind %d", int(k))
}

// VideoPacketsDigest is Packets and BaseLayerDigest (or HDR10PlusDigest, as
// kind says) of one video stream (absolute index) in a single read of the
// file: one ffmpeg process copies the stream to two outputs, the Annex B
// stream the digest hashes and a list of its packets (ffmpegVideoReadArgs),
// and both are read at the same time. A film is read once, not twice.
//
// fn gets every packet the demuxer returned, in file order, as Packets gives
// them: presentation timestamp, duration and key flag in the stream's time
// base. timeBase is that time base as ffprobe reports it ("1/1000"); a list
// in any other is refused. The decoding timestamp is not reported (HasDTS is
// false): ffmpeg fills in the ones the file leaves out, ffprobe does not.
//
// The digest is returned only when ffmpeg read the whole stream, both
// outputs were read to the end and ffmpeg exited 0. fn may have been called
// for some packets when an error is returned; nothing read is then valid. An
// error from fn stops the read and is returned. The file is only read;
// ffmpeg runs at the lowest priority.
func (s *Set) VideoPacketsDigest(ctx context.Context, mediaPath string, stream int, timeBase string, kind DigestKind,
	fn func(Packet) error) (hevc.Digest, error) {
	name, hash, err := kind.hash()
	if err != nil {
		return hevc.Digest{}, err
	}
	if _, err := ffmpegVideoReadArgs("/", stream); err != nil {
		return hevc.Digest{}, err
	}
	if !validTimeBase(timeBase) {
		return hevc.Digest{}, fmt.Errorf("time base %q", timeBase)
	}
	var d hevc.Digest
	err = s.readFFmpegPair(ctx, mediaPath, fmt.Sprintf("%s and packets of stream %d", name, stream),
		func(media string) ([]string, error) { return ffmpegVideoReadArgs(media, stream) },
		func(r io.Reader) error {
			var err error
			d, err = hash(r)
			return err
		},
		func(r io.Reader) error { return eachFrameCRC(r, timeBase, fn) })
	if err != nil {
		return hevc.Digest{}, err
	}
	return d, nil
}

// readFFmpegPair is readFFmpeg for an ffmpeg with two outputs: stdout piped
// into readOut and descriptor videoReadFD into readFD. Both are read at the
// same time, so neither output can stall ffmpeg while the other is waited
// on. It succeeds only when both readers returned nil and ffmpeg exited 0
// after writing everything (what a reader leaves unread is drained). The
// first reader to fail stops ffmpeg, and its error is the one returned
// unless ffmpeg's own failure explains it better.
func (s *Set) readFFmpegPair(parent context.Context, mediaPath, what string, args func(media string) ([]string, error),
	readOut, readFD func(io.Reader) error) error {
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
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	defer pr.Close()
	cmd.ExtraFiles = []*os.File{pw} // descriptor 3 in the child (videoReadFD)
	stderr := newTail()
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	err = startLowPriority(cmd)
	// The child has its own copy now; ours would keep the reader below from
	// ever seeing the end of the list.
	pw.Close()
	if err != nil {
		return &ToolError{Tool: FFmpeg, Err: err}
	}

	var mu sync.Mutex
	var first error
	var wg sync.WaitGroup
	read := func(r io.Reader, fn func(io.Reader) error) {
		defer wg.Done()
		if err := fn(r); err != nil {
			mu.Lock()
			if first == nil {
				first = err
			}
			mu.Unlock()
			cancel() // stop ffmpeg; the stream is not one we can prove anything about
		}
		_, _ = io.Copy(io.Discard, r)
	}
	wg.Add(2)
	go read(stdout, readOut)
	go read(pr, readFD)
	wg.Wait() // both outputs at their end: ffmpeg closed them or was stopped
	werr := cmd.Wait()
	switch {
	case parent.Err() != nil:
		return fmt.Errorf("%s read cancelled: %w", what, parent.Err())
	case werr != nil && (first == nil || exitedOnItsOwn(cmd)):
		return &ToolError{Tool: FFmpeg, Err: werr, Stderr: stderr.String()}
	case first != nil:
		return fmt.Errorf("%s of %s: %w", what, filepath.Base(media), first)
	}
	return nil
}

// validTimeBase: "<num>/<den>", both positive.
func validTimeBase(tb string) bool {
	a, b, ok := strings.Cut(tb, "/")
	x, xerr := strconv.ParseInt(a, 10, 64)
	y, yerr := strconv.ParseInt(b, 10, 64)
	return ok && xerr == nil && yerr == nil && x > 0 && y > 0
}

// adler32Hex is how framecrc prints a packet's checksum.
var adler32Hex = regexp.MustCompile(`^0x[0-9a-f]{8}$`)

// errFrameCRCTimeBase: the packet list is in another time base than the
// caller's, so its timestamps would be read wrong.
var errFrameCRCTimeBase = errors.New("framecrc: time base differs from the stream's")

// eachFrameCRC reads framecrc output (libavformat/framecrcenc.c) for exactly
// one output stream and hands each packet to fn:
//
//	#tb 0: 1/1000
//	#media_type 0: video … (more comment lines)
//	0,        -80,          0,       40,     4358, 0x41b57dc3
//	0,        -40,        160,       40,     1805, 0x2cc8828f, F=0x0
//	0,     126000,     133200,     3600,     6770, 0x104fb9cd, S=1, MPEGTS Stream ID, 1, 0x00e000e0
//
// A packet line is "stream, dts, pts, duration, size, checksum", then
// "F=0x<flags>" when the flags are anything but key frame alone, then the
// side data ("S=n, …", whose layout changed between ffmpeg versions and is
// not read). The stream's time base line must come before the first packet
// and equal timeBase; every packet must belong to stream 0. A stream with no
// packet is an error (errNoPackets), as is anything unreadable.
func eachFrameCRC(r io.Reader, timeBase string, fn func(Packet) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	tb, line, packets := "", 0, 0
	for sc.Scan() {
		line++
		l := strings.TrimSpace(sc.Text())
		switch {
		case l == "":
			continue
		case strings.HasPrefix(l, "#tb "):
			st, got, err := parseTimeBase(l, 1)
			if err != nil || st != 0 {
				return fmt.Errorf("framecrc line %d: unreadable time base line %q", line, l)
			}
			if tb != "" {
				return fmt.Errorf("framecrc line %d: a second time base", line)
			}
			if got != timeBase {
				return fmt.Errorf("%w: %s, want %s", errFrameCRCTimeBase, got, timeBase)
			}
			tb = got
			continue
		case strings.HasPrefix(l, "#"):
			continue
		}
		if tb == "" {
			return fmt.Errorf("framecrc line %d: packet before the time base", line)
		}
		p, err := parseFrameCRCLine(l)
		if err != nil {
			return fmt.Errorf("framecrc line %d: %w", line, err)
		}
		packets++
		if err := fn(p); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("framecrc: %w", err)
	}
	if packets == 0 {
		return errNoPackets
	}
	return nil
}

// parseFrameCRCLine reads one framecrc packet line of output stream 0.
func parseFrameCRCLine(l string) (Packet, error) {
	f := strings.Split(l, ",")
	for i := range f {
		f[i] = strings.TrimSpace(f[i])
	}
	if len(f) < 6 || f[0] != "0" {
		return Packet{}, fmt.Errorf("unreadable packet line %q", l)
	}
	var n [4]int64
	for i := range n {
		v, err := strconv.ParseInt(f[1+i], 10, 64)
		if err != nil {
			return Packet{}, fmt.Errorf("unreadable packet line %q", l)
		}
		n[i] = v
	}
	// n[0], the decoding timestamp, is not reported: ffmpeg guesses it where
	// the file has none (see VideoPacketsDigest).
	pts, dur, size := n[1], n[2], n[3]
	if size < 0 || !adler32Hex.MatchString(f[5]) {
		return Packet{}, fmt.Errorf("unreadable packet line %q", l)
	}
	p := Packet{Duration: dur, Key: true}
	// ffmpeg prints a missing timestamp as AV_NOPTS_VALUE, INT64_MIN.
	if pts != math.MinInt64 {
		p.PTS, p.HasPTS = pts, true
	}
	rest := f[6:]
	if len(rest) > 0 && strings.HasPrefix(rest[0], "F=") {
		flags, err := strconv.ParseUint(strings.TrimPrefix(rest[0], "F=0x"), 16, 32)
		if err != nil || !strings.HasPrefix(rest[0], "F=0x") {
			return Packet{}, fmt.Errorf("unreadable flags in packet line %q", l)
		}
		p.Key = flags&1 != 0 // AV_PKT_FLAG_KEY
		rest = rest[1:]
	}
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "S=") {
		return Packet{}, fmt.Errorf("unreadable packet line %q", l)
	}
	return p, nil
}
