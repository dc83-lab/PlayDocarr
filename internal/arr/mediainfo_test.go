package arr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// mediaInstance is an *arr whose rescan ends at once and whose item then
// answers with the fixture, each old → new of edits replaced in it.
func mediaInstance(t *testing.T, kind, fixture string, edits ...string) Instance {
	t.Helper()
	b, err := os.ReadFile("testdata/" + fixture)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(string(b), edits[i]) {
			t.Fatalf("the fixture does not hold %q", edits[i])
		}
	}
	body := strings.NewReplacer(edits...).Replace(string(b))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/command":
			io.WriteString(w, `{"id":5,"name":"x","status":"completed"}`)
		case "/api/v3/movie/7", "/api/v3/episodefile":
			io.WriteString(w, body)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	pm, err := libpath.ParsePathMap("/movies=/srv/media/movies;/tv=/srv/media/tv")
	if err != nil {
		t.Fatal(err)
	}
	return Instance{ID: "a1", Kind: kind, Name: Name(kind), Client: New(s.URL, "k", nil), PathMap: pm}
}

// hdr10Film is the copy the fixture describes: an HDR10 film without HDR10+.
func hdr10Film() *FileFacts {
	return &FileFacts{Size: 48000000000, VideoCodec: "hevc", Range: "HDR10", HDR10PlusRead: true,
		Audio: []AudioTrack{{Codec: "truehd", Channels: 8, Layout: "7.1"}, {Codec: "ac3", Channels: 6, Layout: "5.1(side)"}}}
}

func checkFilm(t *testing.T, want *FileFacts, edits ...string) RescanResult {
	t.Helper()
	in := mediaInstance(t, KindRadarr, "radarr_movie_media.json", edits...)
	return RescanAndCheck(context.Background(), in, Entry{Instance: "a1", Kind: KindRadarr, ItemID: 7, FileID: 70}, filmHere, "", want, fast)
}

func TestStreamDataOfAReplacedFilm(t *testing.T) {
	noMedia := []string{`"mediaInfo"`, `"somethingElse"`}
	for _, c := range []struct {
		name  string
		edits []string
		data  string
		code  string
		diffs []Difference
	}{
		{name: "the same data", data: StreamDataOK},
		{name: "the old size: not read again", edits: []string{"48000000000", "50000000000"},
			data: StreamDataDiffers, code: MismatchNotReread, diffs: []Difference{{DiffSize, "50.00 GB", "48.00 GB"}}},
		{name: "a size that differs by a byte", edits: []string{"48000000000", "48000000001"},
			data: StreamDataDiffers, code: MismatchNotReread, diffs: []Difference{{DiffSize, "48000000001 bytes", "48000000000 bytes"}}},
		{name: "the old size and range", edits: []string{"48000000000", "50000000000", `"HDR10"`, `"HDR10Plus"`},
			data: StreamDataDiffers, code: MismatchNotReread,
			diffs: []Difference{{DiffSize, "50.00 GB", "48.00 GB"}, {DiffDynamicRange, "HDR10Plus", "HDR10"}}},
		{name: "another range", edits: []string{`"HDR10"`, `"HDR10Plus"`},
			data: StreamDataDiffers, code: MismatchStaleMedia, diffs: []Difference{{DiffDynamicRange, "HDR10Plus", "HDR10"}}},
		{name: "no HDR at all", edits: []string{`"HDR10"`, `""`},
			data: StreamDataDiffers, code: MismatchStaleMedia, diffs: []Difference{{DiffDynamicRange, "none (SDR)", "HDR10"}}},
		{name: "another codec", edits: []string{`"x265"`, `"x264"`},
			data: StreamDataDiffers, code: MismatchStaleMedia, diffs: []Difference{{DiffVideoCodec, "x264", "hevc"}}},
		{name: "another sound", edits: []string{`"TrueHD Atmos"`, `"DTS-HD MA"`},
			data: StreamDataDiffers, code: MismatchStaleMedia, diffs: []Difference{{DiffAudioCodec, "DTS-HD MA", "truehd, ac3"}}},
		{name: "other channels", edits: []string{"7.1", "5.1"},
			data: StreamDataDiffers, code: MismatchStaleMedia, diffs: []Difference{{DiffAudioChannels, "5.1", "7.1"}}},
		{name: "another track of the file", edits: []string{`"TrueHD Atmos"`, `"AC3"`, "7.1", "5.1"}, data: StreamDataOK},
		{name: "the channels as a plain count", edits: []string{"7.1", "8"}, data: StreamDataOK},
		{name: "no mediaInfo", edits: noMedia, data: StreamDataNotTold},
		{name: "mediaInfo null", edits: []string{`"mediaInfo": {`, `"mediaInfo": null, "x": {`}, data: StreamDataNotTold},
		{name: "no mediaInfo, the old size", edits: append([]string{"48000000000", "50000000000"}, noMedia...),
			data: StreamDataDiffers, code: MismatchNotReread, diffs: []Difference{{DiffSize, "50.00 GB", "48.00 GB"}}},
		{name: "no size told", edits: []string{`"size"`, `"sizeOfSomething"`}, data: StreamDataOK},
		{name: "labels not known", edits: []string{`"x265"`, `"H.266"`, `"HDR10"`, `"HDR Vivid"`}, data: StreamDataOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := checkFilm(t, hdr10Film(), c.edits...)
			state := RescanOK
			if c.code != "" {
				state = RescanMismatch
			}
			if got.State != state || got.Code != c.code || got.StreamData != c.data || !reflect.DeepEqual(got.Differences, c.diffs) ||
				got.Managed != filmHere || got.Err != nil {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// Without a changed file (a copy beside its original) nothing is compared,
// whatever the *arr stores; a file the *arr does not manage is the mismatch
// it was, with nothing compared either.
func TestStreamDataIsComparedOnlyForTheManagedChangedFile(t *testing.T) {
	if got := checkFilm(t, nil, "48000000000", "50000000000"); got.State != RescanOK || got.StreamData != "" || got.Differences != nil {
		t.Fatalf("keep both: %+v", got)
	}
	got := checkFilm(t, hdr10Film(), "Example Film (2020).mkv", "Other.mkv", "48000000000", "50000000000")
	if got.State != RescanMismatch || got.Code != MismatchOtherFile || got.StreamData != "" || got.Differences != nil {
		t.Fatalf("another file: %+v", got)
	}
}

func TestStreamDataOfAReplacedEpisode(t *testing.T) {
	e := Entry{Instance: "a1", Kind: KindSonarr, ItemID: 3, FileID: 30}
	want := &FileFacts{Size: 9000000000, VideoCodec: "hevc", Range: "DV HDR10",
		Audio: []AudioTrack{{Codec: "eac3", Channels: 6, Layout: "5.1(side)"}}}
	check := func(edits ...string) RescanResult {
		in := mediaInstance(t, KindSonarr, "sonarr_episodefile_media.json", edits...)
		return RescanAndCheck(context.Background(), in, e, epHere, "", want, fast)
	}
	if got := check(); got.State != RescanOK || got.StreamData != StreamDataOK {
		t.Fatalf("%+v", got)
	}
	if got := check("9000000000", "9500000000"); got.Code != MismatchNotReread ||
		!reflect.DeepEqual(got.Differences, []Difference{{DiffSize, "9.50 GB", "9.00 GB"}}) {
		t.Fatalf("old size: %+v", got)
	}
	// Whether the file holds HDR10+ was not read: it is nothing to hold
	// against the *arr, but a missing Dolby Vision is.
	if got := check(`"DV HDR10"`, `"DV HDR10Plus"`); got.State != RescanOK {
		t.Fatalf("HDR10+ not read: %+v", got)
	}
	if got := check(`"DV HDR10"`, `"HDR10"`); got.Code != MismatchStaleMedia ||
		!reflect.DeepEqual(got.Differences, []Difference{{DiffDynamicRange, "HDR10", "DV HDR10"}}) {
		t.Fatalf("no Dolby Vision: %+v", got)
	}
}

// A file whose streams were not kept is compared by its size alone, and
// nothing is claimed about its streams.
func TestStreamDataWithTheSizeAlone(t *testing.T) {
	if got := checkFilm(t, &FileFacts{Size: 48000000000}); got.State != RescanOK || got.StreamData != StreamDataNotTold {
		t.Fatalf("%+v", got)
	}
	if got := checkFilm(t, &FileFacts{Size: 1}); got.Code != MismatchNotReread {
		t.Fatalf("%+v", got)
	}
	if got := checkFilm(t, &FileFacts{}); got.State != RescanOK || got.StreamData != StreamDataNotTold {
		t.Fatalf("nothing known: %+v", got)
	}
}

func TestRangesCompare(t *testing.T) {
	for _, c := range []struct {
		arr, file string
		plusRead  bool
		same      bool
	}{
		{"", "SDR", false, true},
		{"", "HDR10", false, false},
		{"PQ", "HDR10", true, true},
		{"HDR10Plus", "HDR10", false, true},
		{"HDR10Plus", "HDR10", true, false},
		{"HDR10", "HDR10Plus", true, false},
		{"HLG", "HDR10", false, false},
		{"DV", "DV HDR10", true, true}, // the base layer is not told
		{"DV HLG", "DV HDR10", false, false},
		{"DV SDR", "DV SDR", false, true},
		{"HDR10", "DV HDR10", false, false},
	} {
		there, ok1 := parseRange(c.arr)
		here, ok2 := parseRange(c.file)
		if !ok1 || !ok2 || sameRange(there, here, c.plusRead) != c.same {
			t.Errorf("%q beside %q (HDR10+ read: %v): want same = %v", c.arr, c.file, c.plusRead, c.same)
		}
	}
	for _, s := range []string{"HDR", "DV HDR10 x", "Vivid"} {
		if _, ok := parseRange(s); ok {
			t.Errorf("%q is read as a known range", s)
		}
	}
}

func TestAudioLabelsAndChannels(t *testing.T) {
	for label, name := range map[string]string{
		"TrueHD Atmos": "truehd", "TrueHD": "truehd", "DTS-HD MA": "dts", "DTS-X": "dts", "DTS": "dts", "EAC3 Atmos": "eac3",
		"AC3": "ac3", "HE-AAC": "aac", "PCM": "pcm_s24le", "FLAC": "flac", "Opus": "opus",
	} {
		if got := audioFamily(label); got == "" || got != audioFamily(name) {
			t.Errorf("%q is %q, ffprobe's %q is %q", label, got, name, audioFamily(name))
		}
	}
	for _, c := range []struct {
		t    AudioTrack
		n    float64
		want bool
	}{
		{AudioTrack{Channels: 6, Layout: "5.1(side)"}, 5.1, true},
		{AudioTrack{Channels: 6}, 6, true},
		{AudioTrack{Channels: 2, Layout: "stereo"}, 2, true},
		{AudioTrack{Channels: 8, Layout: "5.1.2(back)"}, 5.1, true}, // heights left out
		{AudioTrack{Channels: 8, Layout: "7.1"}, 5.1, false},
		{AudioTrack{Codec: "dts"}, 5.1, true}, // not known
	} {
		if got := c.t.hasChannels(c.n); got != c.want {
			t.Errorf("%+v beside %v: %v", c.t, c.n, got)
		}
	}
}

// A field of another JSON type is not told; it fails neither the file nor
// the list it is in.
func TestMediaInfoOfAnUnexpectedShapeIsNotTold(t *testing.T) {
	var files []EpisodeFile
	err := json.Unmarshal([]byte(`[{"id":1,"mediaInfo":{"videoCodec":{"a":1},"audioChannels":"5.1","audioCodec":"AC3","videoDynamicRangeType":null}},
		{"id":2,"mediaInfo":"none"},{"id":3,"size":5}]`), &files)
	if err != nil || len(files) != 3 {
		t.Fatalf("%v %+v", err, files)
	}
	if m := files[0].MediaInfo; m == nil || m.VideoCodec != "" || m.AudioChannels != 0 || m.AudioCodec != "AC3" || m.DynamicRange != nil {
		t.Fatalf("%+v", m)
	}
	if m := files[1].MediaInfo; m == nil || *m != (MediaInfo{}) {
		t.Fatalf("%+v", m)
	}
	if files[2].MediaInfo != nil || files[2].Size != 5 {
		t.Fatalf("%+v", files[2])
	}
}
