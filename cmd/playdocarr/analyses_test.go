package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCLIPrintsTheQueueAnswer(t *testing.T) {
	var out bytes.Buffer
	err := printQueued(&out, []byte(`{"report_id":"r1","queued":2,"already_queued":0,"already_analysed":1,
		"refused":[{"source_id":"s3","title":"A film","code":"not_under_root","reason":"not under a configured library root"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"report r1: 2 queued, 0 already queued, 1 already analysed, 1 refused",
		"A film: not under a configured library root", "playdocarr analyses"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestCLIPrintsTheWorkerAndTheResults(t *testing.T) {
	var out bytes.Buffer
	err := printAnalyses(&out, []byte(`{"worker":{"on":true,"waiting":{"reason":"playback","since":"2026-01-01T10:00:00Z"}},
		"counts":{"queued":1,"running":0,"done":1,"failed":0,"refused":0},
		"analyses":[{"source_id":"a","title":"Queued film","state":"queued"},
			{"source_id":"b","title":"Read film","state":"done","loss":"lossless","reason":"the enhancement layer is minimal (MEL)","seconds":312},
			{"source_id":"c","title":"Plus film","state":"done","kind":"hdr10plus","hdr10plus_messages":3,
				"reason":"the video stream carries 3 HDR10+ dynamic metadata messages; a copy without them is HDR10","seconds":40},
			{"source_id":"d","title":"Stream film","state":"done","kind":"remux",
				"reason":"the container and every stream can be carried into Matroska by copy","seconds":1},
			{"source_id":"e","title":"Data film","state":"done","kind":"remux","remux_refusal":"stream 2 (data): the copy would drop it",
				"reason":"a remux to Matroska may not start from this file: stream 2 (data): the copy would drop it","seconds":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"file analysis: on", "waiting: someone is watching", "queued 1, running 0, done 1",
		"[queued] Queued film", "[done] Read film — lossless: the enhancement layer is minimal (MEL) (312 s)",
		"[done] Plus film — HDR10+: the video stream carries 3 HDR10+ dynamic metadata messages; a copy without them is HDR10 (40 s)",
		"[done] Stream film — remux to MKV: the container and every stream can be carried into Matroska by copy (1 s)",
		"[done] Data film — remux to MKV: a remux to Matroska may not start from this file: stream 2 (data): the copy would drop it (1 s)"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	printAnalyses(&out, []byte(`{"worker":{"on":false,"off_reasons":[{"code":"tools_missing","reason":"ffmpeg and dovi_tool must both be installed"}]},"counts":{},"analyses":[]}`))
	if !strings.Contains(out.String(), "file analysis: off — ffmpeg and dovi_tool must both be installed") {
		t.Fatalf("off reason not printed:\n%s", out.String())
	}
}
