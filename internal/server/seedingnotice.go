package server

// The batched seeding notice and the seeding list
// (docs/decisions/2026-12-09-batched-seeding-notice.md). The fix worker
// marks on each fix when its copy started waiting for seeding to end before
// it replaces its original, and when that wait ended; it hands the news over
// as one fixqueue.SeedingNotice, which the notifier tells as one `seeding`
// event. GET /api/v1/seeding lists the same waits from the stored records.
// All of it exists only behind the open replace gate: while the gate is shut
// no copy ever waits to replace its original.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/words"
)

// SeedingEndedShown is how far back GET /seeding lists ended waits.
const SeedingEndedShown = 7 * 24 * time.Hour

// seedingSignal is a seeding answer in words, without a torrent name, a
// path or a connector's error: what a message and a non-owner may read.
func seedingSignal(a *seeding.Answer) string {
	if a == nil {
		return ""
	}
	switch a.State {
	case seeding.Seeding:
		switch a.Source {
		case seeding.SourceQBittorrent:
			return "qBittorrent says it still seeds"
		case seeding.SourceQBittorrentHint:
			return "qBittorrent seeds a file of the same name and size"
		case seeding.SourceLinks:
			return "another link to the file exists"
		}
		return "it is probably still seeding"
	case seeding.NotSeeding:
		return "seeding seems to have ended; it is checked once more"
	}
	return "whether it still seeds is not known"
}

// stoppedWhere says what is known of where a stopped replace left the copy and
// the original. replaced: the copy holds the film's name. at and unsure are the
// fix result's original_at and original_unsure; without paths the original's
// path is left out. With none of them set no file is left moved: nothing was
// renamed, or the exchange was put back. That does not say that both files are
// there: the replace may have stopped because one of them is gone or is another
// file now. Activity has the reason.
func stoppedWhere(replaced bool, at string, unsure, paths bool) string {
	away := at != "" || unsure
	if !replaced && !away {
		return "the copy did not take the film's name; the replace left no file moved"
	}
	copyAt := "the copy is under its own name"
	if replaced {
		copyAt = "the copy has the film's name"
	}
	if !away {
		return copyAt
	}
	place := "at " + at
	if !paths {
		place = "under another name"
	}
	switch {
	case at == "":
		return copyAt + "; its original was not found, so where it is now is not known"
	case unsure:
		return copyAt + "; its original may be " + place
	}
	return copyAt + "; its original is " + place
}

// SeedingNotice tells one batched seeding notice (fixqueue.Config.
// OnSeedingNotice) as one `seeding` event: the copies that started waiting
// for seeding to end, the waits that ended and those that no longer hold.
// Titles and the signal in words only; a torrent name, and the path of an
// original a stopped replace left elsewhere, only with paths allowed, and never
// the reason a replace stopped (it may quote an error).
func (n *Notifier) SeedingNotice(sn fixqueue.SeedingNotice) {
	if sn.Empty() {
		return
	}
	n.Emit(n.seedingEvent(sn))
}

func (n *Notifier) seedingEvent(sn fixqueue.SeedingNotice) notify.Event {
	s := n.Settings()
	var parts []string
	if c := len(sn.Waiting); c > 0 {
		parts = append(parts, words.Count(c, "copy", "copies")+" "+words.Noun(c, "waits", "wait"))
	}
	if c := len(sn.Ended); c > 0 {
		parts = append(parts, fmt.Sprintf("%d ended", c))
	}
	if c := len(sn.NoLongerWaiting); c > 0 {
		parts = append(parts, fmt.Sprintf("%d no longer %s", c, words.Noun(c, "waits", "wait")))
	}
	var sections []string
	if len(sn.Waiting) > 0 {
		sections = append(sections, "Waiting for seeding to end — each copy plays now; its original stays until seeding "+
			"ends, so the film takes twice its space until then:\n"+seedingLines(sn.Waiting, func(it fixqueue.SeedingItem) string {
			why := seedingSignal(it.Seeding)
			if s.IncludePaths && it.Seeding != nil && it.Seeding.Torrent != "" {
				why += " (torrent: " + it.Seeding.Torrent + ")"
			}
			return why
		}))
	}
	where := func(it fixqueue.SeedingItem) string {
		return stoppedWhere(it.Replaced, it.OriginalAt, it.OriginalUnsure, s.IncludePaths)
	}
	if len(sn.Ended) > 0 {
		sections = append(sections, "Seeding ended:\n"+seedingLines(sn.Ended, func(it fixqueue.SeedingItem) string {
			switch {
			case it.OriginalAt != "" || it.OriginalUnsure:
				return "the replace did not end cleanly: " + where(it) + "; see Activity"
			case it.Replaced:
				return "replaced its original"
			}
			return "will replace it when nothing plays, or once its test is answered"
		}))
	}
	if len(sn.NoLongerWaiting) > 0 {
		sections = append(sections, "No longer waiting; see Activity:\n"+seedingLines(sn.NoLongerWaiting, where))
	}
	sections = append(sections, "Whether copies replace their originals is each library's originals choice (Settings → Libraries).")
	return notify.Event{Kind: notify.KindSeeding, Title: "Seeding: " + strings.Join(parts, ", "),
		Text: strings.Join(sections, "\n\n"), Link: uiLink(s.ExternalBaseURL, "home")}
}

// seedingLines lists at most digestMaxTitles items, then how many more.
func seedingLines(items []fixqueue.SeedingItem, detail func(fixqueue.SeedingItem) string) string {
	var lines []string
	for i, it := range items {
		if i == digestMaxTitles {
			lines = append(lines, fmt.Sprintf("…and %d more.", len(items)-digestMaxTitles))
			break
		}
		l := "- " + nonEmpty(it.Title, "a file")
		if detail != nil {
			if d := detail(it); d != "" {
				l += " — " + d
			}
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// seedingAnswerView is a wait's latest seeding answer in GET /seeding.
type seedingAnswerView struct {
	State  string `json:"state"`
	Source string `json:"source,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// seedingWaitView is one copy waiting for seeding to end.
type seedingWaitView struct {
	FixID    string             `json:"fix_id"`
	Title    string             `json:"title"`
	SourceID string             `json:"source_id"`
	Since    time.Time          `json:"since"`
	Seeding  *seedingAnswerView `json:"seeding,omitempty"`
	Links    int                `json:"links"`
	Note     string             `json:"note,omitempty"`
}

// seedingEndView is one wait that ended: seeding ended (the copy replaced
// its original, or will), or the replace stopped. Where is set on a stopped
// one and on one that did not end cleanly (OriginalAway): where the copy and
// the original are, in words (stoppedWhere).
type seedingEndView struct {
	FixID        string    `json:"fix_id"`
	Title        string    `json:"title"`
	EndedAt      time.Time `json:"ended_at"`
	Replaced     bool      `json:"replaced"`
	Stopped      bool      `json:"stopped"`
	OriginalAway bool      `json:"original_away"`
	Where        string    `json:"where,omitempty"`
}

// seedingList is the waits of the stored fixes: those that hold, and those
// that ended within SeedingEndedShown of now, newest first. owner false
// drops the torrent name from every reason and note, and the original's path
// from where a stopped replace left it. Empty while the replace gate is shut.
func (s *Server) seedingList(owner bool) (waiting []seedingWaitView, ended []seedingEndView, err error) {
	waiting, ended = []seedingWaitView{}, []seedingEndView{}
	if !replaceEnabled() || s.cfg.Fixes == nil {
		return waiting, ended, nil
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return nil, nil, err
	}
	now := s.now()
	for _, r := range recs {
		sw := r.SeedingWait
		if r.State != fixqueue.StateDone || sw == nil || sw.WaitSince.IsZero() {
			continue
		}
		lr := r.LaterReplace
		replaced := r.Result != nil && r.Result.Replaced
		stopped := lr != nil && lr.Stopped != ""
		if lr != nil && !stopped && sw.EndedAt.IsZero() && !replaced {
			v := seedingWaitView{FixID: r.ID, Title: r.Title, SourceID: r.SourceID, Since: sw.WaitSince,
				Links: lr.Links, Note: lr.Note}
			if a := lr.Seeding; a != nil {
				v.Seeding = &seedingAnswerView{State: a.State, Source: a.Source, Reason: a.Reason}
				if !owner {
					v.Seeding.Reason = seedingSignal(a)
					v.Note = withoutTorrent(v.Note, a)
				}
			}
			waiting = append(waiting, v)
			continue
		}
		at := sw.EndedAt
		switch {
		case stopped && !lr.StoppedAt.IsZero():
			at = lr.StoppedAt
		case stopped && lr.LastScan.After(sw.WaitSince) && (at.IsZero() || lr.LastScan.After(at)):
			at = lr.LastScan // stopped before StoppedAt was kept: the nearest time known
		}
		if at.IsZero() || now.Sub(at) > SeedingEndedShown {
			continue
		}
		v := seedingEndView{FixID: r.ID, Title: r.Title, EndedAt: at, Replaced: replaced, Stopped: stopped}
		var origAt string
		var unsure bool
		if r.Result != nil {
			origAt, unsure = r.Result.OriginalAt, r.Result.OriginalUnsure
		}
		if v.OriginalAway = origAt != "" || unsure; v.OriginalAway || stopped {
			v.Where = stoppedWhere(replaced, origAt, unsure, owner)
		}
		ended = append(ended, v)
	}
	slices.SortStableFunc(waiting, func(a, b seedingWaitView) int { return b.Since.Compare(a.Since) })
	slices.SortStableFunc(ended, func(a, b seedingEndView) int { return b.EndedAt.Compare(a.EndedAt) })
	return waiting, ended, nil
}

// withoutTorrent is a note with the seeding answer's reason put in words
// and its torrent name left out.
func withoutTorrent(note string, a *seeding.Answer) string {
	if a.Reason != "" {
		note = strings.ReplaceAll(note, a.Reason, seedingSignal(a))
	}
	if a.Torrent != "" {
		note = strings.ReplaceAll(note, a.Torrent, "its torrent")
	}
	return note
}

// getSeeding is GET /api/v1/seeding: the copies waiting for seeding to end
// and the waits that ended in the last 7 days. Always 200; empty lists while
// the replace gate is shut.
func (s *Server) getSeeding(w http.ResponseWriter, r *http.Request) {
	waiting, ended, err := s.seedingList(callerOf(r).is(roleOwner))
	if err != nil {
		writeErr(w, 500, "store_error", "the fixes could not be read")
		return
	}
	writeJSON(w, 200, map[string]any{"replace_enabled": replaceEnabled(), "waiting": waiting, "ended": ended})
}
