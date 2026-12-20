package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// Stage 3 fixes in History: three copies asked for directly in the nights
// before last, each confirmed by the owner on the TV, each still published
// beside its original and so offered "Undo this fix". Every check report is
// worded as its recipe writes it (internal/verify); the numbers are invented
// but consistent with the film (duration, frame rate, packet counts).

// The films the stage 3 fixes ran on, and the subtitle track the SRT is made
// from (Velvet Frequency's first ASS track, stream 2). Each fix is the remedy
// the Living room TV's report gives its film, as the server queues it
// (fixableIn): Lantern Street is a QuickTime file whose streams the TV plays,
// so its file type alone blocks (remux_to_mkv); Velvet Frequency was seen
// converted for its first ASS track (seedPlayers), so it gets the sidecar
// for that track (make_srt_sidecar). Each rests on the finished analysis of
// its kind (stage3Analyses).
//
// Ember and Ash's added track does not match its report: the bundled
// profile of the TV says it plays TrueHD and does not know DTS yet, so no
// film gets add_eac3_track on this TV (diagnose.settleAudio needs a judged
// DTS or TrueHD track the profile refuses). See the plan's Task 3 note.
const (
	remuxFilm = "Lantern Street"
	audioFilm = "Ember and Ash"
	srtFilm   = "Velvet Frequency"
	srtStream = 2
)

// srtSeen is when the TV was seen converting Velvet Frequency for its ASS
// track: 17:00, the day before the analysis night of the sidecar.
func srtSeen(night time.Time) time.Time { return night.Add(-24*time.Hour - 32*time.Hour) }

// stage3Analyses are the finished analyses the remux and the sidecar rest
// on: each ran in the night before its fix was asked for, read the file the
// media server reports, and found nothing that refuses the fix.
func stage3Analyses(night time.Time) []analysis.Record {
	rec := func(title, kind string, at time.Time, seconds float64) analysis.Record {
		it := byTitle(title)
		ms := it.MediaSources[0]
		return analysis.Record{SourceID: ms.ID, ItemID: it.ID, Title: it.Name, ServerPath: ms.Path, LocalPath: localPath(ms.Path),
			Size: ms.Size, ModTime: fileMod(it), State: analysis.StateDone, Kind: kind, QueuedAt: at.Add(-time.Minute),
			StartedAt: at, FinishedAt: at.Add(time.Duration(seconds * float64(time.Second))), Seconds: seconds}
	}
	// The remux ran three nights ago; its analysis the night before.
	rx := rec(remuxFilm, diagnose.AnalysisRemux, night.Add(-4*24*time.Hour+5*time.Minute), 4)
	// The sidecar ran the night before last; its analysis the night before.
	st := rec(srtFilm, diagnose.AnalysisSubtitle, night.Add(-2*24*time.Hour+5*time.Minute), 6)
	st.SubtitleTrack = &diagnose.SubtitleTrack{Index: srtStream, Language: "eng"}
	return []analysis.Record{rx, st}
}

// samplePictures is how many sample pictures a stream copy compares: one at
// each of fix's sample fractions (5, 25, 50, 75 and 95 % of the film).
const samplePictures = 5

// addedTitle is the title tools.AddAudio gives the added track, as
// fix.AudioPlan words it for a TrueHD 7.1 source.
const addedTitle = "E-AC-3 5.1(side) (from TrueHD)"

// stage3Fixes are the three finished stage 3 fixes; each copy (or sidecar)
// gets a sparse stand-in beside its original's stand-in.
func stage3Fixes(night time.Time) ([]fixqueue.Record, error) {
	rec := func(id, batch, title, remedy string, queued, started time.Time, minutes float64) fixqueue.Record {
		it := byTitle(title)
		ms := it.MediaSources[0]
		r := fixqueue.Record{ID: id, Batch: batch, SourceID: ms.ID, ItemID: it.ID, Title: it.Name, Kind: diagnose.KindMovie,
			ServerPath: ms.Path, LocalPath: localPath(ms.Path), Remedy: remedy, Size: ms.Size, AnalysedSize: ms.Size,
			AnalysedModTime: fileMod(it), Attempts: 1, QueuedAt: queued, State: fixqueue.StateDone,
			Canary: true, CanaryState: fixqueue.CanaryPassed, CanaryBy: fixqueue.CanaryByOwner}
		r.StartedAt, r.LastStart = started, started
		r.Seconds = minutes * 60
		r.FinishedAt = started.Add(time.Duration(r.Seconds * float64(time.Second)))
		// The owner said it played right on the TV the next evening.
		r.ConfirmedAt = started.Add(19 * time.Hour)
		return r
	}

	// A remux to Matroska three nights ago: a QuickTime file the TV does not
	// play directly, although it plays every stream in it.
	n3 := night.Add(-3 * 24 * time.Hour)
	rx := rec("demo-fix-11", "demo-batch-11", remuxFilm, fixqueue.RemedyRemuxToMKV, n3.Add(-3*time.Hour), n3.Add(20*time.Minute), 9)
	rxCopy, err := fix.SiblingPath(rx.LocalPath, rx.Kind, placement.DefaultLabel, ".mkv")
	if err != nil {
		return nil, err
	}
	rx.CopyBytes = remuxCopyBytes
	rx.Result = &fix.Result{Sibling: rxCopy, Report: remuxReport()}

	// An added E-AC-3 5.1 track two nights ago: the library is approved for
	// added tracks (seedSettings), so the fix needed no approval of its own.
	n2 := night.Add(-2 * 24 * time.Hour)
	au := rec("demo-fix-12", "demo-batch-12", audioFilm, fixqueue.RemedyAddEAC3Track, n2.Add(-4*time.Hour), n2.Add(65*time.Minute), 47)
	auCopy, err := fix.SiblingPath(au.LocalPath, au.Kind, placement.DefaultLabel, ".mkv")
	if err != nil {
		return nil, err
	}
	au.CopyBytes = audioCopyBytes
	au.Result = &fix.Result{Sibling: auCopy, Report: addedTrackReport()}
	// Radarr was asked to rescan the film after the fix (connectors.go).
	au.ArrRescan = arrConfirmation(au)

	// An SRT sidecar the night before last, approved with its loss words.
	n1 := night.Add(-24 * time.Hour)
	st := rec("demo-fix-13", "demo-batch-13", srtFilm, fixqueue.RemedySRTSidecar, n1.Add(-5*time.Hour), n1.Add(40*time.Minute), 0.7)
	track := diagnose.Subtitle{Index: srtStream, Codec: "ass", Language: "eng"}
	st.SubtitleTrack = &diagnose.SubtitleTrack{Index: track.Index, Language: track.Language}
	st.Approval = &fixqueue.Approval{At: st.QueuedAt, Client: "web",
		Loss: fix.SRTLoss + "; the SRT is made from the subtitle track " + diagnose.SubtitleWords(track)}
	stCopy, err := fix.SRTSidecarPath(st.LocalPath, srtPlan)
	if err != nil {
		return nil, err
	}
	st.CopyBytes = srtBytes
	st.Result = &fix.Result{Sibling: stCopy, Report: srtReport()}

	recs := []fixqueue.Record{rx, au, st}
	for _, r := range recs {
		if err := writeStandIn(r.Result.Sibling, r.CopyBytes, r.FinishedAt); err != nil {
			return nil, err
		}
	}
	return recs, nil
}

// The sizes of the stage 3 copies and of the SRT, as the fixes recorded them
// and the media server lists them.
const (
	remuxCopyBytes = 6_791_872_512
	audioCopyBytes = 31_802_160_128
	srtBytes       = 96_412
)

// srtPlan is the sidecar made from Velvet Frequency's first ASS track.
var srtPlan = fix.SRTPlan{Stream: srtStream, Codec: "ass", Language: "eng"}

// listedLibrary is the library as the fake media server lists it: a library
// scan after each stage 3 fix has listed the copy as a second version of its
// film (in the original's folder, under the copy's own name, the original
// still first) and the SRT as an external subtitle of its film. So History
// shows each copy's tile instead of "Not in the latest scan yet". The undone
// copies are under hidden names and listed nowhere.
var listedLibrary = sync.OnceValue(func() []demoItem {
	out := make([]demoItem, len(library))
	for i, it := range library {
		out[i] = listedItem(it)
	}
	return out
})

func listedItem(it demoItem) demoItem {
	ms := it.MediaSources[0]
	switch it.ID {
	case byTitle(remuxFilm).ID:
		// The same H.264 and AAC streams, now in Matroska.
		it.MediaSources = []demoSource{ms, copySource(it, remuxCopyBytes, slices.Clone(ms.MediaStreams))}
	case byTitle(audioFilm).ID:
		// The TrueHD track stays; the added E-AC-3 5.1 track is the default
		// (addedTrackReport).
		streams := slices.Clone(ms.MediaStreams)
		for j := range streams {
			streams[j].IsDefault = false
		}
		streams = append(streams, audio("eac3", "Dolby Digital Plus", 6, len(streams), true))
		it.MediaSources = []demoSource{ms, copySource(it, audioCopyBytes, streams)}
	case byTitle(srtFilm).ID:
		// Jellyfin numbers the files beside a film first and the film's own
		// streams after them (mediaserver.FilmIndex).
		p, err := fix.SRTSidecarPath(ms.Path, srtPlan)
		if err != nil {
			panic("demo: " + err.Error())
		}
		streams := []demoStream{{Type: "Subtitle", Codec: "subrip", Language: srtPlan.Language, Index: 0, IsExternal: true, Path: p}}
		for _, s := range ms.MediaStreams {
			s.Index++
			streams = append(streams, s)
		}
		ms.MediaStreams = streams
		it.MediaSources = []demoSource{ms}
	}
	return it
}

// copySource is a stage 3 copy as the media server lists it: a version of its
// own, with its own id, beside the original.
func copySource(it demoItem, size int64, streams []demoStream) demoSource {
	orig := it.MediaSources[0]
	p, err := fix.SiblingPath(orig.Path, diagnose.KindMovie, placement.DefaultLabel, ".mkv")
	if err != nil {
		panic("demo: " + err.Error())
	}
	return demoSource{ID: idOf(it.Name + "\x00copy"), Path: p, Protocol: orig.Protocol, Container: "mkv", Size: size, MediaStreams: streams}
}

// remuxReport is what fix.StreamIdentity and the sample pictures write for
// Lantern Street (H.264 video at 25 fps and AAC at 48 kHz in QuickTime,
// 6012.48 s, no chapters) carried into Matroska: one AAC frame is 1024
// samples.
func remuxReport() verify.Report {
	return verify.Report{Checks: []verify.Check{
		{Name: verify.CheckStreamIdentity, OK: true, Detail: "stream 0 (video h264) identical (" + verify.MethodUnits.String() + ")"},
		{Name: verify.CheckStreamIdentity, OK: true, Detail: "stream 1 (audio aac) identical (" + verify.MethodPackets.String() + ")"},
		{Name: verify.CheckTracks, OK: true, Detail: "2 streams match"},
		{Name: verify.CheckChapters, OK: true, Detail: "0 chapters match"},
		{Name: verify.CheckDuration, OK: true, Detail: "6012.480000 s, within one frame"},
		{Name: verify.CheckTimeline, OK: true, Detail: "150312 pictures, at most 0.000 ms apart"},
		{Name: verify.CheckStreamTimeline, OK: true, Detail: "stream 1 (audio aac): 281835 packets, at most 0.000 ms apart"},
		{Name: verify.CheckFrames, OK: true, Detail: fmt.Sprintf("%d sample pictures identical", samplePictures)},
	}}
}

// addedTrackReport is what fix.StreamIdentityAdded, verify.AddedLevels and
// the sample pictures write for Ember and Ash (HEVC at 23.976 fps and TrueHD
// 7.1 at 48 kHz, 7524.517 s, 16 chapters) with an E-AC-3 5.1 track added as
// stream 2: one E-AC-3 frame is 1536 samples, 32 ms.
func addedTrackReport() verify.Report {
	checks := []verify.Check{
		{Name: verify.CheckStreamIdentity, OK: true, Detail: "stream 0 (video hevc) identical (" + verify.MethodUnits.String() + ")"},
		{Name: verify.CheckStreamIdentity, OK: true, Detail: "stream 1 (audio truehd) identical (" + verify.MethodPackets.String() + ")"},
		{Name: verify.CheckTracks, OK: true, Detail: "2 streams match"},
		{Name: verify.CheckChapters, OK: true, Detail: "16 chapters match"},
		{Name: verify.CheckDuration, OK: true, Detail: "7524.517000 s, within one frame"},
		{Name: verify.CheckTimeline, OK: true, Detail: "180407 pictures, at most 0.000 ms apart"},
		{Name: verify.CheckStreamTimeline, OK: true, Detail: "stream 1 (audio truehd): 9029420 packets, at most 0.000 ms apart"},
		{Name: verify.CheckAddedTrack, OK: true, Detail: fmt.Sprintf("added stream 2: %s 5.1(side) 48000 Hz, default, %q, language eng",
			verify.AddedCodec, addedTitle)},
		{Name: verify.CheckAddedTimeline, OK: true, Detail: "starts +0.000 ms and ends +18.667 ms from the source's, within one frame (32.000 ms)"},
	}
	// One second of sound at 5, 25, 50, 75 and 95 % of the film less that second.
	levels := []struct {
		db, worst, lag, corr float64
	}{{-31.4, 0.42, 0, 0.981}, {-24.8, 0.27, 0, 0.993}, {-27.1, 0.35, 0, 0.988}, {-22.6, 0.21, 0, 0.995}, {-29.9, 0.38, 0, 0.984}}
	span := 7524.517 - 1
	for i, f := range []float64{0.05, 0.25, 0.5, 0.75, 0.95} {
		l := levels[i]
		checks = append(checks, verify.Check{Name: verify.CheckAddedSound, OK: true,
			Detail: fmt.Sprintf("point %d at %.3f s: source %.1f dBFS, every channel within %.2f dB, lag %+.2f ms, correlation %.3f",
				i+1, f*span, l.db, l.worst, l.lag, l.corr)})
	}
	checks = append(checks, verify.Check{Name: verify.CheckFrames, OK: true, Detail: fmt.Sprintf("%d sample pictures identical", samplePictures)})
	return verify.Report{Checks: checks}
}

// srtReport is what verify.SRTSidecar writes for Velvet Frequency's first ASS
// track: 1203 events, 15 of them drawing only (no words), 1188 cues.
func srtReport() verify.Report {
	return verify.Report{Checks: []verify.Check{
		{Name: verify.CheckSRTCues, OK: true, Detail: "1188 cues for the 1188 events that show words (1203 events in the track, 1188 cues in the SRT)"},
		{Name: verify.CheckSRTTiming, OK: true, Detail: fmt.Sprintf("every cue starts and ends within %v of its event", verify.SRTTimingTolerance)},
		{Name: verify.CheckSRTText, OK: true, Detail: "every cue shows its event's words"},
	}}
}

// writeStandIn creates one empty sparse file of the given size and
// modification time; it takes no disk space and nothing ever reads it.
func writeStandIn(p string, size int64, mod time.Time) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = f.Truncate(size)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Chtimes(p, mod, mod)
}
