package verify

import (
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// The added-track proof: a copy that carries every stream of the original
// unchanged plus one new E-AC-3 track encoded from one of them
// (tools.AddAudio). Every original stream is proved by the stream-copy
// identity rules once the new track is set aside (SetAside); the new track is
// proved by its declared facts (AddedAudio), its place in time
// (AddedTimeline) and its decoded sound against the source track's
// (AddedLevels). Exit status proves nothing.

// Check names of the added-track proof, stable for the API and the journal.
const (
	// CheckAddedTrack: the new track's declared facts and the set-aside.
	CheckAddedTrack = "added_track"
	// CheckAddedTimeline: the new track starts and ends with the source's.
	CheckAddedTimeline = "added_track_timeline"
	// CheckAddedSound: the new track sounds as the source does at one
	// sample point (or too few points carry sound to prove it).
	CheckAddedSound = "added_track_sound"
)

// AddedCodec is the codec of every track this version adds.
const AddedCodec = "eac3"

// EAC3FrameSamples is one E-AC-3 frame: six blocks of 256 samples. The
// encoder's priming (256 samples, measured 2026-12-10 on ffmpeg 9.1: the
// first packet at −5 ms) and the padding of its last frame are each within
// one frame.
const EAC3FrameSamples = 1536

// AddedTrack names the new track of a copy and the original track it was
// encoded from, with what the encode was asked for.
type AddedTrack struct {
	Index  int    // the new track's stream index in the copy
	Source int    // the source track's stream index in the original
	Layout string // ffmpeg's channel layout name, e.g. "5.1(side)"
	// Channels and Rate are the layout's channel count and the sample rate
	// (ffprobe's decimal string, e.g. "48000").
	Channels int
	Rate     string
}

// FrameNanos is the length of one E-AC-3 frame at the track's rate; ok is
// false for an unreadable or zero rate.
func (a AddedTrack) FrameNanos() (int64, bool) {
	v, ok := new(big.Rat).SetString(a.Rate)
	if !ok || v.Sign() <= 0 {
		return 0, false
	}
	f := new(big.Rat).Quo(big.NewRat(EAC3FrameSamples*1_000_000_000, 1), v)
	n := new(big.Int).Quo(f.Num(), f.Denom())
	return n.Int64(), n.Sign() > 0 && n.IsInt64()
}

func streamAt(p tools.Probe, index int) (int, bool) {
	for i, s := range p.Streams {
		if s.Index == index {
			return i, true
		}
	}
	return -1, false
}

// SetAside returns the copy's probe as the stream-copy checks must see it:
// without the added stream, and with the source copy's default flag
// restored to the original's. Every other fact is left as read, so pairing,
// tracks and every stream's evidence are compared as for any stream copy.
// It refuses (nothing is proved) unless the copy has exactly one stream more
// than the original, the added stream is audio E-AC-3, the source copy sits
// where the source does once the added stream is removed, and its default
// flag is the only flag that may differ — and is cleared: the new track is
// the default, so the source must not be one too.
func SetAside(orig, conv tools.Probe, a AddedTrack) (tools.Probe, error) {
	if len(conv.Streams) != len(orig.Streams)+1 {
		return conv, fmt.Errorf("%d streams in the original, %d in the copy; want exactly one added", len(orig.Streams), len(conv.Streams))
	}
	sp, ok := streamAt(orig, a.Source)
	if !ok {
		return conv, fmt.Errorf("the original has no stream %d", a.Source)
	}
	src := orig.Streams[sp]
	if src.CodecType != "audio" {
		return conv, fmt.Errorf("the original's stream %d is %s, not audio", a.Source, src.CodecType)
	}
	ap, ok := streamAt(conv, a.Index)
	if !ok {
		return conv, fmt.Errorf("the copy has no stream %d", a.Index)
	}
	added := conv.Streams[ap]
	if added.CodecType != "audio" || added.CodecName != AddedCodec {
		return conv, fmt.Errorf("the added stream %d is %s %s, not audio %s", a.Index, added.CodecType, added.CodecName, AddedCodec)
	}
	rest := slices.Delete(slices.Clone(conv.Streams), ap, ap+1)
	cs := rest[sp]
	if cs.CodecType != src.CodecType || cs.CodecName != src.CodecName {
		return conv, fmt.Errorf("the source's copy is not where the source is: stream %d is %s %s in the copy", cs.Index, cs.CodecType, cs.CodecName)
	}
	for _, f := range slices.Sorted(maps.Keys(unionKeys(src.Disposition, cs.Disposition))) {
		if f != "default" && src.Disposition[f] != cs.Disposition[f] {
			return conv, fmt.Errorf("the source's copy changed its %s flag %d → %d; only its default flag may change", f, src.Disposition[f], cs.Disposition[f])
		}
	}
	if cs.Disposition["default"] != 0 {
		return conv, fmt.Errorf("the source's copy (stream %d) is still a default track beside the added one", cs.Index)
	}
	d := maps.Clone(cs.Disposition)
	if d == nil {
		d = map[string]int{}
	}
	d["default"] = src.Disposition["default"]
	cs.Disposition = d
	rest[sp] = cs
	conv.Streams = rest
	return conv, nil
}

func unionKeys(a, b map[string]int) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// AddedAudio checks the new track's declared facts in the copy against what
// the encode asked for and the source track in the original: codec E-AC-3,
// the layout, channel count and sample rate, the default flag set and no
// other audio track of the copy default (a player picks the default track),
// the source's language, and a title so a person can tell the tracks apart.
func AddedAudio(r *Report, orig, conv tools.Probe, a AddedTrack) {
	ap, ok := streamAt(conv, a.Index)
	sp, sok := streamAt(orig, a.Source)
	if !ok || !sok {
		r.add(CheckAddedTrack, false, "added stream %d or source stream %d not found", a.Index, a.Source)
		return
	}
	s, src := conv.Streams[ap], orig.Streams[sp]
	var d []string
	if s.CodecType != "audio" || s.CodecName != AddedCodec {
		d = append(d, fmt.Sprintf("%s %s, want audio %s", s.CodecType, s.CodecName, AddedCodec))
	}
	if s.ChannelLayout != a.Layout {
		d = append(d, fmt.Sprintf("layout %q, want %q", s.ChannelLayout, a.Layout))
	}
	if s.Channels != a.Channels {
		d = append(d, fmt.Sprintf("%d channels, want %d", s.Channels, a.Channels))
	}
	if s.SampleRate != a.Rate {
		d = append(d, fmt.Sprintf("sample rate %s, want %s", s.SampleRate, a.Rate))
	}
	if s.Disposition["default"] != 1 {
		d = append(d, "not the default track")
	}
	for _, o := range conv.Streams {
		if o.Index != a.Index && o.CodecType == "audio" && o.Disposition["default"] != 0 {
			d = append(d, fmt.Sprintf("stream %d is a default audio track too", o.Index))
		}
	}
	if lang(s) != lang(src) {
		d = append(d, fmt.Sprintf("language %q, the source's is %q", lang(s), lang(src)))
	}
	if strings.TrimSpace(s.Tags["title"]) == "" {
		d = append(d, "no title")
	}
	if len(d) > 0 {
		r.add(CheckAddedTrack, false, "added stream %d: %s", a.Index, strings.Join(d, "; "))
		return
	}
	r.add(CheckAddedTrack, true, "added stream %d: %s %s %s Hz, default, %q, language %s",
		a.Index, AddedCodec, a.Layout, a.Rate, s.Tags["title"], lang(s))
}

// AddedTimeline checks that the new track (added) starts and ends with the
// source track (src), each measured from its own file's start: the first
// packet and the last packet's end each within frame nanoseconds (one
// E-AC-3 frame, AddedTrack.FrameNanos). The encoder's priming and its last
// frame's padding are each less than a frame; a shifted, cut or stretched
// track is not.
func AddedTimeline(r *Report, src, added Timeline, frame int64) {
	switch {
	case added.Missing > 0:
		r.add(CheckAddedTimeline, false, "%d packets of the added track carry no timestamp", added.Missing)
		return
	case src.Missing > 0:
		r.add(CheckAddedTimeline, false, "%d packets of the source track carry no timestamp; the timeline cannot be compared", src.Missing)
		return
	case len(src.PTS) == 0 || len(added.PTS) == 0:
		r.add(CheckAddedTimeline, false, "%d packets in the source track, %d in the added track", len(src.PTS), len(added.PTS))
		return
	case frame <= 0:
		r.add(CheckAddedTimeline, false, "no frame length to compare with")
		return
	}
	first := slices.Min(added.PTS) - slices.Min(src.PTS)
	end := added.End - src.End
	ms := func(n int64) float64 { return float64(n) / float64(milli) }
	if abs(first) > frame || abs(end) > frame {
		r.add(CheckAddedTimeline, false, "the added track starts %+.3f ms and ends %+.3f ms from the source's (at most one frame, %.3f ms)",
			ms(first), ms(end), ms(frame))
		return
	}
	r.add(CheckAddedTimeline, true, "starts %+.3f ms and ends %+.3f ms from the source's, within one frame (%.3f ms)",
		ms(first), ms(end), ms(frame))
}

// The decoded-sound rules. Each threshold is a named constant; the tests
// that measured them are in added_test.go and in internal/fix's real-file
// tests.
const (
	// SilenceDBFS: a window or channel whose RMS is at or below this carries
	// no sound.
	SilenceDBFS = -60.0
	// LevelToleranceDB: each channel of the new track is within this of the
	// source's, by RMS over the window.
	LevelToleranceDB = 3.0
	// MaxAddedLag: the best cross-correlation lag of the mono sums. Measured
	// 2026-12-10: 0 to 16 samples (0.33 ms) from a DTS source on ffmpeg 9.1
	// (internal/fix TestRealAddedTrackProved); ITU-R BT.1359 puts the
	// threshold of detectability at +45 ms / −125 ms.
	MaxAddedLag = 10 * time.Millisecond
	// MinCorrelation: the mono sums at the best lag correlate at least this
	// much (normalised, 1 = the same waveform). A different, inverted or
	// shifted-beyond-the-search track correlates near 0 or below; a faithful
	// 640 kb/s E-AC-3 track of pink noise measured 0.968 to 0.976.
	MinCorrelation = 0.5
	// MinSoundingPoints: at least this many sample points must carry sound
	// in the source, else the new track cannot be proved.
	MinSoundingPoints = 3
	// LagSearch: how far either way the lag is searched. A window must hold
	// twice this plus MinCompared.
	LagSearch = 250 * time.Millisecond
	// MinCompared: the least audio compared at every lag.
	MinCompared = 250 * time.Millisecond
)

// AudioWindow is one sample point: the same window of the source track and
// of the new track, each decoded to the new track's layout at
// tools.DecodeRate (interleaved, Channels samples per frame).
type AudioWindow struct {
	At       time.Duration
	Channels int
	Source   []float32
	Added    []float32
}

// AddedLevels checks the new track's decoded sound at every sample point
// against the source's: where the source sounds (RMS of the window above
// SilenceDBFS), every channel within LevelToleranceDB and the mono sums at
// most MaxAddedLag apart, correlating at least MinCorrelation; where it is
// silent, the new track is silent too. Fewer than MinSoundingPoints
// sounding points prove nothing and fail.
func AddedLevels(r *Report, points []AudioWindow) {
	sounding := 0
	for i, w := range points {
		label := fmt.Sprintf("point %d at %.3f s", i+1, w.At.Seconds())
		ok, sounds, detail := soundOf(w)
		if sounds {
			sounding++
		}
		r.add(CheckAddedSound, ok, "%s: %s", label, detail)
	}
	if sounding < MinSoundingPoints {
		r.add(CheckAddedSound, false, "%d of %d sample points carry sound in the source; at least %d are needed to prove the added track",
			sounding, len(points), MinSoundingPoints)
	}
}

func dBFS(rms float64) float64 {
	if rms <= 0 {
		return math.Inf(-1)
	}
	return 20 * math.Log10(rms)
}

func fmtDB(v float64) string {
	if math.IsInf(v, -1) {
		return "-inf dBFS"
	}
	return fmt.Sprintf("%.1f dBFS", v)
}

// soundOf judges one window: whether it passes, whether the source sounds
// there, and the words for the report.
func soundOf(w AudioWindow) (ok, sounds bool, detail string) {
	ch := w.Channels
	if ch <= 0 || len(w.Source)%ch != 0 || len(w.Added)%ch != 0 {
		return false, false, fmt.Sprintf("malformed window (%d channels, %d and %d samples)", ch, len(w.Source), len(w.Added))
	}
	n := min(len(w.Source), len(w.Added)) / ch
	lag := framesOf(LagSearch)
	need := 2*lag + framesOf(MinCompared)
	if n < need {
		return false, false, fmt.Sprintf("%.0f ms of audio decoded, at least %.0f ms needed", framesMs(n), framesMs(need))
	}
	src, add := w.Source[:n*ch], w.Added[:n*ch]
	srcLevel, addLevel := dBFS(rms(src, ch, -1)), dBFS(rms(add, ch, -1))
	if srcLevel <= SilenceDBFS {
		if addLevel > SilenceDBFS {
			return false, false, fmt.Sprintf("the source is silent (%s) but the added track sounds (%s)", fmtDB(srcLevel), fmtDB(addLevel))
		}
		return true, false, fmt.Sprintf("silent in both (%s, %s)", fmtDB(srcLevel), fmtDB(addLevel))
	}
	var bad []string
	worst := 0.0
	for c := range ch {
		a, b := dBFS(rms(src, ch, c)), dBFS(rms(add, ch, c))
		if a <= SilenceDBFS && b <= SilenceDBFS {
			continue
		}
		diff := b - a
		if math.IsInf(a, -1) || math.IsInf(b, -1) || math.Abs(diff) > LevelToleranceDB {
			bad = append(bad, fmt.Sprintf("channel %d %s in the source, %s in the added track", c+1, fmtDB(a), fmtDB(b)))
			continue
		}
		worst = max(worst, math.Abs(diff))
	}
	k, corr := bestLag(monoSum(src, ch), monoSum(add, ch), lag)
	lagMs := float64(k) * 1000 / tools.DecodeRate
	if math.Abs(lagMs) > float64(MaxAddedLag)/float64(time.Millisecond) {
		bad = append(bad, fmt.Sprintf("the added track is %+.2f ms from the source (at most %v)", lagMs, MaxAddedLag))
	}
	if corr < MinCorrelation {
		bad = append(bad, fmt.Sprintf("the added track's waveform correlates %.2f with the source's (at least %.2f)", corr, MinCorrelation))
	}
	if len(bad) > 0 {
		return false, true, strings.Join(bad, "; ")
	}
	return true, true, fmt.Sprintf("source %s, every channel within %.2f dB, lag %+.2f ms, correlation %.3f",
		fmtDB(srcLevel), worst, lagMs, corr)
}

func framesOf(d time.Duration) int { return int(d.Seconds() * tools.DecodeRate) }

func framesMs(frames int) float64 { return float64(frames) * 1000 / tools.DecodeRate }

// rms is the root mean square of channel c of interleaved samples, or of
// every sample when c is -1.
func rms(s []float32, ch, c int) float64 {
	var sum float64
	n := 0
	for i, v := range s {
		if c >= 0 && i%ch != c {
			continue
		}
		sum += float64(v) * float64(v)
		n++
	}
	if n == 0 {
		return 0
	}
	return math.Sqrt(sum / float64(n))
}

func monoSum(s []float32, ch int) []float64 {
	out := make([]float64, len(s)/ch)
	for i := range out {
		var v float64
		for c := range ch {
			v += float64(s[i*ch+c])
		}
		out[i] = v
	}
	return out
}

// lagDecimation: the coarse search runs on block means of this many samples.
const lagDecimation = 8

// bestLag finds the lag k in [-maxLag, maxLag] (in samples; positive: b is
// late) at which b[i+k] best matches a[i], by normalised cross-correlation
// over a's samples [maxLag, n-maxLag). A coarse search on block means
// narrows it, a full-rate search around the coarse answer settles it. a and
// b have the same length, at least 2·maxLag+1.
func bestLag(a, b []float64, maxLag int) (int, float64) {
	ad, bd := decimate(a, lagDecimation), decimate(b, lagDecimation)
	ml := maxLag / lagDecimation
	coarse, best := 0, math.Inf(-1)
	for k := -ml; k <= ml; k++ {
		if c := ncc(ad, bd, k, ml); c > best {
			coarse, best = k, c
		}
	}
	lo := max(-maxLag, coarse*lagDecimation-2*lagDecimation)
	hi := min(maxLag, coarse*lagDecimation+2*lagDecimation)
	lag, best := 0, math.Inf(-1)
	for k := lo; k <= hi; k++ {
		if c := ncc(a, b, k, maxLag); c > best {
			lag, best = k, c
		}
	}
	return lag, best
}

func decimate(x []float64, by int) []float64 {
	out := make([]float64, len(x)/by)
	for i := range out {
		var s float64
		for _, v := range x[i*by : (i+1)*by] {
			s += v
		}
		out[i] = s / float64(by)
	}
	return out
}

// ncc is the normalised correlation of a[i] with b[i+k] over i in
// [margin, len(a)-margin); 0 when either side carries no energy there.
func ncc(a, b []float64, k, margin int) float64 {
	var xy, xx, yy float64
	for i := margin; i < len(a)-margin; i++ {
		x, y := a[i], b[i+k]
		xy += x * y
		xx += x * x
		yy += y * y
	}
	if xx == 0 || yy == 0 {
		return 0
	}
	return xy / math.Sqrt(xx*yy)
}
