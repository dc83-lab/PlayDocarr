package diagnose

import "testing"

func TestCodecAndContainerNames(t *testing.T) {
	for in, want := range map[string]string{
		"dca": "dts", "DCA": "dts", "dts": "dts", // Plex's name for DTS
		"h265": "hevc", "H265": "hevc", "hevc": "hevc",
		"TrueHD": "truehd", " eac3 ": "eac3", "": "",
	} {
		if got := CodecName(in); got != want {
			t.Errorf("CodecName(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"mpegts": "ts", "MPEGTS": "ts", "m2ts": "ts", "ts": "ts", // Emby and Plex for .m2ts
		"MKV": "mkv", "mp4": "mp4", "": "",
	} {
		if got := ContainerName(in); got != want {
			t.Errorf("ContainerName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeNamesCopies(t *testing.T) {
	v := &Video{Codec: "H265"}
	a := []Audio{{Codec: "dca"}, {Codec: "AC3"}}
	f := NormalizeNames(File{Container: "mpegts", Video: v, Audio: a})
	if f.Container != "ts" || f.Video.Codec != "hevc" || f.Audio[0].Codec != "dts" || f.Audio[1].Codec != "ac3" {
		t.Fatalf("%+v %+v %+v", f, f.Video, f.Audio)
	}
	if v.Codec != "H265" || a[0].Codec != "dca" {
		t.Fatal("NormalizeNames changed the caller's video or audio in place")
	}
	if g := NormalizeNames(File{}); g.Video != nil || g.Audio != nil {
		t.Fatalf("%+v", g)
	}
}
