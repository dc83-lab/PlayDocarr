package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/verify"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// The fake media server reports files under /media; the seed writes an empty
// sparse stand-in for each of them under DIR/media, so that the doctor finds
// the files its stored analyses describe. run.sh passes DIR/media/movies and
// DIR/media/shows as PLAYDOCARR_LIBRARY_ROOTS and maps /media to DIR/media.
const serverMedia = "/media"

// localMedia is DIR/media with symbolic links resolved, as the doctor records
// a file's local path; set by seed.
var localMedia string

func localPath(serverPath string) string {
	return localMedia + strings.TrimPrefix(serverPath, serverMedia)
}

// profileID is the bundled device profile the demo TV app matches.
const profileID = "google-tv-streamer-4k.jellyfin-androidtv"

// placementKey mirrors the server's key for one library's placement document.
func placementKey(root string) string { return "placement.library:" + filepath.Clean(root) }

// seed writes a database in which every screen has something to show.
func seed(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, "dpd.db")
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s exists; seed a fresh directory", path)
	}
	media := filepath.Join(dir, "media")
	if err := writeStandIns(media); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(media)
	if err != nil {
		return err
	}
	localMedia = real
	db, err := store.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	now := time.Now().UTC().Truncate(time.Second)
	// Work happened in last night's window, 01:00–07:00 local time.
	y, m, d := now.Local().Date()
	night := time.Date(y, m, d, 1, 0, 0, 0, time.Local).UTC()
	if night.After(now) {
		night = night.Add(-24 * time.Hour)
	}
	for _, step := range []func(*store.Store, time.Time, time.Time) error{seedAnalyses, seedFixes, seedPlayers} {
		if err := step(db, now, night); err != nil {
			return err
		}
	}
	ws := workSettings(now)
	// The movies library was approved for added audio tracks before the
	// stage 3 fixes ran. Its placement is keyed by the resolved root, as
	// run.sh passes PLAYDOCARR_LIBRARY_ROOTS from the resolved temp dir: the page
	// finds a fix's library by its resolved local path (the undo confirm
	// row's retention words), and the server keys placement by the root.
	if err := seedSettings(db, ws, filepath.Join(localMedia, "movies"), night.Add(-4*24*time.Hour)); err != nil {
		return err
	}
	if err := seedConnections(db); err != nil {
		return err
	}
	dev, err := seedDevice(db, now.Add(-72*time.Hour))
	if err != nil {
		return err
	}
	if err := seedKindMemory(db, dev, now.Add(-70*time.Hour)); err != nil {
		return err
	}
	// The test ran in the last fix window that has ended its first hours.
	lastNight := night
	if lastNight.Add(3 * time.Hour).After(now) {
		lastNight = lastNight.Add(-24 * time.Hour)
	}
	return seedPlans(db, dev, ws, now, lastNight)
}

// writeStandIns creates one sparse file per library item, with the size the
// fake server reports and a fixed modification time. Sparse files take no
// disk space; nothing ever reads them, since analysis and fixes stay off.
func writeStandIns(media string) error {
	for _, it := range library {
		ms := it.MediaSources[0]
		p := filepath.Join(media, strings.TrimPrefix(ms.Path, serverMedia))
		if err := writeStandIn(p, ms.Size, fileMod(it)); err != nil {
			return err
		}
	}
	return nil
}

func fileMod(it demoItem) time.Time { return time.Date(2024, 3, 9, 20, 14, 0, 0, time.UTC) }

func summary(it demoItem) *dovi.Summary {
	frames := int(it.MediaSources[0].Size/330_000) + 120_000 // roughly two hours at 24 fps
	return &dovi.Summary{Frames: frames, Profile: 7, Layer: dovi.Layer(it.dvLayer), DMVersion: "2 (CM v4.0)", Scenes: frames / 110}
}

func seedAnalyses(db *store.Store, now, night time.Time) error {
	at := night.Add(-24 * time.Hour) // analyses ran the night before last
	done := func(title string, minutes float64) analysis.Record {
		it := byTitle(title)
		ms := it.MediaSources[0]
		s := summary(it)
		loss, why := s.P7ToP81Loss()
		r := analysis.Record{SourceID: ms.ID, ItemID: it.ID, Title: it.Name, ServerPath: ms.Path, LocalPath: localPath(ms.Path),
			Size: ms.Size, ModTime: fileMod(it), State: analysis.StateDone, Summary: s, Loss: loss, Reason: why,
			QueuedAt: at, StartedAt: at, FinishedAt: at.Add(time.Duration(minutes * float64(time.Minute))), Seconds: minutes * 60}
		at = r.FinishedAt.Add(2 * time.Minute)
		return r
	}
	recs := []analysis.Record{
		done("The Lighthouse Keeper", 21),
		done("Paper Moons", 19),
		done("The Quiet Orchard", 18),
		done("Saltwater Rooms", 16),
		done("Northern Static", 26),
	}
	q := byTitle("Glass Harbour")
	recs = append(recs, stage3Analyses(night)...)
	recs = append(recs, analysis.Record{SourceID: q.ID, ItemID: q.ID, Title: q.Name, ServerPath: q.Path, LocalPath: localPath(q.Path),
		Size: q.MediaSources[0].Size, State: analysis.StateQueued, QueuedAt: now.Add(-40 * time.Minute)})
	for _, r := range recs {
		if err := db.SaveAnalysis(r); err != nil {
			return err
		}
	}
	return nil
}

func passedChecks(frames int) verify.Report {
	return verify.Report{Checks: []verify.Check{
		{Name: verify.CheckDoviRecord, OK: true, Detail: "profile 8.1, level 6"},
		{Name: verify.CheckTracks, OK: true, Detail: "4 streams match"},
		{Name: verify.CheckChapters, OK: true, Detail: "24 chapters match"},
		{Name: verify.CheckTimeline, OK: true, Detail: fmt.Sprintf("%d pictures, at most 0.021 ms apart", frames)},
		{Name: verify.CheckBaseLayer, OK: true, Detail: fmt.Sprintf("%d base-layer units identical, one RPU per picture", frames*3)},
		{Name: verify.CheckDuration, OK: true, Detail: "7932.410 s, within one frame"},
		{Name: verify.CheckFrames, OK: true, Detail: "24 sample pictures identical"},
	}}
}

func sibling(it demoItem) string {
	dir := filepath.Dir(it.Path)
	return dir + "/" + filepath.Base(dir) + " - " + placement.DefaultLabel + filepath.Ext(it.Path)
}

func seedFixes(db *store.Store, now, night time.Time) error {
	fixRec := func(id, batch, title string, queued time.Time) fixqueue.Record {
		it := byTitle(title)
		ms := it.MediaSources[0]
		return fixqueue.Record{ID: id, Batch: batch, SourceID: ms.ID, ItemID: it.ID, Title: it.Name, ServerPath: ms.Path,
			LocalPath: localPath(ms.Path), Remedy: fixqueue.RemedyP7MELToP81, Size: ms.Size, AnalysedSize: ms.Size,
			AnalysedModTime: fileMod(it), Attempts: 1, QueuedAt: queued}
	}
	// A week ago, before plans: two copies asked for directly. One was
	// confirmed and later undone by the owner (History shows the undone
	// copy, the cleanup list its hidden name waiting out the retention
	// days); the other failed verification and was discarded.
	earlier := night.Add(-6 * 24 * time.Hour)
	pm := fixRec("demo-fix-01", "demo-batch-1", "Paper Moons", earlier.Add(-2*time.Hour))
	pm.State, pm.Canary, pm.CanaryState, pm.CanaryBy = fixqueue.StateUndone, true, fixqueue.CanaryPassed, fixqueue.CanaryByOwner
	pm.StartedAt, pm.LastStart = earlier.Add(2*time.Hour), earlier.Add(2*time.Hour)
	pm.FinishedAt, pm.Seconds = pm.StartedAt.Add(34*time.Minute), 34*60
	pm.ConfirmedAt = earlier.Add(11 * time.Hour)
	pm.UndoneAt, pm.UndoneBy = night.Add(-2*24*time.Hour+10*time.Hour), fixqueue.UndoneByOwner
	pm.CopyBytes = p81CopyBytes(pm.Size)
	pmCopy, err := localSibling(pm.LocalPath)
	if err != nil {
		return err
	}
	pm.Result = &fix.Result{Sibling: pmCopy, Report: passedChecks(summary(byTitle("Paper Moons")).Frames)}

	sr := fixRec("demo-fix-02", "demo-batch-1", "Saltwater Rooms", earlier.Add(-2*time.Hour))
	sr.State = fixqueue.StateFailed
	sr.StartedAt, sr.LastStart = earlier.Add(3*time.Hour), earlier.Add(3*time.Hour)
	sr.FinishedAt, sr.Seconds = sr.StartedAt.Add(29*time.Minute), 29*60
	fr := summary(byTitle("Saltwater Rooms")).Frames
	sr.Result = &fix.Result{Report: verify.Report{Checks: []verify.Check{
		{Name: verify.CheckDoviRecord, OK: true, Detail: "profile 8.1, level 6"},
		{Name: verify.CheckTracks, OK: true, Detail: "3 streams match"},
		{Name: verify.CheckTimeline, OK: false, Detail: fmt.Sprintf("picture %d is 41.708 ms off (tolerance 1.000 ms)", fr/2)},
	}}}
	sr.Error = "the copy failed verification and was discarded: the picture timeline moved by one frame half-way through; the original was not touched"

	qo, err := undoneLongAgo(night)
	if err != nil {
		return err
	}
	stage3, err := stage3Fixes(night)
	if err != nil {
		return err
	}
	for _, r := range append([]fixqueue.Record{qo, pm, sr}, stage3...) {
		if err := db.SaveFix(r); err != nil {
			return err
		}
		switch {
		case r.State == fixqueue.StateUndone:
			err = undoneCopy(db, r)
		case r.State == fixqueue.StateDone:
			// Stage 3 copies still beside their originals: undoable.
			err = publishedCopy(db, r)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func seedPlayers(db *store.Store, now, night time.Time) error {
	obs := []diagnose.Observation{
		{DeviceID: tvDeviceID, Device: tvDevice, Client: tvClient, ClientVersion: tvVersion,
			ItemID: byTitle("The Lighthouse Keeper").ID, SourceID: byTitle("The Lighthouse Keeper").ID, Method: "Transcode",
			Reasons: []string{"VideoRangeTypeNotSupported", "AudioCodecNotSupported"}, LastSeen: now.Add(-74 * time.Hour)},
		{DeviceID: tvDeviceID, Device: tvDevice, Client: tvClient, ClientVersion: tvVersion,
			ItemID: byTitle("Copper Skies").ID, SourceID: byTitle("Copper Skies").ID, Method: "DirectPlay",
			VideoDirect: true, AudioDirect: true, LastSeen: now.Add(-50 * time.Hour)},
		{DeviceID: tvDeviceID, Device: tvDevice, Client: tvClient, ClientVersion: tvVersion,
			ItemID: byTitle("Midnight Cartography").ID, SourceID: byTitle("Midnight Cartography").ID, Method: "DirectPlay",
			VideoDirect: true, AudioDirect: true, LastSeen: now.Add(-122 * time.Hour)},
		// Burned-in ASS subtitles: the profile forecasts direct play, the
		// server transcoded and named the subtitle format and the track that
		// was on (the film's first ASS track), so the report offers the SRT
		// sidecar for that track (stage3.go). Seen the evening before the
		// owner asked for the sidecar, before the analysis it rests on.
		{DeviceID: tvDeviceID, Device: tvDevice, Client: tvClient, ClientVersion: tvVersion,
			ItemID: byTitle(srtFilm).ID, SourceID: byTitle(srtFilm).ID, Method: "Transcode",
			VideoDirect: false, AudioDirect: true, Reasons: []string{"SubtitleCodecNotSupported"},
			SubtitleIndex: intp(srtStream), Selection: diagnose.SelectionTrack, LastSeen: srtSeen(night)},
		{DeviceID: tabletDeviceID, Device: tabletDevice, Client: tabletClient, ClientVersion: tabletVersion,
			ItemID: byTitle("Harbour Lights — The Tide Table").ID, SourceID: byTitle("Harbour Lights — The Tide Table").ID,
			Method: "DirectPlay", VideoDirect: true, AudioDirect: true, LastSeen: now.Add(-20 * time.Hour)},
		{DeviceID: tabletDeviceID, Device: tabletDevice, Client: tabletClient, ClientVersion: tabletVersion,
			ItemID: byTitle("Old Reel Stories").ID, SourceID: byTitle("Old Reel Stories").ID,
			Method: "DirectStream", VideoDirect: true, AudioDirect: true, Reasons: []string{"ContainerNotSupported"}, LastSeen: now.Add(-98 * time.Hour)},
	}
	for _, o := range obs {
		if err := db.SaveObservation(o); err != nil {
			return err
		}
	}
	if cp, ok := players.NewClientProfile(tvDeviceID, tvDevice, tvClient, tvVersion, json.RawMessage(tvProfile), now.Add(-74*time.Hour)); ok {
		if err := db.SaveClientProfile(cp); err != nil {
			return err
		}
	}
	tv := players.Confirmation{ID: players.ID(tvDeviceID, tvClient), DeviceID: tvDeviceID, Client: tvClient,
		State: players.StateMine, OpensIn: players.OpensInApp, ProfileID: profileID, UpdatedAt: now.Add(-72 * time.Hour)}
	// The tablet is the owner's too, films open in its own app; no shipped
	// profile describes a phone app, so Share results lists its playback as
	// not covered by a profile — the second player of the shareable report.
	tablet := players.Confirmation{ID: players.ID(tabletDeviceID, tabletClient), DeviceID: tabletDeviceID, Client: tabletClient,
		State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: now.Add(-60 * time.Hour)}
	for _, c := range []players.Confirmation{tv, tablet} {
		if err := db.SaveConfirmation(c); err != nil {
			return err
		}
	}
	syms := []players.Symptom{
		{ID: "demo-symptom-1", PlayerID: tv.ID, ItemID: byTitle("Northern Static").ID, SourceID: byTitle("Northern Static").ID,
			Title: byTitle("Northern Static").Name, Kind: "wrong_colours", Note: "Faces look green and purple in dark scenes.", CreatedAt: now.Add(-49 * time.Hour)},
		{ID: "demo-symptom-2", PlayerID: tv.ID, ItemID: byTitle(srtFilm).ID, SourceID: byTitle(srtFilm).ID,
			Title: byTitle(srtFilm).Name, Kind: "stutter", Note: "The picture stutters whenever subtitles appear.", CreatedAt: srtSeen(night).Add(30 * time.Minute)},
	}
	for _, x := range syms {
		if err := db.SaveSymptom(x); err != nil {
			return err
		}
	}
	return nil
}

// workSettings: lossless copies consented, one Sunday break.
func workSettings(now time.Time) work.Settings {
	ws := work.Defaults()
	granted := now.Add(-80 * time.Hour)
	ws.LosslessConsent = work.Consent{Granted: true, At: &granted, Note: "Lossless profile 8.1 copies are fine."}
	ws.Blackouts = []work.Blackout{{Days: []string{"sun"}, Start: "03:00", End: "05:00"}}
	return ws
}

func seedSettings(db *store.Store, ws work.Settings, moviesRoot string, addTracksSince time.Time) error {
	no := false
	ps := placement.Defaults()
	ps.Preset, ps.SharedPath, ps.FloorBytes = placement.SideBySide, &no, 50_000_000_000
	ps.AddAudioTracks, ps.AddAudioTracksSince = true, &addTracksSince
	events, _ := json.Marshal([]notify.Kind{notify.KindFinding, notify.KindJobDone, notify.KindJobFailed})
	kv := map[string]string{
		server.SettingNotifyWebhookEnabled:  "false",
		server.SettingNotifyWebhookShape:    string(notify.ShapeNtfy),
		server.SettingNotifyTelegramEnabled: "false",
		server.SettingNotifyEvents:          string(events),
		// The owner said yes to preparing shareable player results, so Share
		// results shows the report and the JSON a person would post. The demo
		// has no network: nothing is sent, the person posts it themself.
		server.SettingSharePrepare: "on",
	}
	for k, v := range map[string]any{server.SettingWork: ws, placementKey(moviesRoot): ps} {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		kv[k] = string(b)
	}
	return db.SetSettings(kv)
}
