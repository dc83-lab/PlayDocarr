package verify

import (
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
)

func p81(compat int) tools.Stream {
	return tools.Stream{CodecType: "video", CodecName: "hevc", Width: 3840, Height: 2160,
		SideData: []tools.SideData{{Type: tools.DoviConfigType, DVProfile: 8, DVLevel: 6,
			RPUPresent: 1, BLPresent: 1, Compatibility: compat}}}
}

func TestDoviP81(t *testing.T) {
	var r Report
	DoviP81(&r, p81(1))
	if !r.OK() {
		t.Fatalf("valid 8.1 refused: %+v", r)
	}
	for name, s := range map[string]tools.Stream{"leftover compat id 6": p81(6), "no record": {CodecType: "video"}} {
		var r Report
		DoviP81(&r, s)
		if r.OK() {
			t.Fatalf("%s passed", name)
		}
	}
}

func TestEmptyReportFails(t *testing.T) {
	if (Report{}).OK() {
		t.Fatal("an empty report passed")
	}
}

func TestTracks(t *testing.T) {
	audio := tools.Stream{CodecType: "audio", CodecName: "truehd", Channels: 8, SampleRate: "48000",
		Tags: map[string]string{"language": "eng"}, Disposition: map[string]int{"default": 1}}
	orig := tools.Probe{Streams: []tools.Stream{p81(6), audio}}
	conv := tools.Probe{Streams: []tools.Stream{p81(1), audio}}
	var r Report
	Tracks(&r, orig, conv)
	if !r.OK() {
		t.Fatalf("matching tracks refused: %+v", r)
	}
	lost := audio
	lost.Disposition = map[string]int{"default": 0}
	r = Report{}
	Tracks(&r, orig, tools.Probe{Streams: []tools.Stream{p81(1), lost}})
	if r.OK() {
		t.Fatal("a lost default flag passed")
	}
	r = Report{}
	Tracks(&r, orig, tools.Probe{Streams: []tools.Stream{p81(1)}})
	if r.OK() {
		t.Fatal("a dropped track passed")
	}
}

func TestChaptersAcrossTimeBases(t *testing.T) {
	a := []tools.Chapter{{TimeBase: "1/1000", Start: 60000, Tags: map[string]string{"title": "One"}}}
	b := []tools.Chapter{{TimeBase: "1/1000000000", Start: 60_000_000_000, Tags: map[string]string{"title": "One"}}}
	var r Report
	Chapters(&r, a, b)
	if !r.OK() {
		t.Fatalf("equal chapters refused: %+v", r)
	}
	b[0].Start += 2 * milli
	r = Report{}
	Chapters(&r, a, b)
	if r.OK() {
		t.Fatal("a moved chapter passed")
	}
}

func timeline(t *testing.T, tb string, pkts ...tools.Packet) Timeline {
	var tl Timeline
	fn, err := tl.Collect(tb)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkts {
		if err := fn(p); err != nil {
			t.Fatal(err)
		}
	}
	return tl
}

func pk(pts int64) tools.Packet { return tools.Packet{PTS: pts, HasPTS: true} }

func TestVideoTimeline(t *testing.T) {
	// Decode order differs (B-frames), presentation order is what counts.
	orig := timeline(t, "1/1000", pk(0), pk(83), pk(42), pk(125))
	conv := timeline(t, "1/90000", pk(0), pk(3754), pk(7507), pk(11261))
	var r Report
	VideoTimeline(&r, orig, conv, milli)
	if !r.OK() {
		t.Fatalf("same timeline refused: %+v", r)
	}
	r = Report{}
	VideoTimeline(&r, orig, timeline(t, "1/1000", pk(0), pk(42), pk(83)), milli)
	if r.OK() {
		t.Fatal("a dropped picture passed")
	}
	r = Report{}
	VideoTimeline(&r, orig, timeline(t, "1/1000", pk(0), pk(42), pk(90), pk(125)), milli)
	if r.OK() {
		t.Fatal("a shifted picture passed")
	}
	r = Report{}
	VideoTimeline(&r, orig, timeline(t, "1/1000", pk(0), pk(42), pk(83), tools.Packet{}), milli)
	if r.OK() {
		t.Fatal("a packet without timestamp passed")
	}
	if _, err := (&Timeline{}).Collect("0/1"); err == nil {
		t.Fatal("a zero time base was accepted")
	}
}

func TestBaseLayer(t *testing.T) {
	orig := hevc.Digest{Units: 300, Vision: 200, RPUs: 100, Sum: []byte("same-sum")}
	good := hevc.Digest{Units: 300, Vision: 100, RPUs: 100, Sum: []byte("same-sum")}
	var r Report
	BaseLayer(&r, orig, good, 100)
	if !r.OK() {
		t.Fatalf("identical base layer refused: %+v", r)
	}
	for name, c := range map[string]hevc.Digest{
		"changed":      {Units: 300, Vision: 100, RPUs: 100, Sum: []byte("other-sum")},
		"missing rpus": {Units: 300, Vision: 99, RPUs: 99, Sum: []byte("same-sum")},
		"el left":      {Units: 300, Vision: 150, RPUs: 100, Sum: []byte("same-sum")},
	} {
		r := Report{}
		BaseLayer(&r, orig, c, 100)
		if r.OK() {
			t.Fatalf("%s passed", name)
		}
	}
}

func TestDuration(t *testing.T) {
	fn, ok := FrameNanos("24000/1001")
	if !ok || fn != 41_708_333 {
		t.Fatalf("frame = %d", fn)
	}
	if _, ok := FrameNanos("0/0"); ok {
		t.Fatal("a zero rate gave a frame length")
	}
	var r Report
	Duration(&r, "7200.000000", "7200.040000", fn)
	if !r.OK() {
		t.Fatalf("within a frame refused: %+v", r)
	}
	r = Report{}
	Duration(&r, "7200.000000", "7200.050000", fn)
	if r.OK() {
		t.Fatal("more than a frame passed")
	}
	r = Report{}
	Duration(&r, "N/A", "7200", fn)
	if r.OK() {
		t.Fatal("an unreadable duration passed")
	}
}

func TestFrames(t *testing.T) {
	for name, c := range map[string]struct {
		a, b []string
		ok   bool
	}{
		"same":    {[]string{"x", "y"}, []string{"x", "y"}, true},
		"differs": {[]string{"x", "y"}, []string{"x", "z"}, false},
		"short":   {[]string{"x", "y"}, []string{"x"}, false},
		"none":    {nil, nil, false},
		"empty":   {[]string{""}, []string{""}, false},
	} {
		var r Report
		Frames(&r, c.a, c.b)
		if r.OK() != c.ok {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func hdr10(md, cl bool) tools.Stream {
	s := tools.Stream{CodecType: "video", CodecName: "hevc", ColorTransfer: "smpte2084",
		ColorPrimaries: "bt2020", ColorSpace: "bt2020nc"}
	if md {
		s.SideData = append(s.SideData, tools.SideData{Type: tools.MasteringDisplayType,
			RedX: "34000/50000", RedY: "16000/50000", GreenX: "13250/50000", GreenY: "34500/50000",
			BlueX: "7500/50000", BlueY: "3000/50000", WhitePointX: "15635/50000", WhitePointY: "16450/50000",
			MinLuminance: "50/10000", MaxLuminance: "40000000/10000"})
	}
	if cl {
		s.SideData = append(s.SideData, tools.SideData{Type: tools.ContentLightType, MaxContent: 1000, MaxAverage: 400})
	}
	return s
}

func TestHDR10Static(t *testing.T) {
	type pair struct{ orig, conv tools.Stream }
	// The same coded value printed as a different rational (a float
	// round trip through the container) is the same value.
	reprinted := hdr10(true, true)
	reprinted.SideData[0].RedX = "17/25"
	reprinted.SideData[0].MinLuminance = "1/200"
	for name, c := range map[string]pair{
		"all kept":                   {hdr10(true, true), hdr10(true, true)},
		"original has none":          {hdr10(false, false), hdr10(false, false)},
		"copy gains metadata":        {hdr10(false, false), hdr10(true, true)},
		"same value, other rational": {hdr10(true, true), reprinted},
	} {
		var r Report
		HDR10Static(&r, c.orig, c.conv, tools.HeaderColour{}, tools.HeaderColour{})
		if !r.OK() {
			t.Errorf("%s refused: %+v", name, r)
		}
	}
	// A copy carrying what the original lacks passes and says so.
	var gained Report
	HDR10Static(&gained, hdr10(false, false), hdr10(true, true), tools.HeaderColour{}, tools.HeaderColour{})
	if d := gained.Checks[0].Detail; !strings.Contains(d, "also declares") || !strings.Contains(d, "MaxCLL 1000") {
		t.Errorf("gained values not reported: %s", d)
	}

	for name, mutate := range map[string]func(*tools.Stream){
		"not hevc":              func(s *tools.Stream) { s.CodecName = "h264" },
		"transfer lost":         func(s *tools.Stream) { s.ColorTransfer = "bt709" },
		"primaries changed":     func(s *tools.Stream) { s.ColorPrimaries = "bt709" },
		"matrix changed":        func(s *tools.Stream) { s.ColorSpace = "bt709" },
		"mastering lost":        func(s *tools.Stream) { s.SideData = s.SideData[1:] },
		"content light lost":    func(s *tools.Stream) { s.SideData = s.SideData[:1] },
		"white point moved":     func(s *tools.Stream) { s.SideData[0].WhitePointX = "15636/50000" },
		"max luminance changed": func(s *tools.Stream) { s.SideData[0].MaxLuminance = "10000000/10000" },
		"mastering unreadable":  func(s *tools.Stream) { s.SideData[0].BlueY = "" },
		"max cll changed":       func(s *tools.Stream) { s.SideData[1].MaxContent = 4000 },
		"max fall changed":      func(s *tools.Stream) { s.SideData[1].MaxAverage = 100 },
	} {
		conv := hdr10(true, true)
		mutate(&conv)
		var r Report
		HDR10Static(&r, hdr10(true, true), conv, tools.HeaderColour{}, tools.HeaderColour{})
		if r.OK() {
			t.Errorf("%s passed", name)
		}
		if len(r.Checks) != 1 || r.Checks[0].Name != CheckHDR10Static {
			t.Errorf("%s: %+v", name, r.Checks)
		}
	}
}

// headerHDR10 is the header of hdr10(true, true) as mkvmerge reports it
// (floats, not ffprobe's rationals).
func headerHDR10() tools.HeaderColour {
	return tools.HeaderColour{Matrix: "9", Range: "1", Transfer: "16", Primaries: "9", MaxCLL: "1000", MaxFALL: "400",
		Chromaticity: [6]string{"0.680000007152557", "0.319999992847443", "0.264999985694885", "0.689999997615814", "0.150000005960464", "0.0599999986588955"},
		White:        [2]string{"0.312700003385544", "0.328999996185303"},
		MaxLuminance: "4000", MinLuminance: "0.00499999988824129"}
}

func limited(s tools.Stream) tools.Stream {
	s.ColorRange = "tv"
	return s
}

func TestHDR10StaticReadsTheTrackHeaders(t *testing.T) {
	none := hdr10(false, false) // ffprobe sees no static metadata at all
	luminanceOnly := tools.HeaderColour{MaxLuminance: "1000", MinLuminance: "0.005"}
	cllOnly := tools.HeaderColour{MaxCLL: "1000"}
	// ffprobe's entry for a luminance-only block: chromaticities empty.
	lumaStream := hdr10(false, false)
	lumaStream.SideData = []tools.SideData{{Type: tools.MasteringDisplayType, MinLuminance: "50/10000", MaxLuminance: "10000000/10000"}}

	type c struct {
		orig, conv       tools.Stream
		origHdr, convHdr tools.HeaderColour
	}
	for name, c := range map[string]c{
		"header values kept":       {none, none, headerHDR10(), headerHDR10()},
		"header and stream agree":  {hdr10(true, true), hdr10(true, true), headerHDR10(), headerHDR10()},
		"maxcll without maxfall":   {none, none, cllOnly, cllOnly},
		"luminance-only block":     {lumaStream, lumaStream, luminanceOnly, luminanceOnly},
		"copy's stream view only":  {none, limited(hdr10(true, true)), headerHDR10(), tools.HeaderColour{}},
		"unspecified codes absent": {none, none, tools.HeaderColour{Matrix: "2", Range: "0", Transfer: "2", Primaries: "2"}, tools.HeaderColour{}},
	} {
		var r Report
		HDR10Static(&r, c.orig, c.conv, c.origHdr, c.convHdr)
		if !r.OK() {
			t.Errorf("%s refused: %+v", name, r)
		}
	}

	for name, c := range map[string]struct {
		c
		want string
	}{
		"maxcll lost":                       {c{none, none, cllOnly, tools.HeaderColour{}}, "lost in the copy: MaxCLL 1000"},
		"luminance lost":                    {c{none, none, luminanceOnly, cllOnly}, "max luminance 1000, min luminance 0.005"},
		"header maxcll moved":               {c{none, none, cllOnly, tools.HeaderColour{MaxCLL: "999"}}, "MaxCLL 1000 → 999"},
		"chromaticity lost":                 {c{none, none, headerHDR10(), tools.HeaderColour{MaxCLL: "1000", MaxFALL: "400", Matrix: "9", Range: "1", Transfer: "16", Primaries: "9", MaxLuminance: "4000", MinLuminance: "0.005"}}, "red x 0.68"},
		"white point moved":                 {c{none, none, headerHDR10(), func() tools.HeaderColour { h := headerHDR10(); h.White[0] = "0.31272"; return h }()}, "white point x"},
		"range code changed":                {c{none, none, headerHDR10(), func() tools.HeaderColour { h := headerHDR10(); h.Range = "2"; return h }()}, "range 1 → 2"},
		"stream and header":                 {c{hdr10(true, true), hdr10(true, true), func() tools.HeaderColour { h := headerHDR10(); h.MaxCLL = "4000"; return h }(), headerHDR10()}, "original's MaxCLL: 1000 in the stream but 4000 in the track header"},
		"unreadable header":                 {c{none, none, tools.HeaderColour{Chromaticity: [6]string{"0.68,0.32"}}, tools.HeaderColour{}}, "original's red x: unreadable"},
		"fractional light":                  {c{none, none, tools.HeaderColour{MaxCLL: "1000.5"}, tools.HeaderColour{MaxCLL: "1000.5"}}, "unreadable"},
		"copy disagrees with itself":        {c{none, hdr10(true, true), cllOnly, tools.HeaderColour{MaxCLL: "999"}}, "copy's MaxCLL: 1000 in the stream but 999"},
		"copy disagrees, original lacks it": {c{none, hdr10(true, true), tools.HeaderColour{}, tools.HeaderColour{MaxCLL: "999"}}, "copy's MaxCLL: 1000 in the stream but 999"},
		"range lost":                        {c{none, hdr10(true, true), headerHDR10(), tools.HeaderColour{}}, "lost in the copy: range 1"},
	} {
		var r Report
		HDR10Static(&r, c.orig, c.conv, c.origHdr, c.convHdr)
		if r.OK() || len(r.Checks) != 1 {
			t.Errorf("%s passed: %+v", name, r)
			continue
		}
		if !strings.Contains(r.Checks[0].Detail, c.want) {
			t.Errorf("%s: detail %q, want %q", name, r.Checks[0].Detail, c.want)
		}
	}
}

func TestPictureStream(t *testing.T) {
	orig := hevc.Digest{Units: 300, SEIMessages: 200, HDR10Plus: 100, Sum: []byte("same-sum")}
	good := hevc.Digest{Units: 300, SEIMessages: 200, Sum: []byte("same-sum")}
	var r Report
	PictureStream(&r, orig, good)
	if !r.OK() || r.Checks[0].Name != CheckPictureStream {
		t.Fatalf("an identical stream refused: %+v", r)
	}
	for name, c := range map[string]hevc.Digest{
		"other bytes": {Units: 300, Sum: []byte("other-sum")},
		"lost unit":   {Units: 299, Sum: []byte("same-sum")},
	} {
		r = Report{}
		PictureStream(&r, orig, c)
		if r.OK() {
			t.Errorf("%s passed", name)
		}
	}
}

func TestNoHDR10Plus(t *testing.T) {
	var r Report
	NoHDR10Plus(&r, 0)
	if !r.OK() || r.Checks[0].Name != CheckNoHDR10Plus {
		t.Fatalf("a clean copy refused: %+v", r)
	}
	r = Report{}
	NoHDR10Plus(&r, 3)
	if r.OK() {
		t.Fatal("a copy with HDR10+ left passed")
	}
}
