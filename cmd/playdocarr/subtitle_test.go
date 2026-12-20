package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLISubtitlePickAndClear(t *testing.T) {
	var asked []string
	answer := `{"source_id":"s/1","report_id":"r1","subtitle_track":{"index":3},"finding":{"code":"subtitle_burn_in",
		"reason":"the track picked for this film is ASS, eng, track 3 of the file","remedy":"lossy_needs_approval","explain":"An SRT file can be written."}}`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asked = append(asked, r.Method+" "+r.URL.EscapedPath()+" "+strings.TrimSpace(string(b)))
		if r.Method == "DELETE" {
			fmt.Fprint(w, `{"source_id":"s/1","cleared":true}`)
			return
		}
		fmt.Fprint(w, answer)
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)

	var out bytes.Buffer
	if err := subtitleCmd([]string{"pick", "s/1", "3", "--report", "r1"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "picked: the track picked for this film is ASS, eng, track 3 of the file (lossy_needs_approval)\n  An SRT file can be written.\n")
	out.Reset()
	if err := subtitleCmd([]string{"pick", "--json", "s/1", "3"}, &out); err != nil || out.String() != answer {
		t.Fatalf("--json: %v %q", err, out.String())
	}
	out.Reset()
	if err := subtitleCmd([]string{"clear", "s/1"}, &out); err != nil || !strings.HasPrefix(out.String(), "cleared: ") {
		t.Fatalf("clear: %v %q", err, out.String())
	}
	want := []string{`PUT /api/v1/settings/subtitle-tracks/s%2F1 {"index":3,"report_id":"r1"}`,
		`PUT /api/v1/settings/subtitle-tracks/s%2F1 {"index":3}`, "DELETE /api/v1/settings/subtitle-tracks/s%2F1"}
	for i := range asked {
		asked[i] = strings.TrimSpace(asked[i])
	}
	if strings.Join(asked, "\n") != strings.Join(want, "\n") {
		t.Fatalf("asked:\n%s\nwant:\n%s", strings.Join(asked, "\n"), strings.Join(want, "\n"))
	}

	// What is not a pick never reaches the server.
	for _, args := range [][]string{nil, {"pick"}, {"pick", "s1"}, {"pick", "s1", "eng"}, {"pick", "s1", "3", "4"}, {"clear"},
		{"clear", "s1", "3"}, {"clear", "s1", "--report", "r1"}, {"show", "s1"}} {
		if err := subtitleCmd(args, &out); err == nil {
			t.Errorf("%v was taken", args)
		}
	}
	if len(asked) != len(want) {
		t.Fatalf("a refused command asked the server: %v", asked[len(want):])
	}
}

// The report lists the tracks to pick from, marks the picked one and gives
// the command; a finding with nothing to pick prints neither.
func TestCLIReportListsTheSubtitleTracksToPick(t *testing.T) {
	rep := func(track string) string {
		return `{"id":"r1","profile":{"id":"p","name":"P","verified":true},"summary":{"files":1},"results":[
			{"file":{"title":"Sample Film (2020)","source_id":"s1"},"verdict":"will_not_direct_play","findings":[
			 {"code":"subtitle_burn_in","reason":"a styled track was on","remedy":"report_only",` + track + `"subtitle_choices":[
			  {"index":2,"codec":"ass","language":"eng","label":"ASS, eng, \"Signs\", track 2 of the file"},
			  {"index":3,"codec":"ass","language":"eng","label":"ASS, eng, track 3 of the file"}]},
			 {"code":"audio_codec","reason":"TrueHD","remedy":"advice"}]}]}`
	}
	var out bytes.Buffer
	if err := printReport(&out, []byte(rep(""))); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "  - a styled track was on (report_only)\n    which subtitle track you turn on:\n"+
		"      2  ASS, eng, \"Signs\", track 2 of the file\n      3  ASS, eng, track 3 of the file\n"+
		"    pick one: playdocarr subtitle pick s1 TRACK --report r1\n  - TrueHD (advice)\n")
	if strings.Contains(out.String(), "[picked]") {
		t.Fatalf("a pick is shown before one is made:\n%s", out.String())
	}
	out.Reset()
	if err := printReport(&out, []byte(rep(`"subtitle_track":{"index":3,"language":"eng"},`))); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "      3  ASS, eng, track 3 of the file  [picked]\n")
	if strings.Count(out.String(), "[picked]") != 1 {
		t.Fatalf("picked marks:\n%s", out.String())
	}
}
