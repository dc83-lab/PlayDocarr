package main

import (
	"bytes"
	"strings"
	"testing"
)

// The per-file report prints the server's choice: recommended, alternative
// and what else stops direct play; a row without one prints none of them.
func TestCLIPrintsTheChoiceOfAFile(t *testing.T) {
	rep := `{"id":"r1","profile":{"id":"p","name":"P","verified":true},"summary":{"files":2},"results":[
		{"file":{"title":"Sample Film (2020)"},"verdict":"will_not_direct_play",
		 "findings":[{"code":"dv_profile_7","reason":"profile 7","remedy":"needs_analysis"},{"code":"audio_codec","reason":"TrueHD","remedy":"report_only"}],
		 "choice":{"recommended":{"class":"needs_analysis","action":"dv_p7_to_p81","finding":"dv_profile_7","words":"a copy in profile 8.1"},
		   "alternative":{"class":"keep","words":"leave it as it is"},"also":["audio_codec"]}},
		{"file":{"title":"Older Film (2019)"},"verdict":"will_not_direct_play","findings":[{"reason":"x","remedy":"advice"}]}]}`
	var out bytes.Buffer
	if err := printReport(&out, []byte(rep)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "Sample Film (2020)  [will_not_direct_play]",
		"  recommended: needs_analysis — a copy in profile 8.1\n  alternative: keep — leave it as it is\n  also stops direct play: audio_codec\n")
	older := out.String()[strings.Index(out.String(), "Older Film"):]
	if strings.Contains(older, "recommended") || strings.Contains(older, "alternative") {
		t.Fatalf("a row without a choice printed one:\n%s", older)
	}
}

// playdocarr plan show prints each item's alternative and what else stops direct
// play after its fix.
func TestCLIPlanShowPrintsTheAlternative(t *testing.T) {
	plan := `{"id":"plan1","device_id":"d1","state":"proposed","mode":"untested","plan_hash":"h","items":[
		{"source_id":"s1","title":"Sample Film (2020)","remedy":"dv_p7_mel_to_p81","action_class":"lossless","size":1000,"item_hash":"i","state":"pending",
		 "alternative":{"class":"keep","words":"leave it as it is"},"also":["audio_codec"]},
		{"source_id":"s2","title":"Older Film (2019)","remedy":"dv_p7_mel_to_p81","action_class":"lossless","size":1000,"item_hash":"j","state":"pending"}]}`
	var out bytes.Buffer
	if err := printPlan(&out, []byte(plan)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "Sample Film (2020)", "        instead: keep — leave it as it is\n        also stops direct play: audio_codec\n")
	if n := strings.Count(out.String(), "instead:"); n != 1 {
		t.Fatalf("%d alternatives printed for one item that has one:\n%s", n, out.String())
	}
}
