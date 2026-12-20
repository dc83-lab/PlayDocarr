package server

import (
	"slices"
	"sync"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// ownSidecar is an SRT file this service made and still keeps beside a film:
// where the media server lists it, what its name carries, and the track it was
// made from (fixqueue.Record.SubtitleTrack).
type ownSidecar struct {
	path, language string
	forced         bool
	track          *diagnose.SubtitleTrack
}

// ownSidecars are this service's published SRT sidecars by their film's path
// on the media server. An undone one is hidden, so it is not among them.
func ownSidecars(recs []fixqueue.Record) map[string][]ownSidecar {
	out := map[string][]ownSidecar{}
	for _, rec := range recs {
		p := copyPath(rec)
		if rec.Remedy != fixqueue.RemedySRTSidecar || p == "" {
			continue
		}
		if lang, forced, ok := fix.SRTSidecarTrack(p); ok {
			out[rec.ServerPath] = append(out[rec.ServerPath], ownSidecar{p, lang, forced, rec.SubtitleTrack})
		}
	}
	return out
}

// markGivenPaths sets PathGiven on the external tracks the media server gave a
// path for: all a stored report keeps of that path.
func markGivenPaths(files []diagnose.File) {
	given := func(t diagnose.Subtitle) bool { return t.External && t.Path != "" }
	for i := range files {
		if !slices.ContainsFunc(files[i].Subtitles, given) {
			continue
		}
		subs := slices.Clone(files[i].Subtitles)
		for j, t := range subs {
			subs[j].PathGiven = given(t)
		}
		files[i].Subtitles = subs
	}
}

// markOwnSidecars sets Own, and the track it was made from (OwnTrack), on the
// external SRT tracks of files that are this service's own sidecars. The server's path of the track decides; a server
// that gives none (Plex) is believed only when one external SRT of the film
// has the sidecar's language and forced flag.
func markOwnSidecars(files []diagnose.File, recs []fixqueue.Record) {
	own := ownSidecars(recs)
	if len(own) == 0 {
		return
	}
	for i := range files {
		made := own[files[i].Path]
		if len(made) == 0 {
			continue
		}
		subs := slices.Clone(files[i].Subtitles)
		for _, o := range made {
			like := -1 // the one track that could be o, by its name alone
			for j, t := range subs {
				switch {
				case !t.External || !diagnose.IsSRT(t):
				case t.Path != "":
					if t.Path == o.path {
						subs[j].Own, subs[j].OwnTrack = true, o.track
					}
				case !diagnose.SameLanguage(diagnose.SubtitleLanguage(t), o.language) || t.Forced != o.forced:
				case like >= 0:
					like = len(subs) // a second one: which is ours is not known
				default:
					like = j
				}
			}
			if like >= 0 && like < len(subs) {
				subs[like].Own, subs[like].OwnTrack = true, o.track
			}
		}
		files[i].Subtitles = subs
	}
}

// listedSRT is one SRT file beside a film as the media server lists it. path
// is "" when the listing does not carry it: Plex names none, and a stored
// report keeps none (pathGiven and own are what it kept of it: markGivenPaths,
// markOwnSidecars).
type listedSRT struct {
	path, language         string
	forced, pathGiven, own bool
}

// like: the file is in that language and has that forced flag.
func (t listedSRT) like(lang string, forced bool) bool {
	return diagnose.SameLanguage(t.language, lang) && t.forced == forced
}

// externalSRTs are the SRT files beside a film among its listed subtitles.
func externalSRTs(subs []diagnose.Subtitle) []listedSRT {
	var out []listedSRT
	for _, t := range subs {
		if t.External && diagnose.IsSRT(t) {
			out = append(out, listedSRT{path: t.Path, language: diagnose.SubtitleLanguage(t), forced: t.Forced,
				pathGiven: t.PathGiven || t.Path != "", own: t.Own})
		}
	}
	return out
}

// listsSidecar: the listing shows a finished SRT sidecar's own file among the
// original's subtitles. The path the server gives the track decides: compared
// here when the listing carries it; a stored report does not, so there the
// mark it was made with decides (markOwnSidecars; a film has one finished fix
// at a time, so the marked track is this sidecar).
//
// Only for tracks the server gave no path for (Plex) are files counted: the
// film must have more SRT files of the sidecar's language and forced flag than
// the newest report from before the publish showed; with no such report kept
// any more, the mark decides. The count excludes only the files that report
// showed: a like SRT somebody added after it can open the test early.
//
// A listing read before the publish cannot show the file; one read after it
// proves nothing by itself, because the media server may not have scanned the
// film since.
func (s *Server) listsSidecar(l listed, rec fixqueue.Record) bool {
	path := copyPath(rec)
	film := l.byPath[rec.ServerPath]
	if path == "" || film.sourceID == "" || !l.at.After(rec.FinishedAt) {
		return false
	}
	lang, forced, named := fix.SRTSidecarTrack(path)
	alike, own := 0, false
	for _, t := range film.srts {
		switch {
		case t.path == path, t.path == "" && t.pathGiven && t.own:
			return true
		case !t.pathGiven && named && t.like(lang, forced):
			alike++
			own = own || t.own
		}
	}
	if alike == 0 {
		return false
	}
	before, err := s.srtsBefore(rec, lang, forced)
	if err != nil {
		s.logf("test copies: reading the report from before fix %s: %v", rec.ID, err)
		return false
	}
	if !before.known {
		return own
	}
	return alike > before.n
}

// srtBaseline remembers what srtsBefore found: the reports from before a
// publish do not change. files is the last such report read, since the fixes
// of one night share it.
type srtBaseline struct {
	mu       sync.Mutex
	found    map[srtPublish]srtCount
	reportID string
	files    listed
}

// srtPublish is one publish of a fix (a fix tried again finishes anew).
type srtPublish struct {
	fixID    string
	finished int64
}

// srtCount is how many like SRT files a film had; known is false when no
// report from before the publish lists the film.
type srtCount struct {
	n     int
	known bool
}

// srtsBefore counts the SRT files of a language and forced flag the film had
// in the newest stored report from before the sidecar's publish that lists
// it. An earlier sidecar of this service that the report still shows does not
// count: an undo took it away, and the new one has its name. An SRT file added
// between that report and the publish is not in the count, so listsSidecar can
// take it for the sidecar.
func (s *Server) srtsBefore(rec fixqueue.Record, lang string, forced bool) (srtCount, error) {
	b := &s.listing.before
	b.mu.Lock()
	defer b.mu.Unlock()
	key := srtPublish{rec.ID, rec.FinishedAt.UnixNano()}
	if c, ok := b.found[key]; ok {
		return c, nil
	}
	rows, err := s.cfg.Reports.Reports(keepReports) // the newest first
	if err != nil {
		return srtCount{}, err
	}
	var c srtCount
	for _, row := range rows {
		if row.CreatedAt.After(rec.FinishedAt) {
			continue
		}
		files, err := b.report(s.cfg.Reports, row)
		if err != nil {
			return srtCount{}, err
		}
		film, ok := files.byPath[rec.ServerPath]
		if !ok {
			continue // an older report may list the film
		}
		c.known = true
		for _, t := range film.srts {
			if !t.own && t.like(lang, forced) {
				c.n++
			}
		}
		break
	}
	if b.found == nil {
		b.found = map[srtPublish]srtCount{}
	}
	b.found[key] = c
	return c, nil
}

// report is a stored report's listing, empty when the report is gone; the
// caller holds b.mu.
func (b *srtBaseline) report(reports ReportStore, row ReportSummary) (listed, error) {
	if row.ID == b.reportID {
		return b.files, nil
	}
	rep, err := reports.Report(row.ID)
	if err != nil || rep == nil {
		return listed{}, err
	}
	b.reportID, b.files = row.ID, reportListing(rep, row.CreatedAt)
	return b.files, nil
}
