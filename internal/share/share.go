// Package share builds the player results a person may share with the
// project: for each of their players, what it did with each kind of file, and
// whether that agrees with the shipped device profile. The person reviews the
// report and posts it themself; the service sends it nowhere.
//
// The report is built by allow-list, never by redacting text: every field is
// a value of a closed vocabulary (vocab.go), a count, a version of a strict
// shape, or a shipped profile id. No title, file name, path, host, address,
// user, device or server id, or any other text from the library or the media
// server reaches it.
//
// Decision: docs/decisions/2026-12-11-share-results-person-sent.md.
package share

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
)

// Schema is the version of the report's shape. A change to a field or a
// vocabulary's meaning makes a new version.
const Schema = 1

// MaxReportBytes is the largest report, as the JSON text a person posts: the
// service makes none larger (Encode) and triage reads none larger
// (ReadReport), so whatever one writes the other takes. A real report is far
// smaller: one row of about 400 bytes per kind of file per player.
const MaxReportBytes = 4 << 20

var errTooLarge = fmt.Errorf("the report is larger than %d MiB", MaxReportBytes>>20)

// Report is one shareable report.
type Report struct {
	Schema  int      `json:"schema"`
	Service string   `json:"service"` // this service's version
	Server  Server   `json:"server"`
	Players []Player `json:"players"`
}

// Server is the media server kind and version.
type Server struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
}

// Player is one kind of player: a shipped profile, an app and its version.
// Two of the person's players alike in all three are one entry.
type Player struct {
	ProfileID  string `json:"profile_id"`
	App        string `json:"app"`
	AppVersion string `json:"app_version"`
	Rows       []Row  `json:"rows"`
}

// Row is one kind of file on one player with one outcome. Count is how many
// files of the person's library had it, not how many playbacks: a file played
// often, or with several subtitle tracks, counts once for each of the person's
// players the entry stands for. A file delivered in two ways is in two rows.
type Row struct {
	Container       string   `json:"container"`
	Video           string   `json:"video"`
	VideoProfile    string   `json:"video_profile"`
	Range           string   `json:"range"`
	DVProfile       string   `json:"dv_profile"`
	Audio           string   `json:"audio"`
	Subtitle        string   `json:"subtitle"`
	Forecast        string   `json:"forecast"`
	ForecastReasons []string `json:"forecast_reasons"`
	HDROutcome      string   `json:"hdr_outcome"`
	Observed        string   `json:"observed"`
	// ObservedReasons are the media server's reasons for a playback that was not
	// direct; empty when it gave none.
	ObservedReasons []string `json:"observed_reasons"`
	Matches         string   `json:"matches"`
	Count           int      `json:"count"`
}

// Input is what a report is built from.
type Input struct {
	ServiceVersion string
	ServerKind     string
	ServerVersion  string
	// Files are the files of the latest library report.
	Files []diagnose.File
	// Forecasts are every stored answer; only those given under the player's
	// current key count.
	Forecasts []diagnose.Forecast
	// CurrentKeys is each player's current forecast key by player id, the
	// file's part empty: the media server's version, the captured profile, the
	// app version and the scenario. A player without one has no current answer.
	CurrentKeys map[string]diagnose.ForecastKey
	// Observations are every stored playback; only those of each player's
	// current app version count.
	Observations []diagnose.Observation
	// Players are the players as the Devices screen shows them; only those
	// confirmed as the person's own, with films opening in the app itself,
	// are reported — the others' playback does not describe their app.
	Players []players.Player
	// Catalogue is the loaded profile catalogue; only shipped ids count.
	Catalogue []diagnose.Profile
}

// Build makes the report. Rows that contradict the shipped profile, or that
// it does not cover, come first, then confirmations.
func Build(in Input) Report {
	rep := Report{Schema: Schema, Service: serviceVersion(in.ServiceVersion),
		Server:  Server{Kind: pickKind(in.ServerKind), Version: serverVersion(in.ServerKind, in.ServerVersion)},
		Players: []Player{}}
	catalogue := map[string]diagnose.Profile{}
	for _, p := range in.Catalogue {
		if slices.Contains(ShippedProfileIDs, p.ID) {
			catalogue[p.ID] = p
		}
	}
	byKey := map[string]*Player{}
	var order []string
	for _, p := range in.Players {
		if p.State != players.StateMine || p.OpensIn != players.OpensInApp {
			continue
		}
		prof, shipped := catalogue[p.ProfileID]
		head := Player{ProfileID: Unknown, App: Other, AppVersion: version(p.ClientVersion)}
		if shipped {
			head.ProfileID = p.ProfileID
		}
		if slices.Contains(KnownApps, p.Client) {
			head.App = p.Client
		}
		var profile *diagnose.Profile
		if shipped {
			profile = &prof
		}
		rows := playerRows(p, profile, in)
		if len(rows) == 0 {
			continue
		}
		k := head.ProfileID + "\x00" + head.App + "\x00" + head.AppVersion
		if byKey[k] == nil {
			h := head
			byKey[k] = &h
			order = append(order, k)
		}
		byKey[k].Rows = append(byKey[k].Rows, rows...)
	}
	for _, k := range order {
		p := byKey[k]
		p.Rows = collapse(p.Rows)
		rep.Players = append(rep.Players, *p)
	}
	sort.SliceStable(rep.Players, func(i, j int) bool {
		a, b := rep.Players[i], rep.Players[j]
		if ra, rb := matchRank(a.Rows[0].Matches), matchRank(b.Rows[0].Matches); ra != rb {
			return ra < rb
		}
		if a.ProfileID != b.ProfileID {
			return a.ProfileID < b.ProfileID
		}
		if a.App != b.App {
			return a.App < b.App
		}
		return a.AppVersion < b.AppVersion
	})
	return rep
}

// Encode is the report as the text a person posts: indented JSON with a final
// newline. It refuses a report larger than MaxReportBytes.
func Encode(rep Report) ([]byte, error) {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return nil, err
	}
	if b = append(b, '\n'); len(b) > MaxReportBytes {
		return nil, errTooLarge
	}
	return b, nil
}

// playerRows is one row per file and outcome on one player, before collapse.
func playerRows(p players.Player, profile *diagnose.Profile, in Input) []Row {
	key, hasKey := in.CurrentKeys[p.ID]
	var rows []Row
	for _, f := range in.Files {
		f = diagnose.NormalizeNames(f)
		var fc diagnose.Forecast
		hasFC := false
		if hasKey {
			fc, hasFC = newestForecast(key, f, in.Forecasts)
		}
		var seen []diagnose.Observation
		for _, o := range in.Observations {
			if o.ItemID == f.ItemID && o.SourceID == f.SourceID && o.ClientVersion == p.ClientVersion &&
				players.ID(o.DeviceID, o.Client) == p.ID {
				seen = append(seen, o)
			}
		}
		if !hasFC && len(seen) == 0 {
			continue
		}
		base := formatOf(f)
		base.Forecast, base.ForecastReasons, base.HDROutcome = Unknown, []string{}, diagnose.HDRUnknown
		base.ObservedReasons = []string{}
		if hasFC {
			base.Forecast = ForecastTranscode
			if fc.DirectPlay {
				base.Forecast = ForecastDirect
			}
			base.ForecastReasons = reasonsOf(fc.Reasons)
			if slices.Contains(hdrValues, fc.HDROutcome) {
				base.HDROutcome = fc.HDROutcome
			}
		}
		verdict := profileVerdict(f, profile)
		if len(seen) == 0 {
			r := base
			r.Observed = None
			r.Matches = matches(verdict, forecastEvidence(fc, hasFC))
			rows = append(rows, r)
			continue
		}
		for _, o := range diagnose.NewestPerMethod(seen) { // a file counts once per method
			r := base
			r.Observed = observedOf(o.Method)
			if r.Observed == ObservedDirectStream || r.Observed == ObservedTranscode {
				r.ObservedReasons = reasonsOf(o.Reasons)
			}
			ev := observedEvidence(r.Observed, o.Reasons)
			if ev == evNone && !unexplained(r) {
				ev = forecastEvidence(fc, hasFC)
			}
			r.Matches = matches(verdict, ev)
			rows = append(rows, r)
		}
	}
	return rows
}

// newestForecast is the newest answer given under the player's current key
// about this very file (same item, source, size and modification time) that
// says something. An answer for an older server version, profile, app version
// or scenario is never used, as in the main report.
func newestForecast(key diagnose.ForecastKey, f diagnose.File, fcs []diagnose.Forecast) (diagnose.Forecast, bool) {
	key.ItemID, key.SourceID, key.FileSize, key.FileMTime = f.ItemID, f.SourceID, f.Size, f.MTime
	var out diagnose.Forecast
	found := false
	for _, fc := range fcs {
		if fc.ForecastKey != key || !(fc.DirectPlay || fc.DirectStream || fc.Transcode) {
			continue
		}
		if !found || fc.Checked.After(out.Checked) {
			out, found = fc, true
		}
	}
	return out, found
}

// formatOf names the file's format in the report's vocabularies.
func formatOf(f diagnose.File) Row {
	r := Row{Container: pick(f.Container, Containers), Video: Unknown, VideoProfile: Unknown, Range: Unknown,
		DVProfile: Unknown, Audio: None, Subtitle: Unknown}
	if v := f.Video; v != nil {
		r.Video = pick(v.Codec, VideoCodecs)
		if v.BitDepth > 0 {
			r.VideoProfile = pick(fmt.Sprintf("%dbit", v.BitDepth), VideoProfiles)
			if r.VideoProfile == Other {
				r.VideoProfile = Unknown
			}
		}
		r.Range = pick(v.Range, Ranges)
		r.DVProfile = None
		if v.DVProfile != 0 {
			r.DVProfile = pick(fmt.Sprint(v.DVProfile), DVProfiles)
		}
	}
	if a, ok := diagnose.JudgedAudio(f); ok {
		r.Audio = pick(a.Codec, AudioCodecs)
	}
	return r
}

func observedOf(method string) string {
	switch {
	case strings.EqualFold(method, "DirectPlay"):
		return ObservedDirectPlay
	case strings.EqualFold(method, "DirectStream"):
		return ObservedDirectStream
	case strings.EqualFold(method, "Transcode"):
		return ObservedTranscode
	}
	return Unknown
}

// What one piece of evidence says of direct play.
type evidence int

const (
	evNone    evidence = iota // nothing usable
	evDirect                  // played (or would play) directly
	evNot                     // did not, for a reason of the file or the player
	evSetting                 // did not, only for something the row's format does not hold
)

// besideTheFile: every reason is a streaming limit or the subtitle track that
// was on, so they say nothing of the file's own picture and sound.
func besideTheFile(reasons []string) bool {
	return len(reasons) > 0 && !slices.ContainsFunc(reasons, func(x string) bool {
		return !diagnose.BitrateReason(x) && x != "SubtitleCodecNotSupported"
	})
}

// unexplained: the playback was converted and the media server did not say why.
// A forecast must not speak for it: the row would then count for or against
// the profile on a playback that says neither.
func unexplained(r Row) bool {
	return (r.Observed == ObservedDirectStream || r.Observed == ObservedTranscode) && len(r.ObservedReasons) == 0
}

func observedEvidence(observed string, reasons []string) evidence {
	switch observed {
	case ObservedDirectPlay:
		return evDirect
	case ObservedDirectStream, ObservedTranscode:
		switch {
		case len(reasons) == 0:
			return evNone // the server did not say why
		case besideTheFile(reasons):
			return evSetting
		}
		return evNot
	}
	return evNone
}

func forecastEvidence(fc diagnose.Forecast, ok bool) evidence {
	switch {
	case !ok:
		return evNone
	case fc.DirectPlay:
		return evDirect
	case besideTheFile(fc.Reasons):
		return evSetting
	}
	return evNot
}

// profileVerdict is what the shipped profile's rules alone say of the file;
// "" when no shipped profile is bound.
func profileVerdict(f diagnose.File, p *diagnose.Profile) diagnose.Verdict {
	if p == nil {
		return ""
	}
	return diagnose.Diagnose(f, *p).Verdict
}

// matches compares the evidence with the profile's verdict. A streaming limit
// or a subtitle track comes first: it says nothing of the file, so nothing of the profile either,
// whether or not the profile covers the file.
func matches(v diagnose.Verdict, ev evidence) string {
	switch {
	case ev == evSetting:
		return MatchNotJudged
	case v == "" || v == diagnose.Unknown:
		return MatchNotInProfile
	case ev == evNone:
		return MatchNotJudged
	}
	plays := v == diagnose.DirectPlay || v == diagnose.Degraded
	if plays == (ev == evDirect) {
		return MatchAgrees
	}
	return MatchContradicts
}

func matchRank(m string) int { return slices.Index(matchValues, m) }

// collapse merges equal rows, adding their counts, and orders them:
// disagreements first, then the larger counts, then by format.
func collapse(rows []Row) []Row {
	by := map[string]int{}
	var out []Row
	for _, r := range rows {
		n := r.Count
		if n == 0 {
			n = 1
		}
		k := rowKey(r)
		if i, ok := by[k]; ok {
			out[i].Count += n
			continue
		}
		r.Count = n
		by[k] = len(out)
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := matchRank(out[i].Matches), matchRank(out[j].Matches); ri != rj {
			return ri < rj
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return rowKey(out[i]) < rowKey(out[j])
	})
	return out
}

func rowKey(r Row) string {
	return strings.Join([]string{r.Container, r.Video, r.VideoProfile, r.Range, r.DVProfile, r.Audio, r.Subtitle,
		r.Forecast, strings.Join(r.ForecastReasons, ","), r.HDROutcome, r.Observed, strings.Join(r.ObservedReasons, ","), r.Matches}, "\x00")
}

func serviceVersion(v string) string {
	v = strings.TrimSpace(v)
	if ServiceVersion(v) {
		return v
	}
	return Unknown
}

func pickKind(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	if slices.Contains(diagnose.ServerKinds, k) {
		return k
	}
	return Unknown
}
