package server

import (
	"context"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/grouping"
	"github.com/dc83-lab/playdocarr/internal/placement"
)

// fixPreview is what a person sees before asking for a fix of one file: the
// copy's name, and whether the media server will show it with the original
// as one title and which of the two it plays first (scope record item 8).
type fixPreview struct {
	SourceID string `json:"source_id"`
	CopyName string `json:"copy_name"`
	grouping.Forecast
	ServerVersion string `json:"server_version"`
	// OriginalNote: on a library that replaces originals, when the original
	// is deleted and that a lossy fix's dropped picture data cannot come back;
	// empty when the original stays next to the copy.
	OriginalNote string `json:"original_note,omitempty"`
	// Estimate is how long the file's fix is expected to take and the most
	// space it is expected to use, from this server's finished fixes of the
	// same recipe; from "none" with too few of them or while the file has no
	// fix to estimate (not analysed, or nothing to fix).
	Estimate fixqueue.Estimate `json:"estimate"`
	// Sidecar: the fix writes an SRT subtitle file beside the film, not a
	// copy of it; CopyName is that file's expected name (its language as the
	// media server lists the track; the fix reads it from the file itself),
	// the tile and default version are sidecarForecast and there is no
	// original note.
	Sidecar bool `json:"sidecar,omitempty"`
}

// sidecarForecast is the preview of an SRT sidecar: no second version is
// made, so the film stays one title and plays itself.
var sidecarForecast = grouping.Forecast{
	Tile:           grouping.Together,
	TileReason:     "an SRT file beside the film is not a second version: the media server lists it as one of the film's subtitle tracks after its next library scan",
	DefaultVersion: grouping.Original,
	DefaultReason:  "the film itself is not touched; the viewer picks the SRT subtitles in the player",
}

// sidecarName is the SRT sidecar's expected name for the file of x, from the
// media server's view of the track it is made from; "" when there is none.
func sidecarName(x diagnose.Result) string {
	t, ok := diagnose.FixSubtitle(x)
	if !ok {
		return ""
	}
	_, base := splitServerPath(x.File.Path)
	stem := strings.TrimSuffix(base, path.Ext(base))
	name := stem + "." + diagnose.SubtitleLanguage(t)
	if t.Forced {
		name += ".forced"
	}
	return name + ".srt"
}

// previewEstimate is the estimate for the fix the file x would get now.
func (s *Server) previewEstimate(rep *Report, x diagnose.Result) fixqueue.Estimate {
	a, remedy, code, _ := s.fixableIn(rep, x)
	if code != "" {
		return fixqueue.Estimate{From: fixqueue.EstimateNone}
	}
	size := a.Size
	if size <= 0 {
		size = x.File.Size
	}
	return fixqueue.LearnHistory(s.fixRecords()).Estimate(remedy, size)
}

// previewVersionTimeout bounds the one question the preview puts to the media
// server: its version.
const previewVersionTimeout = 5 * time.Second

// splitServerPath cuts a media-server path into its folder and file name; the
// server may use either separator.
func splitServerPath(p string) (dir, name string) {
	i := strings.LastIndexAny(p, `/\`)
	return p[:i+1], p[i+1:]
}

// folderName is the last element of a folder path as splitServerPath gives it.
func folderName(dir string) string {
	_, name := splitServerPath(strings.TrimRight(dir, `/\`))
	return name
}

// previewFix answers GET /fixes/preview?source_id=: the copy name a fix would
// use now and the grouping forecast, from the latest report. It writes
// nothing and only asks the media server its version.
func (s *Server) previewFix(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	id := r.URL.Query().Get("source_id")
	if id == "" {
		writeErr(w, 400, "bad_request", "source_id is required")
		return
	}
	rep, code, msg := s.reportFor("")
	if rep == nil {
		writeErr(w, code, "not_found", msg)
		return
	}
	idx := -1
	for i, x := range rep.Results {
		if x.File.SourceID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		writeErr(w, 404, "not_found", "not a file of the latest report")
		return
	}
	if x := rep.Results[idx]; diagnose.AnalysisKind(x) == diagnose.AnalysisSubtitle {
		name := sidecarName(x)
		if name == "" {
			writeErr(w, 409, "no_copy_name", "no subtitle file can be named for this file: it has no styled subtitle track to make it from")
			return
		}
		writeJSON(w, 200, fixPreview{SourceID: id, CopyName: name, Sidecar: true, Forecast: sidecarForecast,
			Estimate: s.previewEstimate(rep, x)})
		return
	}
	version := s.serverVersion(r.Context())
	name, fc, err := s.groupingForecast(rep.Results, rep.Results[idx].File, version, s.managerKinds())
	if err != nil {
		writeErr(w, 409, "no_copy_name", "no copy can be named for this file: "+err.Error())
		return
	}
	note, err := s.cfg.Fixes.LossyOriginalNote(rep.Results[idx].File.Path)
	if err != nil {
		writeErr(w, 409, "no_copy_name", "no copy can be named for this file: "+err.Error())
		return
	}
	x := rep.Results[idx]
	_, remedy, _, _ := s.fixableIn(rep, x)
	note = originalNoteFor(note, diagnose.AnalysisKind(x), remedy)
	writeJSON(w, 200, fixPreview{SourceID: id, CopyName: name, Forecast: fc, ServerVersion: version, OriginalNote: note,
		Estimate: s.previewEstimate(rep, rep.Results[idx])})
}

// originalNoteFor is LossyOriginalNote's text as it holds for this fix. A
// remux and an added track always stay beside the original
// (fixqueue.KeepBothOnly), analysed or not; only a lossy fix drops picture data.
func originalNoteFor(note, kind, remedy string) string {
	switch {
	case kind == diagnose.AnalysisRemux || kind == diagnose.AnalysisAudio:
		return ""
	case !fixqueue.Lossy(remedy):
		return placement.LosslessOriginalNote(note)
	}
	return note
}

// groupingForecast is the copy name a fix of f would use now and the tile and
// default-version forecast for it, reading the folder from the report's
// results; managers are the configured library managers' kinds
// (managerKinds).
func (s *Server) groupingForecast(results []diagnose.Result, f diagnose.File, version string, managers []string) (string, grouping.Forecast, error) {
	name, err := s.cfg.Fixes.CopyName(f.Path, f.Kind)
	if err != nil {
		return "", grouping.Forecast{}, err
	}
	dir, orig := splitServerPath(f.Path)
	var others []string
	for _, x := range results {
		if d, n := splitServerPath(x.File.Path); d == dir && n != "" {
			others = append(others, n)
		}
	}
	return name, grouping.Predict(grouping.Input{Kind: f.Kind, ServerKind: s.cfg.Media.Kind(), ServerVersion: version,
		Folder: folderName(dir), Others: others, Original: orig, Copy: name, Managers: managers}), nil
}

// managerKinds is the kinds of the configured Radarr and Sonarr instances,
// for the forecast's naming advice; none when the connections cannot be read
// (the advice then names no settings page, which is all it costs).
func (s *Server) managerKinds() []string {
	conns, err := s.Connections()
	if err != nil {
		return nil
	}
	var kinds []string
	for _, a := range conns.Arr {
		kinds = append(kinds, a.Kind)
	}
	return kinds
}

// attachForecasts gives every target the forecast a preview of it shows, so
// the fix list can later say when the scan decided otherwise. A target whose
// copy cannot be named keeps none; the worker then refuses it on its own.
func (s *Server) attachForecasts(ctx context.Context, results []diagnose.Result, targets []fixqueue.Target) {
	if len(targets) == 0 {
		return
	}
	byID := make(map[string]diagnose.File, len(results))
	for _, x := range results {
		byID[x.File.SourceID] = x.File
	}
	version, managers := s.serverVersion(ctx), s.managerKinds()
	for i := range targets {
		f, ok := byID[targets[i].SourceID]
		if !ok || targets[i].Remedy == fixqueue.RemedySRTSidecar {
			// A subtitle file is not a version of the film: nothing to group.
			continue
		}
		if _, fc, err := s.groupingForecast(results, f, version, managers); err == nil {
			targets[i].Grouping = &fc
		}
	}
}

// serverVersion is the connected media server's version, "" when it cannot
// say: the forecast then says what it cannot tell.
func (s *Server) serverVersion(ctx context.Context) string {
	lib, _, _, _ := s.cfg.Media.snapshot()
	return versionOf(ctx, lib)
}

// versionOf is serverVersion for one snapshot's connection.
func versionOf(ctx context.Context, lib Library) string {
	v, ok := lib.(versioned)
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, previewVersionTimeout)
	defer cancel()
	info, err := v.Info(ctx)
	if err != nil {
		return ""
	}
	return info.Version
}
