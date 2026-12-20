package diagnose

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// ForecastKey names one forecast: a file (item, media source, size,
// modification time) on one player, asked with one bound device profile, one
// app version, one media server version and one scenario. A change in any
// part makes a new key, so an answer given for an old profile or version, or
// for a file since replaced, is never reused.
type ForecastKey struct {
	ItemID   string `json:"item_id"`
	SourceID string `json:"source_id"`
	// FileSize and FileMTime are the file's size and modification time (Unix
	// seconds) when the question was put. The media server keeps an item's
	// ids when a file is replaced under the same name, so an answer for
	// another size or time is about another file. FileMTime is the service's
	// own stat of the file through the library root (File.MTime), never the
	// media server's; 0 when the file was not reachable, which matches on
	// size alone.
	FileSize           int64  `json:"file_size"`
	FileMTime          int64  `json:"file_mtime"`
	PlayerID           string `json:"player_id"`
	ProfileFingerprint string `json:"profile_fingerprint"`
	ClientVersion      string `json:"client_version"`
	ServerVersion      string `json:"server_version"`
	Scenario           string `json:"scenario"`
}

// Forecast is the media server's own answer to "how would this file play on
// this player", asked without opening a stream.
type Forecast struct {
	ForecastKey
	DirectPlay   bool `json:"direct_play"`
	DirectStream bool `json:"direct_stream"`
	Transcode    bool `json:"transcode"`
	// Reasons are the server's transcode reasons, as it names them.
	Reasons []string `json:"reasons"`
	// VideoCodec is the codec a transcode would produce ("" for direct play).
	VideoCodec string `json:"video_codec"`
	// HDROutcome is one of the HDR* values.
	HDROutcome string    `json:"hdr_outcome"`
	Checked    time.Time `json:"checked"`

	// Player and Reported name the player and say when its device report was
	// bound, for the sentence a report shows. They are not stored.
	Player   string    `json:"-"`
	Reported time.Time `json:"-"`
}

// What a transcode does to a file's high dynamic range.
const (
	HDRKept    = "kept"    // an HEVC/AV1 target with a non-SDR range
	HDRSDR     = "sdr"     // an H.264 target or an SDR range
	HDRUnknown = "unknown" // the answer does not say
	HDRNone    = "n/a"     // direct play: nothing is transcoded
)

// Scenario is the canonical short form of what shaped a forecast answer.
func Scenario(bitrate int64, lan bool) string {
	return fmt.Sprintf("bitrate=%d;lan=%t", bitrate, lan)
}

// Findings a forecast adds.
const (
	FindingForecastPlays     = "forecast_plays"
	FindingForecastNotDirect = "forecast_not_direct"
	FindingForecastConflict  = "forecast_conflict"
)

// ApplyForecasts lets the media server's own answers correct the profile's
// verdict. Give it only answers under the players' current keys, and call it
// before ApplyObservations: what was seen has the last word.
//
//   - the server says the file plays, the verdict says it will not: every
//     action is withdrawn;
//   - both say it will not: the verdict stands on the forecast, and a fix
//     stays only if the server's reasons name the cause it removes (and, for
//     the remux, no other: otherCauses); a fix that does not stay becomes
//     advice, the remux report only;
//   - the server says it will not, the verdict did not: it will not, and only
//     advice is given, because the rules do not explain it;
//   - players under this profile got different answers: nothing is proposed;
//   - an answer that it will not names the subtitle format: the file gets the
//     subtitle_burn_in finding when the rules gave it none (subtitleEvidence).
func ApplyForecasts(results []Result, fc []Forecast) {
	by := forecastsByFile(fc)
	for i := range results {
		r := &results[i]
		list := by[fileKeyOf(r.File)]
		if len(list) == 0 {
			continue
		}
		sort.Slice(list, func(a, b int) bool {
			if !list[a].Checked.Equal(list[b].Checked) {
				return list[a].Checked.After(list[b].Checked)
			}
			return list[a].PlayerID < list[b].PlayerID
		})
		newest := list[0]
		var plays, not []Forecast
		for _, f := range list {
			if f.DirectPlay {
				plays = append(plays, f)
			} else {
				not = append(not, f)
			}
		}
		prov := Provenance{Tier: TierForecast, ProfileID: r.Provenance.ProfileID,
			Source:        "Jellyfin's answer for " + newest.who(),
			ClientVersion: newest.ClientVersion, CheckedOn: dateOf(newest.Checked)}
		switch {
		case len(plays) > 0 && len(not) > 0:
			withdraw(r, Finding{Code: FindingForecastConflict, Remedy: RemedyNone,
				Reason: "Jellyfin says this file plays directly on " + plays[0].who() + " but not on " + not[0].who() +
					" (" + not[0].delivery(r.File) + ")",
				Explain: "Your players differ for this file. Nothing will be changed."})
		case len(plays) > 0 && r.Verdict == NoDirectPlay:
			withdraw(r, Finding{Code: FindingForecastPlays, Remedy: RemedyNone,
				Reason:  "Jellyfin says this file plays directly on " + newest.who(),
				Explain: "The device profile says it should not, so it is probably wrong for this kind of file. Nothing will be changed."})
		case len(plays) > 0 && r.Verdict == Unknown:
			r.Verdict, r.Provenance = DirectPlay, prov
			r.Findings = append([]Finding{{Code: FindingForecastPlays, Remedy: RemedyNone,
				Reason:  "Jellyfin says this file plays directly on " + newest.who(),
				Explain: "The device profile does not know; this answer fills the gap until the file is played."}}, r.Findings...)
		case len(plays) > 0: // direct play or reduced quality: they agree
			r.Provenance = prov
		case r.Verdict == NoDirectPlay:
			r.Provenance = prov
			// An answer that names only a streaming limit says nothing else:
			// Jellyfin stops checking a file once its bitrate is over the
			// limit, so it neither confirms nor contradicts the rules.
			unchecked := !slices.ContainsFunc(not, func(f Forecast) bool { return !BitrateOnly(f.Reasons) })
			for j := range r.Findings {
				f := &r.Findings[j]
				switch {
				case unchecked && (automatic(f.Remedy) || f.Remedy == RemedyAdditive):
					// Nothing confirms the fix yet, and nothing can until the
					// film is played under the limit: it waits as advice.
					f.Remedy, f.Action, f.Explain = RemedyAdvice, "", ExplainWaitsForLimit
				case unchecked || supported(f.Code, not):
				case f.Code == FindingAudioCodec && f.Action == ActionAddAudioTrack:
					// The added track, like the remux, must be the only fix
					// needed: an answer that does not name the audio, or names
					// another reason too, makes it report only (settleAudio).
					f.Remedy, f.Action = RemedyReportOnly, ""
					f.Explain = explainAudioNotNamed
					if other := otherCauses(f.Code, not, nil); len(other) > 0 {
						f.Explain = explainAudioOtherCause("Jellyfin's answer", other)
					}
				case !automatic(f.Remedy):
				case f.Code == FindingContainer:
					// The remux is no advice: a file the copy would not let
					// play directly is reported, as beside another blocker
					// (settleRemux), never offered as "no conversion needed".
					f.Remedy, f.Action = RemedyReportOnly, ""
					f.Explain = explainRemuxNotNamed
					if other := otherCauses(f.Code, not, nil); len(other) > 0 {
						f.Explain = explainRemuxOtherCause("Jellyfin's answer", other)
					}
				default:
					f.Remedy, f.Action = RemedyAdvice, ""
					f.Explain = "Jellyfin gives another reason for not playing this file directly, so this fix may not help. Nothing will be changed."
				}
			}
			// The answer names the subtitle format the rules did not judge
			// (no track is flagged, or the profile does not say).
			subtitleEvidence(r, forecastReasons(not))
			for _, f := range not {
				r.Findings = append(r.Findings, f.finding(r.File, RemedyNone,
					"Jellyfin's own answer; it agrees with the forecast above."))
			}
		default:
			r.rulesVerdict = r.Verdict
			r.Verdict, r.Provenance = NoDirectPlay, prov
			var add []Finding
			for _, f := range not {
				add = append(add, f.finding(r.File, RemedyAdvice,
					"The device profile did not predict this, so no automatic fix is proposed. Another player or audio track may play it directly."))
			}
			r.Findings = append(add, r.Findings...)
			// A subtitle format the answer names is explained by the file's
			// own tracks: the sidecar is offered for it.
			subtitleEvidence(r, forecastReasons(not))
		}
	}
}

// forecastsByFile groups the answers that say something by the file they are
// about. An answer for another size or modification time is about a file
// since replaced under the same name, and never meets the file there now.
func forecastsByFile(fc []Forecast) map[string][]Forecast {
	by := map[string][]Forecast{}
	for _, f := range fc {
		if f.DirectPlay || f.DirectStream || f.Transcode {
			k := forecastFileKey(f.ItemID, f.SourceID, f.FileSize, f.FileMTime)
			by[k] = append(by[k], f)
		}
	}
	return by
}

func forecastFileKey(item, source string, size, mtime int64) string {
	return fmt.Sprintf("%s/%s/%d/%d", item, source, size, mtime)
}

// fileKeyOf is the file part of the forecast keys about f.
func fileKeyOf(f File) string { return forecastFileKey(f.ItemID, f.SourceID, f.Size, f.MTime) }

// ExplainStaticOnly is why a fix only the general rules ask for is not offered.
const ExplainStaticOnly = "Only the general rules say so; Doctor changes a file only when the player itself, or Jellyfin's answer for it, confirms the problem."

// StaticOnly: the result rests on the general rules alone, with neither a
// forecast nor observed playback behind it.
func StaticOnly(r Result) bool {
	return EvidenceRank(r.Provenance.Tier) >= EvidenceRank(TierCapturedProfile)
}

// RequireEvidence turns a fix that only the general rules ask for into advice
// (decision 2026-11-29, point 3). Call it after every other Apply step, and
// Summarize after it.
func RequireEvidence(results []Result) {
	for i := range results {
		if !StaticOnly(results[i]) {
			continue
		}
		for j := range results[i].Findings {
			if f := &results[i].Findings[j]; f.Remedy == RemedyLossless || f.Remedy == RemedyLossy || f.Remedy == RemedyAdditive {
				f.Remedy, f.Action, f.Explain = RemedyAdvice, "", ExplainStaticOnly
			}
		}
	}
}

// ForecastsOn says what the answers about this file say of the fix of a
// finding: plays when one says the file plays directly; supports when one
// that does not names the cause the fix removes. An answer for another size
// or modification time is about another file.
func ForecastsOn(code string, file File, fc []Forecast) (plays, supports bool) {
	var not []Forecast
	for _, f := range forecastsByFile(fc)[fileKeyOf(file)] {
		if f.DirectPlay {
			plays = true
		} else {
			not = append(not, f)
		}
	}
	return plays, supported(code, not)
}

// automatic: the doctor could carry this remedy out itself.
func automatic(remedy string) bool {
	return remedy == RemedyLossless || remedy == RemedyNeedsCheck || remedy == RemedyLossy
}

// causeOf is the media server's transcode reason the fix of a finding
// removes; "" for a finding no fix of this version removes.
func causeOf(code string) string {
	return map[string]string{FindingDVProfile7: "VideoRangeTypeNotSupported", FindingHDRRangeType: "VideoRangeTypeNotSupported",
		FindingContainer: "ContainerNotSupported", FindingAudioCodec: "AudioCodecNotSupported",
		FindingSubtitleBurnIn: causeSubtitle}[code]
}

// supported: some answer names the cause the fix of this finding removes,
// and none names a cause it leaves (otherCauses).
func supported(code string, fc []Forecast) bool {
	cause := causeOf(code)
	if cause == "" || len(otherCauses(code, fc, nil)) > 0 {
		return false
	}
	for _, f := range fc {
		for _, x := range f.Reasons {
			if strings.EqualFold(x, cause) {
				return true
			}
		}
	}
	return false
}

// otherCauses is the one rule for a fix that helps only when it removes the
// one cause — the remux, which changes the file type and nothing else (E2:
// the container must be the file's only stop), and the added audio track
// (E3: the audio must be the file's only stop): the reasons, each once, that
// an answer or a playback that was not direct names besides that cause. The
// copy would still not play directly then. Every other fix gets nil: its
// findings may stand beside others by design. The caller picks the answers
// and the playback that count.
func otherCauses(code string, fc []Forecast, obs []Observation) []string {
	if code != FindingContainer && code != FindingAudioCodec {
		return nil
	}
	var out []string
	add := func(reasons []string) {
		for _, x := range reasons {
			// A streaming limit is a setting, and over it the server checks
			// nothing else: never another cause of the file's.
			if !strings.EqualFold(x, causeOf(code)) && !BitrateReason(x) &&
				!slices.ContainsFunc(out, func(y string) bool { return strings.EqualFold(x, y) }) {
				out = append(out, x)
			}
		}
	}
	for _, f := range fc {
		if !f.DirectPlay {
			add(f.Reasons)
		}
	}
	for _, o := range obs {
		if !o.direct() {
			add(o.Reasons)
			add(streamCauses(code, o))
		}
	}
	return out
}

// Causes a playback's per-stream flags name when the server listed no
// reasons (Plex never lists them), for the added track: the video was
// converted, or the audio was played unchanged — then the audio was not what
// stopped it. The remux keeps its reasons-only rule.
const (
	causeVideoConverted  = "VideoConverted"
	causeAudioNotChanged = "AudioNotConverted"
)

// streamCauses is what a non-direct playback's per-stream flags say besides
// the audio, for an audio_codec finding only, and only when the playback
// lists no reasons of its own (reasons, when given, already say why).
func streamCauses(code string, o Observation) []string {
	if code != FindingAudioCodec || len(o.Reasons) > 0 {
		return nil
	}
	switch {
	case !o.VideoDirect:
		return []string{causeVideoConverted}
	case o.AudioDirect:
		return []string{causeAudioNotChanged}
	}
	return nil
}

// OtherCause says whether the evidence about this file names a cause that
// the fix of this finding leaves in place where that fix must be the only one
// needed (the remux, the added track): an answer for the file (fc, under the
// players' current keys) or a playback of it in obs (the playback a report
// takes) under its own player's newest app version (newestPerPlayer) that was
// not direct and names another reason — for the added track, also by its
// stream flags when it lists no reasons (streamCauses). A newer app on one
// player never hides another player's current playback; an older app version
// of the same player is stale knowledge. Such evidence never supports the
// fix, whatever else does, and it holds with forecasts off too.
func OtherCause(code string, file File, fc []Forecast, obs []Observation) bool {
	var mine []Observation
	for _, o := range obs {
		if o.ItemID == file.ItemID && o.SourceID == file.SourceID {
			mine = append(mine, o)
		}
	}
	return len(otherCauses(code, forecastsByFile(fc)[fileKeyOf(file)],
		newestPerPlayer(mine))) > 0
}

// playerKey groups observations by player: one app on one device. It mirrors
// players.ID (the hash's input, so two observations share a key exactly when
// players.ID gives them the same id); diagnose cannot import players, which
// imports diagnose. Keep the two in step.
func playerKey(deviceID, client string) string { return deviceID + "\x00" + client }

// NewestPerMethod keeps, for each player, file, app version and delivery method
// in obs, only the newest observation, in the order of obs. The store keeps a
// row for every subtitle selection and set of reasons, which only the subtitle
// rule (SubtitleExplained) and the check for playbacks that contradict each
// other need; every other reader counts a film once per method, and goes by
// what the server said last, through this.
func NewestPerMethod(obs []Observation) []Observation {
	type key struct{ player, item, source, version, method string }
	keyOf := func(o Observation) key {
		return key{playerKey(o.DeviceID, o.Client), o.ItemID, o.SourceID, o.ClientVersion, o.Method}
	}
	newest := map[key]int{}
	for i, o := range obs {
		if j, ok := newest[keyOf(o)]; !ok || o.LastSeen.After(obs[j].LastSeen) {
			newest[keyOf(o)] = i
		}
	}
	var out []Observation
	for i, o := range obs {
		if newest[keyOf(o)] == i {
			out = append(out, o)
		}
	}
	return out
}

// newestPerPlayer is, for each player in obs, the observations made with that
// player's own newest app version (newestVersion per player), the newest of
// each delivery method (NewestPerMethod), in the order the players first
// appear. The single-cause rule and the streaming limit read playback this way.
func newestPerPlayer(obs []Observation) []Observation {
	var order []string
	by := map[string][]Observation{}
	for _, o := range obs {
		k := playerKey(o.DeviceID, o.Client)
		if _, ok := by[k]; !ok {
			order = append(order, k)
		}
		by[k] = append(by[k], o)
	}
	var out []Observation
	for _, k := range order {
		out = append(out, NewestPerMethod(newestVersion(by[k]))...)
	}
	return out
}

// eachPlayersNewestVersion is every observation made with its player's own
// newest app version — all of them, unlike newestPerPlayer — in the order the
// players first appear. The subtitle exception reads playback this way, as the
// fix gate does (its currentPlays).
func eachPlayersNewestVersion(obs []Observation) []Observation {
	var order []string
	by := map[string][]Observation{}
	for _, o := range obs {
		k := playerKey(o.DeviceID, o.Client)
		if _, ok := by[k]; !ok {
			order = append(order, k)
		}
		by[k] = append(by[k], o)
	}
	var out []Observation
	for _, k := range order {
		out = append(out, newestVersion(by[k])...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) }) // newest first, as the store gives them
	return out
}

func dateOf(t time.Time) string { return t.UTC().Format("2006-01-02") }

// who names the player and where the answer's knowledge came from.
func (f Forecast) who() string {
	name := f.Player
	if name == "" {
		name = "your player"
	}
	if f.Reported.IsZero() {
		return name + " (its own device report)"
	}
	return name + " (its own device report, " + dateOf(f.Reported) + ")"
}

func (f Forecast) finding(file File, remedy, explain string) Finding {
	return Finding{Code: FindingForecastNotDirect, Remedy: remedy, Explain: explain,
		Reason: "Jellyfin says this file does not play directly on " + f.who() + ": " + f.delivery(file)}
}

// delivery says in plain words why the file is not played directly and what
// the viewer gets instead.
func (f Forecast) delivery(file File) string {
	s := "it gives no reason"
	if len(f.Reasons) > 0 {
		words := make([]string, len(f.Reasons))
		for i, x := range f.Reasons {
			words[i] = plainReason(x)
		}
		s = strings.Join(words, ", ")
	}
	if f.DirectStream {
		return s + "; the video would be repackaged, not converted"
	}
	if !hasHDR(file) {
		return s // there is no HDR to keep
	}
	switch f.HDROutcome {
	case HDRKept:
		s += "; the transcode keeps HDR"
	case HDRSDR:
		s += "; the transcode drops to SDR"
	}
	return s
}

// reasonWords is what Jellyfin's transcode reasons mean to a viewer.
var reasonWords = map[string]string{
	"ContainerNotSupported":        "file type not supported",
	causeVideoConverted:            "the video was converted",
	causeAudioNotChanged:           "the audio was played unchanged",
	"VideoCodecNotSupported":       "video format not supported",
	"AudioCodecNotSupported":       "audio format not supported",
	"SubtitleCodecNotSupported":    "subtitle format not supported",
	"AudioIsExternal":              "audio is in a separate file",
	"SecondaryAudioNotSupported":   "second audio track not supported",
	"VideoProfileNotSupported":     "video profile not supported",
	"VideoLevelNotSupported":       "video level not supported",
	"VideoResolutionNotSupported":  "resolution not supported",
	"VideoBitDepthNotSupported":    "colour depth not supported",
	"VideoFramerateNotSupported":   "frame rate not supported",
	"RefFramesNotSupported":        "too many reference frames",
	"AnamorphicVideoNotSupported":  "anamorphic video not supported",
	"InterlacedVideoNotSupported":  "interlaced video not supported",
	"VideoRangeTypeNotSupported":   "HDR type not supported",
	"VideoCodecTagNotSupported":    "video format tag not supported",
	"AudioChannelsNotSupported":    "too many audio channels",
	"AudioProfileNotSupported":     "audio profile not supported",
	"AudioSampleRateNotSupported":  "audio sample rate not supported",
	"AudioBitDepthNotSupported":    "audio bit depth not supported",
	"ContainerBitrateExceedsLimit": "bitrate above the limit",
	"VideoBitrateNotSupported":     "video bitrate above the limit",
	"AudioBitrateNotSupported":     "audio bitrate above the limit",
	"StreamCountExceedsLimit":      "too many tracks",
	"UnknownVideoStreamInfo":       "video track not recognised",
	"UnknownAudioStreamInfo":       "audio track not recognised",
	"DirectPlayError":              "direct play failed before",
}

// ReasonNames lists the media server reason names this package knows, each
// with its plain words, for callers that map either form back to a code.
func ReasonNames() map[string]string {
	out := make(map[string]string, len(reasonWords))
	for k, v := range reasonWords {
		out[k] = v
	}
	return out
}

// plainReason leaves a reason it does not know as the server names it.
func plainReason(code string) string {
	if w, ok := reasonWords[code]; ok {
		return w
	}
	return code
}
