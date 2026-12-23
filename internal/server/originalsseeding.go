package server

// How many films of a library that wait for a fix are still seeding: what a
// person weighs before choosing how originals are replaced
// (docs/decisions/2026-12-22-replace-per-film-by-seeding.md, item 4). Each film
// is read now, by the same rule its fix would follow at its turn.

import (
	"context"
	"net/http"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/seeding"
)

// seedingCountTimeout bounds one count: the connectors may be asked about every
// film. Films not reached in time are counted as not known.
const seedingCountTimeout = 20 * time.Second

// linkCount is fsops.LinkCount, or a test's.
var linkCount = fsops.LinkCount

// seedingCount is the answer of GET /settings/originals/{root}/seeding.
type seedingCount struct {
	// Known is false when there is nothing to count from: no report yet and no
	// fix queued. Reason then says so, and the numbers are 0.
	Known  bool   `json:"known"`
	Reason string `json:"reason,omitempty"`
	// Films is how many films wait for a fix; the next three add up to it.
	Films int `json:"films"`
	// NotSeeding would be replaced at once.
	NotSeeding int `json:"not_seeding"`
	// Seeding: a torrent seeds it, or the file has another link.
	Seeding int `json:"seeding"`
	// NotKnown is treated as still seeding.
	NotKnown int `json:"not_known"`
	// ReportAt is when the report the films come from was made; absent when they
	// come from the fix queue alone.
	ReportAt *time.Time `json:"report_at,omitempty"`
}

func (s *Server) getOriginalsSeeding(w http.ResponseWriter, r *http.Request) {
	root := s.libraryRoot(w, r, "/api/v1/settings/originals")
	if root == "" {
		return
	}
	films, at, code, msg := s.waitingFilms(root)
	if code != 0 {
		writeErr(w, code, "store_error", msg)
		return
	}
	if at == nil && len(films) == 0 {
		writeJSON(w, 200, seedingCount{Reason: "there is no report yet to say which films need a fix"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), seedingCountTimeout)
	defer cancel()
	out := seedingCount{Known: true, Films: len(films), ReportAt: at}
	for _, f := range films {
		if ctx.Err() != nil {
			out.NotKnown++
			continue
		}
		links, err := linkCount(f.Path)
		if err != nil {
			out.NotKnown++ // not readable here: a fix could not tell either
			continue
		}
		a, fact := seeding.Decide(s.SeedingOf(ctx, f), links)
		switch {
		case ctx.Err() != nil:
			out.NotKnown++ // the connector was cut off: its silence is no answer
		case fact.Quiet(links):
			out.NotSeeding++
		case a.Holds():
			out.Seeding++
		default:
			out.NotKnown++
		}
	}
	writeJSON(w, 200, out)
}

// waitingFilms lists the films under root that wait for a fix whose copy would
// stand in for the original: the latest report's files a fix may help, and the
// queued fixes, without those that have their copy already. at is when that
// report was made, nil without one.
func (s *Server) waitingFilms(root string) (films []seeding.File, at *time.Time, code int, msg string) {
	seen := map[string]bool{}
	add := func(serverPath string, size int64) {
		if serverPath == "" || seen[serverPath] || s.libraryRootOf(serverPath) != root {
			return
		}
		seen[serverPath] = true
		films = append(films, seeding.File{Path: s.localOf(serverPath), Size: size})
	}
	var recs []fixqueue.Record
	if s.cfg.Fixes != nil {
		var err error
		if recs, err = s.cfg.Fixes.Records(); err != nil {
			return nil, nil, 500, "the fixes could not be read"
		}
	}
	for _, rec := range recs {
		if rec.State == fixqueue.StateDone {
			seen[rec.ServerPath] = true
		}
	}
	for _, rec := range recs {
		if rec.State == fixqueue.StateQueued && !fixqueue.KeepBothOnly(rec.Remedy) {
			add(rec.ServerPath, rec.AnalysedSize)
		}
	}
	rep, code, msg := s.reportFor("")
	switch {
	case code == 404:
		return films, nil, 0, ""
	case code != 0:
		return nil, nil, code, msg
	}
	for _, x := range rep.Results {
		switch diagnose.AnalysisKind(x) {
		case "", diagnose.AnalysisSubtitle, diagnose.AnalysisRemux, diagnose.AnalysisAudio:
			// No fix, or one whose copy always stays beside the original
			// (fixqueue.KeepBothOnly).
		default:
			add(x.File.Path, x.File.Size)
		}
	}
	made := rep.CreatedAt
	return films, &made, 0, ""
}
