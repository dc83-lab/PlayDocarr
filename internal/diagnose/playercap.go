package diagnose

import (
	"slices"
	"strings"
)

// FindingPlayerBitrateCap: the media server transcodes the file because its
// bitrate is over a streaming limit (ContainerBitrateExceedsLimit). That limit
// is a setting — the player app's maximum streaming bitrate, or, away from
// home, the server's internet streaming limit — not the file, so the remedy
// is advice. Jellyfin checks nothing else about a file once its bitrate is
// over the limit, so the cap never clears the file of what the rules found.
const FindingPlayerBitrateCap = "player_bitrate_cap"

// bitrateReasons are the media server's reasons that name a streaming limit.
// VideoBitrateNotSupported and AudioBitrateNotSupported are not among them:
// those are decoder limits the device profile declares, a property of the
// device, which the rules read like any other.
var bitrateReasons = []string{"ContainerBitrateExceedsLimit"}

// BitrateReason reports whether a media server reason is a streaming limit.
func BitrateReason(reason string) bool {
	return slices.ContainsFunc(bitrateReasons, func(b string) bool { return strings.EqualFold(b, reason) })
}

// BitrateOnly reports whether reasons name something and every one of them
// is a streaming limit.
func BitrateOnly(reasons []string) bool {
	return len(reasons) > 0 && !slices.ContainsFunc(reasons, func(x string) bool { return !BitrateReason(x) })
}

// ExplainWaitsForLimit is why a fix waits when the only answers name the
// streaming limit (forecasts on): over the limit Jellyfin checks nothing else,
// so nothing confirms the fix until the film is played with the limit raised.
const ExplainWaitsForLimit = "Jellyfin stopped at the streaming limit and checked nothing else, so whether this needs a fix is not known yet. " +
	"Raise the limit, play the film again, and the next report will say; nothing will be changed until then."

// HasFix reports whether a result offers a fix the doctor can carry out.
func HasFix(r Result) bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool {
		return f.Action != "" && (automatic(f.Remedy) || f.Remedy == RemedyAdditive)
	})
}

// ExplainBitrateCap is the advice of a player_bitrate_cap finding. setting is
// where the app keeps its maximum bitrate, as the device profile names it;
// "" when the profile does not know. blocked: the rules found something else
// that stops direct play too.
func ExplainBitrateCap(setting string, blocked bool) string {
	app := "the player app's maximum streaming bitrate"
	if setting != "" {
		app += " (" + setting + ")"
	}
	msg := "The media server transcodes this file because its bitrate is over a streaming limit: " + app +
		", or, for connections from outside the home, the server's internet streaming limit (for the user or the whole server). " +
		"Raise the one that applies, or set it to maximum or auto, then play the file again."
	if blocked {
		return msg + " Where the bitrate is over the limit the server checks nothing else, so the other findings for this file are " +
			"listed as found, each with its own advice or fix."
	}
	return msg + " Nothing else was found in the file itself; nothing will be changed."
}

// ApplyPlayerSettings reads the streaming limit out of the evidence for each
// file: each player's playback under its own newest app version when there is
// any, else the media server's answers (fc, under the players' current keys)
// — the evidence the report's verdict rests on. When none of it was direct
// and it names a streaming limit, the file gets a player_bitrate_cap advice
// finding: first when the rules found nothing that stops direct play, after
// the rules' own findings otherwise, which keep their remedies (the server
// stops checking at the limit, so it cannot clear them). setting is where the
// app keeps its maximum bitrate, "" when unknown. Call it after
// ApplyObservations and ApplyAnalyses, before RequireEvidence.
func ApplyPlayerSettings(results []Result, fc []Forecast, obs []Observation, setting string) {
	byFC, byObs := forecastsByFile(fc), map[string][]Observation{}
	for _, o := range obs {
		k := o.ItemID + "/" + o.SourceID
		byObs[k] = append(byObs[k], o)
	}
	for i := range results {
		r := &results[i]
		direct, reasons := deciding(byFC[fileKeyOf(r.File)], byObs[r.File.ItemID+"/"+r.File.SourceID])
		if direct || !slices.ContainsFunc(reasons, BitrateReason) || HasBitrateCap(*r) {
			continue
		}
		// Blocked: the rules found something, the rules could not judge the
		// file, or the evidence names another reason too (another player).
		blocked := slices.ContainsFunc(r.Findings, rulesBlocker) || !BitrateOnly(reasons)
		var words []string
		for _, x := range reasons {
			if BitrateReason(x) {
				words = append(words, plainReason(x))
			}
		}
		capF := Finding{Code: FindingPlayerBitrateCap, Remedy: RemedyAdvice,
			Reason:  "the media server names a streaming limit: " + strings.Join(words, ", "),
			Explain: ExplainBitrateCap(setting, blocked)}
		if blocked {
			r.Findings = append(r.Findings, capF)
		} else {
			r.Findings = append([]Finding{capF}, r.Findings...)
		}
	}
}

// OnlyBitrateCap reports whether the streaming limit is all that stops the
// file: its cap finding says nothing else was found (it came first), and no
// other finding of the rules stops direct play.
func OnlyBitrateCap(r Result) bool {
	return len(r.Findings) > 0 && r.Findings[0].Code == FindingPlayerBitrateCap && !slices.ContainsFunc(r.Findings, func(f Finding) bool {
		return f.Code != FindingPlayerBitrateCap && rulesBlocker(f)
	})
}

// rulesBlocker: a finding the rules made about the file itself that stops
// direct play, not one that restates the server's answer or playback.
func rulesBlocker(f Finding) bool {
	switch f.Code {
	case FindingForecastNotDirect, FindingForecastPlays, FindingForecastConflict, "observed_not_direct", FindingPlayerBitrateCap:
		return false
	case "dv_profile_unlisted", "no_video_info":
		return true // the rules could not judge the file
	}
	return f.Remedy != RemedyNone || strings.HasPrefix(f.Code, "not_known_")
}

// HasBitrateCap reports whether a result carries a player_bitrate_cap finding
// (a streaming limit; OnlyBitrateCap says whether it is the only cause).
func HasBitrateCap(r Result) bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Code == FindingPlayerBitrateCap })
}

// deciding is the evidence a verdict rests on for one file, as explain reads
// it: each player's playback under its own newest app version when there is
// any (an older app's behaviour is stale knowledge; a newer app on one player
// never hides another player's current playback), else the answers. It says whether any
// of it was direct, and lists the reasons of the rest, each once, as the
// server names them.
func deciding(fc []Forecast, obs []Observation) (direct bool, reasons []string) {
	add := func(rs []string) {
		for _, x := range rs {
			if !slices.ContainsFunc(reasons, func(y string) bool { return strings.EqualFold(x, y) }) {
				reasons = append(reasons, x)
			}
		}
	}
	if seen := newestPerPlayer(obs); len(seen) > 0 {
		for _, o := range seen {
			if o.direct() {
				direct = true
			} else {
				add(o.Reasons)
			}
		}
		return direct, reasons
	}
	for _, f := range fc {
		if f.DirectPlay {
			direct = true
		} else {
			add(f.Reasons)
		}
	}
	return direct, reasons
}
