package server

import (
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
)

// The API description carries the added audio track wherever it lists
// remedies, recipes, analysis kinds, refusal codes or plan classes: the
// enums, its switch and remedies_off, its checks and sources, keep-both only,
// the library approval and the wait for it.
func TestSpecCarriesTheAddedTrack(t *testing.T) {
	s := srv("")
	defer s.Close()
	spec := get(t, s.URL, "/api/v1/openapi.yaml")
	mustContain(t, "openapi.yaml", spec,
		"remedy: {type: string, enum: [hdr10plus_to_hdr10, remux_to_mkv, add_eac3_track",
		"enum: [dv_p7_mel_to_p81, dv_p7_fel_to_p81, hdr10plus_to_hdr10, remux_to_mkv, add_eac3_track",
		"recipe: {type: string, enum: [dv_p7_to_p81, hdr10plus_to_hdr10, remux_to_mkv, add_eac3_track",
		"(dv_p7_to_p81, hdr10plus_to_hdr10, remux_to_mkv, add_eac3_track",
		"(dv_p7_to_p81, hdr10plus_to_hdr10, remux_container, add_compatible_audio_track)",
		"add_eac3_track is listed with code switched_off when PLAYDOCARR_AUDIO_FIX=off",
		"add_eac3_track when\n        PLAYDOCARR_AUDIO_FIX=off",
		"action_class: {type: string, enum: [lossless, lossy, additive]",
		"action_class (lossless | lossy | additive)",
		"adds: {type: string", "additive: {type: integer", "enum: [decision, when_now, test, library_not_approved]",
		"| library_not_approved |", "remedy_off | library_not_approved | analysis_kind_unavailable",
		"audio_refusal", "add_audio_tracks:", "add_audio_tracks_since:", "retention_days, auto_purge, add_audio_tracks and/or member_disk_replace",
		// The library's approval is the only one; no route asks for a yes per file.
		"The\n        library's approval covers every file in it: no file needs an approval of its own",
		"approve only the items that lose nothing (lossless and additive)",
		"additive one (an added compatible audio track) needs its library's approval (add_audio_tracks), never\n        one of its own",
		"covers every file, so it is approved as a lossless item is and needs no approval of its own",
		"it is the approval of every file in the library",
		"Matroska file whose judged\n        track is DTS (any profile) or TrueHD", "never by the tool's exit status",
		"set aside as the added track", "within 3 dB RMS", "at most 10 ms",
		"It is always written beside the original, never in its place, and its original is never\n        offered for deletion.")
	for _, old := range []string{"approves the plan's additive items", "lossy and added-track files", "adds_track"} {
		if strings.Contains(spec, old) {
			t.Errorf("openapi.yaml still says the old per-file rule: %q", old)
		}
	}
	if n := strings.Count(spec, "add_eac3_track"); n < 10 {
		t.Errorf("openapi.yaml names add_eac3_track %d times; every remedy and recipe list should carry it", n)
	}
	// The codes the description names are the server's.
	if fixqueue.RemedyAddEAC3Track != "add_eac3_track" || string(fix.RecipeAddEAC3) != fixqueue.RemedyAddEAC3Track ||
		diagnose.ActionAddAudioTrack != "add_compatible_audio_track" || diagnose.AnalysisAudio != "audio" ||
		fixqueue.RefuseLibraryNotApproved != "library_not_approved" || plans.ClassAdditive != "additive" {
		t.Error("the description's codes no longer match the server's")
	}
	agent := get(t, s.URL, agentOpenAPIPath)
	mustContain(t, "openapi-agent.yaml", agent, "action_class: {type: string, enum: [lossless, lossy, additive]",
		"(action class additive) in a library the owner approved for them")
}
