package fix

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

const (
	addOrig = "/media/film.mkv"
	addConv = "/media/film - fixed.mkv"
)

// addedSetup is a Matroska film (H.264, DTS 5.1 default, a subtitle, a font)
// and its copy with an E-AC-3 track after the subtitle: the font moves from
// stream 3 to stream 4, and the DTS copy's default flag is cleared.
func addedSetup() (*identityFake, verify.AddedTrack) {
	disp := func(def int) map[string]int { return map[string]int{"default": def, "forced": 0} }
	video := tools.Stream{Index: 0, CodecType: "video", CodecName: "h264", TimeBase: "1/1000", RFrameRate: "25/1", Disposition: disp(1)}
	dts := tools.Stream{Index: 1, CodecType: "audio", CodecName: "dts", TimeBase: "1/1000", Channels: 6, SampleRate: "48000",
		ChannelLayout: "5.1(side)", Disposition: disp(1), Tags: map[string]string{"language": "eng"}}
	sub := tools.Stream{Index: 2, CodecType: "subtitle", CodecName: "subrip", TimeBase: "1/1000", Disposition: disp(0)}
	font := tools.Stream{Index: 3, CodecType: "attachment", CodecName: "ttf", Tags: map[string]string{"filename": "a.ttf"}}
	format := tools.Format{FormatName: "matroska,webm", Duration: "4.000000", StartTime: "0.000000"}
	orig := tools.Probe{Format: format, Streams: []tools.Stream{video, dts, sub, font}}

	dtsCopy := dts
	dtsCopy.Disposition = disp(0)
	eac3 := tools.Stream{Index: 3, CodecType: "audio", CodecName: "eac3", TimeBase: "1/1000", Channels: 6, SampleRate: "48000",
		ChannelLayout: "5.1(side)", Disposition: disp(1), Tags: map[string]string{"language": "eng", "title": "E-AC-3 5.1(side) (from DTS)"}}
	fontCopy := font
	fontCopy.Index = 4
	conv := tools.Probe{Format: format, Streams: []tools.Stream{video, dtsCopy, sub, eac3, fontCopy}}

	stream := annexB(h264Units()...)
	att := tools.StreamHashes{Extradata: &tools.Blob{Size: 1152, Hash: sha(2)}}
	f := &identityFake{
		probe:  map[string]tools.Probe{addOrig: orig, addConv: conv},
		annexB: map[string][]byte{key(addOrig, 0): stream, key(addConv, 0): bytes.Clone(stream)},
		packets: map[string]tools.StreamHashes{
			key(addOrig, 1) + "#": list(4, nil), key(addConv, 1) + "#": list(4, nil),
			key(addOrig, 2) + "#": list(2, nil), key(addConv, 2) + "#": list(2, nil),
			// The copy's font is stream 4; stream 3 is the new track,
			// whose packets are not the original's.
			key(addOrig, 3) + "#": att, key(addConv, 4) + "#": att,
		},
		pts:   map[string][]int64{addOrig: {0, 40, 80, 120}, addConv: {0, 40, 80, 120}},
		spts:  map[string][]int64{},
		asked: map[string]string{},
	}
	return f, verify.AddedTrack{Index: 3, Source: 1, Layout: "5.1(side)", Channels: 6, Rate: "48000"}
}

func runAdded(t *testing.T, f *identityFake, a verify.AddedTrack) verify.Report {
	t.Helper()
	r, err := StreamIdentityAdded(context.Background(), f, addOrig, addConv, a)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStreamIdentityAddedPasses(t *testing.T) {
	f, a := addedSetup()
	r := runAdded(t, f, a)
	if !r.OK() {
		t.Fatalf("failed: %+v", r.Failed())
	}
	var names []string
	for _, c := range r.Checks {
		names = append(names, c.Name)
	}
	want := "stream_identity stream_identity stream_identity stream_identity tracks chapters duration video_timeline " +
		"stream_timeline stream_timeline added_track added_track_timeline"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("checks %q, want %q", got, want)
	}
	if _, ok := f.asked[key(addConv, 3)]; ok {
		t.Fatal("the new track's packets were compared with an original stream's")
	}
}

func TestStreamIdentityAddedFails(t *testing.T) {
	for name, c := range map[string]struct {
		edit  func(f *identityFake, a *verify.AddedTrack)
		check string
		want  string
	}{
		"an extra stream elsewhere": {func(f *identityFake, _ *verify.AddedTrack) {
			p := f.probe[addConv]
			p.Streams = append(slices.Clone(p.Streams), tools.Stream{Index: 5, CodecType: "subtitle", CodecName: "subrip"})
			f.probe[addConv] = p
		}, verify.CheckAddedTrack, "4 streams in the original, 6 in the copy"},
		"the added stream is not eac3": {func(f *identityFake, _ *verify.AddedTrack) {
			f.probe[addConv].Streams[3].CodecName = "ac3"
		}, verify.CheckAddedTrack, "not audio eac3"},
		"both default": {func(f *identityFake, _ *verify.AddedTrack) {
			f.probe[addConv].Streams[1].Disposition = map[string]int{"default": 1, "forced": 0}
		}, verify.CheckAddedTrack, "still a default track"},
		"a copied packet differs": {func(f *identityFake, _ *verify.AddedTrack) {
			l := list(4, nil)
			l.Packets[1].Hash = sha(5)
			f.packets[key(addConv, 1)+"#"] = l
		}, verify.CheckStreamIdentity, "stream 1 (audio dts)"},
		"the font changed": {func(f *identityFake, _ *verify.AddedTrack) {
			f.packets[key(addConv, 4)+"#"] = tools.StreamHashes{Extradata: &tools.Blob{Size: 1152, Hash: sha(3)}}
		}, verify.CheckStreamIdentity, "stream 3 (attachment ttf)"},
		"the subtitle moved": {func(f *identityFake, _ *verify.AddedTrack) {
			f.spts[key(addConv, 2)] = []int64{0, 40, 80, 130}
		}, verify.CheckStreamTimeline, "stream 2 (subtitle subrip)"},
		"the new track is late": {func(f *identityFake, _ *verify.AddedTrack) {
			f.spts[key(addConv, 3)] = []int64{100, 140, 180, 220}
		}, verify.CheckAddedTimeline, "starts +100.000 ms"},
		"the new track's layout": {func(f *identityFake, _ *verify.AddedTrack) {
			f.probe[addConv].Streams[3].ChannelLayout = "5.1"
		}, verify.CheckAddedTrack, `layout "5.1"`},
		"an unreadable rate": {func(_ *identityFake, a *verify.AddedTrack) { a.Rate = "" }, verify.CheckAddedTimeline, "unreadable sample rate"},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := addedSetup()
			c.edit(f, &a)
			r := runAdded(t, f, a)
			if r.OK() {
				t.Fatal("passed")
			}
			var got []string
			for _, ch := range r.Failed() {
				if ch.Name == c.check {
					got = append(got, ch.Detail)
				}
			}
			if !strings.Contains(strings.Join(got, " | "), c.want) {
				t.Fatalf("want a failed %s check with %q, got %+v", c.check, c.want, r.Failed())
			}
		})
	}
}

// A refused set-aside reads no stream.
func TestStreamIdentityAddedReadsNothingWhenRefused(t *testing.T) {
	f, a := addedSetup()
	f.probe[addConv].Streams[3].CodecName = "aac"
	r := runAdded(t, f, a)
	if r.OK() || len(r.Checks) != 1 || len(f.asked) != 0 {
		t.Fatalf("report %+v, packets read %v", r, f.asked)
	}
}

func TestStreamIdentityAddedPassesToolErrorsOn(t *testing.T) {
	f, a := addedSetup()
	boom := errors.New("ffprobe died")
	f.fail = func(what string) error {
		if what == "packets "+key(addConv, 4) {
			return boom
		}
		return nil
	}
	if _, err := StreamIdentityAdded(context.Background(), f, addOrig, addConv, a); !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
}

func TestAddedWindowStarts(t *testing.T) {
	got, err := addedWindowStarts("3.000000")
	want := []time.Duration{100 * time.Millisecond, 500 * time.Millisecond, time.Second, 1500 * time.Millisecond, 1900 * time.Millisecond}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%v %v, want %v", got, err, want)
	}
	for _, bad := range []string{"1.000", "0.5", "", "N/A"} {
		if _, err := addedWindowStarts(bad); !errors.Is(err, ErrUnsupported) {
			t.Errorf("duration %q: %v", bad, err)
		}
	}
}

type decodeFake struct {
	asked []string
	fail  error
}

func (d *decodeFake) DecodeAudio(_ context.Context, path string, stream int, at, dur time.Duration, layout tools.AudioLayout) ([]float32, error) {
	d.asked = append(d.asked, fmt.Sprintf("%s#%d@%v+%v %s", path, stream, at, dur, layout))
	if d.fail != nil {
		return nil, d.fail
	}
	return make([]float32, layout.Channels()), nil
}

func TestAddedSoundWindows(t *testing.T) {
	a := verify.AddedTrack{Index: 3, Source: 1, Layout: "5.1(side)", Channels: 6, Rate: "48000"}
	d := &decodeFake{}
	ws, err := addedSoundWindows(context.Background(), d, addOrig, addConv, a, []time.Duration{0, time.Second})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		addOrig + "#1@0s+1s 5.1(side)", addConv + "#3@0s+1s 5.1(side)",
		addOrig + "#1@1s+1s 5.1(side)", addConv + "#3@1s+1s 5.1(side)",
	}
	if !slices.Equal(d.asked, want) {
		t.Fatalf("asked %q", d.asked)
	}
	if len(ws) != 2 || ws[1].At != time.Second || ws[1].Channels != 6 || len(ws[1].Source) != 6 || len(ws[1].Added) != 6 {
		t.Fatalf("%+v", ws)
	}

	a.Layout = "7.1"
	if _, err := addedSoundWindows(context.Background(), &decodeFake{}, addOrig, addConv, a, []time.Duration{0}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("an unknown layout: %v", err)
	}
	boom := errors.New("ffmpeg died")
	a.Layout = "stereo"
	if _, err := addedSoundWindows(context.Background(), &decodeFake{fail: boom}, addOrig, addConv, a, []time.Duration{0}); !errors.Is(err, boom) {
		t.Fatalf("a decode error: %v", err)
	}
}
