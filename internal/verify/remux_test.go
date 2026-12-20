package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// Rules the real-file tests (internal/fix, identity_real_test.go) showed a
// stream-copy remux needs: the PES stream_id out of MPEG-TS, the MP4 muxer's
// implied default track, and the shift to a zero start.

func byteBlob(b byte) tools.Blob {
	sum := sha256.Sum256([]byte{b})
	return tools.Blob{Size: 1, Hash: hex.EncodeToString(sum[:])}
}

// The side data ffmpeg 9.1's MPEG-TS demuxer attached to every packet of the
// samples, as framehash printed it: the PES stream_id of the AAC (0xC0, an
// MPEG audio stream) and of the AC-3 (0xBD, private stream 1).
func TestPESStreamIDsHoldTheMeasuredSideData(t *testing.T) {
	for _, c := range []struct {
		id   byte
		hash string
	}{
		{0xC0, "e4ff5e7d7a7f08e9800a3e25cb774533cb20040df30b6ba10f956f9acd0eb3f7"},
		{0xBD, "68325720aabd7c82f30f554b313d0570c95accbb7dc4b5aae11204c08ffe732b"},
	} {
		b := tools.Blob{Size: 1, Hash: c.hash}
		if b != byteBlob(c.id) || !pesStreamIDs[b] {
			t.Errorf("%#x: %s is not the PES stream_id's hash", c.id, c.hash)
		}
	}
	if pesStreamIDs[byteBlob(0x01)] || pesStreamIDs[byteBlob(0xBB)] || len(pesStreamIDs) != 0x100-0xBC {
		t.Fatalf("the set holds more than PES stream_ids (%d entries)", len(pesStreamIDs))
	}
}

func withSideData(p []tools.PacketHash, sd ...tools.Blob) []tools.PacketHash {
	out := slices.Clone(p)
	for i := range out {
		out[i].SideData = append(slices.Clone(out[i].SideData), sd...)
	}
	return out
}

func TestStreamsIdenticalLeavesOutThePESStreamIDOutOfMPEGTS(t *testing.T) {
	ac3 := st("audio", "ac3")
	pes := byteBlob(0xBD)
	orig := packets(nil, withSideData(pkts(1536, 1536), pes))
	var r Report
	StreamsIdentical(&r, probeOf(mpts, ac3), probeOf(mkv, ac3), SourceStreams{
		Orig: []StreamEvidence{{Packets: orig}}, Conv: []StreamEvidence{{Packets: packets(nil, pkts(1536, 1536))}}})
	if !r.OK() {
		t.Fatalf("%+v", r)
	}
	if len(orig.First.SideData) != 1 {
		t.Fatalf("evidence edited: %+v", orig.First)
	}

	// AAC through aac_adtstoasc: the stream_id stays beside the configuration
	// on the first packet; both are accounted for.
	asc := blob(2, 5)
	adts := withSideData(pkts(177, 80), byteBlob(0xC0))
	adts[0].SideData = append(adts[0].SideData, asc)
	r = Report{}
	aac := st("audio", "aac")
	StreamsIdentical(&r, probeOf(mpts, aac), probeOf(mp4, aac), SourceStreams{
		Orig: []StreamEvidence{{Packets: packets(nil, adts), ADTSConfigs: oneADTS}}, Conv: []StreamEvidence{{Packets: packets(&asc, pkts(177, 80))}}})
	if !r.OK() {
		t.Fatalf("%+v", r)
	}

	for name, c := range map[string]struct {
		from string
		sd   tools.Blob
	}{
		"one byte that is no stream_id": {mpts, byteBlob(0x01)},
		"other side data":               {mpts, blob(10, 3)},
		"same container family":         {mpts, pes},
	} {
		t.Run(name, func(t *testing.T) {
			to := mkv
			if name == "same container family" {
				to = mpts
			}
			var r Report
			StreamsIdentical(&r, probeOf(c.from, ac3), probeOf(to, ac3), SourceStreams{
				Orig: []StreamEvidence{{Packets: packets(nil, withSideData(pkts(1536), c.sd))}},
				Conv: []StreamEvidence{{Packets: packets(nil, pkts(1536))}}})
			if r.OK() || !strings.Contains(r.Failed()[0].Detail, "side data of packet 1") {
				t.Fatalf("%+v", r)
			}
			// The same side data on a later packet, which is folded into a
			// digest: only a PES stream_id is left out there too.
			var later Report
			StreamsIdentical(&later, probeOf(c.from, ac3), probeOf(to, ac3), SourceStreams{
				Orig: []StreamEvidence{{Packets: packets(nil, withSideData(pkts(1536, 1536, 1536), c.sd))}},
				Conv: []StreamEvidence{{Packets: packets(nil, pkts(1536, 1536, 1536))}}})
			if later.OK() || !strings.Contains(later.Failed()[0].Detail, "side data of packet 1") {
				t.Fatalf("%+v", later)
			}
			later = Report{}
			orig := pkts(1536, 1536, 1536)
			orig[2].SideData = []tools.Blob{c.sd}
			StreamsIdentical(&later, probeOf(c.from, ac3), probeOf(to, ac3), SourceStreams{
				Orig: []StreamEvidence{{Packets: packets(nil, orig)}},
				Conv: []StreamEvidence{{Packets: packets(nil, pkts(1536, 1536, 1536))}}})
			if later.OK() || !strings.Contains(later.Failed()[0].Detail, "packets 2 to 3 differ") {
				t.Fatalf("%+v", later)
			}
		})
	}
}

func withDefault(s tools.Stream, d int) tools.Stream {
	s.Disposition = map[string]int{"default": d}
	return s
}

func TestRemuxTracksAcceptsTheMP4ImpliedDefault(t *testing.T) {
	v, a := st("video", "h264"), st("audio", "aac")
	orig := probeOf(mpts, withDefault(v, 0), withDefault(a, 0), withDefault(a, 0))
	conv := probeOf(mp4, withDefault(v, 1), withDefault(a, 1), withDefault(a, 0))
	var r Report
	RemuxTracks(&r, orig, conv)
	if !r.OK() {
		t.Fatalf("%+v", r)
	}
	if conv.Streams[0].Disposition["default"] != 1 {
		t.Fatal("the caller's probe was edited")
	}

	for name, c := range map[string]struct {
		orig, conv tools.Probe
		want       string
	}{
		"second audio marked": {orig,
			probeOf(mp4, withDefault(v, 1), withDefault(a, 0), withDefault(a, 1)), "stream 2: default flag 0 → 1"},
		"original had a default": {probeOf(mpts, withDefault(v, 0), withDefault(a, 0), withDefault(a, 1)),
			probeOf(mp4, withDefault(v, 1), withDefault(a, 1), withDefault(a, 1)), "stream 1: default flag 0 → 1"},
		"not an MP4 copy": {orig,
			probeOf(mkv, withDefault(v, 1), withDefault(a, 0), withDefault(a, 0)), "stream 0: default flag 0 → 1"},
		"default dropped": {probeOf(mpts, withDefault(v, 1), withDefault(a, 0)),
			probeOf(mp4, withDefault(v, 0), withDefault(a, 1)), "stream 0: default flag 1 → 0"},
	} {
		t.Run(name, func(t *testing.T) {
			var r Report
			RemuxTracks(&r, c.orig, c.conv)
			if f := r.Failed(); len(f) != 1 || f[0].Name != CheckTracks || !strings.Contains(f[0].Detail, c.want) {
				t.Fatalf("want %q, got %+v", c.want, r)
			}
		})
	}
}

func TestTimelineSince(t *testing.T) {
	tl := Timeline{PTS: []int64{1_400_000_000, 1_440_000_000}, Missing: 1}
	got, err := tl.Since("1.400000")
	if err != nil || !slices.Equal(got.PTS, []int64{0, 40_000_000}) || got.Missing != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if tl.PTS[0] != 1_400_000_000 {
		t.Fatal("the timeline was edited")
	}
	got, err = Timeline{PTS: []int64{0}}.Since("-0.021333")
	if err != nil || got.PTS[0] != 21_333_000 {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range []string{"", "N/A", "1e30"} {
		if _, err := tl.Since(bad); err == nil {
			t.Errorf("start time %q accepted", bad)
		}
	}
}

func TestTimelineShiftToStart(t *testing.T) {
	tl := Timeline{PTS: []int64{1_400_000_000, 1_440_000_000}, Missing: 1, End: 1_480_000_000}
	if err := tl.ShiftToStart("1.400000"); err != nil || !slices.Equal(tl.PTS, []int64{0, 40_000_000}) ||
		tl.Missing != 1 || tl.End != 80_000_000 {
		t.Fatalf("%+v %v", tl, err)
	}
	for _, bad := range []string{"", "N/A", "1e30"} {
		if err := tl.ShiftToStart(bad); err == nil {
			t.Errorf("start time %q accepted", bad)
		}
	}
}

// The comparison sorts a timeline that is out of order (reordered video
// pictures) without changing the caller's list, and needs no copy of one
// in order.
func TestTimelineCheckLeavesTheListsAlone(t *testing.T) {
	orig := Timeline{PTS: []int64{0, 80, 40}}
	conv := Timeline{PTS: []int64{0, 40, 80}}
	var r Report
	VideoTimeline(&r, orig, conv, 1)
	if !r.OK() || !slices.Equal(orig.PTS, []int64{0, 80, 40}) {
		t.Fatalf("%+v %v", r, orig.PTS)
	}
}

// A copy moved as a whole (each file measured from its own start) keeps its
// timeline; a picture moved against the rest does not.
func TestTimelineSinceKeepsAMovedPictureVisible(t *testing.T) {
	orig, _ := Timeline{PTS: []int64{1_400_000_000, 1_440_000_000, 1_480_000_000}}.Since("1.4")
	conv, _ := Timeline{PTS: []int64{0, 40_000_000, 80_000_000}}.Since("0")
	var r Report
	VideoTimeline(&r, orig, conv, 1_000_000)
	if !r.OK() {
		t.Fatalf("%+v", r)
	}
	moved, _ := Timeline{PTS: []int64{0, 45_000_000, 80_000_000}}.Since("0")
	r = Report{}
	VideoTimeline(&r, orig, moved, 1_000_000)
	if r.OK() {
		t.Fatal("a moved picture passed")
	}
}

var oneADTS = []tools.ADTSConfig{{Profile: 1, FrequencyIndex: 3, Channels: 2}}

// An AAC stream out of MPEG-TS whose ADTS headers change configuration
// mid-way is refused: aac_adtstoasc keeps only the first frame's.
func TestStreamsIdenticalRefusesAnADTSConfigurationChange(t *testing.T) {
	asc := blob(2, 9)
	orig := tools.Probe{Format: tools.Format{FormatName: "mpegts"}, Streams: []tools.Stream{{Index: 0, CodecType: "audio", CodecName: "aac"}}}
	conv := tools.Probe{Format: tools.Format{FormatName: "matroska,webm"}, Streams: []tools.Stream{{Index: 0, CodecType: "audio", CodecName: "aac"}}}
	two := append(slices.Clone(oneADTS), tools.ADTSConfig{Profile: 1, FrequencyIndex: 3, Channels: 6})
	var r Report
	StreamsIdentical(&r, orig, conv, SourceStreams{
		Orig: []StreamEvidence{{Packets: packets(nil, withSideData(pkts(80), asc)), ADTSConfigs: two}},
		Conv: []StreamEvidence{{Packets: packets(&asc, pkts(80))}}})
	if r.OK() || !strings.Contains(r.Checks[0].Detail, "2 AAC configurations") {
		t.Fatalf("%+v", r)
	}
}

// A copy whose coded units are equal but whose container lost the Dolby
// Vision record, or the HDR10 records, is refused.
func TestStreamsIdenticalComparesContainerVideoMetadata(t *testing.T) {
	dv := tools.SideData{Type: tools.DoviConfigType, DVProfile: 8, DVLevel: 6, RPUPresent: 1, BLPresent: 1, Compatibility: 1}
	md := tools.SideData{Type: tools.MasteringDisplayType, RedX: "34000/50000", MaxLuminance: "10000000/10000"}
	cll := tools.SideData{Type: tools.ContentLightType, MaxContent: 1000, MaxAverage: 400}
	for name, c := range map[string]struct {
		orig, conv []tools.SideData
		want       string
	}{
		"dv lost":      {[]tools.SideData{dv}, nil, "lost the DOVI configuration record"},
		"dv changed":   {[]tools.SideData{dv}, []tools.SideData{{Type: tools.DoviConfigType, DVProfile: 8, DVLevel: 5, RPUPresent: 1, BLPresent: 1, Compatibility: 1}}, "differs"},
		"md lost":      {[]tools.SideData{md, cll}, []tools.SideData{cll}, "lost the Mastering display metadata"},
		"cll gained":   {nil, []tools.SideData{cll}, "gained a Content light level metadata"},
		"all the same": {[]tools.SideData{dv, md, cll}, []tools.SideData{dv, md, cll}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			orig := tools.Probe{Format: tools.Format{FormatName: "matroska,webm"}, Streams: []tools.Stream{{Index: 0, CodecType: "video", CodecName: "hevc", SideData: c.orig}}}
			conv := tools.Probe{Format: tools.Format{FormatName: "mov,mp4,m4a,3gp,3g2,mj2"}, Streams: []tools.Stream{{Index: 0, CodecType: "video", CodecName: "hevc", SideData: c.conv}}}
			var r Report
			StreamsIdentical(&r, orig, conv, SourceStreams{
				Orig: []StreamEvidence{{Units: units(40, "x")}}, Conv: []StreamEvidence{{Units: units(40, "x")}}})
			if c.want == "" {
				if !r.OK() {
					t.Fatalf("%+v", r)
				}
				return
			}
			if r.OK() || !strings.Contains(r.Checks[0].Detail, c.want) {
				t.Fatalf("want %q: %+v", c.want, r)
			}
		})
	}
}

func TestWithoutMP4ChapterTrack(t *testing.T) {
	v := tools.Stream{Index: 0, CodecType: "video", CodecName: "h264"}
	chap := tools.Stream{Index: 1, CodecType: "data", CodecName: "bin_data", CodecTagString: "text"}
	orig := tools.Probe{Format: tools.Format{FormatName: "matroska,webm"}, Streams: []tools.Stream{v}, Chapters: []tools.Chapter{{}}}
	mp4 := tools.Probe{Format: tools.Format{FormatName: "mov,mp4,m4a,3gp,3g2,mj2"}, Streams: []tools.Stream{v, chap}}
	if got := WithoutMP4ChapterTrack(orig, mp4); len(got.Streams) != 1 || len(mp4.Streams) != 2 {
		t.Fatalf("the chapter track stays: %+v", got.Streams)
	}
	noChapters := orig
	noChapters.Chapters = nil
	other := mp4
	other.Streams = []tools.Stream{v, {Index: 1, CodecType: "data", CodecName: "bin_data", CodecTagString: "tmcd"}}
	mkv := mp4
	mkv.Format.FormatName = "matroska,webm"
	for name, c := range map[string]struct{ o, c tools.Probe }{
		"no chapters in the original": {noChapters, mp4},
		"another data track":          {orig, other},
		"not mp4":                     {orig, mkv},
	} {
		if got := WithoutMP4ChapterTrack(c.o, c.c); len(got.Streams) != 2 {
			t.Errorf("%s: a stream was removed", name)
		}
	}
}
