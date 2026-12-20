package diagnose

import (
	"fmt"
	"strings"
)

// Media servers name the same codec or container differently: Plex calls DTS
// "dca", Emby and Plex call an MPEG transport stream (.ts, .m2ts) "mpegts".
// Profiles and the rules are written in Jellyfin's names, so every adapter
// passes its files through NormalizeNames before diagnosis. A name with no
// entry here is only lower-cased.

// codecNames maps another server's codec name to Jellyfin's.
var codecNames = map[string]string{
	"dca":  "dts",  // Plex
	"h265": "hevc", // Emby and Plex in some answers; Jellyfin's transcode URLs
}

// containerNames maps another server's container name to Jellyfin's.
var containerNames = map[string]string{
	"mpegts": "ts", // Emby and Plex, for .ts and .m2ts files; Jellyfin says "ts"
	"m2ts":   "ts", // the file extension, as some server versions report it
}

// CodecName is a codec as Jellyfin names it.
func CodecName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if n, ok := codecNames[s]; ok {
		return n
	}
	return s
}

// ContainerName is a container as Jellyfin names it.
func ContainerName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if n, ok := containerNames[s]; ok {
		return n
	}
	return s
}

// friendlyNames are codec and container names as people write them, by
// Jellyfin's name. Only the words change; finding codes and data stay as is.
var friendlyNames = map[string]string{
	"dts": "DTS", "truehd": "TrueHD", "ac3": "AC-3", "eac3": "E-AC-3", "aac": "AAC", "flac": "FLAC",
	"opus": "Opus", "mp3": "MP3", "pcm_s16le": "PCM", "pcm_s24le": "PCM",
	"hevc": "HEVC", "h264": "H.264", "av1": "AV1", "vp9": "VP9", "mpeg2video": "MPEG-2", "mpeg4": "MPEG-4", "vc1": "VC-1",
	"ass": "ASS", "ssa": "SSA", "subrip": "SRT", "srt": "SRT", "pgssub": "PGS", "pgs": "PGS",
	"mkv": "MKV", "mp4": "MP4", "m4v": "M4V", "ts": "MPEG-TS", "m2ts": "M2TS", "avi": "AVI", "webm": "WebM", "mov": "MOV",
}

// FriendlyName is a codec or container name as people write it ("eac3" →
// "E-AC-3"); a name with no entry stays as the server sent it.
func FriendlyName(s string) string {
	if n, ok := friendlyNames[strings.ToLower(strings.TrimSpace(s))]; ok {
		return n
	}
	return s
}

// notKnownWhat is how a "not known" finding names its kind of thing.
var notKnownWhat = map[string]string{"container": "%s files", "video_codec": "%s video", "audio_codec": "%s sound"}

// NotKnownReason is the reason of a "not known" finding: kind is container,
// video_codec or audio_codec, value the server's name. It says "this device";
// the page replaces that with the device's own name.
func NotKnownReason(kind, value string) string {
	what, ok := notKnownWhat[kind]
	if !ok {
		what = strings.ReplaceAll(kind, "_", " ") + " %s"
	}
	return "Not known yet whether this device plays " + fmt.Sprintf(what, FriendlyName(value)) +
		". Play this film there once; the service sees how it was delivered."
}

// NormalizeNames returns f with its container and codec names in Jellyfin's
// terms. The audio slice and video are copied, never changed in place.
func NormalizeNames(f File) File {
	f.Container = ContainerName(f.Container)
	if f.Video != nil {
		v := *f.Video
		v.Codec = CodecName(v.Codec)
		f.Video = &v
	}
	if f.Audio != nil {
		audio := make([]Audio, len(f.Audio))
		for i, a := range f.Audio {
			a.Codec = CodecName(a.Codec)
			audio[i] = a
		}
		f.Audio = audio
	}
	if f.Subtitles != nil {
		subs := make([]Subtitle, len(f.Subtitles))
		for i, s := range f.Subtitles {
			s.Codec = CodecName(s.Codec)
			subs[i] = s
		}
		f.Subtitles = subs
	}
	return f
}
