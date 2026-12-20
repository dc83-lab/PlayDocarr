package verify

import (
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
)

func hashOf(c byte) string { return strings.Repeat(string([]byte{'a' + c%6}), 64) }

func blob(size int64, c byte) tools.Blob { return tools.Blob{Size: size, Hash: hashOf(c)} }

func pkts(sizes ...int64) []tools.PacketHash {
	var out []tools.PacketHash
	for i, s := range sizes {
		out = append(out, tools.PacketHash{Size: s, Hash: hashOf(byte(i))})
	}
	return out
}

const (
	mkv  = "matroska,webm"
	mp4  = "mov,mp4,m4a,3gp,3g2,mj2"
	mpts = "mpegts"
)

func probeOf(format string, s ...tools.Stream) tools.Probe {
	return tools.Probe{Format: tools.Format{FormatName: format}, Streams: s}
}

func st(kind, codec string) tools.Stream { return tools.Stream{CodecType: kind, CodecName: codec} }

func TestStreamMethod(t *testing.T) {
	cover := st("video", "mjpeg")
	cover.Disposition = map[string]int{"attached_pic": 1}
	coverH264 := st("video", "h264")
	coverH264.Disposition = map[string]int{"attached_pic": 1}
	for _, c := range []struct {
		from, to string
		s        tools.Stream
		want     Method
	}{
		{mpts, mkv, st("video", "h264"), MethodUnits},
		{mkv, mp4, st("video", "hevc"), MethodUnits},
		{mpts, mkv, st("audio", "aac"), MethodPacketsADTS},
		{mpts, mp4, st("audio", "aac"), MethodPacketsADTS},
		{mkv, mp4, st("audio", "aac"), MethodPackets},
		{mpts, mpts, st("audio", "aac"), MethodPackets},
		{mpts, mkv, st("audio", "ac3"), MethodPackets},
		{mpts, mkv, st("video", "mpeg2video"), MethodPackets},
		{mkv, mp4, cover, MethodPackets},
		{mkv, mp4, coverH264, MethodPackets},
		{mkv, mkv, st("attachment", "ttf"), MethodPackets},
		{mpts, mkv, st("subtitle", "hdmv_pgs_subtitle"), MethodPacketsPGS},
		{mkv, mkv, st("subtitle", "hdmv_pgs_subtitle"), MethodPackets},
		{mpts, mpts, st("subtitle", "hdmv_pgs_subtitle"), MethodPackets},
		{mpts, mkv, st("subtitle", "dvb_subtitle"), MethodPackets},
	} {
		if got := StreamMethod(c.from, c.to, c.s); got != c.want {
			t.Errorf("%s %s %s → %s: %v, want %v", c.s.CodecType, c.s.CodecName, c.from, c.to, got, c.want)
		}
	}
}

func TestPairStreams(t *testing.T) {
	a := probeOf(mpts, st("video", "h264"), st("audio", "aac"))
	if err := PairStreams(a, probeOf(mkv, st("video", "h264"), st("audio", "aac"))); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]tools.Probe{
		"one lost":  probeOf(mkv, st("video", "h264")),
		"reordered": probeOf(mkv, st("audio", "aac"), st("video", "h264")),
		"recoded":   probeOf(mkv, st("video", "h264"), st("audio", "opus")),
	} {
		if err := PairStreams(a, b); err == nil {
			t.Errorf("%s: paired", name)
		}
	}
	if err := PairStreams(probeOf(mkv), probeOf(mkv)); err == nil {
		t.Error("no streams: paired")
	}
}

func units(n int64, sum string) *hevc.Digest { return &hevc.Digest{Units: n, Sum: []byte(sum)} }

func packets(extra *tools.Blob, p []tools.PacketHash) *PacketDigest {
	return DigestOf(&tools.StreamHashes{Extradata: extra, Packets: p})
}

func TestStreamsIdenticalPassesEqualStreams(t *testing.T) {
	asc := blob(2, 5)
	// MPEG-TS AAC after aac_adtstoasc: the configuration on the first packet;
	// the Matroska copy holds it in the container.
	origAAC := pkts(371, 372)
	origAAC[0].SideData = []tools.Blob{asc}
	orig := probeOf(mpts, st("video", "h264"), st("audio", "aac"), st("subtitle", "dvb_subtitle"))
	conv := probeOf(mkv, st("video", "h264"), st("audio", "aac"), st("subtitle", "dvb_subtitle"))
	src := SourceStreams{
		Orig: []StreamEvidence{{Units: units(40, "x")}, {Packets: packets(nil, origAAC), ADTSConfigs: oneADTS}, {Packets: packets(nil, pkts(90))}},
		Conv: []StreamEvidence{{Units: units(40, "x")}, {Packets: packets(&asc, pkts(371, 372))}, {Packets: packets(nil, pkts(90))}},
	}
	var r Report
	StreamsIdentical(&r, orig, conv, src)
	if !r.OK() || len(r.Checks) != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestStreamsIdenticalComparesAnAttachmentByItsBytes(t *testing.T) {
	font := blob(52144, 1)
	p := probeOf(mkv, st("attachment", "ttf"))
	var r Report
	StreamsIdentical(&r, p, p, SourceStreams{
		Orig: []StreamEvidence{{Packets: packets(&font, nil)}},
		Conv: []StreamEvidence{{Packets: packets(&font, nil)}},
	})
	if !r.OK() {
		t.Fatalf("%+v", r)
	}
	other := blob(52144, 2)
	r = Report{}
	StreamsIdentical(&r, p, p, SourceStreams{
		Orig: []StreamEvidence{{Packets: packets(&font, nil)}},
		Conv: []StreamEvidence{{Packets: packets(&other, nil)}},
	})
	if r.OK() {
		t.Fatal("a changed font passed")
	}
}

func TestStreamsIdenticalRefuses(t *testing.T) {
	asc := blob(2, 5)
	withASC := func() []tools.PacketHash { p := pkts(371, 372); p[0].SideData = []tools.Blob{asc}; return p }
	changed := pkts(371, 372)
	changed[1].Hash = hashOf(4)
	sideData := pkts(371, 372)
	sideData[1].SideData = []tools.Blob{blob(10, 3)}
	type pair struct {
		from, to string
		s        tools.Stream
		a, b     StreamEvidence
	}
	aac := st("audio", "aac")
	for name, c := range map[string]struct {
		pair
		want string
	}{
		"units differ": {pair{mpts, mkv, st("video", "h264"), StreamEvidence{Units: units(40, "x")}, StreamEvidence{Units: units(40, "y")}},
			"stream 0 (video h264): coded units differ"},
		"unit lost": {pair{mpts, mkv, st("video", "hevc"), StreamEvidence{Units: units(40, "x")}, StreamEvidence{Units: units(39, "x")}},
			"coded units differ"},
		"units not measured": {pair{mpts, mkv, st("video", "h264"), StreamEvidence{Units: units(40, "x")}, StreamEvidence{}},
			"not measured"},
		"packets given for video": {pair{mpts, mkv, st("video", "h264"), StreamEvidence{Packets: packets(nil, pkts(1))}, StreamEvidence{Packets: packets(nil, pkts(1))}},
			"not measured"},
		"packet bytes": {pair{mkv, mkv, aac, StreamEvidence{Packets: packets(&asc, pkts(371, 372))}, StreamEvidence{Packets: packets(&asc, changed)}},
			"stream 0 (audio aac): packets 2 to 2 differ"},
		"packet lost": {pair{mkv, mkv, aac, StreamEvidence{Packets: packets(&asc, pkts(371, 372))}, StreamEvidence{Packets: packets(&asc, pkts(371))}},
			"2 packets in the original, 1 in the copy"},
		"side data": {pair{mkv, mkv, aac, StreamEvidence{Packets: packets(&asc, pkts(371, 372))}, StreamEvidence{Packets: packets(&asc, sideData)}},
			"stream 0 (audio aac): packets 2 to 2 differ"},
		"configuration differs": {pair{mkv, mp4, aac, StreamEvidence{Packets: packets(&asc, pkts(371))}, StreamEvidence{Packets: packets(ptr(blob(2, 1)), pkts(371))}},
			"codec configuration differs"},
		"configuration lost": {pair{mkv, mp4, aac, StreamEvidence{Packets: packets(&asc, pkts(371))}, StreamEvidence{Packets: packets(nil, pkts(371))}},
			"is not in the copy"},
		"adts configuration not the copy's": {pair{mpts, mkv, aac, StreamEvidence{Packets: packets(nil, withASC())}, StreamEvidence{Packets: packets(ptr(blob(2, 1)), pkts(371, 372))}},
			"is not in the original"},
		"no packets": {pair{mkv, mkv, aac, StreamEvidence{Packets: packets(&asc, nil)}, StreamEvidence{Packets: packets(&asc, nil)}},
			"no packets"},
		"framing change without a normaliser": {pair{mpts, mkv, st("audio", "ac3"), StreamEvidence{Packets: packets(nil, pkts(1536, 1536))}, StreamEvidence{Packets: packets(nil, pkts(1536, 1537))}},
			"no tested normaliser for ac3 from mpegts"},
		"latm out of mpegts": {pair{mpts, mkv, st("audio", "aac_latm"), StreamEvidence{Packets: packets(nil, pkts(380))}, StreamEvidence{Packets: packets(nil, pkts(371))}},
			"no tested normaliser for aac_latm from mpegts"},
	} {
		t.Run(name, func(t *testing.T) {
			var r Report
			StreamsIdentical(&r, probeOf(c.from, c.s), probeOf(c.to, c.s),
				SourceStreams{Orig: []StreamEvidence{c.a}, Conv: []StreamEvidence{c.b}})
			if r.OK() {
				t.Fatalf("passed: %+v", r)
			}
			if f := r.Failed(); len(f) != 1 || f[0].Name != CheckStreamIdentity || !strings.Contains(f[0].Detail, c.want) {
				t.Fatalf("want %q, got %+v", c.want, f)
			}
		})
	}
}

func TestStreamsIdenticalNamesThePairingFailure(t *testing.T) {
	var r Report
	StreamsIdentical(&r, probeOf(mpts, st("video", "h264"), st("audio", "aac")),
		probeOf(mkv, st("audio", "aac"), st("video", "h264")), SourceStreams{})
	if f := r.Failed(); len(f) != 1 || !strings.Contains(f[0].Detail, "stream 0: video h264 in the original, audio aac in the copy") {
		t.Fatalf("%+v", r)
	}
}

// The configuration taken from the first packet's side data is removed from
// a copy of the list, never from the caller's evidence.
func TestComparePacketsLeavesTheEvidenceAlone(t *testing.T) {
	asc := blob(2, 5)
	p := pkts(371)
	p[0].SideData = []tools.Blob{asc}
	a := packets(nil, p)
	if d := comparePackets(a, packets(&asc, pkts(371)), false); d != "" {
		t.Fatal(d)
	}
	if len(a.First.SideData) != 1 {
		t.Fatalf("evidence edited: %+v", a.First)
	}
}

func ptr[T any](v T) *T { return &v }
