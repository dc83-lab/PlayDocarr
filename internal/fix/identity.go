package fix

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/dc83-lab/playdocarr/internal/avc"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// IdentityToolbox is what the stream-copy identity proof reads; *tools.Set
// implements it, tests pass a fake.
type IdentityToolbox interface {
	ProbeFile(ctx context.Context, path string) (tools.Probe, error)
	Packets(ctx context.Context, path string, stream int, fn func(tools.Packet) error) error
	AllPackets(ctx context.Context, path string, fn func(stream int, p tools.Packet) error) error
	EachPacketHash(ctx context.Context, path string, streams []tools.PacketStream, fn func(i int, p tools.PacketHash) error) ([]*tools.Blob, error)
	AnnexB(ctx context.Context, path string, stream int, codec string, fn func(io.Reader) error) error
	ADTSConfigs(ctx context.Context, path string, stream int) ([]tools.ADTSConfig, error)
}

var _ IdentityToolbox = (*tools.Set)(nil)

// unitDigests are the whole-stream digests verify.MethodUnits compares, by
// codec as ffprobe names it.
var unitDigests = map[string]func(io.Reader) (hevc.Digest, error){
	"h264": avc.AllUnits,
	"hevc": hevc.AllUnits,
}

// StreamIdentity proves that conv is orig carried into another container
// with every stream unchanged (docs/decisions/2026-12-07-stream-copy-mux-identity.md):
// each stream pair by the rule verify.StreamMethod names, then the shared
// checks — tracks, chapters, duration and the timeline of every video
// picture track, audio stream and subtitle stream. Both files are only read. The report passes only if every check
// did; an error means a tool could not be read, and nothing is proved.
func StreamIdentity(ctx context.Context, tb IdentityToolbox, orig, conv string) (verify.Report, error) {
	op, err := tb.ProbeFile(ctx, orig)
	if err != nil {
		return verify.Report{}, err
	}
	cp, err := tb.ProbeFile(ctx, conv)
	if err != nil {
		return verify.Report{}, err
	}
	// The MP4 muxer's chapter track is not a stream of the original; the
	// chapters it holds are compared below.
	cp = verify.WithoutMP4ChapterTrack(op, cp)
	return copiedStreams(ctx, tb, orig, conv, op, cp)
}

// StreamIdentityAdded proves a copy made by tools.AddAudio: every original
// stream carried unchanged, plus the one added track a names. The added
// stream is set aside (verify.SetAside: exactly one more stream, E-AC-3, and
// only the source copy's default flag cleared); every other stream is then
// proved exactly as StreamIdentity proves a remux — pair by pair, tracks,
// chapters, duration and every timeline — reading each copy stream by its
// own index. The added track's declared facts (verify.AddedAudio) and its
// first and last packet against the source track's (verify.AddedTimeline)
// follow. Its decoded sound is the caller's check (addedSoundWindows,
// verify.AddedLevels). Both files are only read; an error means a tool could
// not be read, and nothing is proved.
func StreamIdentityAdded(ctx context.Context, tb IdentityToolbox, orig, conv string, a verify.AddedTrack) (verify.Report, error) {
	var r verify.Report
	op, err := tb.ProbeFile(ctx, orig)
	if err != nil {
		return r, err
	}
	cp, err := tb.ProbeFile(ctx, conv)
	if err != nil {
		return r, err
	}
	rest, err := verify.SetAside(op, cp, a)
	if err != nil {
		r.Checks = append(r.Checks, verify.Check{Name: verify.CheckAddedTrack, Detail: err.Error()})
		return r, nil
	}
	if r, err = copiedStreams(ctx, tb, orig, conv, op, rest); err != nil {
		return r, err
	}
	verify.AddedAudio(&r, op, cp, a)
	if err := addedTimeline(ctx, tb, &r, orig, conv, op, cp, a); err != nil {
		return r, err
	}
	return r, nil
}

// addedTimeline measures the source track in the original and the added
// track in the copy, each from its own file's start, for
// verify.AddedTimeline.
func addedTimeline(ctx context.Context, tb IdentityToolbox, r *verify.Report, orig, conv string, op, cp tools.Probe, a verify.AddedTrack) error {
	var src, added tools.Stream
	for _, s := range op.Streams {
		if s.Index == a.Source {
			src = s
		}
	}
	for _, s := range cp.Streams {
		if s.Index == a.Index {
			added = s
		}
	}
	frame, ok := a.FrameNanos()
	if !ok {
		r.Checks = append(r.Checks, verify.Check{Name: verify.CheckAddedTimeline, Detail: fmt.Sprintf("unreadable sample rate %q", a.Rate)})
		return nil
	}
	x, err := timeline(ctx, tb, orig, src)
	if err != nil {
		return err
	}
	y, err := timeline(ctx, tb, conv, added)
	if err != nil {
		return err
	}
	x, xerr := x.Since(op.Format.StartTime)
	y, yerr := y.Since(cp.Format.StartTime)
	if err := errors.Join(xerr, yerr); err != nil {
		r.Checks = append(r.Checks, verify.Check{Name: verify.CheckAddedTimeline, Detail: err.Error()})
		return nil
	}
	verify.AddedTimeline(r, x, y, frame)
	return nil
}

// copiedStreams is the stream-copy proof shared by StreamIdentity and
// StreamIdentityAdded: cp is the copy's probe with every stream that is not
// a copy of the original's already removed, so op and cp pair by position.
// Every read of the copy goes by the stream's own Index.
func copiedStreams(ctx context.Context, tb IdentityToolbox, orig, conv string, op, cp tools.Probe) (verify.Report, error) {
	var r verify.Report
	if err := verify.PairStreams(op, cp); err != nil {
		// Records the pairing failure; unpaired streams are never read.
		verify.StreamsIdentical(&r, op, cp, verify.SourceStreams{})
		verify.RemuxTracks(&r, op, cp)
		return r, nil
	}
	// Each file is read once for every stream compared by its packets and
	// once for every timeline, not once per stream: a film with twelve
	// tracks is two passes over each file, plus one per picture track
	// compared by its coded units and one per AAC track of an MPEG-TS
	// original (its ADTS headers, tools.ADTSConfigs).
	methods := make([]verify.Method, len(op.Streams))
	for i, s := range op.Streams {
		methods[i] = verify.StreamMethod(op.Format.FormatName, cp.Format.FormatName, s)
	}
	var src verify.SourceStreams
	var err error
	var joined map[int]*verify.Timeline
	if src.Orig, joined, err = measureFile(ctx, tb, orig, op.Streams, methods, true); err != nil {
		return r, err
	}
	if src.Conv, _, err = measureFile(ctx, tb, conv, cp.Streams, methods, false); err != nil {
		return r, err
	}
	verify.StreamsIdentical(&r, op, cp, src)
	verify.RemuxTracks(&r, op, cp)
	verify.Chapters(&r, op.Chapters, cp.Chapters)
	if err := timelines(ctx, tb, &r, orig, conv, op, cp, joined); err != nil {
		return r, err
	}
	return r, nil
}

// measureFile reads one side of every stream pair as methods ask, by
// position. original selects the side: only the original's AAC goes through
// the ADTS filter, and only the original's PGS subtitles through the
// display-set filter. A stream compared by its coded units is read on its
// own; every stream compared by its packets shares one read of the file,
// each folded as read (verify.PacketFolder): no packet list is held whole (a
// two-hour TrueHD track is millions of packets).
//
// joined holds, by position, the timeline of every stream whose filter
// changes its packet count (BSFPGSFrameMerge), taken from the filtered
// packets of the same read, with timestamps as the demuxer reads them (see
// tools.PacketHash), like a timeline from tools.AllPackets.
func measureFile(ctx context.Context, tb IdentityToolbox, path string, streams []tools.Stream, methods []verify.Method, original bool) (ev []verify.StreamEvidence, joined map[int]*verify.Timeline, err error) {
	ev = make([]verify.StreamEvidence, len(streams))
	var sel []tools.PacketStream
	var at []int // position in streams of each entry of sel
	for i, s := range streams {
		switch m := methods[i]; m {
		case verify.MethodUnits:
			e, err := measureUnits(ctx, tb, path, s)
			if err != nil {
				return nil, nil, err
			}
			ev[i] = e
		case verify.MethodPackets, verify.MethodPacketsADTS, verify.MethodPacketsPGS:
			bsf := tools.BSFNone
			switch {
			case m == verify.MethodPacketsADTS && original:
				bsf = tools.BSFADTSToASC
			case m == verify.MethodPacketsPGS && original:
				bsf = tools.BSFPGSFrameMerge
			}
			sel = append(sel, tools.PacketStream{Index: s.Index, BSF: bsf})
			at = append(at, i)
		default:
			return nil, nil, fmt.Errorf("%w: identity method %v", ErrUnsupported, m)
		}
	}
	if len(sel) == 0 {
		return ev, nil, nil
	}
	folders := make([]*verify.PacketFolder, len(sel))
	timed := make([]*joinedTimeline, len(sel))
	for k := range folders {
		folders[k] = verify.NewPacketFolder()
		if sel[k].BSF == tools.BSFPGSFrameMerge {
			timed[k] = new(joinedTimeline)
		}
	}
	extra, err := tb.EachPacketHash(ctx, path, sel, func(k int, p tools.PacketHash) error {
		if timed[k] != nil {
			if err := timed[k].add(p); err != nil {
				return fmt.Errorf("stream %d: %w", sel[k].Index, err)
			}
		}
		return folders[k].Add(p)
	})
	if err != nil {
		return nil, nil, err
	}
	for k, i := range at {
		ev[i].Packets = folders[k].Digest(extra[k])
		if sel[k].BSF == tools.BSFADTSToASC {
			if ev[i].ADTSConfigs, err = tb.ADTSConfigs(ctx, path, sel[k].Index); err != nil {
				return nil, nil, err
			}
		}
		if timed[k] != nil {
			if joined == nil {
				joined = map[int]*verify.Timeline{}
			}
			joined[i] = &timed[k].tl
		}
	}
	return ev, joined, nil
}

// joinedTimeline collects a timeline from filtered packets, in the time
// base ffmpeg printed for their stream, which must not change.
type joinedTimeline struct {
	tl       verify.Timeline
	timeBase string
	collect  func(tools.Packet) error
}

func (j *joinedTimeline) add(p tools.PacketHash) error {
	if j.collect == nil {
		c, err := j.tl.Collect(p.TimeBase)
		if err != nil {
			return err
		}
		j.collect, j.timeBase = c, p.TimeBase
	} else if p.TimeBase != j.timeBase {
		return fmt.Errorf("time base %q changed to %q", j.timeBase, p.TimeBase)
	}
	return j.collect(tools.Packet{PTS: p.PTS, HasPTS: p.HasPTS, Duration: p.Duration})
}

// measureUnits reads one picture track as a whole-stream digest of its coded
// units (verify.MethodUnits).
func measureUnits(ctx context.Context, tb IdentityToolbox, path string, s tools.Stream) (verify.StreamEvidence, error) {
	digest, ok := unitDigests[s.CodecName]
	if !ok {
		return verify.StreamEvidence{}, fmt.Errorf("%w: no coded-unit digest for %s", ErrUnsupported, s.CodecName)
	}
	var d hevc.Digest
	err := tb.AnnexB(ctx, path, s.Index, s.CodecName, func(r io.Reader) error {
		var err error
		d, err = digest(r)
		return err
	})
	if err != nil {
		return verify.StreamEvidence{}, err
	}
	return verify.StreamEvidence{Units: &d}, nil
}

// timelines runs the container-duration check (within one frame of the
// first video stream), the timeline check of every video stream that is a
// picture track, not a cover image, and that of every audio and subtitle
// stream (verify.PacketTimeline). A file with no picture track is refused:
// there is no video timeline to prove. Every timeline of a file comes from
// one read of it (tools.AllPackets), except the original's timeline of a
// stream in joined (measureFile), taken from the packets the copy should
// hold; both are measured from the file's start the same way.
func timelines(ctx context.Context, tb IdentityToolbox, r *verify.Report, orig, conv string, op, cp tools.Probe, joined map[int]*verify.Timeline) error {
	timed := func(s tools.Stream) bool {
		switch s.CodecType {
		case "video":
			return !s.AttachedPicture()
		case "audio", "subtitle":
			return true
		}
		return false
	}
	var want []int // positions in op.Streams (and cp.Streams) with a timeline
	for i, s := range op.Streams {
		if timed(s) {
			want = append(want, i)
		}
	}
	var wantOrig []int
	for _, i := range want {
		if joined[i] == nil {
			wantOrig = append(wantOrig, i)
		}
	}
	a, err := fileTimelines(ctx, tb, orig, op.Streams, wantOrig)
	if err != nil {
		return err
	}
	b, err := fileTimelines(ctx, tb, conv, cp.Streams, want)
	if err != nil {
		return err
	}
	// compare measures each side from its own start (the remux moves the
	// whole file to start at zero; an MPEG-TS source rarely does), in place,
	// and drops both timelines once compared: a two-hour TrueHD track is
	// millions of timestamps, so no second copy of one is made.
	compare := func(i int, failed func(error), check func(x, y verify.Timeline)) {
		x, y := a[i], b[i]
		if j := joined[i]; j != nil {
			x = j
		}
		xerr := x.ShiftToStart(op.Format.StartTime)
		yerr := y.ShiftToStart(cp.Format.StartTime)
		delete(a, i)
		delete(b, i)
		delete(joined, i)
		if err := errors.Join(xerr, yerr); err != nil {
			failed(err)
			return
		}
		check(*x, *y)
	}
	first := true
	for _, i := range want {
		s := op.Streams[i]
		if s.CodecType != "video" {
			continue
		}
		if first {
			frame, ok := verify.FrameNanos(s.RFrameRate)
			if !ok {
				r.Checks = append(r.Checks, verify.Check{Name: verify.CheckDuration,
					Detail: fmt.Sprintf("stream %d: unreadable frame rate %q", i, s.RFrameRate)})
			} else {
				verify.Duration(r, op.Format.Duration, cp.Format.Duration, frame)
			}
			first = false
		}
		compare(i, func(err error) {
			r.Checks = append(r.Checks, verify.Check{Name: verify.CheckTimeline,
				Detail: fmt.Sprintf("stream %d: %v", i, err)})
		}, func(x, y verify.Timeline) { verify.VideoTimeline(r, x, y, timelineTolerance) })
	}
	if first {
		r.Checks = append(r.Checks, verify.Check{Name: verify.CheckTimeline, Detail: "no video stream: there is no timeline to compare"})
	}
	// Audio and subtitles keep their place in time too: the same packets at
	// the same moments, each side from its own start.
	for _, i := range want {
		s := op.Streams[i]
		if s.CodecType == "video" {
			continue
		}
		what := fmt.Sprintf("stream %d (%s %s)", i, s.CodecType, s.CodecName)
		compare(i, func(err error) {
			r.Checks = append(r.Checks, verify.Check{Name: verify.CheckStreamTimeline, Detail: fmt.Sprintf("%s: %v", what, err)})
		}, func(x, y verify.Timeline) { verify.PacketTimeline(r, what, x, y, timelineTolerance) })
	}
	return nil
}

// fileTimelines collects, in one read of path, the timeline of each stream
// at the given positions of streams (read by the stream's own Index), keyed
// by position.
func fileTimelines(ctx context.Context, tb IdentityToolbox, path string, streams []tools.Stream, positions []int) (map[int]*verify.Timeline, error) {
	out := make(map[int]*verify.Timeline, len(positions))
	collect := make(map[int]func(tools.Packet) error, len(positions))
	for _, i := range positions {
		s := streams[i]
		tl := new(verify.Timeline)
		c, err := tl.Collect(s.TimeBase)
		if err != nil {
			return nil, fmt.Errorf("stream %d: %w", s.Index, err)
		}
		out[i], collect[s.Index] = tl, c
	}
	if len(positions) == 0 {
		return out, nil
	}
	err := tb.AllPackets(ctx, path, func(stream int, p tools.Packet) error {
		if c := collect[stream]; c != nil {
			return c(p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func timeline(ctx context.Context, tb IdentityToolbox, path string, s tools.Stream) (verify.Timeline, error) {
	var tl verify.Timeline
	collect, err := tl.Collect(s.TimeBase)
	if err != nil {
		return tl, fmt.Errorf("stream %d: %w", s.Index, err)
	}
	if err := tb.Packets(ctx, path, s.Index, collect); err != nil {
		return tl, err
	}
	return tl, nil
}
