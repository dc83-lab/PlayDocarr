package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// The added compatible audio track has words wherever the command line names
// a fix: its analysis, its name and what its copy keeps, its switch (off by
// default, with the server's reason), what a plan item adds (never "loss"),
// a library's approval, and the usage texts.
func TestCLIPrintsTheAddedAudioTrack(t *testing.T) {
	var out bytes.Buffer
	if err := printAnalyses(&out, []byte(`{"worker":{"on":true},"counts":{"done":2},
		"analyses":[{"source_id":"a","title":"DTS film","state":"done","kind":"audio",
			"reason":"a compatible audio track can be added beside every stream of this file","seconds":1},
		{"source_id":"b","title":"Odd film","state":"done","kind":"audio","audio_refusal":"the source track has 7 channels in no named layout",
			"reason":"a compatible audio track may not be added to this file: the source track has 7 channels in no named layout","seconds":1}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[done] DTS film — added audio track: a compatible audio track can be added beside every stream of this file (1 s)",
		"[done] Odd film — added audio track: a compatible audio track may not be added to this file: the source track has 7 channels"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}

	out.Reset()
	if err := printFixes(&out, []byte(`{"worker":{"on":true,"remedies_off":[{"remedy":"add_eac3_track","code":"switched_off",
			"reason":"adding a compatible audio track is off by default until it has been checked on a real device; set PLAYDOCARR_AUDIO_FIX=on in the container settings to turn it on"}]},
		"counts":{"done":1},
		"fixes":[{"id":"f1","source_id":"a","title":"DTS film","state":"done","remedy":"add_eac3_track"}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"A compatible audio track (E-AC-3) fix: off — adding a compatible audio track is off by default until it has been checked on a real device; set PLAYDOCARR_AUDIO_FIX=on",
		"fix: A compatible audio track (E-AC-3): every original stream is copied unchanged, bit for bit; one E-AC-3 track encoded from the original track is added and made the default; the original stays"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}

	out.Reset()
	if err := printPlan(&out, []byte(`{"id":"p1","state":"proposed","device_id":"d1","plan_hash":"h",
		"items":[{"source_id":"a","title":"DTS film","remedy":"add_eac3_track","action_class":"additive","size":1000000000,"state":"pending",
			"adds":"an E-AC-3 5.1 track at 640 kb/s made from the DTS track, set as the default; the original track stays"}]}`)); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "DTS film  additive") ||
		!strings.Contains(s, "adds: an E-AC-3 5.1 track at 640 kb/s made from the DTS track, set as the default; the original track stays") ||
		strings.Contains(s, "loss:") {
		t.Fatalf("plan:\n%s", s)
	}

	out.Reset()
	if err := printPlacement(&out, []byte(`{"libraries":[{"id":"abc","root":"/library/films","saved":true,"recommended":"side_by_side",
		"settings":{"preset":"side_by_side","label":"direct play","retention_days":14,"add_audio_tracks":true,"add_audio_tracks_since":"2026-01-05T12:00:00Z"}},
		{"id":"def","root":"/library/shows","saved":false,"recommended":"side_by_side","settings":{"preset":"report_only","label":"direct play"}}]}`)); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "added audio tracks: approved ") || !strings.Contains(s, "(covers every film in it)") ||
		!strings.Contains(s, "added audio tracks: not approved") {
		t.Fatalf("placement:\n%s", s)
	}

	for _, want := range []string{"the added compatible audio track", "while that fix is on and its library is approved"} {
		if !strings.Contains(fixUsage, want) {
			t.Errorf("playdocarr fix's usage does not say %q", want)
		}
	}
	if !strings.Contains(usage, "PLAYDOCARR_AUDIO_FIX") || !strings.Contains(usage, "added-audio-track files") {
		t.Error("playdocarr's usage does not name the added track's switch or analysis")
	}
	if fixqueue.EnvAudioFix != "PLAYDOCARR_AUDIO_FIX" {
		t.Error("the switch's name moved")
	}
}

// playdocarr settings placement set --add-audio-tracks on|off approves or withdraws a
// library for the added track; anything else is refused before a request.
func TestCLISetsALibrarysAudioApproval(t *testing.T) {
	for arg, want := range map[string]bool{"on": true, "off": false} {
		_, body, err := placementBody([]string{"--root", "abc", "--add-audio-tracks", arg})
		if err != nil || body["add_audio_tracks"] != want || len(body) != 1 {
			t.Fatalf("%s: %v %v", arg, body, err)
		}
	}
	if _, _, err := placementBody([]string{"--root", "abc", "--add-audio-tracks", "yes"}); err == nil {
		t.Fatal("--add-audio-tracks yes was taken")
	}
}
