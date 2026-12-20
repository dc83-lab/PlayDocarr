package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Probe is what ffprobe reports about a whole file: the facts verification
// compares between an original and its converted copy.
type Probe struct {
	Streams  []Stream  `json:"streams"`
	Format   Format    `json:"format"`
	Chapters []Chapter `json:"chapters"`
}

// Stream is one track of a file.
// AttachedPicture: a cover image (a Matroska image attachment, which ffprobe
// lists as a video stream with the attached_pic disposition), not a track.
func (s Stream) AttachedPicture() bool { return s.Disposition["attached_pic"] == 1 }

type Stream struct {
	Index          int               `json:"index"`
	CodecType      string            `json:"codec_type"`
	CodecName      string            `json:"codec_name"`
	CodecTagString string            `json:"codec_tag_string"`
	Profile        string            `json:"profile"`
	Width          int               `json:"width"`
	Height         int               `json:"height"`
	PixFmt         string            `json:"pix_fmt"`
	ColorRange     string            `json:"color_range"`
	ColorSpace     string            `json:"color_space"`
	ColorTransfer  string            `json:"color_transfer"`
	ColorPrimaries string            `json:"color_primaries"`
	RFrameRate     string            `json:"r_frame_rate"`
	AvgFrameRate   string            `json:"avg_frame_rate"`
	TimeBase       string            `json:"time_base"`
	StartPTS       int64             `json:"start_pts"`
	Channels       int               `json:"channels"`
	ChannelLayout  string            `json:"channel_layout"` // ffmpeg's name, e.g. "5.1(side)"; a channel list for an unnamed layout; empty when unknown
	SampleRate     string            `json:"sample_rate"`
	Disposition    map[string]int    `json:"disposition"`
	Tags           map[string]string `json:"tags"`
	SideData       []SideData        `json:"side_data_list"`
}

// SideData is one entry of a stream's side data. Only the fields of the
// Dolby Vision configuration record and of the HDR10 static metadata
// (mastering display, content light level) are kept.
type SideData struct {
	Type          string `json:"side_data_type"`
	DVProfile     int    `json:"dv_profile"`
	DVLevel       int    `json:"dv_level"`
	RPUPresent    int    `json:"rpu_present_flag"`
	ELPresent     int    `json:"el_present_flag"`
	BLPresent     int    `json:"bl_present_flag"`
	Compatibility int    `json:"dv_bl_signal_compatibility_id"`

	// Mastering display metadata: chromaticities and luminances as ffprobe
	// prints them, rationals such as "34000/50000".
	RedX         string `json:"red_x"`
	RedY         string `json:"red_y"`
	GreenX       string `json:"green_x"`
	GreenY       string `json:"green_y"`
	BlueX        string `json:"blue_x"`
	BlueY        string `json:"blue_y"`
	WhitePointX  string `json:"white_point_x"`
	WhitePointY  string `json:"white_point_y"`
	MinLuminance string `json:"min_luminance"`
	MaxLuminance string `json:"max_luminance"`

	// Content light level metadata, in cd/m².
	MaxContent int `json:"max_content"`
	MaxAverage int `json:"max_average"`
}

// How ffprobe names the side data kinds the service reads.
const (
	DoviConfigType       = "DOVI configuration record"
	MasteringDisplayType = "Mastering display metadata"
	ContentLightType     = "Content light level metadata"
)

// DoviConfig returns the stream's Dolby Vision configuration record, if any.
func (s Stream) DoviConfig() (SideData, bool) { return s.sideData(DoviConfigType) }

// MasteringDisplay returns the stream's mastering display metadata, if any.
func (s Stream) MasteringDisplay() (SideData, bool) { return s.sideData(MasteringDisplayType) }

// ContentLight returns the stream's content light level metadata, if any.
func (s Stream) ContentLight() (SideData, bool) { return s.sideData(ContentLightType) }

func (s Stream) sideData(kind string) (SideData, bool) {
	for _, sd := range s.SideData {
		if sd.Type == kind {
			return sd, true
		}
	}
	return SideData{}, false
}

// Format is the container.
type Format struct {
	FormatName string `json:"format_name"`
	Duration   string `json:"duration"`
	// StartTime is the file's first timestamp in decimal seconds (ffprobe's
	// start_time; may be negative, empty when unknown).
	StartTime string            `json:"start_time"`
	NbStreams int               `json:"nb_streams"`
	Tags      map[string]string `json:"tags"`
}

// Chapter is one chapter mark.
type Chapter struct {
	Start    int64             `json:"start"`
	End      int64             `json:"end"`
	TimeBase string            `json:"time_base"`
	Tags     map[string]string `json:"tags"`
}

// probeOutputLimit bounds ffprobe's JSON. Hundreds of tracks and chapters fit
// in far less; more means the output is not what it claims to be.
const probeOutputLimit = 8 << 20

// ProbeFile reads the streams, container and chapters of a file. The file is
// only read.
func (s *Set) ProbeFile(ctx context.Context, mediaPath string) (Probe, error) {
	var p Probe
	if s == nil || s.FFprobePath == "" {
		return p, fmt.Errorf("%s: %w", FFprobe, ErrToolMissing)
	}
	media, err := filepath.Abs(mediaPath)
	if err != nil {
		return p, fmt.Errorf("media file: %w", err)
	}
	if err := regularFile(media); err != nil {
		return p, err
	}
	cmd := exec.CommandContext(ctx, s.FFprobePath, ffprobeFileArgs(media)...)
	var stdout bytes.Buffer
	lw := &limitWriter{w: &stdout, n: probeOutputLimit + 1}
	stderr := newTail()
	cmd.Stdout = lw
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	if err := startLowPriority(cmd); err != nil {
		return p, &ToolError{Tool: FFprobe, Err: err}
	}
	if err := cmd.Wait(); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return p, fmt.Errorf("probe cancelled: %w", cerr)
		}
		return p, &ToolError{Tool: FFprobe, Err: err, Stderr: stderr.String()}
	}
	if stdout.Len() > probeOutputLimit {
		return p, &ToolError{Tool: FFprobe, Err: fmt.Errorf("output larger than %d bytes", probeOutputLimit)}
	}
	if err := json.Unmarshal(stdout.Bytes(), &p); err != nil {
		return p, fmt.Errorf("%s output unreadable: %w", FFprobe, err)
	}
	return p, nil
}

// Packet is one packet of a stream, in the stream's time base.
type Packet struct {
	PTS, DTS int64
	HasPTS   bool
	HasDTS   bool
	Duration int64
	Key      bool
}

// Packets calls fn for every packet of one stream, in file order, without
// holding them in memory (a feature film has ~170 000 video packets). An
// error from fn stops ffprobe and is returned.
func (s *Set) Packets(ctx context.Context, mediaPath string, streamIndex int, fn func(Packet) error) error {
	if streamIndex < 0 {
		return fmt.Errorf("stream index %d", streamIndex)
	}
	return s.readPackets(ctx, mediaPath, ffprobePacketsArgs, streamIndex, func(_ int, p Packet) error { return fn(p) })
}

// AllPackets calls fn for every packet of every stream, in file order, with
// the packet's absolute stream index: one read of the file gives the
// timeline of all its streams. Nothing is held in memory.
func (s *Set) AllPackets(ctx context.Context, mediaPath string, fn func(stream int, p Packet) error) error {
	return s.readPackets(ctx, mediaPath, func(media string, _ int) []string { return ffprobeAllPacketsArgs(media) }, -1, fn)
}

// readPackets runs ffprobe with args and hands each packet line to fn. With
// stream >= 0 the lines are "pts,dts,duration,flags" of that stream; with -1
// they lead with the stream index.
func (s *Set) readPackets(ctx context.Context, mediaPath string, args func(string, int) []string, stream int, fn func(int, Packet) error) error {
	if s == nil || s.FFprobePath == "" {
		return fmt.Errorf("%s: %w", FFprobe, ErrToolMissing)
	}
	media, err := filepath.Abs(mediaPath)
	if err != nil {
		return fmt.Errorf("media file: %w", err)
	}
	if err := regularFile(media); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.FFprobePath, args(media, stream)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := newTail()
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	if err := startLowPriority(cmd); err != nil {
		return &ToolError{Tool: FFprobe, Err: err}
	}
	sc := bufio.NewScanner(stdout)
	var stop error
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		st, rest := stream, line
		var err error
		if stream < 0 {
			st, rest, err = cutStreamIndex(line)
		}
		var pk Packet
		if err == nil {
			pk, err = parsePacket(rest)
		}
		if err == nil {
			err = fn(st, pk)
		}
		if err != nil {
			stop = err
			cancel()
			break
		}
	}
	if stop == nil {
		stop = sc.Err()
	}
	werr := cmd.Wait()
	if stop != nil {
		return stop
	}
	if werr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("probe cancelled: %w", cerr)
		}
		return &ToolError{Tool: FFprobe, Err: werr, Stderr: stderr.String()}
	}
	return nil
}

// cutStreamIndex splits "stream_index,pts,dts,duration,flags" into the
// stream index and the rest.
func cutStreamIndex(line string) (int, string, error) {
	idx, rest, ok := strings.Cut(line, ",")
	n, err := strconv.Atoi(idx)
	if !ok || err != nil || n < 0 {
		return 0, "", fmt.Errorf("%s packet line %q: no stream index", FFprobe, line)
	}
	return n, rest, nil
}

// parsePacket reads "pts,dts,duration,flags".
func parsePacket(line string) (Packet, error) {
	var p Packet
	f := strings.Split(line, ",")
	if len(f) < 4 {
		return p, fmt.Errorf("%s packet line %q", FFprobe, line)
	}
	num := func(s string) (int64, bool, error) {
		if s == "N/A" || s == "" {
			return 0, false, nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		return v, err == nil, err
	}
	var err error
	if p.PTS, p.HasPTS, err = num(f[0]); err != nil {
		return p, fmt.Errorf("%s packet line %q: %w", FFprobe, line, err)
	}
	if p.DTS, p.HasDTS, err = num(f[1]); err != nil {
		return p, fmt.Errorf("%s packet line %q: %w", FFprobe, line, err)
	}
	if p.Duration, _, err = num(f[2]); err != nil {
		return p, fmt.Errorf("%s packet line %q: %w", FFprobe, line, err)
	}
	p.Key = strings.HasPrefix(f[3], "K")
	return p, nil
}
