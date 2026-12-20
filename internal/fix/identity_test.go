package fix

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

const (
	origFile = "/media/film.ts"
	convFile = "/media/film.mkv"
)

// identityFake stands in for the media tools: probes, Annex B bytes, packet
// lists and timelines by file, and a record of the filters asked for.
type identityFake struct {
	probe   map[string]tools.Probe
	annexB  map[string][]byte             // file + "#" + stream
	packets map[string]tools.StreamHashes // file + "#" + stream + "#" + bsf
	pts     map[string][]int64            // file
	spts    map[string][]int64            // file + "#" + stream; overrides pts for that stream
	asked   map[string]string             // file + "#" + stream → bsf
	adts    map[string][]tools.ADTSConfig // file + "#" + stream; one stereo configuration when absent
	fail    func(what string) error       // optional failure injection
	reads   map[string]int                // "hash "/"timelines " + file → reads of the whole file
}

func key(file string, stream int) string { return fmt.Sprintf("%s#%d", file, stream) }

// matroskaLayout stands in for reading a copy's layout (layoutReader) in a
// remux or an added-track job: their fakes write placeholder bytes. A
// failure injected as "layout" fails the check.
func (f *identityFake) matroskaLayout(r *verify.Report, _ string) error {
	ok := f.err("layout") == nil
	r.Checks = append(r.Checks, verify.Check{Name: verify.CheckMatroskaLayout, OK: ok})
	return nil
}

func (f *identityFake) err(what string) error {
	if f.fail != nil {
		return f.fail(what)
	}
	return nil
}

func (f *identityFake) ProbeFile(_ context.Context, p string) (tools.Probe, error) {
	if err := f.err("probe " + p); err != nil {
		return tools.Probe{}, err
	}
	return f.probe[p], nil
}

func (f *identityFake) Packets(_ context.Context, p string, stream int, fn func(tools.Packet) error) error {
	pts, ok := f.spts[key(p, stream)]
	if !ok {
		pts = f.pts[p]
	}
	for _, t := range pts {
		if err := fn(tools.Packet{PTS: t, HasPTS: true}); err != nil {
			return err
		}
	}
	return nil
}

func (f *identityFake) StreamPackets(_ context.Context, p string, stream int, bsf string) (tools.StreamHashes, error) {
	if err := f.err("packets " + key(p, stream)); err != nil {
		return tools.StreamHashes{}, err
	}
	f.asked[key(p, stream)] = bsf
	h, ok := f.packets[key(p, stream)+"#"+bsf]
	if !ok {
		return tools.StreamHashes{}, fmt.Errorf("no packets for %s with filter %q", key(p, stream), bsf)
	}
	return h, nil
}

// EachPacketHash hands each named stream's stored list over one packet at a
// time, as the real tool does (one stream after another rather than
// interleaved), and counts the read.
func (f *identityFake) EachPacketHash(ctx context.Context, p string, streams []tools.PacketStream, fn func(int, tools.PacketHash) error) ([]*tools.Blob, error) {
	f.count("hash " + p)
	extra := make([]*tools.Blob, len(streams))
	for k, st := range streams {
		h, err := f.StreamPackets(ctx, p, st.Index, st.BSF)
		if err != nil {
			return nil, err
		}
		for _, pk := range h.Packets {
			if err := fn(k, pk); err != nil {
				return nil, err
			}
		}
		extra[k] = h.Extradata
	}
	return extra, nil
}

// AllPackets hands over the timeline of every stream the file's probe
// lists, and counts the read.
func (f *identityFake) AllPackets(ctx context.Context, p string, fn func(int, tools.Packet) error) error {
	f.count("timelines " + p)
	for _, s := range f.probe[p].Streams {
		if err := f.Packets(ctx, p, s.Index, func(pk tools.Packet) error { return fn(s.Index, pk) }); err != nil {
			return err
		}
	}
	return nil
}

func (f *identityFake) count(what string) {
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[what]++
}

func (f *identityFake) ADTSConfigs(_ context.Context, p string, stream int) ([]tools.ADTSConfig, error) {
	if err := f.err("adts " + key(p, stream)); err != nil {
		return nil, err
	}
	if c, ok := f.adts[key(p, stream)]; ok {
		return c, nil
	}
	return []tools.ADTSConfig{{Profile: 1, FrequencyIndex: 3, Channels: 2}}, nil
}

func (f *identityFake) AnnexB(_ context.Context, p string, stream int, _ string, fn func(io.Reader) error) error {
	return fn(bytes.NewReader(f.annexB[key(p, stream)]))
}

var start = []byte{0, 0, 0, 1}

func annexB(units ...[]byte) []byte {
	var b []byte
	for _, u := range units {
		b = append(append(b, start...), u...)
	}
	return b
}

// An H.264 stream: SPS, PPS, SEI, an IDR slice and a non-IDR slice.
func h264Units() [][]byte {
	return [][]byte{
		{0x67, 0x64, 0x00, 0x28, 0xac},
		{0x68, 0xee, 0x3c, 0x80},
		{0x06, 0x05, 0x10, 0xaa},
		{0x65, 0x88, 0x84, 0x00, 0x33},
		{0x41, 0x9a, 0x02, 0x04, 0x10},
	}
}

func sha(c byte) string { return strings.Repeat(string([]byte{'a' + c%6}), 64) }

func list(n int, extra *tools.Blob) tools.StreamHashes {
	h := tools.StreamHashes{Extradata: extra}
	for i := range n {
		h.Packets = append(h.Packets, tools.PacketHash{Size: int64(370 + i), Hash: sha(byte(i))})
	}
	return h
}

// identitySetup is a remux of an MPEG-TS file (H.264, AAC, AC-3) into
// Matroska that carried every stream unchanged.
func identitySetup() *identityFake {
	video := tools.Stream{Index: 0, CodecType: "video", CodecName: "h264", TimeBase: "1/90000", RFrameRate: "25/1",
		Width: 640, Height: 360}
	aac := tools.Stream{Index: 1, CodecType: "audio", CodecName: "aac", Channels: 2, SampleRate: "48000",
		Tags: map[string]string{"language": "eng"}}
	ac3 := tools.Stream{Index: 2, CodecType: "audio", CodecName: "ac3", Channels: 6, SampleRate: "48000"}
	probe := func(format string, tb string) tools.Probe {
		// The fake lists one timeline per file, so every stream of a side
		// shares the video's time base.
		v, a, b := video, aac, ac3
		v.TimeBase, a.TimeBase, b.TimeBase = tb, tb, tb
		return tools.Probe{Format: tools.Format{FormatName: format, Duration: "4.000000", StartTime: "0.000000"}, Streams: []tools.Stream{v, a, b}}
	}
	asc := tools.Blob{Size: 2, Hash: sha(5)}
	adts := list(3, nil) // as stored in MPEG-TS: every packet 7 bytes longer
	for i := range adts.Packets {
		adts.Packets[i].Size += 7
		adts.Packets[i].Hash = sha(byte(i + 3))
	}
	filtered := list(3, nil)
	filtered.Packets[0].SideData = []tools.Blob{asc}
	ac3List := list(4, nil)
	stream := annexB(h264Units()...)
	return &identityFake{
		probe:  map[string]tools.Probe{origFile: probe("mpegts", "1/90000"), convFile: probe("matroska,webm", "1/1000")},
		annexB: map[string][]byte{key(origFile, 0): stream, key(convFile, 0): bytes.Clone(stream)},
		packets: map[string]tools.StreamHashes{
			key(origFile, 1) + "#":                      adts,
			key(origFile, 1) + "#" + tools.BSFADTSToASC: filtered,
			key(convFile, 1) + "#":                      list(3, &asc),
			key(origFile, 2) + "#":                      ac3List,
			key(convFile, 2) + "#":                      ac3List,
		},
		pts:   map[string][]int64{origFile: {0, 3600, 7200, 10800}, convFile: {0, 40, 80, 120}},
		asked: map[string]string{},
	}
}

func run(t *testing.T, f *identityFake) verify.Report {
	t.Helper()
	r, err := StreamIdentity(context.Background(), f, origFile, convFile)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStreamIdentityPassesAnUnchangedRemux(t *testing.T) {
	f := identitySetup()
	r := run(t, f)
	if !r.OK() {
		t.Fatalf("failed: %+v", r.Failed())
	}
	var names []string
	for _, c := range r.Checks {
		names = append(names, c.Name)
	}
	want := "stream_identity stream_identity stream_identity tracks chapters duration video_timeline stream_timeline stream_timeline"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("checks %q, want %q", got, want)
	}
	// Only the original's AAC goes through the ADTS filter.
	if f.asked[key(origFile, 1)] != tools.BSFADTSToASC || f.asked[key(convFile, 1)] != tools.BSFNone ||
		f.asked[key(origFile, 2)] != tools.BSFNone {
		t.Fatalf("filters asked: %v", f.asked)
	}
	// Each file is read once for both packet-compared streams and once for
	// every timeline, not once per stream (a 46 GB film with twelve tracks
	// took over four hours stream by stream).
	wantReads := map[string]int{"hash " + origFile: 1, "hash " + convFile: 1, "timelines " + origFile: 1, "timelines " + convFile: 1}
	if !maps.Equal(f.reads, wantReads) {
		t.Fatalf("whole-file reads %v, want %v", f.reads, wantReads)
	}
}

func TestStreamIdentityFails(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*identityFake)
		want string
	}{
		"one audio packet differs": {func(f *identityFake) {
			l := list(4, nil)
			l.Packets[2].Hash = sha(4)
			f.packets[key(convFile, 2)+"#"] = l
		}, "stream 2 (audio ac3)"},
		"one H.264 slice byte differs": {func(f *identityFake) {
			u := h264Units()
			u[4][3] ^= 0x01
			f.annexB[key(convFile, 0)] = annexB(u...)
		}, "stream 0 (video h264): coded units differ"},
		"SEI dropped": {func(f *identityFake) {
			u := h264Units()
			f.annexB[key(convFile, 0)] = annexB(u[0], u[1], u[3], u[4])
		}, "stream 0 (video h264): coded units differ"},
		"stream order differs": {func(f *identityFake) {
			p := f.probe[convFile]
			p.Streams[1], p.Streams[2] = p.Streams[2], p.Streams[1]
		}, "stream 1: audio aac in the original, audio ac3 in the copy"},
		"unknown framing change": {func(f *identityFake) {
			l := list(4, nil)
			l.Packets[0].Size++
			f.packets[key(convFile, 2)+"#"] = l
		}, "no tested normaliser for ac3 from mpegts"},
		"aac configuration changed": {func(f *identityFake) {
			f.packets[key(convFile, 1)+"#"] = list(3, &tools.Blob{Size: 5, Hash: sha(1)})
		}, "stream 1 (audio aac)"},
		"timeline moved": {func(f *identityFake) { f.pts[convFile] = []int64{0, 40, 80, 125} }, "picture"},
		"chapter lost": {func(f *identityFake) {
			p := f.probe[origFile]
			p.Chapters = []tools.Chapter{{Start: 0, TimeBase: "1/1000"}}
			f.probe[origFile] = p
		}, "1 chapters in the original, 0 in the copy"},
	} {
		t.Run(name, func(t *testing.T) {
			f := identitySetup()
			c.edit(f)
			r := run(t, f)
			if r.OK() {
				t.Fatal("passed")
			}
			var got []string
			for _, ch := range r.Failed() {
				got = append(got, ch.Detail)
			}
			if !strings.Contains(strings.Join(got, " | "), c.want) {
				t.Fatalf("want %q in %q", c.want, got)
			}
		})
	}
}

// Unpaired streams are never read: the pairing failure alone is reported.
func TestStreamIdentityReadsNothingOnAPairingFailure(t *testing.T) {
	f := identitySetup()
	p := f.probe[convFile]
	p.Streams = p.Streams[:2]
	f.probe[convFile] = p
	r := run(t, f)
	if r.OK() || len(f.asked) != 0 {
		t.Fatalf("report %+v, packets read %v", r, f.asked)
	}
}

func TestStreamIdentityRefusesAFileWithoutVideo(t *testing.T) {
	f := identitySetup()
	for _, file := range []string{origFile, convFile} {
		p := f.probe[file]
		p.Streams = p.Streams[2:]
		p.Streams[0].Index = 0
		f.probe[file] = p
	}
	f.packets[key(origFile, 0)+"#"] = list(4, nil)
	f.packets[key(convFile, 0)+"#"] = list(4, nil)
	r := run(t, f)
	if r.OK() {
		t.Fatal("passed without a timeline")
	}
	if f := r.Failed(); len(f) != 1 || f[0].Name != verify.CheckTimeline {
		t.Fatalf("%+v", f)
	}
}

func TestStreamIdentityPassesToolErrorsOn(t *testing.T) {
	f := identitySetup()
	boom := errors.New("ffmpeg died")
	f.fail = func(what string) error {
		if what == "packets "+key(convFile, 2) {
			return boom
		}
		return nil
	}
	if _, err := StreamIdentity(context.Background(), f, origFile, convFile); !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
}
