package diagnose

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/words"
)

// SubtitleSelection is which subtitles a playback had on, as far as the media
// server said.
type SubtitleSelection string

const (
	SelectionUnknown SubtitleSelection = ""      // the server did not say, or what it said fits no track
	SelectionOff     SubtitleSelection = "off"   // subtitles were off
	SelectionTrack   SubtitleSelection = "track" // a track inside the film: Observation.SubtitleIndex
	SelectionFile    SubtitleSelection = "file"  // a separate file beside the film
)

// Observation is the strongest evidence there is: the media server recorded
// how this exact file was delivered to this exact device.
type Observation struct {
	DeviceID      string    `json:"device_id"`
	Device        string    `json:"device"`
	Client        string    `json:"client"`
	ClientVersion string    `json:"client_version"`
	ItemID        string    `json:"item_id"`
	SourceID      string    `json:"source_id"`
	Method        string    `json:"method"` // DirectPlay, DirectStream or Transcode, as the server names them
	VideoDirect   bool      `json:"video_direct"`
	AudioDirect   bool      `json:"audio_direct"`
	Reasons       []string  `json:"reasons,omitempty"` // the server's own transcode reasons
	LastSeen      time.Time `json:"last_seen"`
	// SubtitleIndex is the subtitle track that was on, by its index inside the
	// film (Subtitle.Index); nil when subtitles were off, the track was a
	// separate file, or the server did not say which one it was. Selection
	// tells those apart.
	SubtitleIndex *int `json:"subtitle_index,omitempty"`
	// Selection is what the viewer had on for subtitles. Plex playbacks and
	// those stored before it was kept have SelectionUnknown, also when
	// SubtitleIndex names a track. On a direct playback it decides whether a
	// conversion under the same app version is explained by its ASS/SSA track
	// alone (SubtitleExplained): only a known selection other than that track
	// (another track, a separate file, off) lets it be; SelectionUnknown keeps
	// the contradiction.
	Selection SubtitleSelection `json:"subtitle_selection,omitempty"`
	// UserID is the server's id of the user who was playing. It is kept so a
	// forecast can ask as that user (the device id a session reports need not
	// match the one the server filed the device under), and never shown.
	UserID string `json:"-"`
	// Paused: the session is paused or buffering, as far as the media server
	// says. Position is how far into the file the session is (0 = not told).
	// Both serve only the live canary check, and are not stored.
	Paused   bool          `json:"-"`
	Position time.Duration `json:"-"`
	// CheckIn is when the app itself last reported its playback to the
	// server (Jellyfin and Emby LastPlaybackCheckIn); zero when the server
	// does not say (Plex). Between real reports the server moves Position on
	// by itself, so only a new CheckIn is the app speaking. Live only.
	CheckIn time.Time `json:"-"`
}

// Describes reports whether the profile covers the app an observation came from.
func (p Profile) Describes(o Observation) bool { return has(p.MatchClients, o.Client) }

// SuggestFor is the one profile of the catalogue that covers the app named
// client, or "" when none does or when several do: the same app runs on
// different boxes, and the app's name cannot tell which box this is.
func SuggestFor(client string, catalogue []Profile) string {
	id := ""
	for _, p := range catalogue {
		if !p.Describes(Observation{Client: client}) {
			continue
		}
		if id != "" {
			return ""
		}
		id = p.ID
	}
	return id
}

func (o Observation) direct() bool { return strings.EqualFold(o.Method, "DirectPlay") }

// ApplyObservations lets observed playback override the profile forecast.
//
//   - every observation of the file agrees with the forecast: the verdict
//     stands and is promoted to tier 1;
//   - observations contradict each other or the forecast: the verdict becomes
//     "unknown" and every proposed action is withdrawn — two sources that
//     disagree must never lead to a change on disk;
//   - the one exception to that (SubtitleExplained): the file played directly,
//     and for every playback that was not direct the subtitle format is its
//     sole reason, the track it had on is named and is ASS/SSA inside the film,
//     and every direct playback under each player's newest app version is known to have had
//     another track, a separate file or no subtitles on. The file then gets the
//     subtitle_burn_in finding for the track of the newest such playback and
//     nothing else is proposed. A direct playback whose selection is not known
//     keeps the contradiction;
//   - the forecast said it will not play and it did not: a remux stays only
//     while no playback under its player's newest app version names a reason
//     besides the file type (otherCauses over newestPerPlayer);
//   - a playback that was not direct names the subtitle format: the file gets
//     the subtitle_burn_in finding for the track that was on, or, when that is
//     not known, when it has none yet (observedSubtitle), even where the
//     forecast said it plays.
func ApplyObservations(results []Result, obs []Observation) {
	by := map[string][]Observation{}
	for _, o := range obs {
		k := o.ItemID + "/" + o.SourceID
		by[k] = append(by[k], o)
	}
	for i := range results {
		r := &results[i]
		list := by[r.File.ItemID+"/"+r.File.SourceID]
		if len(list) == 0 {
			continue
		}
		cur := newestVersion(list) // an older app's behaviour is stale knowledge
		// The exception reads each player's newest app version, as the fix
		// gate does (currentPlays), so the report never offers a sidecar the
		// gate would refuse.
		if direct, bySub := SubtitleExplained(r.File, eachPlayersNewestVersion(list)); len(bySub) > 0 && playsButForSubtitle(r, direct, bySub) {
			continue
		}
		newest := cur[0]
		played, failed := 0, 0
		for _, o := range cur {
			if o.direct() {
				played++
			} else {
				failed++
			}
		}
		when := dateOf(newest.LastSeen)
		prov := observedProvenance(newest, r.Provenance.ProfileID)
		forecastPlays := r.Verdict == DirectPlay || r.Verdict == Degraded
		switch {
		case played > 0 && failed > 0:
			withdraw(r, Finding{Code: "observed_conflict", Remedy: RemedyNone,
				Reason:  "this file played directly " + words.Count(played, "time", "") + " and not directly " + words.Count(failed, "time", "") + " on the same app version",
				Explain: "Something outside the file changes the outcome (network speed, a setting, the audio chain). Nothing will be changed until that is understood."})
		case played > 0 && forecastPlays:
			r.Provenance = prov
		case played > 0 && r.rulesVerdict != "":
			// The rules said it plays and only the media server's answer said
			// it would not: what was seen on the device decides.
			r.Verdict, r.Provenance = r.rulesVerdict, prov
			for j := range r.Findings {
				// The subtitle finding here came from the answer too
				// (subtitleEvidence): the rules said the file plays.
				if f := &r.Findings[j]; f.Code == FindingForecastNotDirect || f.Code == FindingSubtitleBurnIn {
					f.Remedy, f.Action = RemedyNone, ""
					f.Explain = "Observed playback outranks this answer: the file was seen playing directly on " + when + "."
				}
			}
			r.Findings = append([]Finding{{Code: "observed_plays_against_answer", Remedy: RemedyNone,
				Reason:  "this file was seen playing directly on " + when + ", although Jellyfin's answer says it would not",
				Explain: "What was seen on the device decides. Nothing will be changed."}}, r.Findings...)
		case played > 0:
			withdraw(r, Finding{Code: "observed_plays_against_forecast", Remedy: RemedyNone,
				Reason:  "this file was seen playing directly on " + when + ", although the device profile says it should not",
				Explain: "The device profile is probably wrong for this kind of file. Nothing will be changed."})
		case forecastPlays || r.Verdict == Unknown:
			f := Finding{Code: "observed_not_direct", Remedy: RemedyNone,
				Reason:  "the server did not deliver this file directly on " + when + " (" + describe(newest) + ")",
				Explain: "The device profile did not predict this. The server's reasons are listed; no fix is proposed until the profile explains them."}
			withdraw(r, f)
			// The server named the subtitle format, and the file's own
			// tracks explain it: the sidecar is offered for that track.
			// What the server said last for each method decides: an older
			// conversion's subtitle reason it no longer gives does not.
			if observedSubtitle(r, NewestPerMethod(cur)) {
				r.Verdict, r.Provenance = NoDirectPlay, prov
				r.Findings[0].Explain = "The device profile did not predict this. The server names the subtitle format; " +
					"the subtitle finding below says what can be done about it, and nothing else is proposed."
			}
		default: // forecast said it will not play, and it did not
			r.Provenance = prov
			for j := range r.Findings {
				// The server named another reason when it was played: the
				// remux or the added track, each of which must be the only
				// fix needed, would not help.
				f := &r.Findings[j]
				// Each player is read by its own newest app version here,
				// as OtherCause reads it when the fix is asked for.
				if other := otherCauses(f.Code, nil, newestPerPlayer(list)); len(other) > 0 &&
					(f.Action == ActionRemuxContainer || f.Action == ActionAddAudioTrack) {
					f.Remedy, f.Action = RemedyReportOnly, ""
					f.Explain = explainOtherCause(f.Code, "Observed playback", other)
				}
			}
			observedSubtitle(r, NewestPerMethod(cur))
			r.Findings = append(r.Findings, Finding{Code: "observed_not_direct", Remedy: RemedyNone,
				Reason:  "confirmed on " + when + ": " + describe(newest),
				Explain: "Observed on the device itself; this agrees with the forecast above."})
		}
	}
}

// observedProvenance is the provenance of a verdict that rests on playback o.
func observedProvenance(o Observation, profileID string) Provenance {
	who := strings.TrimSpace(o.Device + " · " + o.Client + " " + o.ClientVersion)
	return Provenance{Tier: TierObservedThisFile, ProfileID: profileID, Verified: true,
		Source: "observed playback on " + who, ClientVersion: o.ClientVersion, CheckedOn: dateOf(o.LastSeen)}
}

// playsButForSubtitle settles r when SubtitleExplained split its playbacks
// (both lists newest first): direct ones, and bySub, converted for the
// subtitle track they had on. The verdict rests on the newest conversion, the
// playback that named the track. What the rules or an answer proposed besides
// is withdrawn: the film itself was seen playing directly. It reports false,
// and leaves r alone, when the track does not resolve.
func playsButForSubtitle(r *Result, direct, bySub []Observation) bool {
	conv := bySub[0]
	t, ok := playedSubtitle(r.File, bySub[:1])
	if !ok {
		return false
	}
	withdraw(r, Finding{Code: "observed_direct_but_subtitle", Remedy: RemedyNone,
		Reason: fmt.Sprintf("this file was seen playing directly on %s, but not with the subtitle track (%s, track %d of the file) "+
			"that was on when it was converted on %s", dateOf(direct[0].LastSeen), describeSubtitle(t), t.Index, dateOf(conv.LastSeen)),
		Explain: "The film plays directly on the device; the latest conversion seen was for that subtitle track, and the fix offered is for it. " +
			"The subtitle finding below says what can be done about it, and nothing else is proposed."})
	observedSubtitle(r, bySub[:1])
	r.Verdict, r.Provenance = NoDirectPlay, observedProvenance(conv, r.Provenance.ProfileID)
	return true
}

func describe(o Observation) string {
	s := o.Method
	if len(o.Reasons) > 0 {
		s += ": " + strings.Join(o.Reasons, ", ")
	}
	switch {
	case o.direct():
	case o.VideoDirect && o.AudioDirect:
		s += "; video and audio untouched, only repackaged"
	case o.VideoDirect:
		s += "; video untouched, audio converted"
	default:
		s += "; video converted"
	}
	return s
}

// withdraw turns a result into "unknown": the evidence goes first, the
// forecast findings stay visible for the reader, and no action survives.
func withdraw(r *Result, evidence Finding) {
	r.Verdict = Unknown
	for i := range r.Findings {
		r.Findings[i].Action = ""
		r.Findings[i].Remedy = RemedyNone
	}
	r.Findings = append([]Finding{evidence}, r.Findings...)
}

// Summarize counts results and puts the files that need attention first.
func Summarize(out []Result) Summary {
	s := Summary{ByVerdict: map[string]int{}, ByFinding: map[string]int{}, ByRemedy: map[string]int{}, Bytes: map[string]int64{}}
	for _, r := range out {
		s.Files++
		s.ByVerdict[string(r.Verdict)]++
		s.Bytes[string(r.Verdict)] += r.File.Size
		for _, fd := range r.Findings {
			s.ByFinding[fd.Code]++
			s.ByRemedy[fd.Remedy]++
		}
	}
	rank := map[Verdict]int{NoDirectPlay: 0, Unknown: 1, Degraded: 2, DirectPlay: 3}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Verdict] != rank[out[j].Verdict] {
			return rank[out[i].Verdict] < rank[out[j].Verdict]
		}
		return out[i].File.Title < out[j].File.Title
	})
	return s
}
