package server

// The one question of the interface: "Replace the files your TV can't play?"
// (docs/decisions/2026-12-23-one-question-interface.md). One request answers it
// for every library and saves, in one write, everything the answer implies:
//
//   - yes: each library that can replace does so film by film as seeding
//     allows, keeps the original for its undo days and then deletes it by
//     itself, through the pool's disk where the check says that is the way;
//     the lossless consent and the consent card are given with it.
//   - no: every library only reports and the consents are withdrawn, so no
//     original held from before is deleted either.
//
// What the service can see itself is not asked. Whether a torrent client seeds
// straight from a library is asked only when nothing here can tell.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

const settingReplaceAnswer = "replace.answer"

// The answers, and what the libraries' own settings amount to.
const (
	answerYes    = "yes"
	answerNo     = "no"
	answerCustom = "custom" // the libraries differ, or keep both files
)

// Codes of a refused answer and of a library that cannot replace.
const (
	replaceAskTorrents = "torrents_question"
	replaceExpired     = "expired_originals"
	replaceNowhere     = "no_library_can_replace"
	blockedTorrents    = "torrents"
	blockedFilesystem  = "filesystem"
)

// replaceAnswer is the stored answer. Answer "" = never asked: an installation
// of an earlier version keeps acting by its libraries' settings alone.
type replaceAnswer struct {
	Answer string    `json:"answer"`
	At     time.Time `json:"at"`
	// Paused: a person pressed Stop after the yes.
	Paused bool `json:"paused,omitempty"`
	// ByQBit are the libraries saved as holding no torrent's own files only
	// because a connected qBittorrent is asked about every film. Without it that
	// is not known any more: the question opens again and SeedingOf says so.
	ByQBit []string `json:"by_qbit,omitempty"`
}

func (s *Server) replaceAnswer() (replaceAnswer, error) {
	var a replaceAnswer
	_, err := s.loadDoc(settingReplaceAnswer, &a)
	return a, err
}

// OriginalsPaused is fixqueue.Config.OriginalsPaused: after a no, the originals
// held in a library that does not replace stay, whoever starts the purge. An
// answer that cannot be read keeps them too.
func (s *Server) OriginalsPaused(ps placement.Settings) bool {
	if ps.Preset.IsReplace() {
		return false
	}
	a, err := s.replaceAnswer()
	if err != nil {
		s.logf("the answer about replacing files could not be read, so held originals stay: %v", err)
	}
	return err != nil || a.Answer == answerNo
}

// replaceLibrary is one library under the answer.
type replaceLibrary struct {
	Root   string `json:"root"`
	Choice string `json:"choice"`
	// Blocked says why this library cannot replace ("" = it can), Why in words.
	Blocked string `json:"blocked,omitempty"`
	Why     string `json:"why,omitempty"`
	// AskTorrents: nothing here tells whether a torrent client seeds from it.
	AskTorrents bool `json:"ask_torrents,omitempty"`
}

type expiredOriginals struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

type replaceView struct {
	Answer string `json:"answer"` // yes, no, custom or "" (not answered)
	// UndoDays is the shortest undo time of the libraries a yes makes replace:
	// no original goes sooner than the person is told.
	UndoDays  int              `json:"undo_days"`
	Libraries []replaceLibrary `json:"libraries"`
	// AskTorrents: a yes needs torrents_in_library too.
	AskTorrents bool `json:"ask_torrents"`
	// Expired are originals held from before whose undo time is over and which
	// a yes would let go at the next quiet moment.
	Expired expiredOriginals `json:"expired"`
}

// replaceState is the view and the settings it was made from.
type replaceState struct {
	view replaceView
	libs []replaceLib
}

type replaceLib struct {
	root   string
	ps     placement.Settings
	next   placement.Settings // the settings a yes gives it, not yet judged
	byQBit bool               // no torrent's own files here only because qBittorrent is asked
}

func (s *Server) replaceState(fresh bool) (replaceState, error) {
	st := replaceState{view: replaceView{UndoDays: placement.Defaults().RetentionDays, Libraries: []replaceLibrary{}}}
	v := &st.view
	conns, err := s.Connections()
	if err != nil {
		return st, err
	}
	given, err := s.replaceAnswer()
	if err != nil {
		return st, err
	}
	choices, days, deletes := map[string]int{}, -1, true
	for _, root := range s.libraryRoots() {
		ps, _, err := s.PlacementSettings(root)
		if err != nil {
			return st, err
		}
		rec, probed, err := s.StoredProbe(root)
		if err != nil {
			return st, err
		}
		var p *RootProbe
		if probed {
			p = &rec
		}
		o := placement.OriginalsOf(ps)
		choices[o.Choice]++
		l := replaceLibrary{Root: root, Choice: o.Choice}
		next := ps
		next.MemberDiskReplace = ps.MemberDiskReplace || memberDiskRefusal(p) == ""
		if why := replaceRefusal(p, next); why != "" {
			l.Blocked, l.Why = blockedFilesystem, why
		}
		if ps.SharedPath != nil && *ps.SharedPath {
			l.Blocked, l.Why = blockedTorrents, "a torrent app downloads straight into this folder, so its files must stay"
		}
		asked := conns.holdsSeeding()
		inferred := slices.Contains(given.ByQBit, root)
		if l.Blocked == "" && (ps.SharedPath == nil || inferred && !asked) {
			if s.torrentsElsewhere(root, conns, fresh) {
				no := false
				next.SharedPath = &no
			} else {
				l.AskTorrents, v.AskTorrents = true, true
			}
		}
		if l.Blocked == "" {
			if days < 0 || ps.RetentionDays < days {
				days = ps.RetentionDays
			}
			// The consent in force, not the setting: one from before the card
			// never covered originals.
			deletes = deletes && s.PurgeConsent(ps).HeldOriginals
		}
		v.Libraries = append(v.Libraries, l)
		st.libs = append(st.libs, replaceLib{root: root, ps: ps, next: next,
			byQBit: asked && (inferred || ps.SharedPath == nil)})
	}
	if days >= 0 {
		v.UndoDays = days
	}
	switch n := len(st.libs); {
	case n == 0:
		if given.Answer == answerNo { // reports need no library folder here
			v.Answer = answerNo
		}
	case given.Answer == answerYes && choices[placement.Replace] > 0 && choices[placement.KeepBoth] == 0 && !st.unblockedLeft():
		v.Answer = answerYes
	case choices[placement.Replace] == n:
		v.Answer = answerYes
	case choices[placement.NotFixing] == n:
		if given.Answer == answerNo {
			v.Answer = answerNo
		}
	default:
		v.Answer = answerCustom
	}
	// Settings of an earlier version without the consent let nothing run: the
	// question is still open there.
	if v.Answer == answerYes || v.Answer == answerCustom {
		ws, _, err := s.WorkSettings()
		if err != nil {
			return st, err
		}
		card, err := s.consentCard()
		if err != nil {
			return st, err
		}
		if card.accepted(ws) == "" {
			v.Answer = ""
		}
	}
	if v.Answer != answerYes || !deletes { // a yes would let the service delete where it may not now
		if v.Expired, err = s.expiredOriginals(); err != nil {
			return st, err
		}
	}
	return st, nil
}

// unblockedLeft: a library that could replace does not.
func (st replaceState) unblockedLeft() bool {
	for _, l := range st.view.Libraries {
		if l.Blocked == "" && l.Choice != placement.Replace {
			return true
		}
	}
	return false
}

// torrentLookTime bounds the look through a library for the question below.
const torrentLookTime = 5 * time.Second

// torrentsElsewhere: no torrent client can depend on this library's own file
// names without the service seeing it. A connected qBittorrent that holds what
// seeds is asked about every film before it is replaced. Otherwise every single
// film must have a second name, in a download folder; Radarr and Sonarr also
// manage films a torrent seeds in place, so their word is not enough. One film
// without, a folder that cannot be read or a library too large to look through
// means: ask.
func (s *Server) torrentsElsewhere(root string, conns Connections, fresh bool) bool {
	if conns.holdsSeeding() {
		return true
	}
	if at, ok := s.torrentLooks.Load(root); ok && !fresh {
		if l := at.(torrentLook); time.Since(l.at) < torrentLookKept {
			return l.elsewhere
		}
	}
	dir := root
	if real, err := filepath.EvalSymlinks(root); err == nil { // a walk does not enter a linked root
		dir = real
	}
	files, until := 0, time.Now().Add(torrentLookTime)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p != dir && strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.IsDir() || !d.Type().IsRegular() || !videoFile[strings.ToLower(filepath.Ext(p))]:
			return nil
		case time.Now().After(until):
			return errLookTooLong
		}
		files++
		if n, err := fsops.LinkCount(p); err != nil || n < 2 {
			return errNotShown
		}
		return nil
	})
	elsewhere := err == nil && files > 0
	// "Ask" found at one film is cheap to find again; the two answers that took the whole look are kept.
	if elsewhere || errors.Is(err, errLookTooLong) {
		s.torrentLooks.Store(root, torrentLook{time.Now(), elsewhere})
	} else {
		s.torrentLooks.Delete(root)
	}
	return elsewhere
}

var (
	errNotShown    = errors.New("a file does not show where it came from")
	errLookTooLong = errors.New("the library is too large to look through")
)

// torrentLookKept is how long a look through a library answers the page; a yes
// always looks again.
const torrentLookKept = 10 * time.Minute

type torrentLook struct {
	at        time.Time
	elsewhere bool
}

var videoFile = map[string]bool{".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".ts": true, ".m2ts": true, ".mts": true, ".mov": true,
	".wmv": true, ".webm": true, ".mpg": true, ".mpeg": true, ".vob": true, ".iso": true, ".flv": true, ".ogm": true, ".divx": true}

func (s *Server) expiredOriginals() (expiredOriginals, error) {
	var out expiredOriginals
	if s.cfg.Fixes == nil {
		return out, nil
	}
	list, err := s.cfg.Fixes.PurgePlan()
	if err != nil {
		return out, err
	}
	for _, c := range list {
		if c.Kind == swap.PurgeHeldOriginal && (c.State == purge.Eligible || c.Due) {
			out.Count++
			out.Bytes += c.Size
		}
	}
	return out, nil
}

func (s *Server) getReplaceAnswer(w http.ResponseWriter, r *http.Request) {
	st, err := s.replaceState(false)
	if err != nil {
		writeErr(w, 500, "store_error", "the answer could not be read: "+err.Error())
		return
	}
	writeJSON(w, 200, st.view)
}

func (s *Server) putReplaceAnswer(w http.ResponseWriter, r *http.Request) {
	if !s.actor(r).Person() {
		writeErr(w, 403, "person_only", "whether files are replaced is the owner's choice in person: agents cannot answer it; "+
			"a person does it from the web page or the API")
		return
	}
	var req struct {
		Answer string `json:"answer"`
		// TorrentsInLibrary answers ask_torrents.
		TorrentsInLibrary *bool `json:"torrents_in_library"`
		// ExpiredShown is the count the person was told would be deleted at once.
		ExpiredShown int `json:"expired_shown"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Answer != answerYes && req.Answer != answerNo {
		writeErr(w, 400, "bad_request", "body must be a JSON object: answer (yes or no) and, when asked, torrents_in_library and expired_shown")
		return
	}
	yes := req.Answer == answerYes
	if yes && !replaceEnabled() {
		writeErr(w, 409, "replace_gate_closed", msgReplaceNotOffered)
		return
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	st, err := s.replaceState(true)
	if err != nil {
		writeErr(w, 500, "store_error", "the answer could not be read: "+err.Error())
		return
	}
	if yes {
		if st.view.AskTorrents && req.TorrentsInLibrary == nil {
			writeErr(w, 409, replaceAskTorrents, "one more answer is needed: does a torrent app download straight into your film folders?")
			return
		}
		if n := st.view.Expired.Count; n > req.ExpiredShown {
			writeJSON(w, 409, map[string]any{"error": replaceExpired, "expired": st.view.Expired,
				"message": "originals kept from before are past their undo time and may be deleted at once; nothing was saved"})
			return
		}
	}
	now := s.now()
	given, err := s.replaceAnswer()
	if err != nil {
		writeErr(w, 500, "store_error", "the answer could not be read: "+err.Error())
		return
	}
	answer := replaceAnswer{Answer: req.Answer, At: now.UTC().Truncate(time.Second), ByQBit: given.ByQBit}
	if yes {
		answer.ByQBit = nil
	}
	docs := map[string]any{}
	replacing := 0
	torrents := "torrent files must stay in your folders, so nothing there can be replaced"
	for i, l := range st.libs {
		view := st.view.Libraries[i]
		next, choice := l.ps, placement.NotFixing
		if yes && view.Blocked == "" {
			choice = placement.Replace
			next = l.next
			// The person's word wins over what this look found.
			if req.TorrentsInLibrary != nil && (view.AskTorrents || l.ps.SharedPath == nil || slices.Contains(given.ByQBit, l.root)) {
				next.SharedPath, l.byQBit = req.TorrentsInLibrary, false
				if *req.TorrentsInLibrary {
					choice = placement.NotFixing
					next.MemberDiskReplace = l.ps.MemberDiskReplace
				}
			}
		} else if yes && l.ps.Preset == placement.SideBySide {
			continue // it cannot replace; keeping both there was the owner's own choice
		}
		next, err := placement.WithOriginals(next, choice, "", next.RetentionDays, cleanerMeasurementPassed, now)
		if err != nil {
			invalidSettings(w, err)
			return
		}
		next, no := s.judgePlacement(true, l.root, l.ps, next, true)
		if no != nil {
			no.write(w)
			return
		}
		if choice == placement.Replace {
			replacing++
			if l.byQBit {
				answer.ByQBit = append(answer.ByQBit, l.root)
			}
		}
		docs[settingPlacementPrefix+l.root] = next
	}
	if yes && replacing == 0 {
		msg := "none of your library folders can replace files"
		for _, l := range st.view.Libraries {
			if l.Why != "" {
				msg += "; " + l.Root + ": " + l.Why
			}
			if l.AskTorrents || req.TorrentsInLibrary != nil && *req.TorrentsInLibrary {
				msg = torrents
			}
		}
		writeErr(w, 409, replaceNowhere, msg)
		return
	}
	ws, _, err := s.WorkSettings()
	if err != nil {
		writeErr(w, 500, "store_error", "the work settings could not be read")
		return
	}
	card, err := s.consentCard()
	if err != nil {
		writeErr(w, 500, "store_error", "the consent could not be read")
		return
	}
	if yes {
		ws, card, err = acceptedNow(ws, card, now)
		if err != nil {
			invalidSettings(w, err)
			return
		}
	} else {
		ws = mergeWork(ws, consentUpdate(false), now)
	}
	docs[SettingWork], docs[settingConsentCard], docs[settingReplaceAnswer] = ws, card, answer
	if err := s.saveDocs(docs); err != nil {
		writeErr(w, 500, "store_error", "the answer could not be saved; nothing changed")
		return
	}
	for _, f := range []string{"replace_answer", "auto_purge", "lossless_consent", "consent_card"} {
		auditChanged(w, f)
	}
	if s.cfg.Fixes != nil {
		s.cfg.Fixes.Wake()
	}
	s.wakeAnswer()
	if st, err = s.replaceState(false); err != nil {
		writeErr(w, 500, "store_error", "the answer was saved but could not be read back: "+err.Error())
		return
	}
	writeJSON(w, 200, st.view)
}

func consentUpdate(on bool) workUpdate {
	var u workUpdate
	u.LosslessConsent = &struct {
		Granted *bool   `json:"granted"`
		Note    *string `json:"note"`
	}{Granted: &on}
	return u
}

// acceptedNow gives the lossless consent, unless it is given, and marks the
// consent card accepted.
func acceptedNow(ws work.Settings, c consentCard, at time.Time) (work.Settings, consentCard, error) {
	now := at.UTC().Truncate(time.Second)
	ws = mergeWork(ws, consentUpdate(true), now)
	c.AcceptedAt = &now
	return ws, c, ws.Validate()
}
