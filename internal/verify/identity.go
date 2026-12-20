package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
)

// The stream-copy identity check: a remux (tools.Remux) must carry every
// stream of the original, matched one to one, with every coded unit
// unchanged. What "unchanged" means is decided in
// docs/decisions/2026-12-07-stream-copy-mux-identity.md: only container
// framing may differ, and only where a tested normaliser removes it.

// CheckStreamIdentity names the per-stream comparison; one check per stream
// pair, or one failed check when the streams cannot be paired.
const CheckStreamIdentity = "stream_identity"

// Method is how one stream pair is proved identical.
type Method int

const (
	// MethodUnits: H.264 or HEVC video. Both sides are read as Annex B
	// (tools.AnnexB) and hashed unit by unit (hevc.AllUnits, avc.AllUnits);
	// the start codes or length prefixes are the only framing removed.
	MethodUnits Method = iota + 1
	// MethodPackets: every packet as stored (tools.StreamPackets, no
	// filter), size, bytes and side data, in order.
	MethodPackets
	// MethodPacketsADTS: AAC carried out of MPEG-TS. The original's packets
	// go through aac_adtstoasc (tools.BSFADTSToASC), which removes the ADTS
	// header MPEG-TS puts on every frame; the copy's are read as stored.
	MethodPacketsADTS
	// MethodPacketsPGS: Blu-ray PGS subtitles carried out of MPEG-TS into
	// Matroska. MPEG-TS holds each segment of a display set as its own
	// packet, Matroska one display set per block; the original's packets go
	// through pgs_frame_merge (tools.BSFPGSFrameMerge), which joins them the
	// same way, and the copy's are read as stored. The packet count changes,
	// so the original's timeline is taken from the joined packets too.
	MethodPacketsPGS
)

func (m Method) String() string {
	switch m {
	case MethodUnits:
		return "coded units"
	case MethodPackets:
		return "packets"
	case MethodPacketsADTS:
		return "packets, ADTS headers removed from the original"
	case MethodPacketsPGS:
		return "packets, the original's PGS segments joined into display sets"
	}
	return fmt.Sprintf("method %d", int(m))
}

// containerFamily reduces ffprobe's format_name ("matroska,webm",
// "mov,mp4,m4a,3gp,3g2,mj2", "mpegts") to the framing it implies.
func containerFamily(formatName string) string {
	names := strings.Split(formatName, ",")
	switch {
	case slices.Contains(names, "mpegts"):
		return "mpegts"
	case slices.Contains(names, "matroska"):
		return "matroska"
	case slices.Contains(names, "mp4") || slices.Contains(names, "mov"):
		return "mp4"
	}
	return formatName
}

// StreamMethod chooses how the original's stream s, carried from a file of
// format origFormat into one of format convFormat (ffprobe format names), is
// compared with its copy. It depends only on the original's stream: pairing
// already requires the copy's to have the same kind and codec.
func StreamMethod(origFormat, convFormat string, s tools.Stream) Method {
	switch {
	case s.CodecType == "video" && !s.AttachedPicture() && (s.CodecName == "h264" || s.CodecName == "hevc"):
		return MethodUnits
	case s.CodecType == "audio" && s.CodecName == "aac" && containerFamily(origFormat) == "mpegts" &&
		(containerFamily(convFormat) == "matroska" || containerFamily(convFormat) == "mp4"):
		return MethodPacketsADTS
	case s.CodecType == "subtitle" && s.CodecName == "hdmv_pgs_subtitle" && containerFamily(origFormat) == "mpegts" &&
		containerFamily(convFormat) == "matroska":
		return MethodPacketsPGS
	}
	return MethodPackets
}

// StreamEvidence is what the caller measured on one side of one stream pair:
// Units for MethodUnits, Packets for the packet methods.
type StreamEvidence struct {
	Units *hevc.Digest
	// Packets is the stream's packet list folded (PacketFolder): its size
	// does not grow with the stream.
	Packets *PacketDigest
	// ADTSConfigs: for MethodPacketsADTS, the original's distinct ADTS
	// configurations (tools.ADTSConfigs). aac_adtstoasc keeps only the
	// first, so anything but exactly one is refused.
	ADTSConfigs []tools.ADTSConfig
}

// SourceStreams is the evidence for every stream pair, by position in the
// probes' stream lists. The caller measures each pair with the Method
// StreamMethod names; a missing piece fails that pair's check.
type SourceStreams struct {
	Orig, Conv []StreamEvidence
}

// PairStreams reports why the copy's streams cannot be matched one to one
// with the original's, or nil: the same count, and at each position the same
// kind and codec (the remux maps every stream in order).
func PairStreams(orig, conv tools.Probe) error {
	if len(orig.Streams) != len(conv.Streams) {
		return fmt.Errorf("%d streams in the original, %d in the copy", len(orig.Streams), len(conv.Streams))
	}
	if len(orig.Streams) == 0 {
		return fmt.Errorf("the original has no streams")
	}
	for i := range orig.Streams {
		a, b := orig.Streams[i], conv.Streams[i]
		if a.CodecType != b.CodecType || a.CodecName != b.CodecName {
			return fmt.Errorf("stream %d: %s %s in the original, %s %s in the copy",
				i, a.CodecType, a.CodecName, b.CodecType, b.CodecName)
		}
	}
	return nil
}

// StreamsIdentical checks that every stream of the copy carries the
// original's coded data unchanged, one check per stream pair. Pairing comes
// first (PairStreams); unpaired streams are never compared. Each pair is
// then compared by StreamMethod's rule on the evidence in src. Where the two
// containers differ and the packets of a stream with no tested normaliser
// differ, the reason says so: the difference may be framing only, but no
// tested rule tells framing from content, so it is refused. Out of MPEG-TS
// into another container, the PES stream_id the demuxer attaches to every
// original packet is left out (withoutPESStreamID).
func StreamsIdentical(r *Report, orig, conv tools.Probe, src SourceStreams) {
	if err := PairStreams(orig, conv); err != nil {
		r.add(CheckStreamIdentity, false, "%s", err)
		return
	}
	of, cf := containerFamily(orig.Format.FormatName), containerFamily(conv.Format.FormatName)
	for i, s := range orig.Streams {
		m := StreamMethod(orig.Format.FormatName, conv.Format.FormatName, s)
		what := fmt.Sprintf("stream %d (%s %s)", i, s.CodecType, s.CodecName)
		a, b := evidenceAt(src.Orig, i), evidenceAt(src.Conv, i)
		var diff string
		switch m {
		case MethodUnits:
			diff = compareUnits(a.Units, b.Units)
		default:
			ap := a.Packets
			if of == "mpegts" && cf != "mpegts" {
				ap = withoutPESStreamID(ap)
			}
			diff = comparePackets(ap, b.Packets, s.CodecType == "attachment")
			if diff != "" && m == MethodPackets && of != cf {
				diff = fmt.Sprintf("no tested normaliser for %s from %s: %s", s.CodecName, of, diff)
			}
			if diff == "" && m == MethodPacketsADTS && len(a.ADTSConfigs) != 1 {
				diff = fmt.Sprintf("the original's ADTS headers declare %d AAC configurations; the ADTS normaliser keeps only the first, so the copy cannot be proved", len(a.ADTSConfigs))
			}
		}
		if diff == "" && s.CodecType == "video" {
			diff = containerVideoMetadata(s, conv.Streams[i])
		}
		if diff != "" {
			r.add(CheckStreamIdentity, false, "%s: %s", what, diff)
			continue
		}
		r.add(CheckStreamIdentity, true, "%s identical (%s)", what, m)
	}
}

// containerVideoMetadata compares what a container may hold for a video
// stream outside its coded units: the Dolby Vision configuration record and
// the HDR10 mastering display and content light level records. Each must be
// on both sides with equal fields, or on neither. A muxer that does not write
// one (ffmpeg's MP4 muxer writes no Dolby Vision record without -strict
// unofficial) loses it while every coded unit stays the same.
func containerVideoMetadata(a, b tools.Stream) string {
	for _, kind := range []string{tools.DoviConfigType, tools.MasteringDisplayType, tools.ContentLightType} {
		x, okx := sideDataOf(a, kind)
		y, oky := sideDataOf(b, kind)
		switch {
		case okx && !oky:
			return fmt.Sprintf("the copy lost the %s", kind)
		case !okx && oky:
			return fmt.Sprintf("the copy gained a %s", kind)
		case okx && x != y:
			return fmt.Sprintf("the %s differs", kind)
		}
	}
	return ""
}

func sideDataOf(s tools.Stream, kind string) (tools.SideData, bool) {
	for _, sd := range s.SideData {
		if sd.Type == kind {
			return sd, true
		}
	}
	return tools.SideData{}, false
}

// WithoutMP4ChapterTrack returns conv without the chapter text track ffmpeg's
// MP4 muxer adds when it writes chapters (libavformat/movenc.c); demuxed, it
// reads back as one more stream, a data stream tagged "text", after every
// stream of the original. It is removed only when conv is MP4, the original
// has chapters, and conv has exactly one stream more than the original whose
// last stream is that track; the chapters themselves are compared by
// Chapters. Otherwise conv is returned unchanged.
func WithoutMP4ChapterTrack(orig, conv tools.Probe) tools.Probe {
	n := len(orig.Streams)
	if containerFamily(conv.Format.FormatName) != "mp4" || len(orig.Chapters) == 0 || len(conv.Streams) != n+1 {
		return conv
	}
	last := conv.Streams[n]
	if last.CodecType != "data" || last.CodecTagString != "text" {
		return conv
	}
	conv.Streams = slices.Clone(conv.Streams[:n])
	return conv
}

func evidenceAt(e []StreamEvidence, i int) StreamEvidence {
	if i < len(e) {
		return e[i]
	}
	return StreamEvidence{}
}

// compareUnits returns "" when both whole-stream digests are present and
// equal, or the difference.
func compareUnits(a, b *hevc.Digest) string {
	switch {
	case a == nil || b == nil:
		return "coded units not measured"
	case a.Units == 0:
		return "the original holds no coded units"
	case !a.Equal(*b):
		return fmt.Sprintf("coded units differ: %d in the original, %d in the copy, digests %x… and %x…",
			a.Units, b.Units, prefix(a.Sum), prefix(b.Sum))
	}
	return ""
}

// comparePackets returns "" when both packet lists are present and equal, or
// the first difference it can name. Equal means: the same codec
// configuration by content, the same number of packets, the same first
// packet (size, bytes and side data) and the same digest of every later one.
// Codec configuration may sit in the container on one side (extradata) and,
// on the other, as side data of the first packet (how aac_adtstoasc hands
// over the AudioSpecificConfig it builds from the ADTS headers); the two
// count as equal only when the bytes are. An attachment carries its bytes as
// codec configuration and may have no packet; any other stream must have at
// least one. Neither digest is changed.
func comparePackets(a, b *PacketDigest, attachment bool) string {
	if a == nil || b == nil {
		return "packets not measured"
	}
	af, bf := cloneFirst(a.First), cloneFirst(b.First)
	switch {
	case a.Extradata != nil && b.Extradata != nil:
		if *a.Extradata != *b.Extradata {
			return fmt.Sprintf("codec configuration differs: %d bytes in the original, %d in the copy",
				a.Extradata.Size, b.Extradata.Size)
		}
	case a.Extradata != nil:
		if !takeConfig(bf, *a.Extradata) {
			return fmt.Sprintf("the original's codec configuration (%d bytes) is not in the copy", a.Extradata.Size)
		}
	case b.Extradata != nil:
		if !takeConfig(af, *b.Extradata) {
			return fmt.Sprintf("the copy's codec configuration (%d bytes) is not in the original", b.Extradata.Size)
		}
	}
	if a.Count == 0 && !(attachment && a.Extradata != nil) {
		return "the original holds no packets"
	}
	if a.Count != b.Count {
		return fmt.Sprintf("%d packets in the original, %d in the copy", a.Count, b.Count)
	}
	if a.Count == 0 {
		return ""
	}
	if af.Size != bf.Size || af.Hash != bf.Hash {
		return fmt.Sprintf("packet 1 of %d differs (%d bytes in the original, %d in the copy)", a.Count, af.Size, bf.Size)
	}
	if !slices.Equal(af.SideData, bf.SideData) {
		return fmt.Sprintf("side data of packet 1 of %d differs (%d entries in the original, %d in the copy)",
			a.Count, len(af.SideData), len(bf.SideData))
	}
	if a.Rest != b.Rest {
		return fmt.Sprintf("packets 2 to %d differ: their digests are %x… in the original and %x… in the copy",
			a.Count, a.Rest[:6], b.Rest[:6])
	}
	return ""
}

// RemuxTracks is Tracks for a stream-copy remux. An MP4 copy cannot say "no
// default track": when no stream of a kind (video, audio, subtitle) is
// marked default, ffmpeg's MP4 muxer enables the first stream of that kind,
// which reads back as its default flag (libavformat/movenc.c,
// enable_tracks). Exactly that flag, on exactly that stream, is not counted
// as a difference; every other track fact is compared as Tracks does.
func RemuxTracks(r *Report, orig, conv tools.Probe) {
	if containerFamily(conv.Format.FormatName) != "mp4" || len(orig.Streams) != len(conv.Streams) {
		Tracks(r, orig, conv)
		return
	}
	streams := slices.Clone(conv.Streams)
	for _, kind := range []string{"video", "audio", "subtitle"} {
		first, anyDefault := -1, false
		for i, s := range orig.Streams {
			if s.CodecType != kind {
				continue
			}
			if first < 0 {
				first = i
			}
			anyDefault = anyDefault || s.Disposition["default"] != 0
		}
		if first < 0 || anyDefault || streams[first].CodecType != kind || streams[first].Disposition["default"] != 1 {
			continue
		}
		d := maps.Clone(streams[first].Disposition)
		d["default"] = 0
		streams[first].Disposition = d
	}
	conv.Streams = streams
	Tracks(r, orig, conv)
}

// pesStreamIDs holds the SHA-256 of every one-byte value an MPEG-TS PES
// stream_id can take (ISO/IEC 13818-1: 0xBC to 0xFF), as tools.Blobs.
var pesStreamIDs = func() map[tools.Blob]bool {
	m := map[tools.Blob]bool{}
	for id := 0xBC; id <= 0xFF; id++ {
		sum := sha256.Sum256([]byte{byte(id)})
		m[tools.Blob{Size: 1, Hash: hex.EncodeToString(sum[:])}] = true
	}
	return m
}()

// withoutPESStreamID returns the digest of the same packets with the PES
// stream_id left out of every packet's side data. ffmpeg's MPEG-TS demuxer
// attaches it (one byte) to each packet it reads; it is the PES header's
// field, container framing the copy's container has no place for, never
// coded data. Only a one-byte entry whose value is a PES stream_id is
// removed; every other side data stays and is compared. nil stays nil; d is
// not changed.
func withoutPESStreamID(d *PacketDigest) *PacketDigest {
	if d == nil {
		return nil
	}
	out := *d
	out.Rest = d.RestNoPES
	if d.First != nil {
		f := *d.First
		f.SideData = slices.DeleteFunc(slices.Clone(f.SideData), func(b tools.Blob) bool { return pesStreamIDs[b] })
		if len(f.SideData) == 0 {
			f.SideData = nil
		}
		out.First = &f
	}
	return &out
}

// cloneFirst copies a first packet deep enough that takeConfig may edit its
// side data without touching the digest's; nil stays nil.
func cloneFirst(p *tools.PacketHash) *tools.PacketHash {
	if p == nil {
		return nil
	}
	c := *p
	c.SideData = slices.Clone(p.SideData)
	return &c
}

// takeConfig removes from the first packet's side data the one entry whose
// bytes are the codec configuration cfg, and reports whether it was there.
func takeConfig(first *tools.PacketHash, cfg tools.Blob) bool {
	if first == nil {
		return false
	}
	i := slices.Index(first.SideData, cfg)
	if i < 0 {
		return false
	}
	first.SideData = slices.Delete(first.SideData, i, i+1)
	return true
}
