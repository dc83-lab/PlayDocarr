package plans

import (
	"fmt"
	"slices"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
)

// What a person says was wrong with a copy (design user-flow-v1 condition
// 10), in the order a card offers them.
const (
	SymptomNoPicture       = "no_picture"
	SymptomWrongColours    = "wrong_colours"
	SymptomNoSound         = "no_sound"
	SymptomSoundOutOfStep  = "sound_out_of_step"
	SymptomStutter         = "stutter"
	SymptomWontStart       = "wont_start"
	SymptomCantFindCopy    = "cant_find_copy"
	SymptomServerConverted = "server_converted"
)

// Symptoms lists every symptom a person may name, in the order a card
// offers them. An answer of an older build ("stop") names none: unknown.
var Symptoms = []string{SymptomNoPicture, SymptomWrongColours, SymptomNoSound, SymptomSoundOutOfStep,
	SymptomStutter, SymptomWontStart, SymptomCantFindCopy, SymptomServerConverted}

// ValidSymptom: s is one of Symptoms.
func ValidSymptom(s string) bool { return slices.Contains(Symptoms, s) }

// symptomWords says each symptom as a person would.
var symptomWords = map[string]string{
	SymptomNoPicture:       "no picture",
	SymptomWrongColours:    "wrong colours",
	SymptomNoSound:         "no sound",
	SymptomSoundOutOfStep:  "sound out of step",
	SymptomStutter:         "stutter",
	SymptomWontStart:       "would not start",
	SymptomCantFindCopy:    "could not find the copy",
	SymptomServerConverted: "the server still converted it",
	"":                     "something was wrong (no symptom named)",
}

// SymptomWords is a symptom in plain words.
func SymptomWords(s string) string {
	if w, ok := symptomWords[s]; ok {
		return w
	}
	return symptomWords[""]
}

// symptomWordsFor is SymptomWords about a fix of a kind: an SRT sidecar has no
// copy to find, so "could not find the copy" is its subtitles not showing.
func symptomWordsFor(s string, r fix.Recipe) string {
	if r == fix.RecipeSRTSidecar && s == SymptomCantFindCopy {
		return "the subtitles did not show"
	}
	return SymptomWords(s)
}

// adviceTable is what may help, by symptom, cheapest first: a setting,
// another track, another app. The first sentence of each names no format; a
// later one may, for the person who wants the detail.
var adviceTable = map[string][]string{
	SymptomNoPicture: {
		"Restart the player app and play the new copy again: a black screen on the first start is sometimes the app, not the file.",
		"In the player app's playback settings, set the picture or dynamic range mode to automatic (match the content) rather than a forced mode.",
		"Try another app on the same TV, such as your media server's own app if you used a different one.",
	},
	SymptomWrongColours: {
		"Set the player app to match the film's picture mode automatically, and turn off any picture mode the TV forces for this input.",
		"Colours that look purple and green, or washed out, mean the TV took the picture as the wrong type: try another app on the same TV, which may read the copy's Dolby Vision or HDR10 data differently.",
	},
	SymptomNoSound: {
		"Pick another audio track in the player app: the copy keeps every track of the original.",
		"Set the player app's audio output to automatic, or turn passthrough off if the sound stays silent through your sound system.",
		"Try another app on the same TV.",
	},
	SymptomSoundOutOfStep: {
		"Stop the film and start it again, or jump back a little: a delay that goes away was the app catching up.",
		"Check the audio delay (lip sync) setting of the TV and of the sound system, and try another audio track.",
	},
	SymptomStutter: {
		"Open the player app's playback information and check that it plays the copy directly, not converted.",
		"Let the TV follow the film's frame rate (often called match frame rate) in the app or the TV's settings.",
		"If the stutter comes with buffering, a wired network connection or another app on the same TV may help.",
	},
	SymptomWontStart: {
		"Restart the player app and try once more, then try another app on the same TV.",
		"Look at your media server's dashboard while the copy starts: an error it shows for the new copy is worth noting here.",
	},
	SymptomCantFindCopy: {
		"Open the film in the player app and look for a version choice (often \"Version\" or a \"…\" menu): the new copy is listed there once the media server's library scan has seen it.",
		"If no version choice appears, start a library scan in your media server and try again in a few minutes.",
	},
	SymptomServerConverted: {
		"In the player app, turn off any quality or bandwidth limit: choose the original or maximum quality.",
		"Check the subtitle setting: subtitles drawn into the picture make the server convert any file, so pick none or a text subtitle.",
		"Try another app on the same TV: the server decides by what each app says it can play.",
	},
	"": {
		"Restart the player app and play the copy again, then try another app on the same TV.",
	},
}

// sidecarSteps is adviceTable for an SRT sidecar: what plays is the film's own
// file, so no step speaks of a copy. track is the subtitle track to turn on
// ("" = not known). A step settingAdvice replaces keeps its place in the list.
func sidecarSteps(symptom, track string) []string {
	subs := "the new external SRT subtitles"
	if track != "" {
		subs = "the external subtitles named “" + track + "”"
	}
	general := adviceTable[symptom]
	switch symptom {
	case SymptomNoPicture:
		return []string{
			"Restart the player app and play the film again: a black screen on the first start is sometimes the app, not the file.",
			general[1], general[2],
		}
	case SymptomWrongColours:
		return []string{
			general[0],
			"Play the film with subtitles turned off: if the colours are wrong then too, they do not come from the new subtitles.",
		}
	case SymptomNoSound:
		return []string{
			"Pick another audio track in the player app: the new subtitles changed nothing in the film's own file.",
			general[1], general[2],
		}
	case SymptomSoundOutOfStep:
		return general
	case SymptomStutter:
		return []string{
			"Open the player app's playback information and check that it plays the film directly, not converted.",
			general[1], general[2],
		}
	case SymptomWontStart:
		return []string{
			general[0],
			"Look at your media server's dashboard while the film starts: an error it shows is worth noting here.",
		}
	case SymptomCantFindCopy:
		return []string{
			"Open the film itself, then the player's subtitle menu, and turn on " + subs + ".",
			"If the menu does not list them, close the film and open it again; if they are still missing, start a library " +
				"scan in your media server and try again in a few minutes.",
			"Try another app on the same TV.",
		}
	case SymptomServerConverted:
		return []string{
			general[0],
			"Check which subtitles are on: turn on " + subs + ", not the styled ones inside the film, which the server " +
				"draws into the picture.",
			general[2],
		}
	}
	return []string{
		"Restart the player app, play the film again and turn on " + subs + ", then try another app on the same TV.",
	}
}

// otherRecipes are the recipes that could fix a kind's films another way;
// none in this version.
var otherRecipes = map[fix.Recipe][]fix.Recipe{}

// settingAdvice is the first line of a symptom's advice when the device's
// profile names the player app's own setting for it: the line in plain words
// with the menu path, and the generic table line it stands in for.
var settingAdvice = map[string]struct {
	replaces int
	line     func(diagnose.PlayerSettings) string
}{
	SymptomStutter: {1, func(ps diagnose.PlayerSettings) string {
		if ps.RefreshRateSwitching == "" {
			return ""
		}
		return fmt.Sprintf("Turn on the player app's own refresh-rate switching (%s): while it is off, "+
			"the TV keeps its own rate and a film made at another rate judders.", ps.RefreshRateSwitching)
	}},
	SymptomServerConverted: {0, func(ps diagnose.PlayerSettings) string {
		if ps.MaxBitrate == "" {
			return ""
		}
		def := ""
		if ps.DefaultMaxBitrateMbps > 0 {
			def = fmt.Sprintf(" (as the app ships, %d Mbit/s)", ps.DefaultMaxBitrateMbps)
		}
		return fmt.Sprintf("Raise the player app's maximum bitrate (%s) to its highest value or to "+
			"maximum/auto: a file above the app's cap%s is converted for its bitrate alone.", ps.MaxBitrate, def)
	}},
}

// Advice is what may help with a symptom on a kind of fix, cheapest first,
// in plain words: the table's steps, then whether another recipe exists for
// the kind, then how to get back to the original. When the device's profile
// names the player app's setting for the symptom (ps; zero = none known),
// the first line names it, in place of the generic line about it.
func Advice(symptom string, r fix.Recipe, ps diagnose.PlayerSettings) []string {
	return adviceOn(symptom, r, ps, "")
}

// adviceOn is Advice where track names the subtitle track an SRT sidecar
// added (sidecarTrack; "" = not known, or the fix made a copy).
func adviceOn(symptom string, r fix.Recipe, ps diagnose.PlayerSettings, track string) []string {
	steps, ok := adviceTable[symptom]
	if !ok {
		steps = adviceTable[""]
	}
	last := "The original was never changed: play it instead where it sits next to the copy; where the copy took its place, " +
		"undo the fix to get it back, as long as it is still kept."
	if r == fix.RecipeSRTSidecar {
		steps = sidecarSteps(symptom, track)
		last = "The original film file was never changed: you can always play it without these subtitles."
	}
	out := slices.Clone(steps)
	if sa, ok := settingAdvice[symptom]; ok {
		if line := sa.line(ps); line != "" {
			out = append([]string{line}, slices.Delete(out, sa.replaces, sa.replaces+1)...)
		}
	}
	if len(otherRecipes[r]) == 0 {
		out = append(out, "Another recipe for this kind of fix: none in this version.")
	}
	return append(out, last)
}
