package tools

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// Blob is the size and SHA-256 (lowercase hex) of a piece of bytes ffmpeg's
// framehash muxer reports: a packet's payload, one of its side data, or the
// stream's codec configuration.
type Blob struct {
	Size int64
	Hash string
}

// PacketHash is one packet of a stream as stored (after the allowed
// bitstream filter, if any). Its timestamps take no part in a packet
// comparison (time bases differ between containers, and the timeline has its
// own check); they are kept for the timeline of a stream whose filter changes
// how many packets it has (BSFPGSFrameMerge).
type PacketHash struct {
	Size int64
	Hash string
	// PTS (when HasPTS) and Duration are in TimeBase, the "#tb" of the
	// packet's output stream ("" when ffmpeg printed none), as the demuxer
	// reads them (ffmpegStreamPacketsArgs passes -copyts): like ffprobe's,
	// not yet measured from the file's start.
	PTS      int64
	HasPTS   bool
	Duration int64
	TimeBase string
	// SideData is the packet's side data in ffmpeg's order (nil when none):
	// codec configuration a filter or demuxer attached to the packet, skip
	// samples, and the like. Whether it takes part in a comparison is the
	// identity check's decision.
	SideData []Blob
}

// StreamHashes is the packet list of one stream.
type StreamHashes struct {
	// Extradata is the codec configuration ffmpeg holds for the stream
	// (avcC, AudioSpecificConfig, ...); nil when the stream has none.
	Extradata *Blob
	Packets   []PacketHash
}

// StreamPackets lists every packet of one stream of a file (absolute stream
// index) with its size and the SHA-256 of its bytes, in file order, through
// ffmpeg's framehash muxer (stream copy, nothing decoded). bsf is BSFNone or
// one of the filters on the fixed list (BSFADTSToASC); any other name is
// refused before ffmpeg starts. The list is returned only when ffmpeg read
// the whole stream and exited 0. The file is only read; ffmpeg runs at the
// lowest priority.
func (s *Set) StreamPackets(ctx context.Context, mediaPath string, stream int, bsf string) (StreamHashes, error) {
	var out StreamHashes
	extra, err := s.EachStreamPacket(ctx, mediaPath, stream, bsf, func(p PacketHash) error {
		out.Packets = append(out.Packets, p)
		return nil
	})
	if err != nil {
		return StreamHashes{}, err
	}
	out.Extradata = extra
	return out, nil
}

// EachStreamPacket reads the same packets as StreamPackets but hands them to
// fn one at a time, in file order, and keeps none: memory does not grow with
// the stream (a two-hour TrueHD track is millions of packets). It returns the
// stream's codec configuration (nil when none). fn may have been called for
// some packets when an error is returned; nothing read is then valid. An
// error from fn stops the read and is returned.
func (s *Set) EachStreamPacket(ctx context.Context, mediaPath string, stream int, bsf string, fn func(PacketHash) error) (*Blob, error) {
	extra, err := s.EachPacketHash(ctx, mediaPath, []PacketStream{{Index: stream, BSF: bsf}}, func(_ int, p PacketHash) error {
		return fn(p)
	})
	if err != nil {
		return nil, err
	}
	return extra[0], nil
}

// EachPacketHash is EachStreamPacket for several streams of one file in a
// single read: a film's twelve tracks cost one pass over the file, not
// twelve. fn gets each packet with the position in streams it belongs to:
// each stream's own packets in file order, the streams interleaved as
// ffmpeg's muxer orders them (by timestamp, not as stored); every stream
// must yield a packet or a codec configuration.
// The returned slice holds each stream's codec configuration by position
// (nil when none).
func (s *Set) EachPacketHash(ctx context.Context, mediaPath string, streams []PacketStream, fn func(i int, p PacketHash) error) ([]*Blob, error) {
	if _, err := ffmpegStreamPacketsArgs("/", streams); err != nil {
		return nil, err
	}
	what := "packets of stream " + strconv.Itoa(streams[0].Index)
	if len(streams) > 1 {
		what = fmt.Sprintf("packets of %d streams", len(streams))
	}
	var extra []*Blob
	err := s.readFFmpeg(ctx, mediaPath, what, func(media string) ([]string, error) {
		return ffmpegStreamPacketsArgs(media, streams)
	}, func(r io.Reader) error {
		var err error
		extra, err = eachPacketHash(r, streams, fn)
		return err
	})
	if err != nil {
		return nil, err
	}
	return extra, nil
}

// errNoPackets: the stream held no packet, so there is nothing to compare.
var errNoPackets = errors.New("framehash: the stream holds no packets")

// parseStreamPackets reads framehash output (format version 2,
// libavformat/hashenc.c) for exactly one output stream:
//
//	#format: frame checksums
//	#version: 2
//	#hash: SHA256
//	#extradata 0,                               2, <hex>        (only with codec configuration)
//	#tb 0: 1/48000 … (more comment lines)
//	#stream#, dts, pts, duration, size, hash
//	0,          0,          0,     1024,      371, <hex>
//	0,       1024,       1024,     1024,      372, <hex>, S=1,       10, <hex>
//
// Every packet line must belong to stream 0 (one stream is mapped), carry a
// SHA-256 and, when it has side data, exactly the count of entries "S=n"
// announces. Anything else is an error, never skipped.
func parseStreamPackets(r io.Reader) (StreamHashes, error) {
	var out StreamHashes
	extra, err := eachPacketHash(r, []PacketStream{{}}, func(_ int, p PacketHash) error {
		out.Packets = append(out.Packets, p)
		return nil
	})
	if err != nil {
		return StreamHashes{}, err
	}
	out.Extradata = extra[0]
	return out, nil
}

// eachPacketHash reads framehash output for len(streams) output streams
// (numbered 0..n-1, in the order they were mapped; packet lines of the
// streams interleaved in the muxer's order). A line naming any other output stream,
// a second codec configuration for one stream, or a stream left with neither
// packets nor configuration is an error.
func eachPacketHash(r io.Reader, streams []PacketStream, fn func(i int, p PacketHash) error) ([]*Blob, error) {
	n := len(streams)
	extra := make([]*Blob, n)
	tbs := make([]string, n)
	counts := make([]int, n)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	sawHash, line := false, 0
	for sc.Scan() {
		line++
		l := strings.TrimSpace(sc.Text())
		switch {
		case l == "":
			continue
		case strings.HasPrefix(l, "#hash:"):
			if h := strings.TrimSpace(strings.TrimPrefix(l, "#hash:")); h != "SHA256" {
				return nil, fmt.Errorf("framehash line %d: hash %q, want SHA256", line, h)
			}
			sawHash = true
			continue
		case strings.HasPrefix(l, "#extradata"):
			st, b, err := parseExtradata(l, n)
			if err != nil {
				return nil, fmt.Errorf("framehash line %d: %w", line, err)
			}
			if extra[st] != nil {
				return nil, fmt.Errorf("framehash line %d: a second codec configuration for output stream %d", line, st)
			}
			extra[st] = &b
			continue
		case strings.HasPrefix(l, "#tb "):
			st, tb, err := parseTimeBase(l, n)
			if err != nil {
				return nil, fmt.Errorf("framehash line %d: %w", line, err)
			}
			if tbs[st] != "" {
				return nil, fmt.Errorf("framehash line %d: a second time base for output stream %d", line, st)
			}
			tbs[st] = tb
			continue
		case strings.HasPrefix(l, "#"):
			continue
		}
		if !sawHash {
			return nil, fmt.Errorf("framehash line %d: packet before the #hash header", line)
		}
		st, p, err := parsePacketLine(l, n)
		if err != nil {
			return nil, fmt.Errorf("framehash line %d: %w", line, err)
		}
		counts[st]++
		p.TimeBase = tbs[st]
		if err := fn(st, p); err != nil {
			return nil, err
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("framehash: %w", err)
	}
	// An attachment stream (a font, a cover image file) has no packets: its
	// bytes are the stream's codec configuration. A stream with neither has
	// nothing to compare. Whether a stream kind may come without packets is
	// the identity check's decision.
	for i := range streams {
		if counts[i] == 0 && extra[i] == nil {
			if n == 1 {
				return nil, errNoPackets
			}
			return nil, fmt.Errorf("stream %d: %w", streams[i].Index, errNoPackets)
		}
	}
	return extra, nil
}

// parseExtradata reads "#extradata <stream>, <size>, <hash>" (a ":" after
// the stream number is accepted too) for one of n mapped output streams.
func parseExtradata(l string, n int) (int, Blob, error) {
	rest := strings.TrimSpace(strings.TrimPrefix(l, "#extradata"))
	i := strings.IndexAny(rest, ":,")
	if i < 0 {
		return 0, Blob{}, fmt.Errorf("unreadable extradata line %q", l)
	}
	st, err := outputStream(rest[:i], n)
	if err != nil {
		return 0, Blob{}, fmt.Errorf("extradata: %w", err)
	}
	f := strings.Split(rest[i+1:], ",")
	if len(f) != 2 {
		return 0, Blob{}, fmt.Errorf("unreadable extradata line %q", l)
	}
	b, err := parseBlob(f[0], f[1])
	return st, b, err
}

// parseTimeBase reads "#tb <stream>: <num>/<den>" for one of n mapped
// output streams; both numbers must be positive.
func parseTimeBase(l string, n int) (int, string, error) {
	num, tb, ok := strings.Cut(strings.TrimPrefix(l, "#tb "), ":")
	if !ok {
		return 0, "", fmt.Errorf("unreadable time base line %q", l)
	}
	st, err := outputStream(num, n)
	if err != nil {
		return 0, "", fmt.Errorf("time base: %w", err)
	}
	tb = strings.TrimSpace(tb)
	a, b, ok := strings.Cut(tb, "/")
	x, xerr := strconv.ParseInt(a, 10, 64)
	y, yerr := strconv.ParseInt(b, 10, 64)
	if !ok || xerr != nil || yerr != nil || x <= 0 || y <= 0 {
		return 0, "", fmt.Errorf("unreadable time base line %q", l)
	}
	return st, tb, nil
}

// outputStream reads an output stream number that must name one of the n
// mapped streams.
func outputStream(s string, n int) (int, error) {
	s = strings.TrimSpace(s)
	st, err := strconv.Atoi(s)
	if err != nil || st < 0 || st >= n || strconv.Itoa(st) != s {
		return 0, fmt.Errorf("output stream %q; %d mapped", s, n)
	}
	return st, nil
}

// parsePacketLine reads "<stream>, dts, pts, duration, size, hash[, S=n,
// size, hash…]" for one of n mapped output streams.
func parsePacketLine(l string, n int) (int, PacketHash, error) {
	f := strings.Split(l, ",")
	for i := range f {
		f[i] = strings.TrimSpace(f[i])
	}
	if len(f) < 6 {
		return 0, PacketHash{}, fmt.Errorf("unreadable packet line %q", l)
	}
	st, err := outputStream(f[0], n)
	if err != nil {
		return 0, PacketHash{}, fmt.Errorf("packet line %q: %w", l, err)
	}
	b, err := parseBlob(f[4], f[5])
	if err != nil {
		return 0, PacketHash{}, fmt.Errorf("packet line %q: %w", l, err)
	}
	pts, err1 := strconv.ParseInt(f[2], 10, 64)
	dur, err2 := strconv.ParseInt(f[3], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, PacketHash{}, fmt.Errorf("unreadable timestamps in packet line %q", l)
	}
	p := PacketHash{Size: b.Size, Hash: b.Hash, Duration: dur}
	// ffmpeg prints a missing timestamp as AV_NOPTS_VALUE, INT64_MIN.
	if pts != math.MinInt64 {
		p.PTS, p.HasPTS = pts, true
	}
	if len(f) == 6 {
		return st, p, nil
	}
	cnt, ok := strings.CutPrefix(f[6], "S=")
	k, err := strconv.Atoi(cnt)
	if !ok || err != nil || k < 1 || len(f) != 7+2*k {
		return 0, PacketHash{}, fmt.Errorf("unreadable side data in packet line %q", l)
	}
	for i := 7; i < len(f); i += 2 {
		sd, err := parseBlob(f[i], f[i+1])
		if err != nil {
			return 0, PacketHash{}, fmt.Errorf("side data in packet line %q: %w", l, err)
		}
		p.SideData = append(p.SideData, sd)
	}
	return st, p, nil
}

func parseBlob(size, hash string) (Blob, error) {
	size, hash = strings.TrimSpace(size), strings.TrimSpace(hash)
	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil || n < 0 {
		return Blob{}, fmt.Errorf("size %q is not a byte count", size)
	}
	if !sha256Hex.MatchString(hash) {
		return Blob{}, fmt.Errorf("%q is not a SHA-256", hash)
	}
	return Blob{Size: n, Hash: hash}, nil
}
