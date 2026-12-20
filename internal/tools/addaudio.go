package tools

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// AudioLayout is a channel layout AddAudio may encode to and DecodeAudio may
// decode to, by ffmpeg's name for it.
type AudioLayout string

// The layouts ffmpeg's eac3 encoder lists under "Supported channel layouts"
// that carry a name (ffmpeg 9.1, `ffmpeg -h encoder=eac3`, 2026-12-10). The
// encoder also takes two unnamed ones (FC+LFE and FL+FR+LFE+BC); they are not
// offered: an unnamed or other layout is refused. Note ffmpeg's naming: "5.1"
// has back surrounds, "5.1(side)" side surrounds.
const (
	LayoutMono     AudioLayout = "mono"
	LayoutStereo   AudioLayout = "stereo"
	Layout21       AudioLayout = "2.1"
	Layout30       AudioLayout = "3.0"
	Layout30Back   AudioLayout = "3.0(back)"
	Layout31       AudioLayout = "3.1"
	Layout40       AudioLayout = "4.0"
	LayoutQuad     AudioLayout = "quad"
	LayoutQuadSide AudioLayout = "quad(side)"
	Layout41       AudioLayout = "4.1"
	Layout50       AudioLayout = "5.0"
	Layout50Side   AudioLayout = "5.0(side)"
	Layout51       AudioLayout = "5.1"
	Layout51Side   AudioLayout = "5.1(side)"
)

var audioLayoutChannels = map[AudioLayout]int{
	LayoutMono: 1, LayoutStereo: 2,
	Layout21: 3, Layout30: 3, Layout30Back: 3,
	Layout31: 4, Layout40: 4, LayoutQuad: 4, LayoutQuadSide: 4,
	Layout41: 5, Layout50: 5, Layout50Side: 5,
	Layout51: 6, Layout51Side: 6,
}

// Channels is the layout's channel count; 0 for a layout this package does
// not know.
func (l AudioLayout) Channels() int { return audioLayoutChannels[l] }

// AudioLayoutNamed returns the layout ffprobe or ffmpeg calls name, if it is
// one AddAudio can encode to.
func AudioLayoutNamed(name string) (AudioLayout, bool) {
	l := AudioLayout(name)
	return l, l.Channels() > 0
}

// AudioLayouts lists every layout AddAudio can encode to, fewest channels
// first.
func AudioLayouts() []AudioLayout {
	out := make([]AudioLayout, 0, len(audioLayoutChannels))
	for l := range audioLayoutChannels {
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b AudioLayout) int {
		if c := a.Channels() - b.Channels(); c != 0 {
			return c
		}
		return strings.Compare(string(a), string(b))
	})
	return out
}

// AudioRate is a sample rate AddAudio may encode at: the eac3 encoder's list.
type AudioRate int

const (
	Rate32k  AudioRate = 32000
	Rate44k1 AudioRate = 44100
	Rate48k  AudioRate = 48000
)

func (r AudioRate) valid() bool { return r == Rate32k || r == Rate44k1 || r == Rate48k }

// AudioBitrate is an encoded track's bitrate in kb/s.
type AudioBitrate int

// 640 kb/s is the highest rate AC-3 defines and a common E-AC-3 5.1 delivery
// rate; 256 kb/s for stereo, 128 kb/s for mono.
const (
	Bitrate640 AudioBitrate = 640
	Bitrate256 AudioBitrate = 256
	Bitrate128 AudioBitrate = 128
)

func (b AudioBitrate) valid() bool { return b == Bitrate640 || b == Bitrate256 || b == Bitrate128 }

// AddAudioSpec names one added track: In's streams listed in Streams are
// copied unchanged into Out (Matroska) in that order, and one new E-AC-3 track
// encoded from In's stream Source is placed after the first After of them.
// Source must itself be among Streams: the original track is always kept
// beside the new one. Both paths must be clean and absolute.
type AddAudioSpec struct {
	In      string // the source file; only ever read
	Out     string // an existing, empty file the caller claimed
	Streams []int  // every original stream index to copy, in output order
	Source  int    // the original stream to encode
	After   int    // output position of the new track: after this many copied streams
	Layout  AudioLayout
	Rate    AudioRate
	Bitrate AudioBitrate
	// Language and Title are written as the new track's tags; empty writes
	// nothing for that tag.
	Language, Title string
	// ClearDefault is the output index of Source's copy, whose default flag
	// is cleared (every other flag kept); -1 leaves every copied flag as it
	// was.
	ClearDefault int
}

// AddAudioResult reports a finished encode. Messages is the tail of what
// ffmpeg printed; a clean exit is not a verified copy.
type AddAudioResult struct {
	Messages string
}

// maxTagBytes bounds a tag AddAudio writes.
const maxTagBytes = 64

// outputIndex is where original stream position i (in Streams) lands in the
// output: the new track takes position After.
func (a AddAudioSpec) outputIndex(i int) int {
	if i < a.After {
		return i
	}
	return i + 1
}

func (a AddAudioSpec) check() error {
	for name, p := range map[string]string{"input": a.In, "output": a.Out} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("add audio: %s path %q is not a clean absolute path", name, p)
		}
	}
	if a.In == a.Out {
		return errors.New("add audio: input and output are the same path")
	}
	if len(a.Streams) == 0 {
		return errors.New("add audio: no stream to copy")
	}
	seen := map[int]bool{}
	src := -1
	for i, s := range a.Streams {
		if s < 0 || seen[s] {
			return fmt.Errorf("add audio: stream %d listed twice or negative", s)
		}
		seen[s] = true
		if s == a.Source {
			src = i
		}
	}
	if src < 0 {
		return fmt.Errorf("add audio: source stream %d is not among the copied streams", a.Source)
	}
	if a.After < 0 || a.After > len(a.Streams) {
		return fmt.Errorf("add audio: position %d is outside 0..%d", a.After, len(a.Streams))
	}
	if a.ClearDefault != -1 && a.ClearDefault != a.outputIndex(src) {
		return fmt.Errorf("add audio: output stream %d is not the source's copy (%d)", a.ClearDefault, a.outputIndex(src))
	}
	if a.Layout.Channels() == 0 {
		return fmt.Errorf("add audio: unknown channel layout %q", a.Layout)
	}
	if !a.Rate.valid() {
		return fmt.Errorf("add audio: sample rate %d is not one the encoder takes", a.Rate)
	}
	if !a.Bitrate.valid() {
		return fmt.Errorf("add audio: bitrate %d kb/s is not one this version uses", a.Bitrate)
	}
	for name, v := range map[string]string{"language": a.Language, "title": a.Title} {
		if err := tagValue(v); err != nil {
			return fmt.Errorf("add audio: %s: %w", name, err)
		}
	}
	if err := regularFile(a.In); err != nil {
		return err
	}
	fi, err := os.Lstat(a.Out)
	if err != nil {
		return fmt.Errorf("add audio: output: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != 0 {
		return fmt.Errorf("add audio: output %s must be the empty file the job claimed", a.Out)
	}
	if in, err := os.Stat(a.In); err == nil && os.SameFile(in, fi) {
		return errors.New("add audio: input and output are the same file")
	}
	return nil
}

// ValidTag is the rule AddAudio applies to Language and Title, for a caller
// that refuses a value before anything is claimed.
func ValidTag(v string) error { return tagValue(v) }

// tagValue refuses a tag that is not short, valid UTF-8 free of control
// characters.
func tagValue(v string) error {
	if len(v) > maxTagBytes {
		return fmt.Errorf("%d bytes, at most %d", len(v), maxTagBytes)
	}
	if !utf8.ValidString(v) {
		return errors.New("not valid UTF-8")
	}
	if strings.ContainsFunc(v, unicode.IsControl) {
		return errors.New("contains a control character")
	}
	return nil
}

// ffmpegAddAudioArgs is AddAudio's one argument list. For Streams [0 1 2 3]
// (video, DTS 5.1, subtitle, attachment), Source 1, After 3, Layout
// 5.1(side), Rate 48000, Bitrate 640, ClearDefault 1:
//
//	-nostdin -hide_banner -y -i file:In
//	-map 0:0 -map 0:1 -map 0:2 -map 0:1 -map 0:3
//	-map_metadata 0 -map_chapters 0
//	-c copy -c:3 eac3 -b:3 640k -ch_layout:3 5.1(side) -ar:3 48000
//	-disposition:3 default -disposition:1 -default
//	-metadata:s:3 language=eng -metadata:s:3 title=E-AC-3 5.1(side) (from DTS)
//	-f matroska file:Out
//
// The new track's disposition is set to default alone; "-default" removes the
// default flag from the source's copy and keeps its other flags. ffmpeg
// downmixes a source with more channels than Layout with its default matrix
// and resamples to Rate. -ch_layout is the per-stream spelling of ffmpeg 6.1
// and later (the older -channel_layout is not used); checked on ffmpeg 9.1,
// the image's version (with 8.0 the copy's timestamps shift and it fails
// verification: docs/decisions/2026-12-10-ffmpeg-9-1.md).
func ffmpegAddAudioArgs(a AddAudioSpec) []string {
	args := []string{"-nostdin", "-hide_banner", "-y", "-i", "file:" + a.In}
	for i, s := range a.Streams {
		if i == a.After {
			args = append(args, "-map", "0:"+strconv.Itoa(a.Source))
		}
		args = append(args, "-map", "0:"+strconv.Itoa(s))
	}
	if a.After == len(a.Streams) {
		args = append(args, "-map", "0:"+strconv.Itoa(a.Source))
	}
	n := strconv.Itoa(a.After)
	args = append(args,
		"-map_metadata", "0", "-map_chapters", "0",
		"-c", "copy",
		"-c:"+n, "eac3",
		"-b:"+n, strconv.Itoa(int(a.Bitrate))+"k",
		"-ch_layout:"+n, string(a.Layout),
		"-ar:"+n, strconv.Itoa(int(a.Rate)),
		"-disposition:"+n, "default",
	)
	if a.ClearDefault >= 0 {
		args = append(args, "-disposition:"+strconv.Itoa(a.ClearDefault), "-default")
	}
	if a.Language != "" {
		args = append(args, "-metadata:s:"+n, "language="+a.Language)
	}
	if a.Title != "" {
		args = append(args, "-metadata:s:"+n, "title="+a.Title)
	}
	args = append(args, ffmpegMatroskaMuxer()...)
	return append(args, "file:"+a.Out)
}

// AddAudio writes Out as In's listed streams copied unchanged plus one new
// E-AC-3 track encoded by ffmpeg's built-in eac3 encoder from In's stream
// Source (argument list: ffmpegAddAudioArgs). In is only ever read; Out must
// be the empty file the caller claimed and is written in place. AddAudio
// never removes Out: on a failure it is left to the caller that claimed it,
// as with Remux. A clean exit that wrote nothing is an error; a missing ffmpeg
// is ErrToolMissing. ffmpeg runs at the lowest CPU and I/O priority. A clean
// exit is not a verified copy: the caller proves every copied stream
// identical and the new track faithful.
func (s *Set) AddAudio(ctx context.Context, a AddAudioSpec) (AddAudioResult, error) {
	if s == nil || s.FFmpegPath == "" {
		return AddAudioResult{}, fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if err := a.check(); err != nil {
		return AddAudioResult{}, err
	}
	msgs, err := s.writeClaimed(ctx, "add audio", a.Out, ffmpegAddAudioArgs(a))
	if err != nil {
		return AddAudioResult{}, err
	}
	return AddAudioResult{Messages: msgs}, nil
}

// writeClaimed runs ffmpeg with argv, which writes the claimed, empty file
// out in place, and checks afterwards that out is still that file and is no
// longer empty. It returns the tail of ffmpeg's messages. what names the job
// in errors ("<what> cancelled").
func (s *Set) writeClaimed(ctx context.Context, what, out string, argv []string) (string, error) {
	claimed, err := os.Lstat(out)
	if err != nil {
		return "", fmt.Errorf("%s: output: %w", what, err)
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("%s cancelled: %w", what, err)
	}
	cmd := exec.CommandContext(ctx, s.FFmpegPath, argv...)
	msgs := newTail()
	cmd.Stdout = msgs
	cmd.Stderr = msgs
	cmd.WaitDelay = waitDelay
	if err := startLowPriority(cmd); err != nil {
		return "", &ToolError{Tool: FFmpeg, Err: err}
	}
	werr := cmd.Wait()
	if cerr := ctx.Err(); cerr != nil {
		return "", fmt.Errorf("%s cancelled: %w", what, cerr)
	}
	if werr != nil {
		return "", &ToolError{Tool: FFmpeg, Err: werr, Stderr: msgs.String()}
	}
	fi, err := os.Lstat(out)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return "", &ToolError{Tool: FFmpeg, Err: errors.New("exited cleanly but wrote no file"), Stderr: msgs.String()}
	}
	if !os.SameFile(claimed, fi) {
		return "", &ToolError{Tool: FFmpeg, Err: errors.New("the output path no longer names the claimed file")}
	}
	return msgs.String(), nil
}

// DecodeRate is the sample rate DecodeAudio returns.
const DecodeRate = 48000

// MaxDecodeWindow bounds one DecodeAudio call.
const MaxDecodeWindow = 10 * time.Second

// ffmpegDecodeAudioArgs decodes dur of one stream to interleaved 32-bit float
// PCM at DecodeRate in layout, on stdout. The demuxer seeks to seek (an
// input option, omitted when seek is ""), then the decoded samples are cut
// from trim after it (an output option, by the decoded frames' timestamps).
// An input seek alone is not sample-accurate: when the demuxer lands on a
// cluster whose first audio packet starts after the point, the packet that
// straddles it is dropped and nothing pads the gap — measured with ffmpeg 9.1
// on 2026-12-10 at a 1 s key frame of a Matroska file: a DTS window 2.7 ms
// and an E-AC-3 window 19 ms late, and an E-AC-3 track decoded "from 0"
// without its first frame. A source with other channels is up- or downmixed
// by ffmpeg's default matrix. -t is an output option (as an input option it
// cuts whole packets); even so ffmpeg's cut is by timestamp, and a 1 s window
// came back 8 ms short of E-AC-3 and 0.2 ms of PCM in Matroska. DecodeAudio
// therefore asks for decodeSlack more and cuts the samples to the window
// itself.
func ffmpegDecodeAudioArgs(absMediaPath string, stream int, seek, trim, dur string, layout AudioLayout) []string {
	args := []string{"-nostdin", "-v", "error"}
	if seek != "" {
		args = append(args, "-ss", seek)
	}
	return append(args,
		"-i", "file:"+absMediaPath,
		"-ss", trim,
		"-t", dur,
		"-map", "0:"+strconv.Itoa(stream),
		"-vn", "-sn", "-dn",
		"-ch_layout", string(layout), "-ar", strconv.Itoa(DecodeRate),
		"-c:a", "pcm_f32le", "-f", "f32le", "-",
	)
}

// DecodePreroll is how far before a window DecodeAudio seeks the demuxer;
// the decoder then walks to the window. More than any audio frame, so the
// packet that holds the window's first sample is always decoded.
const DecodePreroll = time.Second

// decodeSeek splits a window's start into the demuxer's seek ("" when the
// window starts within DecodePreroll of the file's start: no seek) and the
// cut after it, in seconds.
func decodeSeek(at time.Duration) (seek, trim string) {
	if at <= DecodePreroll {
		return "", secondsArg(at.Seconds())
	}
	return secondsArg((at - DecodePreroll).Seconds()), secondsArg(DecodePreroll.Seconds())
}

// decodeSlack is how much more than the window DecodeAudio asks ffmpeg for.
const decodeSlack = 250 * time.Millisecond

// windowFrames is how many sample frames a window of dur holds at DecodeRate.
func windowFrames(dur time.Duration) int {
	return int(math.Round(dur.Seconds() * DecodeRate))
}

// decodeCap is the most bytes DecodeAudio accepts for a window: the samples
// asked for plus one second (more than decodeSlack), so a broken file or tool
// cannot fill memory.
func decodeCap(dur time.Duration, layout AudioLayout) int64 {
	frames := int64(windowFrames(dur)) + DecodeRate
	return frames * int64(layout.Channels()) * 4
}

// ErrDecodeTooLong means ffmpeg wrote more audio than the window holds.
var ErrDecodeTooLong = errors.New("decoded audio is longer than the window asked for")

// DecodeAudio decodes dur (at most MaxDecodeWindow) of stream from at and
// returns its samples as interleaved float32 at DecodeRate in layout: exactly
// round(dur × DecodeRate) frames of layout.Channels() samples while the stream
// lasts. The window may come back shorter near the end of the stream; the
// caller decides what a short window means. The window starts where the
// decoded frames' timestamps say at is (ffmpegDecodeAudioArgs: the demuxer
// seeks DecodePreroll earlier); a caller comparing two tracks still measures
// their lag. The file is only read; ffmpeg runs at idle priority.
func (s *Set) DecodeAudio(ctx context.Context, path string, stream int, at, dur time.Duration, layout AudioLayout) ([]float32, error) {
	if stream < 0 {
		return nil, fmt.Errorf("stream index %d", stream)
	}
	if at < 0 || dur <= 0 || dur > MaxDecodeWindow {
		return nil, fmt.Errorf("decode window %v from %v is outside (0, %v] from the start", dur, at, MaxDecodeWindow)
	}
	if layout.Channels() == 0 {
		return nil, fmt.Errorf("decode: unknown channel layout %q", layout)
	}
	limit := decodeCap(dur, layout)
	var samples []float32
	seek, trim := decodeSeek(at)
	err := s.readFFmpeg(ctx, path, "decoded audio", func(media string) ([]string, error) {
		return ffmpegDecodeAudioArgs(media, stream, seek, trim, secondsArg((dur + decodeSlack).Seconds()), layout), nil
	}, func(r io.Reader) error {
		var err error
		samples, err = readF32(r, limit, layout.Channels())
		return err
	})
	if err != nil {
		return nil, err
	}
	if n := windowFrames(dur) * layout.Channels(); len(samples) > n {
		samples = samples[:n:n]
	}
	return samples, nil
}

// readF32 reads little-endian float32 samples, at most limit bytes, in whole
// frames of channels samples.
func readF32(r io.Reader, limit int64, channels int) ([]float32, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w (more than %d bytes)", ErrDecodeTooLong, limit)
	}
	if len(data)%(4*channels) != 0 {
		return nil, fmt.Errorf("decoded audio ends mid-frame (%d bytes, %d channels)", len(data), channels)
	}
	out := make([]float32, len(data)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
	}
	return out, nil
}

func ffmpegEncodersArgs() []string { return []string{"-hide_banner", "-encoders"} }

var encoderName = regexp.MustCompile(`^[a-z0-9_]+$`)

// HasEncoder reports whether this ffmpeg lists an encoder of that exact name
// in `ffmpeg -hide_banner -encoders`.
func (s *Set) HasEncoder(ctx context.Context, name string) (bool, error) {
	if s == nil || s.FFmpegPath == "" {
		return false, fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if !encoderName.MatchString(name) {
		return false, fmt.Errorf("encoder name %q", name)
	}
	out, err := s.outputLimit(ctx, FFmpeg, s.FFmpegPath, ffmpegEncodersArgs(), 1<<20)
	if err != nil {
		return false, err
	}
	names, err := parseEncoders(out)
	if err != nil {
		return false, err
	}
	return slices.Contains(names, name), nil
}

// parseEncoders reads the encoder names of `ffmpeg -encoders`: a legend, a
// line of dashes, then one line per encoder, "<6 flag characters> <name>
// <description>". A listing without the dashes line or without one encoder
// is refused.
func parseEncoders(out string) ([]string, error) {
	var names []string
	listed := false
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !listed {
			listed = line != "" && strings.Trim(line, "-") == ""
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 || len(f[0]) != 6 || !encoderName.MatchString(f[1]) {
			continue
		}
		names = append(names, f[1])
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errors.New("ffmpeg -encoders: no encoder listed")
	}
	return names, nil
}
