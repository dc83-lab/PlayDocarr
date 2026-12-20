package diagnose

import "strings"

// FindingAudioCodec: no audio track of the file is in a format the profile
// lists (the default track, else the first, is judged; a file that already
// has a playable track gets the advice finding audio_default_track instead).
const FindingAudioCodec = "audio_codec"

// ActionAddAudioTrack is the action of an audio_codec finding the added-track
// fix removes: an E-AC-3 track made from the judged track, added beside every
// original stream and set as the default. Reports made before this version
// carry it too, on every audio_codec finding (OfferFixes settles those).
const ActionAddAudioTrack = "add_compatible_audio_track"

// addAudioTarget is the only format a track is added in (fix.RecipeAddEAC3);
// a profile that does not list it as played gains nothing from one.
const addAudioTarget = "eac3"

// addAudioSources are the codecs, as Jellyfin names them, a track is made from
// in this version: DTS of every profile (core, DTS-HD MA, DTS:X; Plex's "dca"
// is normalised to "dts") and TrueHD. fix.AudioSource holds the same list.
var addAudioSources = []string{"dts", "truehd"}

// matroskaContainers are the media server's names for a Matroska file; a
// track is added to a Matroska file only (fix.AudioSource).
var matroskaContainers = []string{"mkv", "matroska"}

// explainAudioBefore is the audio_codec finding's explanation in every report
// made before the added track existed. Such a finding carries the same remedy
// and action as an added track this version offers, but no rule ever checked
// that it was the file's only stop, so it is never one (OfferFixes). The text
// is history: it must not change.
const explainAudioBefore = "A compatible audio track beside the original one would let it play directly; " +
	"this version does not add tracks, so it is reported only."

// ExplainAddAudio is what the added track does and does not do, for a file
// whose judged track is in codec (Jellyfin's name).
func ExplainAddAudio(codec string) string {
	return "An E-AC-3 track made from the " + FriendlyName(codec) + " track, added beside every original stream and set as " +
		"the default, would let this device play it directly; the original track stays, unchanged."
}

// Explanations of an audio_codec finding the added track does not answer.
const (
	// explainAudioNoEAC3: the profile does not list E-AC-3 as played.
	explainAudioNoEAC3 = "This device's profile does not list E-AC-3 as a format it plays, and E-AC-3 is the only format " +
		"a track is added in, so adding one would not help; this version reports it and changes nothing."
	// explainAudioNoMKV: the profile does not list Matroska.
	explainAudioNoMKV = "This device's profile does not list Matroska, the only file type a track is added to, " +
		"so adding one would not help; this version reports it and changes nothing."
	// explainAudioNotMatroska: the file is not a Matroska file.
	explainAudioNotMatroska = "A compatible track is added only to a Matroska (.mkv) file in this version, and this file " +
		"is another type; this version reports it and changes nothing."
	// explainAudioNotNamed: the media server's answer does not name the audio.
	explainAudioNotNamed = "Jellyfin's answer does not name the audio format as the reason this file does not play directly, " +
		"so adding a compatible audio track may not help; this version reports it and changes nothing."
)

// explainAudioAlso: another finding stops direct play too.
func explainAudioAlso(reason string) string {
	return "This file has another problem too (" + reason + ") that also stops direct play, " +
		"so adding a compatible audio track alone would not help; this version reports it and changes nothing."
}

// explainAudioCodec: the judged track is in a codec this version does not
// make a track from.
func explainAudioCodec(codec string) string {
	return "Adding a compatible track made from a " + FriendlyName(codec) + " track is not proved in this version " +
		"(only DTS and TrueHD are); this version reports it and changes nothing."
}

// explainAudioOtherCause: the media server, in its answer or when the file
// was played (who), named another reason too.
func explainAudioOtherCause(who string, reasons []string) string {
	words := make([]string, len(reasons))
	for i, x := range reasons {
		words[i] = plainReason(x)
	}
	return who + " names another reason this file does not play directly (" + strings.Join(words, ", ") +
		"), so adding a compatible audio track alone would not help; this version reports it and changes nothing."
}

// explainOtherCause is the explanation of a fix finding that must be the
// only fix needed (the remux, the added track) when the evidence names
// another reason.
func explainOtherCause(code, who string, reasons []string) string {
	if code == FindingAudioCodec {
		return explainAudioOtherCause(who, reasons)
	}
	return explainRemuxOtherCause(who, reasons)
}

// Explanations of an audio_codec finding the added track will not act on now
// (OfferFixes, AudioGate).
const (
	// ExplainAudioOldReport: the report was made before this version.
	ExplainAudioOldReport = "This report was made before this version could add an audio track, so it does not say whether " +
		"adding one alone would help; make a new report to find out. Nothing will be changed."
	// ExplainAudioOff: the added track is switched off on this server.
	ExplainAudioOff = "An E-AC-3 track added beside the original one may let this device play it directly, but adding a " +
		"compatible audio track is switched off on this server (PLAYDOCARR_AUDIO_FIX=off; removing it turns it back on); this version reports it and changes nothing."
	// ExplainAudioNotApproved: the file's library has not been approved for
	// added tracks.
	ExplainAudioNotApproved = "An E-AC-3 track added beside the original one may let this device play it directly, but this " +
		"library is not approved for added audio tracks (Settings → Libraries: add audio tracks); this version reports it and changes nothing."
)

// ExplainAudioRefused is an audio_codec finding whose file analysis found that
// no track can be added provably, and why.
func ExplainAudioRefused(why string) string {
	return "File analysis found that a compatible audio track cannot be added to this file provably: " + why +
		". This version reports it and changes nothing."
}

// AudioGate is the added track's entry: an audio_codec finding that offers it
// (remedy additive, action ActionAddAudioTrack) stays only while the fix is on,
// the finding was made by this version's rules (settleAudio) and refusal
// answers nothing. refusal returns the whole report-only explanation (a
// current analysis's refusal through ExplainAudioRefused, or
// ExplainAudioNotApproved), so the gate does not word it again.
func AudioGate(on bool, refusal func(File) string) Gate {
	return Gate{Code: FindingAudioCodec, Action: ActionAddAudioTrack, Remedy: RemedyAdditive, On: on,
		Before: explainAudioBefore, ExplainBefore: ExplainAudioOldReport, ExplainOff: ExplainAudioOff,
		Refusal: refusal}
}

// JudgedAudio is the track the diagnosis judges: the default one, else the
// first — the one an added track is made from. ok is false when the file
// lists no audio.
func JudgedAudio(f File) (Audio, bool) {
	if len(f.Audio) == 0 {
		return Audio{}, false
	}
	for _, a := range f.Audio {
		if a.Default {
			return a, true
		}
	}
	return f.Audio[0], true
}

// settleAudio decides, once every finding of r is known, whether its
// audio_codec finding is an added track the doctor can carry out: only when it
// is the one finding that stops direct play (no other with the verdict "will
// not direct play" or "unknown"), the profile lists E-AC-3 and Matroska, the
// file is Matroska and the judged track is DTS or TrueHD. Otherwise it is
// report only and says the first reason, in that order. verdicts holds each
// finding's own verdict.
func settleAudio(r *Result, verdicts []Verdict, p Profile) {
	at := -1
	for i, f := range r.Findings {
		if f.Code == FindingAudioCodec && f.Action == ActionAddAudioTrack {
			at = i
		}
	}
	if at < 0 {
		return
	}
	other := ""
	for i, f := range r.Findings {
		if i != at && (verdicts[i] == NoDirectPlay || verdicts[i] == Unknown) {
			other = f.Reason
			break
		}
	}
	sel, _ := JudgedAudio(r.File)
	f := &r.Findings[at]
	why := ""
	switch {
	case other != "":
		why = explainAudioAlso(other)
	case !has(p.AudioCodecs, addAudioTarget) || has(p.NotKnown.AudioCodecs, addAudioTarget):
		why = explainAudioNoEAC3
	case !has(p.Containers, remuxTarget):
		why = explainAudioNoMKV
	case !has(matroskaContainers, r.File.Container):
		why = explainAudioNotMatroska
	case !has(addAudioSources, sel.Codec):
		why = explainAudioCodec(sel.Codec)
	}
	if why != "" {
		f.Remedy, f.Action, f.Explain = RemedyReportOnly, "", why
		return
	}
	f.Explain = ExplainAddAudio(sel.Codec)
}
