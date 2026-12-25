package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// Work settings (spec §3.3) and placement settings per library (§3.4). They
// are saved now so that the fix engine finds them decided; nothing in this
// version acts on them yet. Each is one JSON document in the settings table:
// it is read and written whole, never queried by field, so a table of its
// own would add a migration and nothing else.

// Keys of the stored documents.
const (
	SettingWork            = "work.settings"
	settingPlacementPrefix = "placement.library:" // + the cleaned library root
)

// PrefsStore keeps the work and placement settings (*store.Store).
type PrefsStore interface {
	Setting(key string) (string, error)
	SetSettings(map[string]string) error
}

// memPrefs keeps them in memory when no store is configured (tests, a quick
// try-out).
type memPrefs struct {
	mu sync.Mutex
	m  map[string]string
}

func (p *memPrefs) Setting(k string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.m[k], nil
}

func (p *memPrefs) SetSettings(kv map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range kv {
		p.m[k] = v
	}
	return nil
}

func (s *Server) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now()
	}
	return time.Now()
}

// loadDoc reads one stored document into v; false when it was never saved.
func (s *Server) loadDoc(key string, v any) (bool, error) {
	raw, err := s.cfg.Prefs.Setting(key)
	if err != nil || raw == "" {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), v)
}

func (s *Server) saveDoc(key string, v any) error { return s.saveDocs(map[string]any{key: v}) }

// saveDocs stores several documents, all or none.
func (s *Server) saveDocs(docs map[string]any) error {
	kv := make(map[string]string, len(docs))
	for key, v := range docs {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		kv[key] = string(b)
	}
	return s.cfg.Prefs.SetSettings(kv)
}

// WorkSettings returns the work settings in force: the saved ones, or the
// defaults when none were saved. The fix engine reads them through this.
func (s *Server) WorkSettings() (work.Settings, bool, error) {
	ws := work.Defaults()
	saved, err := s.loadDoc(SettingWork, &ws)
	return ws.Normalize(), saved, err
}

func (s *Server) workView(ws work.Settings, saved bool) map[string]any {
	now := s.now()
	open, reason, next := work.Open(now, ws)
	var nextAt *time.Time
	if !next.IsZero() {
		nextAt = &next
	}
	zone, _ := now.Zone()
	return map[string]any{"settings": ws, "saved": saved, "weekdays": work.Weekdays,
		"status": map[string]any{"open": open, "reason": reason, "next_open": nextAt,
			"server_time": now, "time_zone": zone, "time_zone_name": zoneName(now.Location()),
			"server_clock": now.Format("15:04")}}
}

// zoneName is the IANA name of the zone the fix hours are read in ("Europe/Paris",
// "UTC"), or "" when the server took its zone from the system without a name
// (no TZ set): the abbreviation is then all there is to show.
func zoneName(loc *time.Location) string {
	if n := loc.String(); n != "Local" {
		return n
	}
	return ""
}

var placementFields = map[string]bool{"preset": true, "shared_path": true, "floor_bytes": true, "retention_days": true, "label": true,
	"choice": true, "replace_when": true, "keep_original_days": true}

func invalidSettings(w http.ResponseWriter, err error) {
	var fe *work.FieldError
	fields := []string{}
	if errors.As(err, &fe) {
		fields = append(fields, fe.Field)
	} else if f, _, ok := strings.Cut(err.Error(), " "); ok && placementFields[strings.TrimSuffix(f, ":")] {
		f = strings.TrimSuffix(f, ":")
		// placement.Validate starts each message with the field's name.
		fields = append(fields, f)
	}
	writeJSON(w, 400, map[string]any{"error": "invalid_settings", "message": err.Error(), "fields": fields})
}

func (s *Server) getWorkSettings(w http.ResponseWriter, r *http.Request) {
	ws, saved, err := s.WorkSettings()
	if err != nil {
		writeErr(w, 500, "store_error", "the work settings could not be read")
		return
	}
	writeJSON(w, 200, s.workView(ws, saved))
}

// workUpdate is the PUT body. An absent field keeps what is saved. The
// consent's time is set by the server, never sent.
type workUpdate struct {
	WindowStart       *string          `json:"window_start"`
	WindowEnd         *string          `json:"window_end"`
	Blackouts         *[]work.Blackout `json:"blackouts"`
	NightlyLimitBytes *int64           `json:"nightly_rewrite_limit_bytes"`
	ScratchReserve    *float64         `json:"scratch_reserve_factor"`
	LibraryFloorBytes *int64           `json:"library_free_floor_bytes"`
	LosslessConsent   *struct {
		Granted *bool   `json:"granted"`
		Note    *string `json:"note"`
	} `json:"lossless_consent"`
	AgentMayApproveLossy *bool `json:"agent_may_approve_lossy"`
	AgentMayUndo         *bool `json:"agent_may_undo"`
}

func mergeWork(cur work.Settings, u workUpdate, now time.Time) work.Settings {
	s := cur
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&s.WindowStart, u.WindowStart)
	set(&s.WindowEnd, u.WindowEnd)
	if u.Blackouts != nil {
		s.Blackouts = make([]work.Blackout, 0, len(*u.Blackouts))
		for _, b := range *u.Blackouts {
			days := make([]string, 0, len(b.Days))
			for _, d := range b.Days {
				days = append(days, strings.ToLower(strings.TrimSpace(d)))
			}
			s.Blackouts = append(s.Blackouts, work.Blackout{Days: days, Start: strings.TrimSpace(b.Start), End: strings.TrimSpace(b.End)})
		}
	}
	if u.NightlyLimitBytes != nil {
		s.NightlyLimitBytes = *u.NightlyLimitBytes
	}
	if u.ScratchReserve != nil {
		s.ScratchReserve = *u.ScratchReserve
	}
	if u.LibraryFloorBytes != nil {
		s.LibraryFloorBytes = *u.LibraryFloorBytes
	}
	if c := u.LosslessConsent; c != nil {
		if c.Granted != nil {
			switch {
			case *c.Granted && !cur.LosslessConsent.Granted:
				t := now.UTC().Truncate(time.Second)
				s.LosslessConsent.Granted, s.LosslessConsent.At = true, &t
			case !*c.Granted:
				s.LosslessConsent.Granted, s.LosslessConsent.At = false, nil
			}
		}
		set(&s.LosslessConsent.Note, c.Note)
	}
	if u.AgentMayApproveLossy != nil {
		s.AgentMayApproveLossy = *u.AgentMayApproveLossy
	}
	if u.AgentMayUndo != nil {
		s.AgentMayUndo = *u.AgentMayUndo
	}
	return s.Normalize()
}

func (s *Server) putWorkSettings(w http.ResponseWriter, r *http.Request) {
	var u workUpdate
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		writeErr(w, 400, "bad_request", "body must be a JSON object of work settings")
		return
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	cur, _, err := s.WorkSettings()
	if err != nil {
		writeErr(w, 500, "store_error", "the work settings could not be read")
		return
	}
	next := mergeWork(cur, u, s.now())
	if err := next.Validate(); err != nil {
		invalidSettings(w, err)
		return
	}
	if err := s.saveDoc(SettingWork, next); err != nil {
		writeErr(w, 500, "store_error", "the work settings could not be saved")
		return
	}
	writeJSON(w, 200, s.workView(next, true))
}

// Libraries are the configured library roots (PLAYDOCARR_LIBRARY_ROOTS), each one
// library. A library is named in URLs by LibraryID, so a path never has to
// be escaped into one, and the name stays when roots are reordered.

// LibraryID is the first 12 hex digits of the SHA-256 of the cleaned root.
func LibraryID(root string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return hex.EncodeToString(sum[:6])
}

// libraryRoots is the configured roots, cleaned, without blanks or repeats.
func (s *Server) libraryRoots() []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range s.cfg.LibraryRoots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		c := filepath.Clean(r)
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// PlacementSettings returns one library's placement settings in force: the
// saved ones as they act (placement.Settings.Settled), or the defaults.
func (s *Server) PlacementSettings(root string) (placement.Settings, bool, error) {
	ps := placement.Defaults()
	saved, err := s.loadDoc(settingPlacementPrefix+filepath.Clean(root), &ps)
	if replaceEnabled() {
		ps = ps.Settled()
	}
	return ps, saved, err
}

func (s *Server) libraryView(root string) (map[string]any, error) {
	ps, saved, err := s.PlacementSettings(root)
	if err != nil {
		return nil, err
	}
	rec, probed, err := s.StoredProbe(root)
	if err != nil {
		return nil, err
	}
	var probe *RootProbe
	if probed {
		probe = &rec
	}
	ws, _, err := s.WorkSettings()
	if err != nil {
		return nil, err
	}
	card, err := s.consentCard()
	if err != nil {
		return nil, err
	}
	// The recommended preset depends on the replace gate and on
	// cleanerMeasurementPassed (decision 2026-11-21-seeding-presets).
	v := map[string]any{"id": LibraryID(root), "root": root, "saved": saved, "settings": ps, "delete_waits": card.deleteWaits(ws, ps), "undone_copies_purge": card.purgeConsent(ws, ps).UndoneCopies,
		"recommended": placement.Recommended(replaceEnabled(), cleanerMeasurementPassed),
		"probe":       probe, "allowed_presets": allowedPresets(probe, ps)}
	if md := memberDiskView(probe, ps); md != nil {
		v["member_disk"] = md
	}
	if note := sideBySideNote(probe, ps); note != "" {
		v["placement_note"] = note
	} else if ps.ReplaceUnconfirmed {
		v["placement_note"] = placement.ReplaceUnconfirmedNote
	}
	return v, nil
}

func (s *Server) getPlacementSettings(w http.ResponseWriter, r *http.Request) {
	libs := []map[string]any{}
	for _, root := range s.libraryRoots() {
		v, err := s.libraryView(root)
		if err != nil {
			writeErr(w, 500, "store_error", "the placement settings could not be read")
			return
		}
		libs = append(libs, v)
	}
	writeJSON(w, 200, map[string]any{"libraries": libs, "presets": placement.Presets, "replace_enabled": replaceEnabled(),
		"replace_layouts": replaceLayouts})
}

// libraryRoot is the configured root a URL's library id names; "" when none
// does (the answer is then written).
func (s *Server) libraryRoot(w http.ResponseWriter, r *http.Request, listRoute string) string {
	id := r.PathValue("root")
	for _, c := range s.libraryRoots() {
		if LibraryID(c) == id {
			return c
		}
	}
	writeErr(w, 404, "unknown_library", "no configured library root has this id (see GET "+listRoute+")")
	return ""
}

func (s *Server) putPlacementSettings(w http.ResponseWriter, r *http.Request) {
	root := s.libraryRoot(w, r, "/api/v1/settings/placement")
	if root == "" {
		return
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	prev, _, err := s.PlacementSettings(root)
	if err != nil {
		writeErr(w, 500, "store_error", "the placement settings could not be read")
		return
	}
	// Decoding onto the settings in force: an absent field keeps its value,
	// and shared_path: null makes the question unanswered again. The consent
	// time is the server's: decoding must not write a client's value through
	// the pointer prev shares, and savePlacement stamps it from prev.
	ps := prev
	ps.AutoPurgeSince, ps.AddAudioTracksSince, ps.MemberDiskReplaceSince = nil, nil, nil
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ps); err != nil {
		writeErr(w, 400, "bad_request", "body must be a JSON object of placement settings")
		return
	}
	if !s.savePlacement(w, r, root, prev, ps, ps.Preset != prev.Preset) {
		return
	}
	v, err := s.libraryView(root)
	if err != nil {
		writeErr(w, 500, "store_error", "the placement settings could not be read")
		return
	}
	writeJSON(w, 200, v)
}

// savePlacement validates and saves one library's new settings ps over prev,
// the settings saved before; false when it refused or failed (the answer is
// then written). The time of the purge consent is the server's: stamped when
// auto_purge turns on, kept while it stays on, cleared when it turns off; the
// time of the library's approval of added audio tracks likewise. retention_days
// and auto_purge decide when the service deletes files, and add_audio_tracks
// whether it adds newly encoded tracks to this library's films, so only the
// owner in person changes them: not through the MCP bridge, whose agent could
// otherwise make a deletion come sooner or approve its own fixes. The same
// holds for member_disk_replace, which lets the service work on a pool's disks
// directly; it turns on only where the stored probe qualifies the pool, and
// once on it stays through other saves. chosen says
// that this request picks the preset: a replace preset is then judged by the
// root's probe, while a save of other fields (the purge consent withdrawn, say)
// goes through on a library that replaces already. The caller holds prefsMu.
func (s *Server) savePlacement(w http.ResponseWriter, r *http.Request, root string, prev, ps placement.Settings, chosen bool) bool {
	ps, no := s.judgePlacement(s.actor(r).Person(), root, prev, ps, chosen)
	if no != nil {
		no.write(w)
		return false
	}
	if err := s.saveDoc(settingPlacementPrefix+root, ps); err != nil {
		writeErr(w, 500, "store_error", "the placement settings could not be saved")
		return false
	}
	if ps.AutoPurge != prev.AutoPurge {
		// Who gave or withdrew the consent, and when, is this request's audit row.
		auditChanged(w, "auto_purge")
	}
	if ps.AddAudioTracks != prev.AddAudioTracks {
		auditChanged(w, "add_audio_tracks")
	}
	if ps.MemberDiskReplace != prev.MemberDiskReplace {
		auditChanged(w, "member_disk_replace")
	}
	return true
}

// placementRefusal is why settings were not taken: an invalid field (err), or
// a status with its body.
type placementRefusal struct {
	err    error
	status int
	body   map[string]any
}

func (n *placementRefusal) write(w http.ResponseWriter) {
	if n.err != nil {
		invalidSettings(w, n.err)
		return
	}
	writeJSON(w, n.status, n.body)
}

// judgePlacement is savePlacement's judgement without the save: the settings
// to store, stamped, or why they are refused. The caller holds prefsMu.
func (s *Server) judgePlacement(person bool, root string, prev, ps placement.Settings, chosen bool) (placement.Settings, *placementRefusal) {
	refuse := func(status int, body map[string]any) (placement.Settings, *placementRefusal) {
		return prev, &placementRefusal{status: status, body: body}
	}
	unread := func() (placement.Settings, *placementRefusal) {
		return refuse(500, map[string]any{"error": "store_error", "message": "the filesystem probe of this library could not be read"})
	}
	ps.Label = strings.TrimSpace(ps.Label)
	ps = ps.StampConsent(prev, s.now()).StampAudioApproval(prev, s.now()).StampMemberDisk(prev, s.now())
	if replaceEnabled() { // chosen while the gate is shut, it is confirmed once it opens
		ps = ps.StampReplace(prev, s.now())
	}
	if !person {
		var fields []string
		if ps.RetentionDays != prev.RetentionDays {
			fields = append(fields, "retention_days")
		}
		if ps.AutoPurge != prev.AutoPurge {
			fields = append(fields, "auto_purge")
		}
		if ps.AddAudioTracks != prev.AddAudioTracks {
			fields = append(fields, "add_audio_tracks")
		}
		if ps.MemberDiskReplace != prev.MemberDiskReplace {
			fields = append(fields, "member_disk_replace")
		}
		if len(fields) > 0 {
			return refuse(403, map[string]any{"error": "person_only", "fields": fields,
				"message": "how long the service keeps what it may delete, whether it deletes by itself, whether it adds audio tracks " +
					"to a library's films and whether it replaces files through a pool's disk is the owner's choice in person: agents cannot change " +
					"retention_days, auto_purge, add_audio_tracks or member_disk_replace; " +
					"a person changes them from the web page, the CLI or the API"})
		}
	}
	if err := ps.Validate(); err != nil {
		return prev, &placementRefusal{err: err}
	}
	// Side by side publishes the copy with a no-overwrite rename or link. A
	// root whose stored probe saw the filesystem refuse both can never do it,
	// so the preset is refused here rather than failing every fix later. A
	// root not probed yet, or whose probe could not run, is not judged: the
	// fix worker probes again before it writes.
	if ps.Preset == placement.SideBySide {
		rec, probed, err := s.StoredProbe(root)
		if err != nil {
			return unread()
		}
		if probed && rec.Error == "" && !rec.Capabilities.KeepBothAllowed() {
			return refuse(409, map[string]any{"error": "preset_not_allowed", "fields": []string{"preset"},
				"message": "side by side is not possible in this library: its filesystem refused both ways to add a file without overwriting (rename without replace and link); choose report only, or check the filesystem again"})
		}
	}
	if ps.MemberDiskReplace && !prev.MemberDiskReplace {
		rec, probed, err := s.StoredProbe(root)
		if err != nil {
			return unread()
		}
		var p *RootProbe
		if probed {
			p = &rec
		}
		if why := memberDiskRefusal(p); why != "" {
			return refuse(409, map[string]any{"error": "member_disk_not_possible", "fields": []string{"member_disk_replace"},
				"message": "replacing through the pool's disk cannot be turned on for this library: " + why})
		}
	}
	// A replace preset needs a probe that allows it, so one the filesystem cannot
	// do is never stored. A root not probed yet is refused too, except while the
	// gate is shut: the preset cannot act then, whatever the filesystem can do.
	if chosen && ps.Preset.IsReplace() {
		rec, probed, err := s.StoredProbe(root)
		if err != nil {
			return unread()
		}
		var p *RootProbe
		if probed {
			p = &rec
		}
		if why := replaceRefusal(p, ps); why != "" && (probed || replaceEnabled()) {
			return refuse(409, map[string]any{"error": "preset_not_allowed", "fields": []string{"preset"},
				"message": "replacing originals is not possible in this library: " + why + "; choose keep both or report only, or check the filesystem again"})
		}
	}
	return ps, nil
}
