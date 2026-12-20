package fix

import "github.com/dc83-lab/playdocarr/internal/tools"

// MediaPair is what a conversion read of both its files: the original before
// the copy was made and the copy once it passed every check. Radarr or Sonarr
// is compared with one of them after a replace or its undo, when the file
// under the managed name changed.
type MediaPair struct {
	Original MediaFacts `json:"original"`
	Copy     MediaFacts `json:"copy"`
}

// MediaFacts is one file's size and its streams as this service read them. An
// empty field is not known.
type MediaFacts struct {
	Size       int64  `json:"size,omitempty"`
	VideoCodec string `json:"video_codec,omitempty"` // ffprobe's name, e.g. hevc
	// Range is the picture's dynamic range, in the words Radarr and Sonarr
	// use: SDR, HDR10, HDR10Plus, HLG, or DV with its base layer's range
	// after it when that is known (DV HDR10, DV HLG, DV SDR).
	Range string `json:"range,omitempty"`
	// HDR10PlusRead: the video stream was searched for HDR10+ metadata, so
	// HDR10 in Range means there is none. Without it HDR10 may be HDR10+.
	HDR10PlusRead bool `json:"hdr10plus_read,omitempty"`
	// Audio holds every audio track, in file order.
	Audio []AudioFacts `json:"audio,omitempty"`
}

// AudioFacts is one audio track.
type AudioFacts struct {
	Codec    string `json:"codec"` // ffprobe's name, e.g. truehd
	Channels int    `json:"channels,omitempty"`
	Layout   string `json:"layout,omitempty"` // ffmpeg's name, e.g. 5.1(side)
}

// mediaFacts reads the facts of a probed file whose picture track is video.
// hdr10plus says whether its video stream holds HDR10+ metadata; nil = it was
// not searched for.
func mediaFacts(p tools.Probe, video tools.Stream, size int64, hdr10plus *bool) MediaFacts {
	m := MediaFacts{Size: size, VideoCodec: video.CodecName, HDR10PlusRead: hdr10plus != nil}
	m.Range = rangeWords(video, hdr10plus != nil && *hdr10plus)
	for _, s := range p.Streams {
		if s.CodecType == "audio" {
			m.Audio = append(m.Audio, AudioFacts{Codec: s.CodecName, Channels: s.Channels, Layout: s.ChannelLayout})
		}
	}
	return m
}

// rangeWords names a video stream's dynamic range; "" when the stream does
// not say.
func rangeWords(v tools.Stream, hdr10plus bool) string {
	hdr10 := "HDR10"
	if hdr10plus {
		hdr10 = "HDR10Plus"
	}
	if dv, ok := v.DoviConfig(); ok {
		switch dv.Compatibility {
		case 1, 6:
			return "DV " + hdr10
		case 2:
			return "DV SDR"
		case 4:
			return "DV HLG"
		}
		return "DV"
	}
	switch v.ColorTransfer {
	case "", "unknown", "reserved":
		return ""
	case "smpte2084":
		return hdr10
	case "arib-std-b67":
		return "HLG"
	}
	return "SDR"
}
