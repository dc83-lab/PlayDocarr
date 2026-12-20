package diagnose

import "testing"

func TestFriendlyNames(t *testing.T) {
	for in, want := range map[string]string{
		"dts": "DTS", "truehd": "TrueHD", "ac3": "AC-3", "eac3": "E-AC-3", "aac": "AAC",
		"hevc": "HEVC", "h264": "H.264", "av1": "AV1", "vp9": "VP9", "mpeg2video": "MPEG-2", "vc1": "VC-1",
		"ts": "MPEG-TS", "mkv": "MKV", "avi": "AVI", "DTS": "DTS", "wmav2": "wmav2",
	} {
		if got := FriendlyName(in); got != want {
			t.Errorf("FriendlyName(%q) = %q, want %q", in, got, want)
		}
	}
}

const howToFindOut = ". Play this film there once; the service sees how it was delivered."

func TestNotKnownReason(t *testing.T) {
	for _, c := range []struct{ kind, value, want string }{
		{"audio_codec", "dts", "Not known yet whether this device plays DTS sound" + howToFindOut},
		{"video_codec", "vc1", "Not known yet whether this device plays VC-1 video" + howToFindOut},
		{"container", "avi", "Not known yet whether this device plays AVI files" + howToFindOut},
	} {
		if got := NotKnownReason(c.kind, c.value); got != c.want {
			t.Errorf("NotKnownReason(%q, %q) = %q, want %q", c.kind, c.value, got, c.want)
		}
	}
}

// The finding keeps its code; only the words are new.
func TestNotKnownFindingWords(t *testing.T) {
	var p Profile
	p.Containers, p.VideoCodecs, p.AudioCodecs = []string{"mkv"}, []string{"h264"}, []string{"aac"}
	p.NotKnown.AudioCodecs = []string{"dts"}
	r := Diagnose(File{Container: "mkv", Video: &Video{Codec: "h264"}, Audio: []Audio{{Codec: "dts", Default: true}}}, p)
	if r.Verdict != Unknown || len(r.Findings) != 1 {
		t.Fatalf("got %+v", r)
	}
	f := r.Findings[0]
	if f.Code != "not_known_audio_codec" || f.Reason != "Not known yet whether this device plays DTS sound"+howToFindOut {
		t.Fatalf("got %+v", f)
	}
}
