package arr

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// The stream data check. After a replace or its undo the file under the
// managed name is another one, and an *arr that did not read it again keeps
// showing the old file's streams (and its old size, which a size condition
// of a custom format reads). The size and
// media info the *arr answers with are compared with the file as this service
// read it; the result is only reported.
//
// An *arr reads a file again on a rescan only when its size differs from the
// stored one, so an old size means the file was not read again.

// MediaInfo is what an *arr stored about a file's streams (mediaInfo of a
// Radarr movie file and of a Sonarr episode file). The zero value of a field
// is "not told"; a range the *arr told as empty is a file without HDR.
type MediaInfo struct {
	VideoCodec    string  // the *arr's label: x265, h265, HEVC, x264, AV1, …
	DynamicRange  *string // videoDynamicRangeType: "", HDR10, HDR10Plus, HLG, PQ, DV, DV HDR10, …
	AudioCodec    string  // the *arr's label: TrueHD Atmos, DTS-HD MA, EAC3, …
	AudioChannels float64 // 5.1, 7.1, 2, …
}

// UnmarshalJSON reads each field on its own: one with another JSON type than
// expected is "not told", and never fails the library list it came in.
func (m *MediaInfo) UnmarshalJSON(b []byte) error {
	*m = MediaInfo{}
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	text := func(key string) *string {
		var s *string
		if json.Unmarshal(raw[key], &s) != nil {
			return nil
		}
		return s
	}
	if s := text("videoCodec"); s != nil {
		m.VideoCodec = *s
	}
	m.DynamicRange = text("videoDynamicRangeType")
	if s := text("audioCodec"); s != nil {
		m.AudioCodec = *s
	}
	if json.Unmarshal(raw["audioChannels"], &m.AudioChannels) != nil {
		m.AudioChannels = 0
	}
	return nil
}

// FileFacts is the file an *arr should describe, as this service read it.
// An empty field is not known and not compared.
type FileFacts struct {
	Size       int64
	VideoCodec string // ffprobe's name
	// Range is in the *arr's words, SDR for none.
	Range string
	// HDR10PlusRead: Range tells HDR10+ from HDR10.
	HDR10PlusRead bool
	Audio         []AudioTrack
}

// AudioTrack is one audio track of the file.
type AudioTrack struct {
	Codec    string // ffprobe's name
	Channels int
	Layout   string // ffmpeg's name, e.g. 5.1(side)
}

// What a Difference is about.
const (
	DiffSize          = "size"
	DiffVideoCodec    = "video_codec"
	DiffDynamicRange  = "dynamic_range"
	DiffAudioCodec    = "audio_codec"
	DiffAudioChannels = "audio_channels"
)

// Difference is one thing the *arr says otherwise than the file.
type Difference struct {
	What string
	Arr  string // in the *arr's own words
	File string // as this service read the file
}

// What the stream data check said (RescanResult.StreamData).
const (
	StreamDataOK      = "ok"       // what the *arr told matches the file
	StreamDataNotTold = "not_told" // the *arr told no stream data to compare
	StreamDataDiffers = "differs"  // see Differences
)

// compareMedia compares what the *arr stored for a file with the file. The
// code is MismatchNotReread when the size differs, MismatchStaleMedia when
// only the streams do, "" when nothing does.
func compareMedia(f ItemFile, want FileFacts) (streamData, code string, diffs []Difference) {
	if f.Size > 0 && want.Size > 0 && f.Size != want.Size {
		there, here := sizeWords(f.Size, want.Size)
		diffs = append(diffs, Difference{DiffSize, there, here})
		code = MismatchNotReread
	}
	told := false
	if m := f.Media; m != nil {
		var ds []Difference
		ds, told = compareStreams(*m, want)
		if len(ds) > 0 && code == "" {
			code = MismatchStaleMedia
		}
		diffs = append(diffs, ds...)
	}
	switch {
	case len(diffs) > 0:
		return StreamDataDiffers, code, diffs
	case told:
		return StreamDataOK, "", nil
	}
	return StreamDataNotTold, "", nil
}

// compareStreams compares each thing both sides told in words this service
// knows; told says whether there was one.
func compareStreams(m MediaInfo, want FileFacts) (diffs []Difference, told bool) {
	if there, here := codecFamily(m.VideoCodec), codecFamily(want.VideoCodec); there != "" && here != "" {
		told = true
		if there != here {
			diffs = append(diffs, Difference{DiffVideoCodec, m.VideoCodec, want.VideoCodec})
		}
	}
	if m.DynamicRange != nil && want.Range != "" {
		there, ok1 := parseRange(*m.DynamicRange)
		here, ok2 := parseRange(want.Range)
		if ok1 && ok2 {
			told = true
			if !sameRange(there, here, want.HDR10PlusRead) {
				words := *m.DynamicRange
				if words == "" {
					words = "none (SDR)"
				}
				diffs = append(diffs, Difference{DiffDynamicRange, words, want.Range})
			}
		}
	}
	if d, compared := compareAudio(m, want.Audio); compared {
		told = true
		if d != nil {
			diffs = append(diffs, *d)
		}
	}
	return diffs, told
}

// compareAudio: the *arr describes one audio track and chooses which, so a
// track that matches what it says is enough.
func compareAudio(m MediaInfo, tracks []AudioTrack) (*Difference, bool) {
	codec := audioFamily(m.AudioCodec)
	if len(tracks) == 0 || (codec == "" && m.AudioChannels <= 0) {
		return nil, false
	}
	var same []AudioTrack // the tracks the codec fits
	var codecs, layouts []string
	for _, t := range tracks {
		codecs = appendNew(codecs, t.Codec)
		if here := audioFamily(t.Codec); codec == "" || here == "" || here == codec {
			same = append(same, t)
		}
	}
	if len(same) == 0 {
		return &Difference{DiffAudioCodec, m.AudioCodec, strings.Join(codecs, ", ")}, true
	}
	if m.AudioChannels <= 0 {
		return nil, true
	}
	for _, t := range same {
		if t.hasChannels(m.AudioChannels) {
			return nil, true
		}
		layouts = appendNew(layouts, t.channelWords())
	}
	return &Difference{DiffAudioChannels, strconv.FormatFloat(m.AudioChannels, 'f', -1, 64), strings.Join(layouts, ", ")}, true
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// hasChannels: the *arr writes a known layout as front.bass (5.1 = six
// channels) and any other as the plain count; a layout with height channels
// may lose them (5.1.2 as 5.1).
func (t AudioTrack) hasChannels(n float64) bool {
	if t.Channels <= 0 {
		return true // not known: nothing to hold against it
	}
	tenths := int(math.Round(n * 10))
	if tenths/10+tenths%10 == t.Channels {
		return true
	}
	return strings.HasPrefix(t.Layout, fmt.Sprintf("%d.%d", tenths/10, tenths%10))
}

func (t AudioTrack) channelWords() string {
	if name, _, _ := strings.Cut(t.Layout, "("); name != "" && name[0] >= '0' && name[0] <= '9' {
		return name
	}
	return strconv.Itoa(t.Channels)
}

// plain lowercases a label and keeps its letters and digits.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, strings.ToLower(s))
}

// codecFamily is the video codec a label of an *arr or an ffprobe name means;
// "" for one this service does not know, which is never compared. The *arr
// picks between several labels of one codec by the release's name.
func codecFamily(s string) string {
	switch p := plain(s); p {
	case "x265", "h265", "hevc":
		return "hevc"
	case "x264", "h264", "avc":
		return "h264"
	case "av1", "vp8", "vp9", "vc1":
		return p
	case "mpeg2", "mpeg2video":
		return "mpeg2"
	case "xvid", "divx", "mpeg4":
		return "mpeg4"
	}
	return ""
}

// audioFamilies are the audio codecs told apart, each by how its labels
// start.
var audioFamilies = []struct{ prefix, family string }{
	{"truehd", "truehd"}, {"eac3", "eac3"}, {"ac3", "ac3"}, {"dts", "dts"}, {"flac", "flac"}, {"heaac", "aac"}, {"aac", "aac"},
	{"mp3", "mp3"}, {"mp2", "mp2"}, {"opus", "opus"}, {"vorbis", "vorbis"}, {"pcm", "pcm"}, {"adpcm", "pcm"}, {"wma", "wma"},
}

// audioFamily is codecFamily for audio: a profile in the label (DTS-HD MA,
// TrueHD Atmos) is left out, as ffprobe's codec name does not hold it.
func audioFamily(s string) string {
	p := plain(s)
	for _, f := range audioFamilies {
		if strings.HasPrefix(p, f.prefix) {
			return f.family
		}
	}
	return ""
}

// dynamicRange is a range taken apart.
type dynamicRange struct {
	dv   bool
	base string // sdr, hdr10, hlg; "" = not told
	plus bool   // HDR10+
}

// parseRange reads a range in the *arr's words; false for words this service
// does not know.
func parseRange(s string) (dynamicRange, bool) {
	var r dynamicRange
	words := strings.Fields(strings.ToLower(s))
	if len(words) > 0 && words[0] == "dv" {
		r.dv, words = true, words[1:]
		if len(words) == 0 {
			return r, true
		}
	}
	if len(words) > 1 {
		return r, false
	}
	if len(words) == 0 {
		r.base = "sdr"
		return r, true
	}
	switch words[0] {
	case "sdr":
		r.base = "sdr"
	case "hdr10", "pq": // PQ: the same transfer without static metadata
		r.base = "hdr10"
	case "hdr10plus", "hdr10+":
		r.base, r.plus = "hdr10", true
	case "hlg":
		r.base = "hlg"
	default:
		return r, false
	}
	return r, true
}

// sameRange compares two ranges; HDR10+ only when the file was searched for it.
func sameRange(there, here dynamicRange, plusRead bool) bool {
	switch {
	case there.dv != here.dv:
		return false
	case there.base == "" || here.base == "":
		return true
	case there.base != here.base:
		return false
	}
	return !plusRead || there.plus == here.plus
}

// sizeWords writes two different sizes so that they read different.
func sizeWords(a, b int64) (string, string) {
	gb := func(n int64) string { return fmt.Sprintf("%.2f GB", float64(n)/1e9) }
	if gb(a) != gb(b) {
		return gb(a), gb(b)
	}
	return fmt.Sprintf("%d bytes", a), fmt.Sprintf("%d bytes", b)
}
