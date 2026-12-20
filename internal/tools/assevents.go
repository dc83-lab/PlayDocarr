package tools

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// SubtitleEvent is one dialogue event of an ASS/SSA track as its packet
// stores it. ffmpeg's demuxers hand every ASS/SSA event over in Matroska's
// layout, "ReadOrder,Layer,Style,Name,MarginL,MarginR,MarginV,Effect,Text",
// with the event's start as the packet's timestamp and its length as the
// packet's duration (Comment lines are not stored as packets).
type SubtitleEvent struct {
	// PTS (when HasPTS) and Duration are in the track's time base, as the
	// demuxer reads them: the container's timeline, not measured from the
	// file's start.
	PTS      int64
	HasPTS   bool
	Duration int64
	// Text is the event's Text field as stored: override blocks, \N and all.
	Text string
}

// SubtitleEvents is every event of one ASS/SSA track, in file order.
type SubtitleEvents struct {
	TimeBase string // e.g. "1/1000"
	Codec    string // "ass" or "ssa"
	Events   []SubtitleEvent
}

// assEventsOutputLimit bounds ffprobe's JSON for one subtitle track. A film's
// dialogue is a few hundred kilobytes of text, about four times that as a hex
// dump; more is not a subtitle track.
const assEventsOutputLimit = 64 << 20

// ffprobeASSEventsArgs prints, as JSON, one stream's codec and time base and
// every packet of it with its timestamp, duration and bytes (-show_data: a
// hex dump, ffprobe's only way to print a packet's payload). Nothing is
// decoded.
func ffprobeASSEventsArgs(absMediaPath string, streamIndex int) []string {
	return []string{
		"-v", "error",
		"-select_streams", strconv.Itoa(streamIndex),
		"-show_entries", "stream=index,codec_type,codec_name,time_base:packet=pts,duration,data",
		"-show_data",
		"-of", "json",
		"file:" + absMediaPath,
	}
}

// ASSEvents reads every dialogue event of one ASS/SSA track (absolute stream
// index) from its packets, without decoding or converting anything: the
// source the SRT proof compares a converted sidecar with. A stream that is not
// an ASS/SSA subtitle is refused with ErrExtractSRTRefused. The file is only
// read; ffprobe runs at the lowest priority.
func (s *Set) ASSEvents(ctx context.Context, mediaPath string, stream int) (SubtitleEvents, error) {
	if s == nil || s.FFprobePath == "" {
		return SubtitleEvents{}, fmt.Errorf("%s: %w", FFprobe, ErrToolMissing)
	}
	if stream < 0 {
		return SubtitleEvents{}, fmt.Errorf("ass events: stream index %d is negative", stream)
	}
	media, err := filepath.Abs(mediaPath)
	if err != nil {
		return SubtitleEvents{}, fmt.Errorf("media file: %w", err)
	}
	if err := regularFile(media); err != nil {
		return SubtitleEvents{}, err
	}
	cmd := exec.CommandContext(ctx, s.FFprobePath, ffprobeASSEventsArgs(media, stream)...)
	var stdout bytes.Buffer
	cmd.Stdout = &limitWriter{w: &stdout, n: assEventsOutputLimit + 1}
	stderr := newTail()
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	if err := startLowPriority(cmd); err != nil {
		return SubtitleEvents{}, &ToolError{Tool: FFprobe, Err: err}
	}
	if err := cmd.Wait(); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return SubtitleEvents{}, fmt.Errorf("ass events cancelled: %w", cerr)
		}
		return SubtitleEvents{}, &ToolError{Tool: FFprobe, Err: err, Stderr: stderr.String()}
	}
	if stdout.Len() > assEventsOutputLimit {
		return SubtitleEvents{}, &ToolError{Tool: FFprobe, Err: fmt.Errorf("output larger than %d bytes", assEventsOutputLimit)}
	}
	return parseASSEvents(stdout.Bytes(), stream)
}

// parseASSEvents reads ffprobeASSEventsArgs' JSON for stream.
func parseASSEvents(b []byte, stream int) (SubtitleEvents, error) {
	var doc struct {
		Streams []struct {
			Index     int    `json:"index"`
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			TimeBase  string `json:"time_base"`
		} `json:"streams"`
		Packets []struct {
			PTS      *int64 `json:"pts"`
			Duration *int64 `json:"duration"`
			Data     string `json:"data"`
		} `json:"packets"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return SubtitleEvents{}, fmt.Errorf("%s output unreadable: %w", FFprobe, err)
	}
	if len(doc.Streams) != 1 || doc.Streams[0].Index != stream {
		return SubtitleEvents{}, fmt.Errorf("%w: the file has no stream %d", ErrExtractSRTRefused, stream)
	}
	st := doc.Streams[0]
	if st.CodecType != "subtitle" || !srtSourceCodecs[st.CodecName] {
		return SubtitleEvents{}, fmt.Errorf("%w: stream %d is %s %s, not an ASS/SSA subtitle", ErrExtractSRTRefused, stream, st.CodecType, codecOrUnknown(st.CodecName))
	}
	out := SubtitleEvents{TimeBase: st.TimeBase, Codec: st.CodecName}
	for i, p := range doc.Packets {
		data, err := parseHexDump(p.Data)
		if err != nil {
			return SubtitleEvents{}, fmt.Errorf("%s packet %d of stream %d: %w", FFprobe, i+1, stream, err)
		}
		text, err := assEventText(data)
		if err != nil {
			return SubtitleEvents{}, fmt.Errorf("packet %d of stream %d: %w", i+1, stream, err)
		}
		if p.Duration == nil || *p.Duration <= 0 {
			return SubtitleEvents{}, fmt.Errorf("packet %d of stream %d has no duration: the event's end is unknown", i+1, stream)
		}
		ev := SubtitleEvent{Duration: *p.Duration, Text: text}
		if p.PTS != nil {
			ev.PTS, ev.HasPTS = *p.PTS, true
		}
		out.Events = append(out.Events, ev)
	}
	return out, nil
}

// assEventText is the Text field of a packet in Matroska's ASS layout: what
// follows the eighth comma (Text itself may hold commas).
func assEventText(data []byte) (string, error) {
	rest := string(data)
	for range 8 {
		_, after, ok := strings.Cut(rest, ",")
		if !ok {
			return "", errors.New("not an ASS event: fewer than nine fields")
		}
		rest = after
	}
	return rest, nil
}

// parseHexDump reads ffprobe's -show_data dump (libavutil's av_hex_dump
// layout as ffprobe prints it):
//
//	00000000: 302c 302c 4465 6661 756c 742c 2c30 2c30  0,0,Default,,0,0
//	00000010: 2c30 2c2c                                ,0,,
//
// Each line is an offset, up to sixteen bytes in groups of two, two spaces
// and the bytes as text. Every offset must follow on from the bytes before
// it and only the last line may be short.
func parseHexDump(dump string) ([]byte, error) {
	var out []byte
	short := false
	for _, line := range strings.Split(dump, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		off, rest, ok := strings.Cut(line, ": ")
		if !ok || len(off) != 8 {
			return nil, fmt.Errorf("hex dump line %q has no offset", line)
		}
		n, err := strconv.ParseUint(off, 16, 32)
		if err != nil || int(n) != len(out) {
			return nil, fmt.Errorf("hex dump line %q: offset, want %08x", line, len(out))
		}
		if short {
			return nil, fmt.Errorf("hex dump line %q follows a short line", line)
		}
		hexPart, _, _ := strings.Cut(rest, "  ")
		b, err := hex.DecodeString(strings.ReplaceAll(hexPart, " ", ""))
		if err != nil || len(b) == 0 || len(b) > 16 {
			return nil, fmt.Errorf("hex dump line %q: unreadable bytes", line)
		}
		short = len(b) < 16
		out = append(out, b...)
	}
	return out, nil
}
