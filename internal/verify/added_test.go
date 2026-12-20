package verify

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// addedProbes: an original of video, DTS 5.1 (default, English), a subtitle
// and a font, and its copy with an E-AC-3 track after the subtitle, the DTS
// track's default flag cleared.
func addedProbes() (orig, conv tools.Probe, a AddedTrack) {
	video := tools.Stream{Index: 0, CodecType: "video", CodecName: "h264", Disposition: map[string]int{"default": 1}}
	dts := tools.Stream{Index: 1, CodecType: "audio", CodecName: "dts", Channels: 6, ChannelLayout: "5.1(side)", SampleRate: "48000",
		Disposition: map[string]int{"default": 1, "forced": 0}, Tags: map[string]string{"language": "eng", "title": "DTS 5.1"}}
	sub := tools.Stream{Index: 2, CodecType: "subtitle", CodecName: "subrip", Disposition: map[string]int{"default": 0}}
	font := tools.Stream{Index: 3, CodecType: "attachment", CodecName: "ttf", Tags: map[string]string{"filename": "a.ttf"}}
	orig = tools.Probe{Format: tools.Format{FormatName: "matroska,webm"}, Streams: []tools.Stream{video, dts, sub, font}}

	dtsCopy := dts
	dtsCopy.Disposition = map[string]int{"default": 0, "forced": 0}
	eac3 := tools.Stream{Index: 3, CodecType: "audio", CodecName: "eac3", Channels: 6, ChannelLayout: "5.1(side)", SampleRate: "48000",
		Disposition: map[string]int{"default": 1, "forced": 0}, Tags: map[string]string{"language": "eng", "title": "E-AC-3 5.1(side) (from DTS)"}}
	fontCopy := font
	fontCopy.Index = 4
	conv = tools.Probe{Format: tools.Format{FormatName: "matroska,webm"}, Streams: []tools.Stream{video, dtsCopy, sub, eac3, fontCopy}}
	return orig, conv, AddedTrack{Index: 3, Source: 1, Layout: "5.1(side)", Channels: 6, Rate: "48000"}
}

func TestSetAside(t *testing.T) {
	orig, conv, a := addedProbes()
	rest, err := SetAside(orig, conv, a)
	if err != nil {
		t.Fatal(err)
	}
	var idx []int
	for _, s := range rest.Streams {
		idx = append(idx, s.Index)
	}
	// The copy's own indexes stay: the font is read as stream 4.
	if !slices.Equal(idx, []int{0, 1, 2, 4}) {
		t.Fatalf("indexes %v", idx)
	}
	if rest.Streams[1].Disposition["default"] != 1 {
		t.Fatal("the source copy's default flag was not restored")
	}
	if conv.Streams[1].Disposition["default"] != 0 || len(conv.Streams) != 5 {
		t.Fatal("the copy's probe was edited")
	}
	var r Report
	if PairStreams(orig, rest) != nil {
		t.Fatal("the set-aside copy does not pair")
	}
	Tracks(&r, orig, rest)
	if !r.OK() {
		t.Fatalf("tracks: %+v", r)
	}

	// A source that was not the default keeps no default in the copy.
	orig.Streams[1].Disposition = map[string]int{"default": 0, "forced": 0}
	if rest, err := SetAside(orig, conv, a); err != nil || rest.Streams[1].Disposition["default"] != 0 {
		t.Fatalf("%v %+v", err, rest.Streams[1].Disposition)
	}
}

func TestSetAsideRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(orig, conv *tools.Probe, a *AddedTrack)
		want string
	}{
		"an extra stream elsewhere": {func(_, conv *tools.Probe, _ *AddedTrack) {
			conv.Streams = append(conv.Streams, tools.Stream{Index: 5, CodecType: "subtitle", CodecName: "subrip"})
		}, "4 streams in the original, 6 in the copy"},
		"a stream missing elsewhere": {func(_, conv *tools.Probe, _ *AddedTrack) {
			conv.Streams = slices.Delete(conv.Streams, 2, 3)
		}, "4 streams in the original, 4 in the copy"},
		"the added stream is not E-AC-3": {func(_, conv *tools.Probe, _ *AddedTrack) {
			conv.Streams[3].CodecName = "ac3"
		}, "audio ac3, not audio eac3"},
		"the added stream is not where it is said to be": {func(_, _ *tools.Probe, a *AddedTrack) {
			a.Index = 7
		}, "no stream 7"},
		"the source is not audio": {func(_, _ *tools.Probe, a *AddedTrack) {
			a.Source = 2
		}, "subtitle, not audio"},
		"another flag changed on the source copy": {func(_, conv *tools.Probe, _ *AddedTrack) {
			conv.Streams[1].Disposition["forced"] = 1
		}, "forced flag 0 → 1"},
		"both default": {func(_, conv *tools.Probe, _ *AddedTrack) {
			conv.Streams[1].Disposition["default"] = 1
		}, "still a default track"},
		"the copies moved": {func(_, conv *tools.Probe, _ *AddedTrack) {
			conv.Streams[1], conv.Streams[2] = conv.Streams[2], conv.Streams[1]
		}, "not where the source is"},
	} {
		t.Run(name, func(t *testing.T) {
			orig, conv, a := addedProbes()
			c.edit(&orig, &conv, &a)
			_, err := SetAside(orig, conv, a)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
		})
	}
}

func TestAddedAudio(t *testing.T) {
	orig, conv, a := addedProbes()
	var r Report
	AddedAudio(&r, orig, conv, a)
	if !r.OK() {
		t.Fatalf("%+v", r)
	}
	for name, c := range map[string]struct {
		edit func(conv *tools.Probe, a *AddedTrack)
		want string
	}{
		"another layout":  {func(conv *tools.Probe, _ *AddedTrack) { conv.Streams[3].ChannelLayout = "5.1" }, `layout "5.1", want "5.1(side)"`},
		"fewer channels":  {func(conv *tools.Probe, _ *AddedTrack) { conv.Streams[3].Channels = 2 }, "2 channels, want 6"},
		"another rate":    {func(conv *tools.Probe, _ *AddedTrack) { conv.Streams[3].SampleRate = "44100" }, "sample rate 44100, want 48000"},
		"not default":     {func(conv *tools.Probe, _ *AddedTrack) { conv.Streams[3].Disposition["default"] = 0 }, "not the default track"},
		"another default": {func(conv *tools.Probe, _ *AddedTrack) { conv.Streams[1].Disposition["default"] = 1 }, "stream 1 is a default audio track too"},
		"another language": {func(conv *tools.Probe, _ *AddedTrack) { conv.Streams[3].Tags["language"] = "ger" },
			`language "ger", the source's is "eng"`},
		"no title":  {func(conv *tools.Probe, _ *AddedTrack) { delete(conv.Streams[3].Tags, "title") }, "no title"},
		"not eac3":  {func(conv *tools.Probe, _ *AddedTrack) { conv.Streams[3].CodecName = "ac3" }, "audio ac3, want audio eac3"},
		"not found": {func(_ *tools.Probe, a *AddedTrack) { a.Index = 9 }, "not found"},
	} {
		t.Run(name, func(t *testing.T) {
			orig, conv, a := addedProbes()
			c.edit(&conv, &a)
			var r Report
			AddedAudio(&r, orig, conv, a)
			if r.OK() || !strings.Contains(r.Checks[0].Detail, c.want) || r.Checks[0].Name != CheckAddedTrack {
				t.Fatalf("%+v, want %q", r, c.want)
			}
		})
	}
}

func TestAddedTrackFrameNanos(t *testing.T) {
	for rate, want := range map[string]int64{"48000": 32_000_000, "44100": 34_829_931, "32000": 48_000_000} {
		if got, ok := (AddedTrack{Rate: rate}).FrameNanos(); !ok || got != want {
			t.Errorf("%s Hz: %d %v, want %d", rate, got, ok, want)
		}
	}
	for _, bad := range []string{"", "0", "N/A"} {
		if _, ok := (AddedTrack{Rate: bad}).FrameNanos(); ok {
			t.Errorf("rate %q accepted", bad)
		}
	}
}

func TestTimelineEnd(t *testing.T) {
	var tl Timeline
	collect, err := tl.Collect("1/1000")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []tools.Packet{{PTS: 0, HasPTS: true, Duration: 32}, {PTS: 64, HasPTS: true, Duration: 32}, {PTS: 32, HasPTS: true, Duration: 32}, {}} {
		if err := collect(p); err != nil {
			t.Fatal(err)
		}
	}
	if tl.End != 96*milli || tl.Missing != 1 {
		t.Fatalf("%+v", tl)
	}
	s, err := tl.Since("-0.005")
	if err != nil || s.End != 101*milli {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestAddedTimeline(t *testing.T) {
	const frame = 32 * milli
	src := Timeline{PTS: []int64{0, 10 * milli, 20 * milli}, End: 30 * milli}
	for name, c := range map[string]struct {
		added Timeline
		ok    bool
		want  string
	}{
		"priming and padding": {Timeline{PTS: []int64{-5 * milli, 27 * milli}, End: 59 * milli}, true, "starts -5.000 ms and ends +29.000 ms"},
		"shifted by 100 ms":   {Timeline{PTS: []int64{100 * milli, 132 * milli}, End: 164 * milli}, false, "starts +100.000 ms"},
		"cut short":           {Timeline{PTS: []int64{0}, End: -10 * milli}, false, "ends -40.000 ms"},
		"no timestamp":        {Timeline{PTS: []int64{0}, Missing: 1, End: 32 * milli}, false, "carry no timestamp"},
		"empty":               {Timeline{}, false, "3 packets in the source track, 0 in the added track"},
	} {
		t.Run(name, func(t *testing.T) {
			var r Report
			AddedTimeline(&r, src, c.added, frame)
			if r.OK() != c.ok || !strings.Contains(r.Checks[0].Detail, c.want) || r.Checks[0].Name != CheckAddedTimeline {
				t.Fatalf("%+v, want ok=%v %q", r, c.ok, c.want)
			}
		})
	}
}

// Six channels of independent noise, each at its own level (the fourth, the
// LFE, quietest), for the decoded-sound checks.
var noiseGains = []float32{0.3, 0.25, 0.2, 0.05, 0.15, 0.1}

func noise(frames int, seed uint64) []float32 {
	rng := rand.New(rand.NewPCG(seed, 7))
	out := make([]float32, frames*len(noiseGains))
	for i := range frames {
		for c, g := range noiseGains {
			out[i*len(noiseGains)+c] = g * float32(rng.NormFloat64())
		}
	}
	return out
}

const pad = 2000 // frames of noise either side of a window, for shifting

// window cuts one second of the noise at offset frames past the pad.
func window(n []float32, offset int) []float32 {
	ch := len(noiseGains)
	return slices.Clone(n[(pad+offset)*ch : (pad+offset+tools.DecodeRate)*ch])
}

func sounding(seed uint64) AudioWindow {
	n := noise(tools.DecodeRate+2*pad, seed)
	return AudioWindow{At: time.Duration(seed) * time.Second, Channels: len(noiseGains), Source: window(n, 0), Added: window(n, 0)}
}

func silent() AudioWindow {
	z := make([]float32, tools.DecodeRate*len(noiseGains))
	return AudioWindow{At: time.Second, Channels: len(noiseGains), Source: z, Added: slices.Clone(z)}
}

func TestAddedLevels(t *testing.T) {
	five := func(edit func(w *AudioWindow, n []float32)) []AudioWindow {
		var out []AudioWindow
		for i := range 5 {
			w := sounding(uint64(i + 1))
			if edit != nil && i == 2 {
				edit(&w, noise(tools.DecodeRate+2*pad, uint64(i+1)))
			}
			out = append(out, w)
		}
		return out
	}
	ch := len(noiseGains)
	for name, c := range map[string]struct {
		points []AudioWindow
		ok     bool
		want   string
	}{
		"sounding": {five(nil), true, "every channel within 0.00 dB, lag +0.00 ms, correlation 1.000"},
		"late by 16 samples": {five(func(w *AudioWindow, n []float32) { w.Added = window(n, -16) }), true,
			"lag +0.33 ms"},
		"silent in both, with three sounding": {append(five(nil)[:3], silent(), silent()), true, "silent in both"},
		"too few sounding points":             {[]AudioWindow{sounding(1), sounding(2), silent(), silent(), silent()}, false, "2 of 5 sample points carry sound"},
		"no point at all":                     {nil, false, "0 of 0 sample points"},
		"sound where the source is silent": {append(five(nil)[:4], func() AudioWindow {
			w := silent()
			w.Added = sounding(9).Added
			return w
		}()), false, "the source is silent (-inf dBFS) but the added track sounds"},
		"shifted by 20 ms": {five(func(w *AudioWindow, n []float32) { w.Added = window(n, -960) }), false,
			"the added track is +20.00 ms from the source"},
		"early by 20 ms": {five(func(w *AudioWindow, n []float32) { w.Added = window(n, 960) }), false,
			"the added track is -20.00 ms from the source"},
		"a channel 6 dB low": {five(func(w *AudioWindow, _ []float32) {
			for i := 1; i < len(w.Added); i += ch {
				w.Added[i] *= 0.5
			}
		}), false, "channel 2 "},
		"a swapped channel pair": {five(func(w *AudioWindow, _ []float32) {
			for i := 0; i < len(w.Added); i += ch {
				w.Added[i], w.Added[i+4] = w.Added[i+4], w.Added[i]
			}
		}), false, "channel 1 "},
		"inverted": {five(func(w *AudioWindow, _ []float32) {
			for i := range w.Added {
				w.Added[i] = -w.Added[i]
			}
		}), false, "correlates"},
		"another sound at the same level": {five(func(w *AudioWindow, _ []float32) {
			w.Added = window(noise(tools.DecodeRate+2*pad, 99), 0)
		}), false, "correlates"},
		"a channel lost": {five(func(w *AudioWindow, _ []float32) {
			for i := 3; i < len(w.Added); i += ch {
				w.Added[i] = 0
			}
		}), false, "channel 4 -26.0 dBFS in the source, -inf dBFS"},
		"a short window": {five(func(w *AudioWindow, _ []float32) { w.Added = w.Added[:ch*tools.DecodeRate/2] }), false,
			"500 ms of audio decoded, at least 750 ms needed"},
	} {
		t.Run(name, func(t *testing.T) {
			var r Report
			AddedLevels(&r, c.points)
			var all []string
			for _, ch := range r.Checks {
				if ch.Name != CheckAddedSound {
					t.Fatalf("check %q", ch.Name)
				}
				all = append(all, ch.Detail)
			}
			if r.OK() != c.ok || !strings.Contains(strings.Join(all, " | "), c.want) {
				t.Fatalf("ok=%v %q, want ok=%v %q", r.OK(), all, c.ok, c.want)
			}
		})
	}
}

// Each failed point names itself and the values measured.
func TestAddedLevelsNamesThePoint(t *testing.T) {
	ws := []AudioWindow{sounding(1), sounding(2), sounding(3)}
	ws[1].At = 1500 * time.Millisecond
	for i := range ws[1].Added {
		ws[1].Added[i] *= 0.25
	}
	var r Report
	AddedLevels(&r, ws)
	f := r.Failed()
	if len(f) != 1 || !strings.HasPrefix(f[0].Detail, "point 2 at 1.500 s: channel 1 -10.5 dBFS in the source, -22.5 dBFS in the added track") {
		t.Fatalf("%+v", f)
	}
}
