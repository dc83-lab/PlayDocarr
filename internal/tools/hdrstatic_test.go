package tools

import (
	"context"
	"strings"
	"testing"
)

// hdr10Probe is an HDR10 video stream as ffprobe lists it: BT.2020, PQ,
// limited range, a P3-D65 mastering display of 1000 cd/m² and content light
// level 1000/400.
func hdr10Probe() Stream {
	return Stream{
		CodecType: "video", CodecName: "hevc",
		ColorSpace: "bt2020nc", ColorRange: "tv", ColorTransfer: "smpte2084", ColorPrimaries: "bt2020",
		SideData: []SideData{
			{Type: MasteringDisplayType, RedX: "34000/50000", RedY: "16000/50000", GreenX: "13250/50000", GreenY: "34500/50000",
				BlueX: "7500/50000", BlueY: "3000/50000", WhitePointX: "15635/50000", WhitePointY: "16450/50000",
				MinLuminance: "50/10000", MaxLuminance: "10000000/10000"},
			{Type: ContentLightType, MaxContent: 1000, MaxAverage: 400},
		},
	}
}

const muxHead = "--command-line-charset UTF-8 --output-charset UTF-8 --quiet --flush-on-close --output /o --timestamps 0:/t --default-track-flag 0:0 "

func hdrArgv(s Stream) string { return hdrArgvWith(s, HeaderColour{}) }

func hdrArgvWith(s Stream, h HeaderColour) string {
	return strings.Join(mkvmergeMuxArgs(muxArgs{out: "/o", timestamps: "/t", video: "/v", original: "/f", colour: HDRStaticOf(s, h)}), " ")
}

// headerColourJSON is a video track's colour properties as mkvmerge -J
// prints them for the header of headerOnlyHDR10 (fix's real-file test):
// floats as the header stores them.
const headerColourJSON = `"color_matrix_coefficients":9,"color_range":1,"color_transfer_characteristics":16,` +
	`"color_primaries":9,"max_content_light":1000,"max_frame_light":400,` +
	`"chromaticity_coordinates":"0.680000007152557,0.319999992847443,0.264999985694885,0.689999997615814,0.150000005960464,0.0599999986588955",` +
	`"white_color_coordinates":"0.312700003385544,0.328999996185303","max_luminance":1000,"min_luminance":0.00499999988824129`

var wantHeaderColour = HeaderColour{Matrix: "9", Range: "1", Transfer: "16", Primaries: "9", MaxCLL: "1000", MaxFALL: "400",
	Chromaticity: [6]string{"0.680000007152557", "0.319999992847443", "0.264999985694885", "0.689999997615814", "0.150000005960464", "0.0599999986588955"},
	White:        [2]string{"0.312700003385544", "0.328999996185303"},
	MaxLuminance: "1000", MinLuminance: "0.00499999988824129"}

func TestParseVideoHeaderColour(t *testing.T) {
	for name, c := range map[string]struct {
		in   string
		want HeaderColour
	}{
		"full set": {`{"tracks":[{"type":"audio","properties":{"max_content_light":5}},{"type":"video","properties":{` + headerColourJSON + `}}]}`,
			wantHeaderColour},
		"none": {`{"tracks":[{"type":"video","properties":{"default_duration":41708333}}]}`, HeaderColour{}},
		"maxcll alone": {`{"tracks":[{"type":"video","properties":{"max_content_light":1000}}]}`,
			HeaderColour{MaxCLL: "1000"}},
		"luminance alone": {`{"tracks":[{"type":"video","properties":{"max_luminance":1000,"min_luminance":0.005}}]}`,
			HeaderColour{MaxLuminance: "1000", MinLuminance: "0.005"}},
		"arrays and strings": {`{"tracks":[{"type":"video","properties":{"chromaticity_coordinates":[0.68,"0.32",0.265,0.69,0.15,0.06],"white_color_coordinates":["0.3127", 0.329],"max_luminance":"1000","color_range":null}}]}`,
			HeaderColour{Chromaticity: [6]string{"0.68", "0.32", "0.265", "0.69", "0.15", "0.06"}, White: [2]string{"0.3127", "0.329"}, MaxLuminance: "1000"}},
		"zero-filled by mkvmerge": {`{"tracks":[{"type":"video","properties":{"white_color_coordinates":"0.3127,0","chromaticity_coordinates":[0.68,0.32,0,0,0,0]}}]}`,
			HeaderColour{Chromaticity: [6]string{"[0.68,0.32,0,0,0,0]"}, White: [2]string{"0.3127,0"}}},
		"short list": {`{"tracks":[{"type":"video","properties":{"chromaticity_coordinates":"0.68,0.32","white_color_coordinates":"0.3127,,0.329"}}]}`,
			HeaderColour{Chromaticity: [6]string{"0.68,0.32"}, White: [2]string{"0.3127,,0.329"}}},
	} {
		got, err := parseVideoHeaderColour(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: %+v %v\nwant %+v", name, got, err, c.want)
		}
	}
	for _, bad := range []string{`{"tracks":[{"type":"audio","properties":{}}]}`, `{not json`} {
		if _, err := parseVideoHeaderColour(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestVideoHeaderColour(t *testing.T) {
	s := fakeSet(t)
	media, _ := fixture(t, "film.mkv")
	t.Setenv(envMode, "identify_colour")
	if got, err := s.VideoHeaderColour(context.Background(), media); err != nil || got != wantHeaderColour {
		t.Fatalf("%+v %v", got, err)
	}
	t.Setenv(envMode, "identify_garbled")
	if _, err := s.VideoHeaderColour(context.Background(), media); err == nil {
		t.Error("garbled identification accepted")
	}
	if _, err := s.VideoHeaderColour(context.Background(), "film.mkv"); err == nil {
		t.Error("relative path accepted")
	}
	if _, err := (&Set{}).VideoHeaderColour(context.Background(), media); err == nil {
		t.Error("no mkvmerge accepted")
	}
}

// The header alone gives the full set: the same options as ffprobe's view.
func TestMuxArgsFromTheTrackHeader(t *testing.T) {
	bare := Stream{CodecType: "video", CodecName: "hevc"}
	full := hdr10Probe()
	if got, want := hdrArgvWith(bare, wantHeaderColour), hdrArgv(full); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	// Both sources agreeing (floats against rationals) pass the header's.
	if got, want := hdrArgvWith(full, wantHeaderColour), hdrArgv(full); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	// What ffprobe cannot show: MaxCLL without MaxFALL, a luminance-only block.
	if got, want := hdrArgvWith(bare, HeaderColour{MaxCLL: "1000"}), muxHead+"--max-content-light 0:1000 /v --no-video /f"; got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	luma := bare
	luma.SideData = []SideData{{Type: MasteringDisplayType, MinLuminance: "50/10000", MaxLuminance: "10000000/10000"}}
	want := muxHead + "--max-luminance 0:1000 --min-luminance 0:0.005 /v --no-video /f"
	if got := hdrArgvWith(luma, HeaderColour{MaxLuminance: "1000", MinLuminance: "0.00499999988824129"}); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	if got := hdrArgv(luma); got != want {
		t.Fatalf("ffprobe's luminance-only block:\n got %s\nwant %s", got, want)
	}
	// Two sources that disagree pass nothing for that field only.
	h := wantHeaderColour
	h.MaxCLL, h.Primaries, h.White[1] = "4000", "1", "0.33"
	got := hdrArgvWith(full, h)
	for _, opt := range []string{"--max-content-light", "--colour-primaries", "--white-colour-coordinates"} {
		if strings.Contains(got, opt+" ") {
			t.Errorf("%s passed despite the disagreement: %s", opt, got)
		}
	}
	if !strings.Contains(got, "--max-frame-light 0:400") || !strings.Contains(got, "--chromaticity-coordinates 0:0.68,") {
		t.Errorf("an agreeing field dropped: %s", got)
	}
	// Unspecified codes declare nothing; unknown codes and bad values pass nothing; range 3 is Matroska's own.
	for name, c := range map[string]struct {
		h    HeaderColour
		want string
	}{
		"unspecified":    {HeaderColour{Matrix: "2", Range: "0", Transfer: "2", Primaries: "2"}, ""},
		"unknown codes":  {HeaderColour{Matrix: "3", Transfer: "99", Primaries: "-1", Range: "1.5"}, ""},
		"range 3":        {HeaderColour{Range: "3"}, "--colour-range 0:3 "},
		"light too high": {HeaderColour{MaxCLL: "65536", MaxFALL: "400.5"}, ""},
		"unreadable":     {HeaderColour{Chromaticity: [6]string{"0.68,0.32"}, MaxLuminance: "a lot"}, ""},
	} {
		if got := hdrArgvWith(bare, c.h); got != muxHead+c.want+"/v --no-video /f" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestColourValuesRead(t *testing.T) {
	v := ColourValuesOf(hdr10Probe(), wantHeaderColour)
	for f := range NumColourFields {
		r := v.Read(f)
		if r.Value == nil || r.Problem != "" {
			t.Errorf("%s: %+v", ColourFieldName(f), r)
		}
	}
	if got := v.Read(ColourMinLuminance).Text(); got != "0.005" {
		t.Errorf("min luminance %s", got)
	}
	h := wantHeaderColour
	h.MaxLuminance = "1000.00004" // within half a coded step
	if r := ColourValuesOf(hdr10Probe(), h).Read(ColourMaxLuminance); r.Problem != "" {
		t.Errorf("same coded value refused: %s", r.Problem)
	}
	h.MaxLuminance = "1000.001"
	if r := ColourValuesOf(hdr10Probe(), h).Read(ColourMaxLuminance); r.Problem == "" || !r.Carried() {
		t.Errorf("disagreement not named: %+v", r)
	}
	if r := (ColourValues{}).Read(ColourMaxCLL); r.Carried() {
		t.Errorf("nothing carried reads as %+v", r)
	}
}

func TestMuxArgsCarryTheFullHDR10Set(t *testing.T) {
	want := muxHead +
		"--colour-matrix-coefficients 0:9 --colour-range 0:1 --colour-transfer-characteristics 0:16 --colour-primaries 0:9 " +
		"--max-content-light 0:1000 --max-frame-light 0:400 " +
		"--chromaticity-coordinates 0:0.68,0.32,0.265,0.69,0.15,0.06 --white-colour-coordinates 0:0.3127,0.329 " +
		"--max-luminance 0:1000 --min-luminance 0:0.005 " +
		"/v --no-video /f"
	if got := hdrArgv(hdr10Probe()); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func TestMuxArgsCarryAPartialSet(t *testing.T) {
	// No mastering display, no range: only what the original declares.
	s := hdr10Probe()
	s.SideData = s.SideData[1:]
	s.ColorRange = ""
	want := muxHead +
		"--colour-matrix-coefficients 0:9 --colour-transfer-characteristics 0:16 --colour-primaries 0:9 " +
		"--max-content-light 0:1000 --max-frame-light 0:400 /v --no-video /f"
	if got := hdrArgv(s); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	// Full range, HLG, BT.709 matrix and primaries, mastering display only.
	s = hdr10Probe()
	s.SideData = s.SideData[:1]
	s.ColorRange, s.ColorTransfer, s.ColorSpace, s.ColorPrimaries = "pc", "arib-std-b67", "bt709", "bt709"
	want = muxHead +
		"--colour-matrix-coefficients 0:1 --colour-range 0:2 --colour-transfer-characteristics 0:18 --colour-primaries 0:1 " +
		"--chromaticity-coordinates 0:0.68,0.32,0.265,0.69,0.15,0.06 --white-colour-coordinates 0:0.3127,0.329 " +
		"--max-luminance 0:1000 --min-luminance 0:0.005 /v --no-video /f"
	if got := hdrArgv(s); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func TestMuxArgsPassNoOptionForUnknownValues(t *testing.T) {
	plain := muxHead + "/v --no-video /f"
	for name, edit := range map[string]func(*Stream){
		"nothing declared": func(s *Stream) { *s = Stream{CodecType: "video"} },
		"unknown names": func(s *Stream) {
			s.ColorSpace, s.ColorRange, s.ColorTransfer, s.ColorPrimaries = "unknown", "unknown", "reserved", "--split"
			s.SideData = nil
		},
	} {
		s := hdr10Probe()
		edit(&s)
		if got := hdrArgv(s); got != plain {
			t.Errorf("%s: %s", name, got)
		}
	}
	// Each bad mastering or light value drops only its own option.
	for name, c := range map[string]struct {
		edit func(*Stream)
		gone []string
	}{
		"chromaticity above 1":    {func(s *Stream) { s.SideData[0].GreenY = "60000/50000" }, []string{"--chromaticity-coordinates"}},
		"negative chromaticity":   {func(s *Stream) { s.SideData[0].RedX = "-1/50000" }, []string{"--chromaticity-coordinates"}},
		"missing chromaticity":    {func(s *Stream) { s.SideData[0].BlueY = "" }, []string{"--chromaticity-coordinates"}},
		"zero denominator":        {func(s *Stream) { s.SideData[0].WhitePointX = "15635/0" }, []string{"--white-colour-coordinates"}},
		"garbled white point":     {func(s *Stream) { s.SideData[0].WhitePointY = "0.3,0.4" }, []string{"--white-colour-coordinates"}},
		"max above the PQ peak":   {func(s *Stream) { s.SideData[0].MaxLuminance = "100000001/10000" }, []string{"--max-luminance", "--min-luminance"}},
		"zero max":                {func(s *Stream) { s.SideData[0].MaxLuminance = "0/10000" }, []string{"--max-luminance", "--min-luminance"}},
		"min not below max":       {func(s *Stream) { s.SideData[0].MinLuminance = "10000000/10000" }, []string{"--min-luminance"}},
		"negative min":            {func(s *Stream) { s.SideData[0].MinLuminance = "-50/10000" }, []string{"--min-luminance"}},
		"content light too large": {func(s *Stream) { s.SideData[1].MaxContent = 70000 }, []string{"--max-content-light"}},
		"negative frame light":    {func(s *Stream) { s.SideData[1].MaxAverage = -1 }, []string{"--max-frame-light"}},
	} {
		s := hdr10Probe()
		c.edit(&s)
		got := hdrArgv(s)
		for _, opt := range c.gone {
			if strings.Contains(got, opt+" ") {
				t.Errorf("%s: %s passed: %s", name, opt, got)
			}
		}
		// " 0:" leads --timestamps, --default-track-flag and each HDR option.
		if n := strings.Count(got, " 0:") - 2; n != 10-len(c.gone) {
			t.Errorf("%s: %d HDR options, want %d: %s", name, n, 10-len(c.gone), got)
		}
	}
}

func TestMuxPassesTheColourOptions(t *testing.T) {
	s := fakeSet(t)
	m := muxFixture(t)
	m.Colour = HDRStaticOf(hdr10Probe(), HeaderColour{})
	expectArgs(t, m) // the fake mkvmerge refuses any other argv
	if _, err := s.Mux(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if a := strings.Join(mkvmergeMuxArgs(muxArgs{colour: m.Colour}), " "); !strings.Contains(a, "--max-content-light 0:1000") {
		t.Fatalf("argv without the colour options: %s", a)
	}
}
