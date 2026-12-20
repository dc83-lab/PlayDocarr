// Package verify decides whether a converted copy is the same film as its
// original, apart from what the conversion was meant to change. It works on
// facts the tools package reads (ffprobe streams, packet timestamps, the
// base-layer digest) and never runs a tool itself, so every rule is a pure,
// tested function. "Verified" is never "the tools exited 0".
package verify

import (
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
)

// Check is one named comparison and its outcome.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Report is every check run on one copy. It passes only if every check did.
type Report struct {
	Checks []Check `json:"checks"`
}

// OK reports whether every check passed (an empty report never passes).
func (r Report) OK() bool {
	if len(r.Checks) == 0 {
		return false
	}
	for _, c := range r.Checks {
		if !c.OK {
			return false
		}
	}
	return true
}

// Failed lists the checks that did not pass.
func (r Report) Failed() []Check {
	var out []Check
	for _, c := range r.Checks {
		if !c.OK {
			out = append(out, c)
		}
	}
	return out
}

func (r *Report) add(name string, ok bool, format string, a ...any) {
	r.Checks = append(r.Checks, Check{Name: name, OK: ok, Detail: fmt.Sprintf(format, a...)})
}

// Check names, stable for the API and the journal.
const (
	CheckDoviRecord = "dolby_vision_record"
	CheckTracks     = "tracks"
	CheckChapters   = "chapters"
	CheckTimeline   = "video_timeline"
	// CheckStreamTimeline: an audio or subtitle stream of a remux keeps its
	// packets at the same moments (PacketTimeline).
	CheckStreamTimeline = "stream_timeline"
	CheckBaseLayer      = "base_layer"
	// CheckFrameDuration compares the video track's declared frame length.
	CheckFrameDuration = "frame_duration"
	// CheckHDR10Static: the HDR10 copy still declares HDR10.
	CheckHDR10Static = "hdr10_static"
	// CheckNoHDR10Plus: the HDR10 copy carries no HDR10+ message.
	CheckNoHDR10Plus = "no_hdr10plus"
	// CheckPictureStream: the HDR10 copy's video stream is the original's
	// apart from the HDR10+ messages removed.
	CheckPictureStream = "picture_stream"
)

// PictureStream checks that the copy's video stream is the original's, bit
// for bit, apart from HDR10+ dynamic metadata messages (both digests from
// tools.Set.VideoPacketsDigest, DigestPictureStream). Whether the copy still carries HDR10+ is
// NoHDR10Plus's check, not this one.
func PictureStream(r *Report, orig, conv hevc.Digest) {
	if !orig.Equal(conv) {
		r.add(CheckPictureStream, false, "video stream differs beyond HDR10+: %d units in the original, %d in the copy, digests %x… and %x…",
			orig.Units, conv.Units, prefix(orig.Sum), prefix(conv.Sum))
		return
	}
	r.add(CheckPictureStream, true, "%d units identical; %d HDR10+ messages in the original", conv.Units, orig.HDR10Plus)
}

// HDR10Static checks that a copy whose HDR10+ dynamic metadata was removed
// still declares HDR10 exactly as the original does: codec HEVC, transfer
// SMPTE ST 2084 (PQ), the original's colour primaries and matrix as ffprobe
// names them, and every colour field the original carries — in ffprobe's
// view of its stream or in its Matroska track header (origHeader, convHeader
// from tools.HeaderColour) — present and equal in the copy (staticDiff).
// Without these a player shows the picture as SDR or tone-maps it wrongly,
// though every picture bit is the same.
func HDR10Static(r *Report, orig, conv tools.Stream, origHeader, convHeader tools.HeaderColour) {
	var d []string
	if conv.CodecName != "hevc" {
		d = append(d, fmt.Sprintf("codec %q, want hevc", conv.CodecName))
	}
	if conv.ColorTransfer != "smpte2084" {
		d = append(d, fmt.Sprintf("transfer %q, want smpte2084", conv.ColorTransfer))
	}
	if orig.ColorPrimaries != conv.ColorPrimaries {
		d = append(d, fmt.Sprintf("primaries %q → %q", orig.ColorPrimaries, conv.ColorPrimaries))
	}
	if orig.ColorSpace != conv.ColorSpace {
		d = append(d, fmt.Sprintf("matrix %q → %q", orig.ColorSpace, conv.ColorSpace))
	}
	diff, extra := staticDiff(tools.ColourValuesOf(orig, origHeader), tools.ColourValuesOf(conv, convHeader))
	d = append(d, diff...)
	if len(d) > 0 {
		r.add(CheckHDR10Static, false, "%s", strings.Join(d, "; "))
		return
	}
	if len(extra) > 0 {
		r.add(CheckHDR10Static, true, "HDR10 (PQ, %s), static metadata kept; the copy also declares %s",
			conv.ColorPrimaries, strings.Join(extra, ", "))
		return
	}
	r.add(CheckHDR10Static, true, "HDR10 (PQ, %s), static metadata kept", conv.ColorPrimaries)
}

// staticDiff compares, field by field, the colour values the original
// carries with the copy's: each must be present and equal within its
// tolerance (tools.ColourTolerance); a field the original carries but cannot
// read as one value (unreadable, or its stream and header disagree) refuses
// too. A field the original does not carry is not required; when the copy
// carries it all the same, it is listed in extra (and refused when the copy
// cannot state it as one value) (this service's options
// come only from the original, so it was not written by them).
func staticDiff(orig, conv tools.ColourValues) (diff, extra []string) {
	var lost []string
	for f := range tools.NumColourFields {
		name := tools.ColourFieldName(f)
		a, b := orig.Read(f), conv.Read(f)
		switch {
		case !a.Carried() && b.Problem != "":
			// The copy declares a value it cannot state consistently: a
			// tool fault the check exists to catch.
			diff = append(diff, fmt.Sprintf("copy's %s: %s", name, b.Problem))
		case !a.Carried():
			if b.Value != nil {
				extra = append(extra, name+" "+b.Text())
			}
		case a.Problem != "":
			diff = append(diff, fmt.Sprintf("original's %s: %s", name, a.Problem))
		case b.Problem != "":
			diff = append(diff, fmt.Sprintf("copy's %s: %s", name, b.Problem))
		case b.Value == nil:
			lost = append(lost, name+" "+a.Text())
		case !tools.Within(a.Value, b.Value, tools.ColourTolerance(f)):
			diff = append(diff, fmt.Sprintf("%s %s → %s", name, a.Text(), b.Text()))
		}
	}
	if len(lost) > 0 {
		diff = append(diff, "lost in the copy: "+strings.Join(lost, ", "))
	}
	return diff, extra
}

// NoHDR10Plus checks that the copy carries no HDR10+ message (count from
// the HDR10Plus field of hevc.WithoutHDR10Plus over the copy's video stream).
func NoHDR10Plus(r *Report, count int64) {
	if count != 0 {
		r.add(CheckNoHDR10Plus, false, "%d HDR10+ messages left in the copy", count)
		return
	}
	r.add(CheckNoHDR10Plus, true, "no HDR10+ message in the copy")
}

// DoviP81 checks that the copy's video stream declares Dolby Vision profile 8
// with base-layer compatibility id 1 (HDR10), a base layer and RPUs, and no
// enhancement layer. A leftover compatibility id from profile 7 makes media
// servers reject the stream (Jellyfin #18097), so it is checked explicitly.
func DoviP81(r *Report, video tools.Stream) {
	dv, ok := video.DoviConfig()
	switch {
	case !ok:
		r.add(CheckDoviRecord, false, "no Dolby Vision configuration record")
	case dv.DVProfile != 8 || dv.Compatibility != 1 || dv.BLPresent != 1 || dv.RPUPresent != 1 || dv.ELPresent != 0:
		r.add(CheckDoviRecord, false, "profile %d, compatibility id %d, BL %d, RPU %d, EL %d; want 8, 1, 1, 1, 0",
			dv.DVProfile, dv.Compatibility, dv.BLPresent, dv.RPUPresent, dv.ELPresent)
	default:
		r.add(CheckDoviRecord, true, "profile 8.1, level %d", dv.DVLevel)
	}
}

// Tracks checks that the copy has the original's streams in the same order
// with the same identity: kind, codec, language, title, default and forced
// flags, and for audio the channels and sample rate. The first video stream
// is the converted one; only its picture facts (codec, size, pixel format,
// colour) must match.
func Tracks(r *Report, orig, conv tools.Probe) {
	if len(orig.Streams) != len(conv.Streams) {
		r.add(CheckTracks, false, "%d streams in the original, %d in the copy", len(orig.Streams), len(conv.Streams))
		return
	}
	var diffs []string
	for i := range orig.Streams {
		a, b := orig.Streams[i], conv.Streams[i]
		for _, d := range streamDiff(a, b) {
			diffs = append(diffs, fmt.Sprintf("stream %d: %s", i, d))
		}
	}
	if len(diffs) > 0 {
		r.add(CheckTracks, false, "%s", strings.Join(diffs, "; "))
		return
	}
	r.add(CheckTracks, true, "%d streams match", len(orig.Streams))
}

func streamDiff(a, b tools.Stream) []string {
	var d []string
	eq := func(what, x, y string) {
		if x != y {
			d = append(d, fmt.Sprintf("%s %q → %q", what, x, y))
		}
	}
	eq("kind", a.CodecType, b.CodecType)
	eq("codec", a.CodecName, b.CodecName)
	eq("language", lang(a), lang(b))
	eq("title", a.Tags["title"], b.Tags["title"])
	// Attachments (cover images, fonts) are identified by name and type.
	eq("file name", a.Tags["filename"], b.Tags["filename"])
	eq("mime type", a.Tags["mimetype"], b.Tags["mimetype"])
	for _, f := range []string{"default", "forced", "hearing_impaired", "visual_impaired", "comment", "attached_pic"} {
		if a.Disposition[f] != b.Disposition[f] {
			d = append(d, fmt.Sprintf("%s flag %d → %d", f, a.Disposition[f], b.Disposition[f]))
		}
	}
	switch a.CodecType {
	case "video":
		eq("size", fmt.Sprintf("%dx%d", a.Width, a.Height), fmt.Sprintf("%dx%d", b.Width, b.Height))
		eq("pixel format", a.PixFmt, b.PixFmt)
		eq("transfer", a.ColorTransfer, b.ColorTransfer)
		eq("primaries", a.ColorPrimaries, b.ColorPrimaries)
		eq("matrix", a.ColorSpace, b.ColorSpace)
		eq("frame rate", a.RFrameRate, b.RFrameRate)
	case "audio":
		eq("channels", fmt.Sprint(a.Channels), fmt.Sprint(b.Channels))
		eq("sample rate", a.SampleRate, b.SampleRate)
	}
	return d
}

// lang treats a missing language tag and "und" as the same thing: muxers
// write one or the other for an unlabelled track.
func lang(s tools.Stream) string {
	if l := s.Tags["language"]; l != "" {
		return l
	}
	return "und"
}

// Chapters checks that the copy has the same chapter marks (to the
// millisecond) and titles.
func Chapters(r *Report, orig, conv []tools.Chapter) {
	if len(orig) != len(conv) {
		r.add(CheckChapters, false, "%d chapters in the original, %d in the copy", len(orig), len(conv))
		return
	}
	for i := range orig {
		as, aerr := toNanos(orig[i].Start, orig[i].TimeBase)
		bs, berr := toNanos(conv[i].Start, conv[i].TimeBase)
		if aerr != nil || berr != nil {
			r.add(CheckChapters, false, "chapter %d: unreadable time base", i+1)
			return
		}
		if abs(as-bs) > milli {
			r.add(CheckChapters, false, "chapter %d starts %d ms apart", i+1, abs(as-bs)/milli)
			return
		}
		if orig[i].Tags["title"] != conv[i].Tags["title"] {
			r.add(CheckChapters, false, "chapter %d title %q → %q", i+1, orig[i].Tags["title"], conv[i].Tags["title"])
			return
		}
	}
	r.add(CheckChapters, true, "%d chapters match", len(orig))
}

const milli = int64(1_000_000) // one millisecond in nanoseconds

func abs(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// toNanos converts a timestamp in a time base such as "1/1000" to
// nanoseconds, exactly (rounded to the nearest nanosecond).
func toNanos(ts int64, timeBase string) (int64, error) {
	tb, ok := new(big.Rat).SetString(timeBase)
	if !ok || tb.Sign() <= 0 {
		return 0, fmt.Errorf("time base %q", timeBase)
	}
	v := new(big.Rat).Mul(new(big.Rat).SetInt64(ts), tb)
	v.Mul(v, new(big.Rat).SetInt64(1_000_000_000))
	n := new(big.Int).Quo(v.Num(), v.Denom()) // truncates toward zero
	rem := new(big.Rat).Sub(v, new(big.Rat).SetInt(n))
	if rem.Cmp(big.NewRat(1, 2)) >= 0 {
		n.Add(n, big.NewInt(1))
	} else if rem.Cmp(big.NewRat(-1, 2)) <= 0 {
		n.Sub(n, big.NewInt(1))
	}
	if !n.IsInt64() {
		return 0, fmt.Errorf("timestamp %d out of range", ts)
	}
	return n.Int64(), nil
}

// Timeline is the presentation timestamps of one stream (video, audio or
// subtitles), in nanoseconds, gathered from tools.Packets.
type Timeline struct {
	PTS     []int64
	Missing int // packets without a presentation timestamp
	// End is the latest moment a timestamped packet reaches: its
	// presentation timestamp plus its duration (0 when the demuxer gives
	// none). Meaningful only when PTS is not empty.
	End int64
}

// Collect returns a packet callback that appends to t, converting from the
// stream's time base.
func (t *Timeline) Collect(timeBase string) (func(tools.Packet) error, error) {
	if _, err := toNanos(1, timeBase); err != nil {
		return nil, err
	}
	return func(p tools.Packet) error {
		if !p.HasPTS {
			t.Missing++
			return nil
		}
		n, err := toNanos(p.PTS, timeBase)
		if err != nil {
			return err
		}
		d, err := toNanos(max(p.Duration, 0), timeBase)
		if err != nil {
			return err
		}
		if len(t.PTS) == 0 || n+d > t.End {
			t.End = n + d
		}
		t.PTS = append(t.PTS, n)
		return nil
	}, nil
}

// Since returns t with every timestamp taken relative to startTime, the
// file's start time (ffprobe's format start_time, decimal seconds, may be
// negative). A remux (tools.Remux) moves the whole file so it starts at
// zero, the same shift for every stream; measured from each file's own start
// the pictures must still fall at the same moments. t is not changed.
func (t Timeline) Since(startTime string) (Timeline, error) {
	start, err := startNanos(startTime)
	if err != nil {
		return t, err
	}
	out := Timeline{Missing: t.Missing, PTS: make([]int64, len(t.PTS)), End: t.End - start}
	for i, p := range t.PTS {
		out.PTS[i] = p - start
	}
	return out, nil
}

// ShiftToStart is Since in place: every timestamp of t is taken relative to
// startTime, with no second copy of the list (a two-hour TrueHD track is
// millions of timestamps). For a caller that owns t and needs it no longer
// as it was.
func (t *Timeline) ShiftToStart(startTime string) error {
	start, err := startNanos(startTime)
	if err != nil {
		return err
	}
	for i := range t.PTS {
		t.PTS[i] -= start
	}
	t.End -= start
	return nil
}

func startNanos(startTime string) (int64, error) {
	v, ok := new(big.Rat).SetString(startTime)
	if !ok {
		return 0, fmt.Errorf("unreadable start time %q", startTime)
	}
	v.Mul(v, new(big.Rat).SetInt64(1_000_000_000))
	n := new(big.Int).Quo(v.Num(), v.Denom())
	if !n.IsInt64() {
		return 0, fmt.Errorf("start time %q out of range", startTime)
	}
	return n.Int64(), nil
}

// VideoTimeline checks that the copy shows the same number of pictures at the
// same moments: equal packet counts, no packet without a timestamp, and every
// presentation timestamp, in presentation order, within tolerance of the
// original's. Measured on a 46 GB film: 165 921 packets, at most 1 ms apart.
func VideoTimeline(r *Report, orig, conv Timeline, tolerance int64) {
	timelineCheck(r, CheckTimeline, "", "picture", orig, conv, tolerance)
}

// PacketTimeline is VideoTimeline for any other stream (audio, subtitles):
// the same packets at the same moments; what names the stream in the report.
func PacketTimeline(r *Report, what string, orig, conv Timeline, tolerance int64) {
	timelineCheck(r, CheckStreamTimeline, what+": ", "packet", orig, conv, tolerance)
}

func timelineCheck(r *Report, check, label, unit string, orig, conv Timeline, tolerance int64) {
	if conv.Missing > 0 {
		r.add(check, false, "%s%d packets of the copy carry no timestamp", label, conv.Missing)
		return
	}
	if len(orig.PTS)+orig.Missing != len(conv.PTS) {
		r.add(check, false, "%s%d %ss in the original, %d in the copy", label, len(orig.PTS)+orig.Missing, unit, len(conv.PTS))
		return
	}
	if orig.Missing > 0 {
		r.add(check, false, "%s%d packets of the original carry no timestamp; the timeline cannot be compared", label, orig.Missing)
		return
	}
	a, b := sortedPTS(orig.PTS), sortedPTS(conv.PTS)
	var worst int64
	worstAt := 0
	for i := range a {
		if d := abs(a[i] - b[i]); d > worst {
			worst, worstAt = d, i
		}
	}
	if worst > tolerance {
		r.add(check, false, "%s%s %d is %.3f ms off (tolerance %.3f ms)", label, unit, worstAt+1,
			float64(worst)/float64(milli), float64(tolerance)/float64(milli))
		return
	}
	r.add(check, true, "%s%d %ss, at most %.3f ms apart", label, len(a), unit, float64(worst)/float64(milli))
}

// sortedPTS returns p in presentation order without changing p: p itself
// when it is already in order (audio and subtitles nearly always are; a
// TrueHD track is millions of timestamps), else a sorted copy (video with
// reordered pictures).
func sortedPTS(p []int64) []int64 {
	if slices.IsSorted(p) {
		return p
	}
	c := slices.Clone(p)
	slices.Sort(c)
	return c
}

// BaseLayer checks that the copy's base layer is the original's, bit for
// bit (both digests from tools.Set.VideoPacketsDigest, DigestBaseLayer), and that the copy carries
// metadata: an RPU for every picture of the original. Units counts every
// base NAL unit, not pictures, so the RPU count is compared with the
// original's picture count passed in.
func BaseLayer(r *Report, orig, conv hevc.Digest, pictures int) {
	switch {
	case !orig.Equal(conv):
		r.add(CheckBaseLayer, false, "base layer differs: %d units in the original, %d in the copy, digests %x… and %x…",
			orig.Units, conv.Units, prefix(orig.Sum), prefix(conv.Sum))
	case conv.RPUs != int64(pictures):
		r.add(CheckBaseLayer, false, "%d Dolby Vision RPUs in the copy for %d pictures", conv.RPUs, pictures)
	case conv.Vision != conv.RPUs:
		r.add(CheckBaseLayer, false, "%d enhancement-layer units left in the copy", conv.Vision-conv.RPUs)
	default:
		r.add(CheckBaseLayer, true, "%d base-layer units identical, one RPU per picture", conv.Units)
	}
}

func prefix(b []byte) []byte {
	if len(b) > 6 {
		return b[:6]
	}
	return b
}

// CheckDuration names the container-duration comparison.
const CheckDuration = "duration"

// Duration checks that the copy lasts as long as the original within one
// frame (frameNanos, from the video frame rate). Durations are ffprobe's
// decimal seconds.
func Duration(r *Report, orig, conv string, frameNanos int64) {
	a, aerr := secondsToNanos(orig)
	b, berr := secondsToNanos(conv)
	switch {
	case aerr != nil || berr != nil:
		r.add(CheckDuration, false, "unreadable duration %q / %q", orig, conv)
	case abs(a-b) > frameNanos:
		r.add(CheckDuration, false, "%s s in the original, %s s in the copy", orig, conv)
	default:
		r.add(CheckDuration, true, "%s s, within one frame", conv)
	}
}

func secondsToNanos(s string) (int64, error) {
	v, ok := new(big.Rat).SetString(s)
	if !ok || v.Sign() < 0 {
		return 0, fmt.Errorf("duration %q", s)
	}
	v.Mul(v, new(big.Rat).SetInt64(1_000_000_000))
	n := new(big.Int).Quo(v.Num(), v.Denom())
	if !n.IsInt64() {
		return 0, fmt.Errorf("duration %q out of range", s)
	}
	return n.Int64(), nil
}

// FrameNanos is the length of one frame for an ffprobe rate such as
// "24000/1001"; ok is false for a missing or zero rate.
func FrameNanos(rate string) (int64, bool) {
	v, ok := new(big.Rat).SetString(rate)
	if !ok || v.Sign() <= 0 {
		return 0, false
	}
	f := new(big.Rat).Quo(big.NewRat(1_000_000_000, 1), v)
	n := new(big.Int).Quo(f.Num(), f.Denom())
	return n.Int64(), n.Sign() > 0
}

// CheckFrames names the decoded-picture comparison.
const CheckFrames = "decoded_frames"

// Frames checks that pictures decoded at the same positions of the original
// and the copy are identical (SHA-256 of the pixels, from tools.FrameHash).
// Equality, not a brightness floor: a naturally dark scene must pass.
func Frames(r *Report, orig, conv []string) {
	switch {
	case len(orig) == 0 || len(orig) != len(conv):
		r.add(CheckFrames, false, "%d sample pictures from the original, %d from the copy", len(orig), len(conv))
		return
	}
	for i := range orig {
		if orig[i] == "" || orig[i] != conv[i] {
			r.add(CheckFrames, false, "sample picture %d of %d differs", i+1, len(orig))
			return
		}
	}
	r.add(CheckFrames, true, "%d sample pictures identical", len(orig))
}

// FrameDuration checks that the copy's video track declares the same default
// frame duration (nanoseconds, 0 for none) as the original. Players announce
// and switch the display to the rate derived from it, so identical pictures
// with a wrong header still play badly: 42 ms instead of 41.708 ms made one
// client report 23.81 fps and fail direct play (2026-11-22).
func FrameDuration(r *Report, orig, conv int64) {
	if orig != conv {
		r.add(CheckFrameDuration, false, "%d ns in the original, %d ns in the copy", orig, conv)
		return
	}
	r.add(CheckFrameDuration, true, "%d ns, as in the original", orig)
}
