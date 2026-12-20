package server

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/grouping"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// The copy check (decision 2026-11-29, item 4): before a copy is made, would
// the player take the format it will have; after it is listed, does the media
// server answer worse for it than for its original. Both only read. Neither
// puts a question to the media server.

// RefuseCopyFormat: a player that is ready for a forecast does not take the
// HDR format the copy would have.
const RefuseCopyFormat = "copy_format_not_supported"

// isAbout: the profile a report was made for describes this player.
func (t forecastTarget) isAbout(prof diagnose.Profile) bool { return playerIsAbout(t.player, prof) }

// playerIsAbout: the profile a report was made for describes this player.
func playerIsAbout(p players.Player, prof diagnose.Profile) bool {
	if p.ProfileID != "" {
		return p.ProfileID == prof.ID
	}
	return prof.Describes(diagnose.Observation{Client: p.Client})
}

func (t forecastTarget) name() string {
	if t.player.Device != "" {
		return t.player.Device
	}
	return t.player.Client
}

// plannedRange is the range type of the copy the fix makes, in Jellyfin's
// words. A profile 7 file becomes profile 8.1: the HDR10 base stays, the
// enhancement layer goes. A plain HDR10+ file becomes HDR10.
func plannedRange(f diagnose.File) string {
	switch {
	case f.Video != nil && f.Video.DVProfile == 0 && strings.EqualFold(f.Video.Range, "HDR10Plus"):
		return "HDR10"
	case f.Video != nil && strings.EqualFold(f.Video.Range, "DOVIWithELHDR10Plus"):
		return "DOVIWithHDR10Plus"
	}
	return "DOVIWithHDR10"
}

// listNames says whether a list of a device profile ("a,b", "-a,b" for all
// but these, "" for any) names one of the names.
func listNames(list string, names ...string) bool {
	if list == "" {
		return true
	}
	rest, except := strings.CutPrefix(list, "-")
	for _, x := range strings.Split(rest, ",") {
		for _, n := range names {
			if strings.EqualFold(strings.TrimSpace(x), n) {
				return !except
			}
		}
	}
	return except
}

// takesRange says whether a device report lets an HEVC file in Matroska with
// this range type play directly. A report that does not limit the range types,
// or limits them only under a condition, does not say no.
func takesRange(profile json.RawMessage, rangeType string) bool {
	var p struct {
		CodecProfiles []struct {
			Type, Codec, Container string
			ApplyConditions        []json.RawMessage
			Conditions             []struct{ Condition, Property, Value string }
		}
	}
	if json.Unmarshal(profile, &p) != nil {
		return true
	}
	for _, c := range p.CodecProfiles {
		if !strings.EqualFold(c.Type, "Video") || len(c.ApplyConditions) > 0 ||
			!listNames(c.Codec, "hevc", "h265") || !listNames(c.Container, "mkv") {
			continue
		}
		for _, k := range c.Conditions {
			if !strings.EqualFold(k.Property, "VideoRangeType") {
				continue
			}
			listed := slices.ContainsFunc(strings.Split(k.Value, "|"), func(v string) bool {
				return strings.EqualFold(strings.TrimSpace(v), rangeType)
			})
			switch strings.ToLower(k.Condition) {
			case "equals", "equalsany":
				if !listed {
					return false
				}
			case "notequals":
				if listed {
					return false
				}
			}
		}
	}
	return true
}

// copyTargets is every ready player the report's profile is about; none with
// forecasts off.
func (s *Server) copyTargets(prof diagnose.Profile) ([]forecastTarget, error) {
	if !s.forecastsApply() {
		return nil, nil
	}
	_, serverURL, _, _ := s.cfg.Media.snapshot()
	all, err := s.forecastTargets("", serverURL)
	return slices.DeleteFunc(all, func(t forecastTarget) bool { return !t.isAbout(prof) }), err
}

// copyFormatProblem is why a copy of this file is not made, "" when every
// player takes the format it would have.
func copyFormatProblem(f diagnose.File, targets []forecastTarget) string {
	return copyFormatProblemFor(f, "", targets)
}

// copyFormatProblemFor is copyFormatProblem for the copy remedy makes. A
// remux, and a copy with an added audio track, copy the video unchanged, so
// the copy keeps the original's own range type; one the media server did not
// name is not checked.
func copyFormatProblemFor(f diagnose.File, remedy string, targets []forecastTarget) string {
	if remedy == fixqueue.RemedySRTSidecar {
		// No copy of the film is made: a subtitle file sits beside it.
		return ""
	}
	if remedy == fixqueue.RemedyRemuxToMKV || remedy == fixqueue.RemedyAddEAC3Track {
		if f.Video == nil || f.Video.Range == "" {
			return ""
		}
		for _, t := range targets {
			if !takesRange(t.profile, f.Video.Range) {
				return "the copy keeps this file's HDR type (" + f.Video.Range + "), and " + t.name() +
					" says it does not play that in Matroska directly (its own device report, " +
					t.reported.UTC().Format("2006-01-02") + "); a copy would not help"
			}
		}
		return ""
	}
	planned := plannedRange(f)
	for _, t := range targets {
		if !takesRange(t.profile, planned) {
			return "the copy would be " + rangeWords(planned) + ", and " + t.name() +
				" says it does not play that directly (its own device report, " +
				t.reported.UTC().Format("2006-01-02") + "); a copy would not help"
		}
	}
	return ""
}

func rangeWords(rangeType string) string {
	switch rangeType {
	case "DOVIWithHDR10Plus":
		return "Dolby Vision profile 8.1 with HDR10+"
	case "HDR10":
		return "HDR10"
	}
	return "Dolby Vision profile 8.1 with HDR10"
}

// Regression marks a finished fix whose copy the media server plays worse
// than the original on one player. Nothing is undone because of it.
type Regression struct {
	PlayerID string    `json:"player_id"`
	Player   string    `json:"player"`
	Reason   string    `json:"reason"`
	Checked  time.Time `json:"checked"`
}

// fixView is a fix record as the API shows it.
type fixView struct {
	fixqueue.Record
	Regression *Regression `json:"regression,omitempty"`
	// Tile and DefaultVersion are what the latest library scan shows for a
	// finished side-by-side copy; empty for any other fix, and for an SRT
	// sidecar once a listing shows it.
	Tile           string `json:"tile,omitempty"`
	DefaultVersion string `json:"default_version,omitempty"`
	// TileNote says in plain words that the scan decided against the
	// forecast made when the fix was asked for, or, when the scan listed the
	// copy as a title of its own and the forecast (separate or uncertain)
	// carried naming advice, how the files would have to be named to group.
	TileNote string `json:"tile_note,omitempty"`
	// PurgeAt is when the retention purge may remove an undone fix's copy
	// (a person still starts the run); absent while a person has to look at
	// the copy, or once it is gone.
	PurgeAt time.Time `json:"purge_at,omitzero"`
	// PoolPendingSince, for a replace on a mergerfs pool's disk or its undo, is
	// since when the pool was not yet seen to serve the file now at the film's
	// name: a player may still get the old one. Absent once it was seen.
	PoolPendingSince time.Time `json:"pool_pending_since,omitzero"`
	// Undoable says whether an undo of the fix can run (fixqueue.Undoable, while
	// fixes are not switched off): the web page offers it only then.
	Undoable bool `json:"undoable"`
}

// After-scan tile states; together and separate are grouping's.
const (
	TileNotScanned = "not_scanned" // the latest report does not list the copy yet
	DefaultUnknown = "unknown"     // the order of the versions does not say
)

// listedFile is where the newest stored report lists one file.
type listedFile struct {
	itemID, sourceID string
	order            int
	size             int64 // as the media server gives it; 0 = not given
	// srts are the SRT files beside it the media server lists among its
	// subtitles (an SRT sidecar's test waits for its own: listsSidecar).
	srts []listedSRT
}

// listed is the newest stored report by path and by item.
type listed struct {
	byPath map[string]listedFile
	byItem map[string][]listedFile
	// at is when the listing was made: the stored report's time, or when the
	// media server's own listing was read.
	at time.Time
}

// listing holds the newest stored report's listing, read once per report,
// and the media server's own listing as the test watcher last read it (and
// when), for test copies no stored report lists yet and held copies none
// describes.
type listing struct {
	mu       sync.Mutex
	reportID string
	files    listed
	liveAt   time.Time
	live     listed

	before srtBaseline // has its own lock
}

func (s *Server) listedSources() (listed, error) {
	l := &s.listing
	l.mu.Lock()
	defer l.mu.Unlock()
	rows, err := s.cfg.Reports.Reports(1)
	if err != nil || len(rows) == 0 {
		return listed{}, err
	}
	if rows[0].ID == l.reportID {
		return l.files, nil
	}
	rep, err := s.cfg.Reports.Report(rows[0].ID)
	if err != nil || rep == nil {
		return listed{}, err
	}
	l.reportID, l.files = rep.ID, reportListing(rep, rows[0].CreatedAt)
	return l.files, nil
}

// reportListing is a stored report's listing, by path and by item.
func reportListing(rep *Report, at time.Time) listed {
	m := listed{byPath: map[string]listedFile{}, byItem: map[string][]listedFile{}, at: at}
	for _, r := range rep.Results {
		if r.File.Path == "" || r.File.SourceID == "" {
			continue
		}
		f := listedFile{itemID: r.File.ItemID, sourceID: r.File.SourceID, order: r.File.SourceOrder, size: r.File.Size,
			srts: externalSRTs(r.File.Subtitles)}
		m.byPath[r.File.Path] = f
		if f.itemID != "" {
			m.byItem[f.itemID] = append(m.byItem[f.itemID], f)
		}
	}
	return m
}

// firstSource is the source the media server lists first for an item, ""
// when the listing does not tell (a report from before the order was kept
// gives every source the same place).
func (l listed) firstSource(itemID string) string {
	first, ties := "", 0
	least := -1
	for _, f := range l.byItem[itemID] {
		switch {
		case least < 0 || f.order < least:
			first, least, ties = f.sourceID, f.order, 1
		case f.order == least:
			ties++
		}
	}
	if ties != 1 {
		return ""
	}
	return first
}

// afterScan is the tile and default version the latest scan shows for a
// finished copy, and a note when the forecast said otherwise, or, when it
// listed the copy as a title of its own and the forecast (separate or
// uncertain) carried naming advice, that advice (grouping.Forecast.TileAdvice) if it had any. All empty when
// the record has no copy.
func afterScan(x fixqueue.Record, l listed) (tile, def, note string) {
	path := copyPath(x)
	if path == "" || path == x.ServerPath {
		return "", "", ""
	}
	c, ok := l.byPath[path]
	if !ok || c.sourceID == x.SourceID {
		return TileNotScanned, "", ""
	}
	item := x.ItemID
	if o, ok := l.byPath[x.ServerPath]; ok && o.itemID != "" {
		item = o.itemID
	}
	if item == "" || c.itemID == "" {
		return "", "", ""
	}
	tile = grouping.Separate
	if c.itemID == item {
		tile = grouping.Together
	}
	switch l.firstSource(item) {
	case x.SourceID:
		def = grouping.Original
	case c.sourceID:
		def = grouping.Copy
	default:
		def = DefaultUnknown
	}
	if tile == grouping.Separate && x.Grouping != nil && x.Grouping.Tile == grouping.Together {
		note = "The forecast said the copy would join the original's title (" +
			strings.TrimSuffix(x.Grouping.TileReason, ".") +
			"); the library scan listed it as a title of its own, and the scan decides."
	} else if tile == grouping.Separate && x.Grouping != nil && x.Grouping.TileAdvice != "" {
		// The forecast named the file names that keep the copy apart, and
		// the scan agrees: say how the files would group (advice only).
		note = "The library scan listed the copy as a title of its own. " + x.Grouping.TileAdvice
	}
	return tile, def, note
}

// copyPath is where the media server lists the copy of a finished fix: in the
// original's folder, under the copy's own name.
func copyPath(x fixqueue.Record) string {
	if x.State != fixqueue.StateDone || x.Result == nil || x.Result.Sibling == "" {
		return ""
	}
	base := x.Result.Sibling[strings.LastIndexAny(x.Result.Sibling, `/\`)+1:]
	return x.ServerPath[:strings.LastIndexAny(x.ServerPath, `/\`)+1] + base
}

// poolPending is, by publication job, since when the pool was not yet seen to
// serve what a replace on its disk, or the undo of one, left at the film's
// name. The journal is read only when a fix ran on a pool's disk.
func (s *Server) poolPending(recs []fixqueue.Record) (map[string]time.Time, error) {
	if s.cfg.Journal == nil || !slices.ContainsFunc(recs, func(r fixqueue.Record) bool { return r.Result != nil && r.Result.Disk != "" }) {
		return nil, nil
	}
	jobs, err := s.cfg.Journal.Jobs(math.MaxInt32, "")
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, j := range fixqueue.OpenVisibility(jobs) {
		job := j.JobID
		if j.Undoes != "" {
			job = j.Undoes
		}
		if j.Member.PendingSince.After(out[job]) {
			out[job] = j.Member.PendingSince // the undo's, when both are open
		}
	}
	return out, nil
}

// fixViews adds what the latest scan shows of each copy, and the regression
// marks, to the fix records.
func (s *Server) fixViews(recs []fixqueue.Record) ([]fixView, error) {
	out := make([]fixView, len(recs))
	copies, undone, off := false, false, s.undoOff()
	for i, x := range recs {
		out[i].Record = x
		// A record stored before canary states were kept shows its state too.
		out[i].CanaryState = x.CanaryStatus()
		out[i].Complaints = s.shownComplaints(x)
		out[i].Undoable = !off && fixqueue.Undoable(x)
		copies = copies || copyPath(x) != ""
		undone = undone || x.State == fixqueue.StateUndone
	}
	if undone {
		dates, err := s.cfg.Fixes.PurgeDates()
		if err != nil {
			return nil, err
		}
		for i := range out {
			if out[i].State == fixqueue.StateUndone {
				out[i].PurgeAt = dates[out[i].ID]
			}
		}
	}
	pending, err := s.poolPending(recs)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].PoolPendingSince = pending[out[i].JobID()]
	}
	if !copies {
		return out, nil
	}
	files, err := s.listedSources()
	if err != nil {
		return nil, err
	}
	resolved := s.rescanned(recs, files)
	for i := range out { // no report yet: every copy is not scanned
		out[i].Record = resolved[i]
		out[i].CanaryState = resolved[i].CanaryStatus()
		out[i].Complaints = s.shownComplaints(resolved[i])
		if sidecarTest(resolved[i]) && s.copySource(files, resolved[i]) != "" {
			// Listed with the film, by the rule that opens its test. An SRT
			// file is no title or version, so it has no tile.
			continue
		}
		out[i].Tile, out[i].DefaultVersion, out[i].TileNote = afterScan(out[i].Record, files)
	}
	if !s.forecastsApply() {
		return out, nil
	}
	_, serverURL, _, _ := s.cfg.Media.snapshot()
	targets, err := s.forecastTargets("", serverURL)
	if err != nil || len(targets) == 0 || len(files.byPath) == 0 {
		return out, err
	}
	all, err := s.cfg.Forecasts.Forecasts()
	if err != nil {
		return nil, err
	}
	bySource := map[string][]diagnose.Forecast{}
	for _, f := range all {
		bySource[f.SourceID] = append(bySource[f.SourceID], f)
	}
	var obs []diagnose.Observation
	if s.cfg.Observed != nil {
		if obs, err = s.cfg.Observed.Observations(); err != nil {
			return nil, err
		}
	}
	for i := range out {
		x := out[i].Record
		path := copyPath(x)
		if path == "" || path == x.ServerPath {
			continue
		}
		src := files.byPath[path].sourceID
		if src == "" || src == x.SourceID {
			continue
		}
		orig, copied := fileHistory(x, src)
		for _, t := range targets {
			if out[i].Regression = regression(t, orig, copied, orig.forecasts(bySource), copied.forecasts(bySource), obs); out[i].Regression != nil {
				if s.cfg.Plans != nil && x.State == fixqueue.StateDone {
					// The mark asks the owner once whether to undo the copy.
					s.cfg.Plans.RegressionSeen(x, out[i].Regression.Reason)
				}
				break
			}
		}
	}
	return out, nil
}

// regression compares the newest answer for the copy on this player with what
// is known of the original there. The copy seen playing directly there, under
// the app version in use, is no regression whatever the answer says.
func regression(t forecastTarget, original, copySource sourceIDs, orig, copied []diagnose.Forecast, obs []diagnose.Observation) *Regression {
	if observedDirectOn(t.player.ID, copySource, t.key.ClientVersion, obs) {
		return nil
	}
	var c, o *diagnose.Forecast
	for i := range copied {
		if f := &copied[i]; t.speaks(*f) && (c == nil || f.Checked.After(c.Checked)) {
			c = f
		}
	}
	if c == nil {
		return nil
	}
	for i := range orig {
		// Answers of two server versions do not compare.
		if f := &orig[i]; t.speaks(*f) && f.ServerVersion == c.ServerVersion && (o == nil || f.Checked.After(o.Checked)) {
			o = f
		}
	}
	var why string
	switch {
	case c.Transcode && o != nil && o.DirectPlay:
		why = "Jellyfin would transcode the copy on " + t.name() + ", and it plays the original directly there"
	case c.Transcode && observedDirect(t.player.ID, original, obs):
		why = "Jellyfin would transcode the copy on " + t.name() + ", and the original was seen playing directly there"
	case o != nil && c.HDROutcome == diagnose.HDRSDR && o.HDROutcome == diagnose.HDRKept:
		why = "the copy would drop to SDR on " + t.name() + ", and the original keeps HDR there"
	default:
		return nil
	}
	return &Regression{PlayerID: t.player.ID, Player: t.name(), Reason: why, Checked: c.Checked}
}

// speaks: the answer is about this player with its current device report, app
// version and scenario.
func (t forecastTarget) speaks(f diagnose.Forecast) bool {
	k := fileless(f.ForecastKey)
	k.ServerVersion = t.key.ServerVersion
	return k == t.key
}

// observedDirect: the newest playback of the file on this player was direct.
func observedDirect(playerID string, ids sourceIDs, obs []diagnose.Observation) bool {
	return observedDirectOn(playerID, ids, "", obs)
}

// observedDirectOn: the newest playback of the file on this player, under
// this app version ("" = any), was direct. A playback counts under the
// source id the file had when it was seen.
func observedDirectOn(playerID string, ids sourceIDs, version string, obs []diagnose.Observation) bool {
	var newest diagnose.Observation
	for _, o := range obs {
		if ids.had(o.SourceID, o.LastSeen) && players.ID(o.DeviceID, o.Client) == playerID && (version == "" || o.ClientVersion == version) &&
			o.LastSeen.After(newest.LastSeen) {
			newest = o
		}
	}
	return strings.EqualFold(newest.Method, "DirectPlay")
}

// IDsChangedRoute names, in the audit journal, the server's own record that
// a rescan gave a fixed film new ids.
const IDsChangedRoute = "ids changed after a rescan"

// idKeeper stores the ids a newer scan lists a fix's files under
// (*fixqueue.Worker); with a fix worker that lacks it the stored ids stay,
// and the views read the listed ones all the same.
type idKeeper interface {
	NewIDs(id string, was, now fixqueue.FileIDs) (fixqueue.Record, bool, error)
}

var _ idKeeper = (*fixqueue.Worker)(nil)

// besideCopy: the fix published a copy that sits beside its original under
// a name of its own (not one that took the original's place).
func besideCopy(x fixqueue.Record) bool {
	p := copyPath(x)
	return p != "" && p != x.ServerPath
}

// listedIDs is the ids the newest scan lists a finished copy and its
// original under, found by their paths; a path the scan does not list keeps
// the stored ids.
func listedIDs(x fixqueue.Record, l listed) fixqueue.FileIDs {
	ids := x.IDs()
	if o, ok := l.byPath[x.ServerPath]; ok {
		ids.SourceID = o.sourceID
		if o.itemID != "" {
			ids.ItemID = o.itemID
		}
	}
	if c, ok := l.byPath[copyPath(x)]; ok && c.sourceID != ids.SourceID {
		ids.CopySourceID = c.sourceID
	}
	return ids
}

// rescanned gives every copy kept beside its original the ids the newest
// scan lists it and its original under, by path, before anything compares
// ids: a full rescan or a server upgrade may renumber them. A change is
// stored in the fix record once (the replaced ids kept in its PastIDs) with
// an audit row, so later views and undo agree (the duplicate check at
// enqueue reads the stored ids, so it agrees once a view has stored them). Other
// fixes, and every fix whose paths no scan lists, keep their ids.
func (s *Server) rescanned(recs []fixqueue.Record, l listed) []fixqueue.Record {
	out := slices.Clone(recs)
	keeper, _ := s.cfg.Fixes.(idKeeper)
	for i, x := range out {
		if !besideCopy(x) {
			continue
		}
		was, now := x.IDs(), listedIDs(x, l)
		if now == was {
			continue
		}
		if keeper != nil {
			rec, changed, err := keeper.NewIDs(x.ID, was, now)
			if err == nil {
				out[i].ItemID, out[i].SourceID, out[i].CopySourceID, out[i].PastIDs = rec.ItemID, rec.SourceID, rec.CopySourceID, rec.PastIDs
				if changed {
					s.auditIDsChanged(x.ID, was, now)
				}
				if out[i].IDs() == now {
					continue
				}
			} else {
				s.logf("fixes: the new ids of fix %s were not stored: %v", x.ID, err)
			}
		}
		// Not stored (no keeper, an error, or a change that got there
		// first): this view still reads the listed ids.
		if fixqueue.Renumbered(out[i].IDs(), now) {
			out[i].PastIDs = append(slices.Clone(out[i].PastIDs), fixqueue.PastIDs{FileIDs: out[i].IDs(), Until: s.now()})
		}
		out[i].ItemID, out[i].SourceID, out[i].CopySourceID = now.ItemID, now.SourceID, now.CopySourceID
	}
	return out
}

// auditIDsChanged keeps one audit row, as the server's own act, for a fix
// whose ids a rescan changed.
func (s *Server) auditIDsChanged(fixID string, was, now fixqueue.FileIDs) {
	if s.cfg.Audit == nil {
		return
	}
	row := store.AuditRow{At: s.now(), TokenName: "library scan", Role: plans.RoleServer, Method: "SERVER",
		Route: IDsChangedRoute, Target: fixID, Outcome: store.AuditOK, Status: 200, Code: "ids_changed",
		Fields: store.AuditText(fixqueue.IDsChangeText(was, now), 500)}
	if _, err := s.cfg.Audit.AppendAudit(row); err != nil {
		s.logf("fixes: the audit row for the new ids of fix %s was not kept: %v", fixID, err)
	}
}

// idSpan is a source id a file had, and the last moment it had it (zero:
// it has it now).
type idSpan struct {
	id    string
	until time.Time
}

// sourceIDs is every source id one file had.
type sourceIDs []idSpan

// had: the file had this source id at this moment.
func (ids sourceIDs) had(id string, at time.Time) bool {
	for _, s := range ids {
		if s.id != "" && s.id == id && (s.until.IsZero() || !at.After(s.until)) {
			return true
		}
	}
	return false
}

// forecasts is the media server's answers about the file, each under the
// source id the file had when it was asked.
func (ids sourceIDs) forecasts(by map[string][]diagnose.Forecast) []diagnose.Forecast {
	var out []diagnose.Forecast
	seen := map[string]bool{}
	for _, s := range ids {
		if seen[s.id] {
			continue
		}
		seen[s.id] = true
		for _, f := range by[s.id] {
			if ids.had(f.SourceID, f.Checked) {
				out = append(out, f)
			}
		}
	}
	return out
}

// fileHistory is the source ids a fix's original and its copy (listed now
// under copySource) had: the current ones, and those a rescan replaced.
func fileHistory(x fixqueue.Record, copySource string) (orig, copied sourceIDs) {
	orig = sourceIDs{{id: x.SourceID}}
	copied = sourceIDs{{id: copySource}}
	for _, p := range x.PastIDs {
		if p.SourceID != x.SourceID {
			orig = append(orig, idSpan{p.SourceID, p.Until})
		}
		if p.CopySourceID != copySource {
			copied = append(copied, idSpan{p.CopySourceID, p.Until})
		}
	}
	return orig, copied
}
