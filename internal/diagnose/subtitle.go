package diagnose

import (
	"fmt"
	"strings"
)

// FindingSubtitleBurnIn: the subtitle track the media server delivers by
// default (default or forced flag) is in a format the player shows only by
// burning it into the video, so turning it on transcodes the whole video
// (decision 2026-12-11-srt-sidecar-when-offered). Also made from a transcode,
// observed or forecast, that names the subtitle format.
const FindingSubtitleBurnIn = "subtitle_burn_in"

// ActionMakeSRTSidecar is the action of a subtitle_burn_in finding: an SRT
// file made from the track, written beside the film; the film is not touched.
const ActionMakeSRTSidecar = "make_srt_sidecar"

// causeSubtitle is the media server's transcode reason the sidecar removes.
const causeSubtitle = "SubtitleCodecNotSupported"

// subtitleBurnInFormats are the values a profile's subtitle_burn_in may list.
var subtitleBurnInFormats = []string{"ass", "ssa"}

// srtSources are the formats an SRT sidecar is made from in this version.
var srtSources = []string{"ass", "ssa"}

// srtCodecs are the names an SRT track goes by: Jellyfin's "subrip" for a
// track inside the file, "srt" from Plex and for some external files.
var srtCodecs = []string{"subrip", "srt"}

func validSubtitleBurnIn(list []string) error {
	for _, k := range list {
		if !hasExact(subtitleBurnInFormats, k) {
			return fmt.Errorf("subtitle_burn_in: %q is not one of %s", k, strings.Join(subtitleBurnInFormats, ", "))
		}
	}
	return nil
}

// DeliveredSubtitle is the subtitle track the media server delivers without
// the viewer choosing one: the first forced track, else the first default
// one. ok is false when no track carries either flag.
func DeliveredSubtitle(f File) (Subtitle, bool) {
	for _, t := range f.Subtitles {
		if t.Forced {
			return t, true
		}
	}
	for _, t := range f.Subtitles {
		if t.Default {
			return t, true
		}
	}
	return Subtitle{}, false
}

// LanguageUnknown is the language of a track that names none.
const LanguageUnknown = "und"

// SubtitleLanguage is a track's language tag, LanguageUnknown when it has none.
func SubtitleLanguage(t Subtitle) string {
	if l := strings.ToLower(strings.TrimSpace(t.Language)); l != "" {
		return l
	}
	return LanguageUnknown
}

// terminologic maps the ISO 639-2 bibliographic codes to the terminologic
// ones, for the languages that have two three-letter codes. A film's own track
// often carries one and the media server lists the other.
var terminologic = map[string]string{
	"alb": "sqi", "arm": "hye", "baq": "eus", "bur": "mya", "chi": "zho",
	"cze": "ces", "dut": "nld", "fre": "fra", "geo": "kat", "ger": "deu",
	"gre": "ell", "ice": "isl", "mac": "mkd", "mao": "mri", "may": "msa",
	"per": "fas", "rum": "ron", "slo": "slk", "tib": "bod", "wel": "cym",
}

// SameLanguage: two language tags, as SubtitleLanguage gives them, name one
// language: the same tag, or the two ISO 639-2 codes of one language.
func SameLanguage(a, b string) bool {
	if t, ok := terminologic[a]; ok {
		a = t
	}
	if t, ok := terminologic[b]; ok {
		b = t
	}
	return a == b
}

// sameWords: the SRT track s stands in for t. Both are forced or neither is
// (a forced track holds only the signs and foreign lines, a full one
// everything), and both are in the same language (SameLanguage). Two tracks
// that name no language may be in different ones, so they match only when s is
// the file this service made from the film's own track (Own).
func sameWords(s, t Subtitle) bool {
	if s.Forced != t.Forced || !SameLanguage(SubtitleLanguage(s), SubtitleLanguage(t)) {
		return false
	}
	return SubtitleLanguage(t) != LanguageUnknown || s.Own
}

// IsSRT: the track is SRT, inside the file or beside it.
func IsSRT(t Subtitle) bool { return has(srtCodecs, t.Codec) }

// srtTrackFor is a track in SRT with t's words (sameWords), inside the file or
// beside it, that the viewer could pick instead. This service's own file is
// one only for the track it was made from: two tracks of one language may be
// two translations.
func srtTrackFor(f File, t Subtitle) (Subtitle, bool) {
	for _, s := range f.Subtitles {
		if IsSRT(s) && sameWords(s, t) && (!s.Own || madeFrom(f, s, t)) {
			return s, true
		}
	}
	return Subtitle{}, false
}

// madeFrom: own, an SRT this service made for f, was made from f's track t.
func madeFrom(f File, own, t Subtitle) bool {
	if t.External {
		return false // only a track inside the film is a source
	}
	// A finished fix's number is the film's own whenever it was stored: the
	// SRT was read from the film's stream of that number.
	if want := own.OwnTrack; want != nil {
		return t.Index == want.Index && SameLanguage(SubtitleLanguage(t), SubtitleLanguage(Subtitle{Language: want.Language}))
	}
	// The flags chose it before this service's file was there.
	before := f
	before.Subtitles = nil
	for _, s := range f.Subtitles {
		if !s.Own {
			before.Subtitles = append(before.Subtitles, s)
		}
	}
	src, ok := SidecarSource(before)
	return ok && src == t
}

// ownFromAnother is this service's own SRT beside f that has the name one made
// from t would get (its language and forced flag) and is from another track.
func ownFromAnother(f File, t Subtitle) (Subtitle, bool) {
	for _, s := range f.Subtitles {
		if s.Own && IsSRT(s) && sameWords(s, t) && !madeFrom(f, s, t) {
			return s, true
		}
	}
	return Subtitle{}, false
}

// describeSubtitle names a track for a reader: "ASS, eng" or "ASS, eng, forced".
func describeSubtitle(t Subtitle) string {
	s := FriendlyName(t.Codec) + ", " + SubtitleLanguage(t)
	if t.Forced {
		s += ", forced"
	}
	return s
}

// burnInReason is the reason of a subtitle_burn_in finding the profile's rules
// made.
func burnInReason(t Subtitle) string {
	return "the subtitle track shown by default (" + describeSubtitle(t) +
		") is shown on this device only by burning it into the video, which converts the whole video"
}

// evidenceReason is the reason of a subtitle_burn_in finding made from a
// transcode that named the subtitle format.
func evidenceReason(t Subtitle) string {
	return "the media server converts the video for the subtitle track (" + describeSubtitle(t) +
		"): its format is not shown on this device"
}

// playedReason is the reason of a subtitle_burn_in finding made from a
// playback that had track t on. The track's index tells two tracks of one
// format and language apart.
func playedReason(t Subtitle) string {
	return fmt.Sprintf("the media server converted the video for the subtitle track that was turned on (%s, track %d of the file): "+
		"its format is not shown on this device", describeSubtitle(t), t.Index)
}

// ExplainSRTSidecar is what the sidecar does and what it loses.
func ExplainSRTSidecar(t Subtitle) string {
	return "An SRT subtitle file made from the " + FriendlyName(t.Codec) + " track and written beside the film would let this " +
		"device show the subtitles without converting the video. The SRT keeps the text and the timing of every line; the " +
		"styling is lost (positions, fonts, colours, karaoke effects), so it is made only with your approval. The film itself is not touched."
}

// explainPickSRT: the file already has an SRT track with the same words.
func explainPickSRT(alt Subtitle) string {
	if alt.Own {
		return "This service already made an SRT subtitle file from the film's styled track, beside the file; choosing it in " +
			"the player shows the subtitles without converting the video — no conversion needed."
	}
	where := "inside the file"
	if alt.External {
		where = "beside the file"
	}
	return "There is already an SRT subtitle track in the same language " + where +
		"; choosing it in the player shows the subtitles without converting the video — no conversion needed."
}

// explainOwnFromAnother: this service's SRT own has the name this track's
// would get, and was made from another track.
func explainOwnFromAnother(own Subtitle) string {
	from := "another subtitle track of the film"
	if own.OwnTrack != nil {
		from += fmt.Sprintf(" (track %d of the file)", own.OwnTrack.Index)
	}
	return "An SRT subtitle file of that name is beside the film and was made by this service from " + from + ", so its words may " +
		"differ from this track's, and a second file of that name cannot be made. To make one from this track, undo that fix, " +
		"let the media server scan the library, and make a new report."
}

// Explanations of a subtitle_burn_in finding the sidecar does not answer.
const (
	// explainSubtitleExternal: the delivered track is a separate file.
	explainSubtitleExternal = "This version makes an SRT file only from a subtitle track inside the film file, and this one " +
		"is a separate file; this version reports it and changes nothing."
	// explainSubtitleWhich: a transcode named the subtitle format, and the
	// file has several tracks it could have been.
	explainSubtitleWhich = "The file has several ASS/SSA subtitle tracks and none is shown by default, so which one was " +
		"turned on is not known" + reportsOnly
	// reportsOnly ends an explanation whose track is not known; while a person
	// may pick the track, explainPickTrack stands there (ApplySubtitlePicks).
	reportsOnly      = "; this version reports it and changes nothing."
	explainPickTrack = ". Pick the track you turn on, and an SRT subtitle file can be made from that one."
)

// explainSubtitleOther: a transcode named the subtitle format, and besides the
// file's one ASS/SSA track, not shown by default, it has other, in a format
// that could have caused it as well.
func explainSubtitleOther(other Subtitle) string {
	return "The file's ASS/SSA subtitle track is not shown by default, and another of its subtitle tracks (" +
		describeSubtitle(other) + ") is not SRT either, so which one was turned on is not known" + reportsOnly
}

// explainOldTrackNumber: the report names a track by a number stored before
// tracks were counted inside the film (SubtitleTrack, a negative Index).
const explainOldTrackNumber = "This report was made by an earlier version, which numbered subtitle tracks as the media server does, " +
	"so which track of the film it is about is not certain and nothing is made from it. Make a new report."

// ExplainSRTOff is a subtitle_burn_in finding whose sidecar cannot run on
// this server now (switched off: PLAYDOCARR_SRT_FIX). The fix queue's reason for the
// remedy being off is given with every refusal.
const ExplainSRTOff = "An SRT subtitle file made from the track and written beside the film would let this device show the " +
	"subtitles without converting the video, but making SRT subtitles is switched off on this server (PLAYDOCARR_SRT_FIX=on turns it on); " +
	"this version reports it and changes nothing."

// ExplainSRTRefused is a subtitle_burn_in finding whose subtitle file
// analysis found no SRT can be made from the file provably, and why.
func ExplainSRTRefused(why string) string {
	return "File analysis found that an SRT subtitle file cannot be made from this file provably: " + why +
		". This version reports it and changes nothing."
}

// SubtitleGate is the SRT sidecar's entry: a subtitle_burn_in finding that
// offers it (remedy lossy, action ActionMakeSRTSidecar) stays only while the
// sidecar is on and no current subtitle analysis refused the file. refusal is
// asked about the track the finding names (nil = the file's own choice): a
// refusal of another track says nothing about this one.
func SubtitleGate(on bool, refusal func(File, *SubtitleTrack) string) Gate {
	g := Gate{Code: FindingSubtitleBurnIn, Action: ActionMakeSRTSidecar, Remedy: RemedyLossy, On: on,
		ExplainOff: ExplainSRTOff, ExplainRefused: ExplainSRTRefused}
	if refusal != nil {
		g.RefusalOf = func(f File, fd Finding) string { return refusal(f, fd.SubtitleTrack) }
	}
	return g
}

// FixTrack is the track the sidecar r offers is to be made from, when the
// finding names one; nil when the fix chooses it by the file's own flags
// (SidecarSource), or r offers no sidecar.
func FixTrack(r Result) *SubtitleTrack {
	for _, f := range r.Findings {
		if f.Code == FindingSubtitleBurnIn && f.Action == ActionMakeSRTSidecar {
			return f.SubtitleTrack
		}
	}
	return nil
}

// FixSubtitle is the track of r's file the sidecar r offers is made from:
// FixTrack's, else SidecarSource's.
func FixSubtitle(r Result) (Subtitle, bool) {
	if want := FixTrack(r); want != nil {
		return sidecarTrackAt(r.File, want.Index)
	}
	return SidecarSource(r.File)
}

// sidecarTrackAt is the film's track at index i, when an SRT can be made from
// it: ASS/SSA, inside the file.
func sidecarTrackAt(f File, i int) (Subtitle, bool) {
	for _, t := range f.Subtitles {
		if t.Index == i && !t.External && has(srtSources, t.Codec) {
			return t, true
		}
	}
	return Subtitle{}, false
}

// subtitleFinding is the subtitle_burn_in finding for track t of file f:
// advice when an SRT track with the same words exists (srtTrackFor), report
// only for a track outside the file or when this service's SRT from another
// track has the name (ownFromAnother), otherwise the sidecar, lossy.
func subtitleFinding(f File, t Subtitle, reason string) Finding {
	fd := Finding{Code: FindingSubtitleBurnIn, Reason: reason}
	if alt, ok := srtTrackFor(f, t); ok {
		fd.Remedy, fd.Explain = RemedyAdvice, explainPickSRT(alt)
		return fd
	}
	if t.External {
		fd.Remedy, fd.Explain = RemedyReportOnly, explainSubtitleExternal
		return fd
	}
	if own, ok := ownFromAnother(f, t); ok {
		fd.Remedy, fd.Explain = RemedyReportOnly, explainOwnFromAnother(own)
		return fd
	}
	fd.Remedy, fd.Action, fd.Explain = RemedyLossy, ActionMakeSRTSidecar, ExplainSRTSidecar(t)
	return fd
}

// SidecarSource is the track an SRT sidecar of file f is made from: the
// delivered track when it is ASS/SSA, else the file's one ASS/SSA track
// inside the file. ok is false when there is none, or several and none is
// delivered.
func SidecarSource(f File) (Subtitle, bool) {
	if t, ok := DeliveredSubtitle(f); ok && has(srtSources, t.Codec) {
		return t, true
	}
	var found []Subtitle
	for _, t := range f.Subtitles {
		if !t.External && has(srtSources, t.Codec) {
			found = append(found, t)
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return Subtitle{}, false
}

// namesSubtitle: the server's reasons name the subtitle format.
func namesSubtitle(reasons []string) bool {
	for _, x := range reasons {
		if strings.EqualFold(x, causeSubtitle) {
			return true
		}
	}
	return false
}

// otherSuspect is a track of f besides t that a transcode naming the subtitle
// format could be about: one, inside the file or beside it, that is not SRT.
func otherSuspect(f File, t Subtitle) (Subtitle, bool) {
	for _, s := range f.Subtitles {
		if s != t && !IsSRT(s) {
			return s, true
		}
	}
	return Subtitle{}, false
}

// subtitleEvidence adds a subtitle_burn_in finding to r when a transcode of
// the file (reasons) named the subtitle format and r has no such finding yet.
// The reason names no track, so it is pinned to SidecarSource's track only
// when that is the delivered one, or when no other track could have caused it
// (otherSuspect); otherwise, and when the file has several ASS/SSA tracks and
// none is delivered, the finding is report only, says why and lists the tracks
// a person may pick from (ApplySubtitlePicks). It reports whether it added one.
func subtitleEvidence(r *Result, reasons []string) bool {
	if !namesSubtitle(reasons) {
		return false
	}
	for _, f := range r.Findings {
		if f.Code == FindingSubtitleBurnIn {
			return false
		}
	}
	unknown := func(why string) bool {
		r.Findings = append(r.Findings, Finding{Code: FindingSubtitleBurnIn, Remedy: RemedyReportOnly,
			Reason:  "the media server converts the video for a subtitle track: its format is not shown on this device",
			Explain: why, SubtitleChoices: subtitleChoices(r.File)})
		return true
	}
	if t, ok := SidecarSource(r.File); ok {
		if d, shown := DeliveredSubtitle(r.File); !shown || d != t {
			if other, found := otherSuspect(r.File, t); found {
				return unknown(explainSubtitleOther(other))
			}
		}
		r.Findings = append(r.Findings, subtitleFinding(r.File, t, evidenceReason(t)))
		return true
	}
	n := 0
	for _, t := range r.File.Subtitles {
		if !t.External && has(srtSources, t.Codec) {
			n++
		}
	}
	return n > 1 && unknown(explainSubtitleWhich)
}

// playedSubtitle is the track the newest playback in obs (newest first) that
// was converted for its subtitle format had on, when it is one an SRT can be
// made from. ok is false when no such playback says which track was on, or it
// was not in the file's list, a separate file, or in another format. A
// playback from before the file was modified does not count (beforeFile).
func playedSubtitle(f File, obs []Observation) (Subtitle, bool) {
	for _, o := range obs {
		if o.direct() || o.SubtitleIndex == nil || !namesSubtitle(o.Reasons) {
			continue
		}
		if beforeFile(f, o) {
			continue
		}
		if t, ok := sidecarTrackAt(f, *o.SubtitleIndex); ok {
			return t, true
		}
	}
	return Subtitle{}, false
}

// beforeFile: playback o was last seen before f was modified. It had another
// file on, whose track numbers say nothing about this one's.
func beforeFile(f File, o Observation) bool { return f.MTime != 0 && f.MTime > o.LastSeen.Unix() }

// SubtitleExplained is the one rule for playbacks of f that differ only by the
// subtitle track that was on. obs are the playbacks of f that count (the app
// versions in use now). bySub are those converted for their track alone, rest
// the direct ones, both in the order of obs. A conversion is set apart only
// when
//
//   - its one reason is the subtitle format, and it names a track an SRT can be
//     made from in the file as it is now (playedSubtitle);
//   - the same app version also played f directly;
//   - every direct playback in obs is known to have had something else on: no
//     subtitles, another track or a separate file (hadAnotherSubtitle).
//
// One conversion this does not explain keeps the contradiction for the whole
// file: nothing is set apart then, and rest is obs. Two sources that disagree
// must never lead to a change on disk.
func SubtitleExplained(f File, obs []Observation) (rest, bySub []Observation) {
	for _, o := range obs {
		if o.direct() {
			rest = append(rest, o)
			continue
		}
		t, ok := playedSubtitle(f, []Observation{o})
		if !ok || !onlySubtitle(o.Reasons) {
			return obs, nil
		}
		sameApp := false
		for _, d := range obs {
			if !d.direct() {
				continue
			}
			if !hadAnotherSubtitle(f, d, t) {
				return obs, nil
			}
			sameApp = sameApp || (d.Client == o.Client && d.ClientVersion == o.ClientVersion)
		}
		if !sameApp {
			return obs, nil
		}
		bySub = append(bySub, o)
	}
	return rest, bySub
}

// onlySubtitle: the server's reasons name the subtitle format and nothing else.
func onlySubtitle(reasons []string) bool {
	for _, x := range reasons {
		if !strings.EqualFold(x, causeSubtitle) {
			return false
		}
	}
	return len(reasons) > 0
}

// hadAnotherSubtitle: playback o of f is known to have had something other than
// f's track t on. A track number from before the file was modified does not say
// (beforeFile).
func hadAnotherSubtitle(f File, o Observation, t Subtitle) bool {
	switch o.Selection {
	case SelectionOff, SelectionFile:
		return true
	case SelectionTrack:
		return o.SubtitleIndex != nil && *o.SubtitleIndex != t.Index && !beforeFile(f, o)
	}
	return false
}

// observedSubtitle is subtitleEvidence for the playbacks obs of the file,
// newest first. A playback that says which track was on settles which one the
// finding is about, whatever other tracks the file has: it replaces a finding
// the rules or an answer made, except a sidecar already offered for this very
// track. That holds when this track needs no sidecar (an SRT with its words is
// there) and another one's was offered: the viewing that was seen is the one
// to help. It reports whether it added or replaced a finding.
func observedSubtitle(r *Result, obs []Observation) bool {
	t, ok := playedSubtitle(r.File, obs)
	if !ok {
		return subtitleEvidence(r, failedReasons(obs))
	}
	fd := subtitleFinding(r.File, t, playedReason(t))
	fd.SubtitleTrack = trackOf(t)
	for i, old := range r.Findings {
		if old.Code != FindingSubtitleBurnIn {
			continue
		}
		if old.Action == ActionMakeSRTSidecar {
			if was, ok := SidecarSource(r.File); ok && was == t {
				return false
			}
		}
		r.Findings[i] = fd
		return true
	}
	r.Findings = append(r.Findings, fd)
	return true
}

// failedReasons are the reasons, each once, of the playbacks in obs that were
// not direct.
func failedReasons(obs []Observation) []string {
	var out []string
	for _, o := range obs {
		if o.direct() {
			continue
		}
		for _, x := range o.Reasons {
			if !has(out, x) {
				out = append(out, x)
			}
		}
	}
	return out
}

// forecastReasons are the reasons, each once, of answers that the file does
// not play directly.
func forecastReasons(fc []Forecast) []string {
	var out []string
	for _, f := range fc {
		for _, x := range f.Reasons {
			if !has(out, x) {
				out = append(out, x)
			}
		}
	}
	return out
}
