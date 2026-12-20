package fix

import (
	"context"
	"os"
	"reflect"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// A conversion keeps the size and streams of both its files, also with the
// candidate stored before the publish.
func TestRunKeepsTheStreamsOfBothFiles(t *testing.T) {
	sound := []AudioFacts{{Codec: "truehd", Channels: 8}}
	for _, c := range []struct {
		name  string
		setup func(*testing.T) (*fakeTools, Job)
		want  MediaPair
	}{
		{"profile 7 to 8.1", setup, MediaPair{
			Original: MediaFacts{VideoCodec: "hevc", Range: "DV HDR10", Audio: sound},
			Copy:     MediaFacts{VideoCodec: "hevc", Range: "DV HDR10", Audio: sound}}},
		{"HDR10+ to HDR10", setupHDR10Plus, MediaPair{
			Original: MediaFacts{VideoCodec: "hevc", Range: "HDR10Plus", HDR10PlusRead: true, Audio: sound},
			Copy:     MediaFacts{VideoCodec: "hevc", Range: "HDR10", HDR10PlusRead: true, Audio: sound}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, j := c.setup(t)
			var cand Candidate
			j.BeforePublish = func(x Candidate) error { cand = x; return nil }
			res, err := Run(context.Background(), f, j)
			if err != nil {
				t.Fatal(err)
			}
			c.want.Original.Size, c.want.Copy.Size = j.ExpectSize, int64(len("converted film"))
			if res.Media == nil || !reflect.DeepEqual(*res.Media, c.want) || !reflect.DeepEqual(cand.Media, res.Media) {
				t.Fatalf("media %+v, candidate %+v, want %+v", res.Media, cand.Media, c.want)
			}
			if fi, err := os.Stat(res.Sibling); err != nil || fi.Size() != res.Media.Copy.Size {
				t.Fatalf("the published copy: %v %v", fi, err)
			}
		})
	}
}

func TestRunKeepsNoStreamsOfACopyThatFailed(t *testing.T) {
	f, j := setup(t)
	f.convDigest.Sum = []byte("another base layer")
	if res, err := Run(context.Background(), f, j); err == nil || res.Media != nil {
		t.Fatalf("%v %+v", err, res.Media)
	}
}

func TestRangeWords(t *testing.T) {
	dv := func(compat int) tools.Stream { return dvStream(8, compat, 0) }
	transfer := func(s string) tools.Stream { return tools.Stream{ColorTransfer: s} }
	for _, c := range []struct {
		v    tools.Stream
		plus bool
		want string
	}{
		{dv(1), false, "DV HDR10"}, {dv(6), false, "DV HDR10"}, {dv(1), true, "DV HDR10Plus"},
		{dv(2), false, "DV SDR"}, {dv(4), false, "DV HLG"}, {dv(0), false, "DV"},
		{transfer("smpte2084"), false, "HDR10"}, {transfer("smpte2084"), true, "HDR10Plus"},
		{transfer("arib-std-b67"), false, "HLG"}, {transfer("bt709"), false, "SDR"},
		{transfer(""), false, ""}, {transfer("unknown"), false, ""},
	} {
		if got := rangeWords(c.v, c.plus); got != c.want {
			t.Errorf("%+v, HDR10+ %v: %q, want %q", c.v, c.plus, got, c.want)
		}
	}
}
