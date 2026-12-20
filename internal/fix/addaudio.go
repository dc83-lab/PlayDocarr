package fix

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// AudioPlan is what the added-track recipe decides from the original's
// probe: the tools.AddAudioSpec fields but the two paths. Every value is an
// enumerated constant or a stream index or tag read from the probe; nothing
// comes from data or a request.
type AudioPlan struct {
	Streams      []int // every original stream, in output order (attachments last)
	Source       int   // the stream the new track is encoded from
	After        int   // the new track's position: after this many copied streams
	Layout       tools.AudioLayout
	Rate         tools.AudioRate
	Bitrate      tools.AudioBitrate
	Language     string // the source's, "" when it has none
	Title        string // "E-AC-3 <layout> (from <DTS|TrueHD>)"
	ClearDefault int    // the source copy's output index (its default flag is cleared), -1 none
}

// Spec is the plan as AddAudio's argument for one original and one claimed
// partial.
func (p AudioPlan) Spec(in, out string) tools.AddAudioSpec {
	return tools.AddAudioSpec{In: in, Out: out, Streams: p.Streams, Source: p.Source, After: p.After,
		Layout: p.Layout, Rate: p.Rate, Bitrate: p.Bitrate, Language: p.Language, Title: p.Title, ClearDefault: p.ClearDefault}
}

// Track is the plan as the added-track proof names it: the new track sits at
// output index After (every stream before it is a track, attachments
// follow), encoded from Source.
func (p AudioPlan) Track() verify.AddedTrack {
	return verify.AddedTrack{Index: p.After, Source: p.Source, Layout: string(p.Layout), Channels: p.Layout.Channels(),
		Rate: strconv.Itoa(int(p.Rate))}
}

// addAudioSources are the source codecs (ffprobe codec names) a track is
// added from, with the name the new track's title gives them. Each entry is
// proved end to end — AudioSource, Toolbox.AddAudio, StreamIdentityAdded,
// the decoded sound and the sample pictures — by a case of
// TestRealAddEAC3PublishesAVerifiedCopy in addaudio_real_test.go:
//
//	dts     "dts 5.1(side) with a second dts track", "dts stereo 44.1 kHz"
//	truehd  "truehd 5.1(side) 96 kHz"
//
// "dts" is every DTS profile (core, DTS-HD MA, DTS:X): ffmpeg can generate
// only the core, so a DTS-HD MA file is first proved in the live check; any
// decode the checks do not trust fails that copy. Anything else is refused:
// unknown is never proved.
var addAudioSources = map[string]string{
	"dts":    "DTS",
	"truehd": "TrueHD",
}

// addedLayouts maps the source track's channel layout (ffprobe's name) to
// the layout the new track is encoded to. AC-3 does not tell back from side
// surrounds: an E-AC-3 track encoded as "quad", "5.0" or "5.1" reads back as
// "quad(side)", "5.0(side)" and "5.1(side)" (measured with ffmpeg 9.1,
// 2026-12-10), so those sources are encoded to the side layout, which the
// proof then finds. "7.1" (more than the encoder's six channels) is
// downmixed to "5.1(side)" by ffmpeg's default matrix (internal/tools
// TestRealAddAudio's PCM 7.1 case). Any other layout, an unnamed one
// included, is refused.
var addedLayouts = map[string]tools.AudioLayout{
	"mono": tools.LayoutMono, "stereo": tools.LayoutStereo, "2.1": tools.Layout21,
	"3.0": tools.Layout30, "3.0(back)": tools.Layout30Back, "3.1": tools.Layout31,
	"4.0": tools.Layout40, "quad": tools.LayoutQuadSide, "quad(side)": tools.LayoutQuadSide, "4.1": tools.Layout41,
	"5.0": tools.Layout50Side, "5.0(side)": tools.Layout50Side,
	"5.1": tools.Layout51Side, "5.1(side)": tools.Layout51Side,
	"7.1": tools.Layout51Side,
}

// addedRate is the new track's sample rate: the source's when the encoder
// takes it (48, 44.1 or 32 kHz), otherwise 48 kHz.
func addedRate(source string) (tools.AudioRate, error) {
	v, err := strconv.Atoi(source)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("%w: unreadable sample rate %q", ErrUnsupported, source)
	}
	switch r := tools.AudioRate(v); r {
	case tools.Rate48k, tools.Rate44k1, tools.Rate32k:
		return r, nil
	}
	return tools.Rate48k, nil
}

// addedTrackBytes is an upper bound of the new track's size in a copy of a
// film of duration (ffprobe's decimal seconds) at bitrate: its bytes plus 2 %
// for the container's framing of them, so the free-space check sizes the copy
// as the original plus this. An unknown duration is refused: the copy's size
// cannot be bounded then.
func addedTrackBytes(duration string, bitrate tools.AudioBitrate) (int64, error) {
	secs, err := strconv.ParseFloat(duration, 64)
	if err != nil || secs <= 0 || math.IsInf(secs, 0) || math.IsNaN(secs) {
		return 0, fmt.Errorf("%w: the original's duration %q is not known, so the copy's size cannot be bounded", ErrUnsupported, duration)
	}
	return int64(math.Ceil(secs*float64(bitrate)*1000/8*1.02)) + 1<<20, nil
}

// addedBitrate is the new track's bitrate by its channel count: 640 kb/s for
// three to six channels, 256 kb/s stereo, 128 kb/s mono.
func addedBitrate(l tools.AudioLayout) tools.AudioBitrate {
	switch l.Channels() {
	case 1:
		return tools.Bitrate128
	case 2:
		return tools.Bitrate256
	}
	return tools.Bitrate640
}

// AddedTrackWords says, for a person approving the fix before it runs, what
// the added track will be: made from a track of codec (the media server's
// name, as Jellyfin gives it) with channels channels (0 = not said). The fix
// decides the layout and bitrate from its own probe of the file (AudioSource,
// addedBitrate); these words follow the same rule by channel count.
func AddedTrackWords(codec string, channels int) string {
	from, ok := addAudioSources[strings.ToLower(codec)]
	if !ok {
		from = codec
	}
	var layout string
	rate := tools.Bitrate640
	switch {
	case channels == 1:
		layout, rate = "mono ", tools.Bitrate128
	case channels == 2:
		layout, rate = "stereo ", tools.Bitrate256
	case channels == 6:
		layout = "5.1 "
	case channels == 8:
		layout = "5.1 (downmixed from 7.1) "
	case channels > 2:
		layout = fmt.Sprintf("%d-channel ", channels)
	default:
		return "an E-AC-3 track made from the " + from + " track (its layout and bitrate follow the original's), " +
			"set as the default; the original track stays"
	}
	return fmt.Sprintf("an E-AC-3 %strack at %d kb/s made from the %s track, set as the default; the original track stays",
		layout, int(rate), from)
}

// AudioSource is the added-track recipe's source rule. It accepts a Matroska
// file whose first video stream is a picture track; whose streams are video,
// audio, subtitles Matroska carries by copy (matroskaSubtitles) and
// attachments after every other stream; that has at least one audio track,
// none of them E-AC-3 already and at most one marked default; and whose
// default audio track (else its first) is in addAudioSources with a layout in
// addedLayouts and a readable sample rate. It returns the plan: every stream
// in its original order with the new track before the attachments, made the
// default, the source's default flag cleared. A cover image is refused: in
// an ffmpeg copy beside an added track it came back as a video track without
// its cover flag (ffmpeg 9.1, 2026-12-10). The file analysis of kind audio
// asks the same rule (AudioRefusal), so it never accepts what the fix
// refuses. Every refusal wraps ErrUnsupported.
func AudioSource(p tools.Probe) (AudioPlan, error) {
	if !strings.Contains(p.Format.FormatName, "matroska") {
		return AudioPlan{}, fmt.Errorf("%w: container %s: a track is added only to a Matroska file in this version", ErrUnsupported,
			orUnknown(p.Format.FormatName))
	}
	firstVideo, attachments := -1, 0
	var audio []int // positions in p.Streams
	for i, s := range p.Streams {
		if s.CodecType != "attachment" && attachments > 0 {
			return AudioPlan{}, fmt.Errorf("%w: stream %d follows an attachment; the copy would reorder the streams", ErrUnsupported, s.Index)
		}
		switch s.CodecType {
		case "video":
			if s.AttachedPicture() {
				return AudioPlan{}, fmt.Errorf("%w: stream %d is a cover image; carrying one beside an added track is not proved in this version",
					ErrUnsupported, s.Index)
			}
			if firstVideo < 0 {
				firstVideo = i
			}
		case "audio":
			if s.CodecName == "eac3" {
				return AudioPlan{}, fmt.Errorf("%w: the file already has an E-AC-3 track (stream %d)", ErrUnsupported, s.Index)
			}
			audio = append(audio, i)
		case "subtitle":
			if !matroskaSubtitles[s.CodecName] {
				return AudioPlan{}, fmt.Errorf("%w: stream %d is a %s subtitle, not known to be carried by copy", ErrUnsupported,
					s.Index, orUnknown(s.CodecName))
			}
		case "attachment":
			attachments++
		default:
			return AudioPlan{}, fmt.Errorf("%w: stream %d is of type %s; the copy would drop it", ErrUnsupported, s.Index, orUnknown(s.CodecType))
		}
	}
	if firstVideo < 0 {
		return AudioPlan{}, fmt.Errorf("%w: no video track", ErrUnsupported)
	}
	if err := pictureDecodable(p.Streams[firstVideo]); err != nil {
		return AudioPlan{}, err
	}
	if len(audio) == 0 {
		return AudioPlan{}, fmt.Errorf("%w: no audio track", ErrUnsupported)
	}
	sp := audio[0]
	defaults := 0
	for _, i := range audio {
		if p.Streams[i].Disposition["default"] != 0 {
			if defaults == 0 {
				sp = i
			}
			defaults++
		}
	}
	if defaults > 1 {
		return AudioPlan{}, fmt.Errorf("%w: %d audio tracks are marked default; which one a player picks is not known", ErrUnsupported, defaults)
	}
	src := p.Streams[sp]
	from, ok := addAudioSources[src.CodecName]
	if !ok {
		return AudioPlan{}, fmt.Errorf("%w: %s: adding a track from it is not proved in this version", ErrUnsupported, orUnknown(src.CodecName))
	}
	layout, ok := addedLayouts[src.ChannelLayout]
	if !ok {
		return AudioPlan{}, fmt.Errorf("%w: stream %d's channel layout %s: adding a track from it is not proved in this version",
			ErrUnsupported, src.Index, orUnknown(src.ChannelLayout))
	}
	rate, err := addedRate(src.SampleRate)
	if err != nil {
		return AudioPlan{}, err
	}
	language := src.Tags["language"]
	if err := tools.ValidTag(language); err != nil {
		return AudioPlan{}, fmt.Errorf("%w: stream %d's language tag: %v", ErrUnsupported, src.Index, err)
	}
	streams := make([]int, 0, len(p.Streams))
	for _, s := range p.Streams {
		streams = append(streams, s.Index)
	}
	clearAt := -1
	if src.Disposition["default"] != 0 {
		clearAt = sp // before the new track, so its output index is its position
	}
	return AudioPlan{
		Streams: streams, Source: src.Index, After: len(p.Streams) - attachments,
		Layout: layout, Rate: rate, Bitrate: addedBitrate(layout),
		Language: language, Title: fmt.Sprintf("E-AC-3 %s (from %s)", layout, from),
		ClearDefault: clearAt,
	}, nil
}

// AudioRefusal is AudioSource as a sentence for a person: "" when a track
// may be added to p, otherwise why not, without ErrUnsupported's generic
// prefix.
func AudioRefusal(p tools.Probe) string {
	_, err := AudioSource(p)
	if err == nil {
		return ""
	}
	return strings.TrimPrefix(err.Error(), ErrUnsupported.Error()+": ")
}
