package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

func TestCLIPrintsTheFixQueueAnswer(t *testing.T) {
	var out bytes.Buffer
	err := printFixQueued(&out, []byte(`{"report_id":"r1","batch":"b1","queued":1,"already_queued":0,"already_fixed":2,
		"refused":[{"source_id":"s3","title":"A film","code":"not_lossless","reason":"converting this file would lose picture data"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"report r1: 1 queued, 0 already queued, 2 already fixed, 1 refused",
		"A film: converting this file would lose picture data", "playdocarr fix confirm"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestCLIPrintsTheFixWorkerAndOutcomes(t *testing.T) {
	var out bytes.Buffer
	err := printFixes(&out, []byte(`{"worker":{"on":true,"tonight_bytes":40000000000,
			"pool_visibility":{"pending":2,"oldest_since":"2026-01-01T00:00:00Z","oldest_seconds":3723.4},
			"waiting":{"reason":"canary","since":"2026-01-01T01:00:00Z"}},
		"counts":{"queued":1,"done":1},"awaiting_confirmation":1,
		"fixes":[{"id":"f1","source_id":"a","title":"First film","state":"done","canary":true},
			{"id":"f2","source_id":"b","title":"Second film","state":"queued"},
			{"id":"f3","source_id":"c","state":"failed","error":"not verified: duration"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fixes: on (keep-both) — 40.0 GB", "pool visibility pending: 2 files, the oldest for 1h2m3s", "waiting: each batch waits until its first copy is confirmed",
		"1 copy awaits confirmation", "[done] f1  First film — canary: play it, then playdocarr fix confirm f1",
		"[queued] f2  Second film", "[failed] f3  c — not verified: duration"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	printFixes(&out, []byte(`{"worker":{"on":false,"off_reasons":[{"code":"tools_missing","reason":"mkvmerge is missing"}]},"counts":{},"fixes":[]}`))
	if !strings.Contains(out.String(), "fixes: off — mkvmerge is missing") {
		t.Fatal(out.String())
	}
}

// The CLI names each fix's remedy with what its copy keeps, and says when a
// remedy is off although fixes are on, with the server's reason.
func TestCLIPrintsRemediesAndTheHDR10PlusSwitch(t *testing.T) {
	var out bytes.Buffer
	err := printFixes(&out, []byte(`{"worker":{"on":true,"remedies_off":[{"remedy":"hdr10plus_to_hdr10","code":"switched_off",
			"reason":"the HDR10+ to HDR10 fix is switched off by PLAYDOCARR_HDR10PLUS_FIX=off; removing it or setting on turns it back on"}]},
		"counts":{"done":2},
		"fixes":[{"id":"f1","source_id":"a","title":"First film","state":"done","remedy":"hdr10plus_to_hdr10"},
			{"id":"f2","source_id":"b","title":"Second film","state":"done","remedy":"dv_p7_mel_to_p81"},
			{"id":"f3","source_id":"c","title":"Third film","state":"queued","remedy":"later_remedy"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"HDR10+ to HDR10 fix: off — the HDR10+ to HDR10 fix is switched off by PLAYDOCARR_HDR10PLUS_FIX=off; removing it or setting on turns it back on",
		"fix: HDR10+ to HDR10: the picture is unchanged, bit for bit; only the HDR10+ dynamic metadata is dropped",
		"fix: Dolby Vision profile 7 to 8.1: the base picture is unchanged",
		"fix: later_remedy\n"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}

// The remux names itself, says what its copy keeps, and says it is switched
// off with the server's reason.
func TestCLIPrintsTheRemuxAndItsSwitch(t *testing.T) {
	var out bytes.Buffer
	err := printFixes(&out, []byte(`{"worker":{"on":true,"remedies_off":[{"remedy":"remux_to_mkv","code":"switched_off",
			"reason":"the remux to Matroska is switched off by PLAYDOCARR_REMUX_FIX=off; removing it or setting on turns it back on"}]},
		"counts":{"done":1},
		"fixes":[{"id":"f1","source_id":"a","title":"First film","state":"done","remedy":"remux_to_mkv"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Another file type (remux to MKV) fix: off — the remux to Matroska is switched off by PLAYDOCARR_REMUX_FIX=off",
		"fix: Another file type (remux to MKV): every stream is copied unchanged, bit for bit, into a Matroska file; the original stays"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if !strings.Contains(fixUsage, "a remux to MKV beside the original — while the remux is on") {
		t.Error("playdocarr fix's usage does not name the remux")
	}
}

func TestCLIPrintsTheFixPreview(t *testing.T) {
	var out bytes.Buffer
	err := printFixPreview(&out, []byte(`{"source_id":"s1","copy_name":"Film (2023) - direct play.mkv","tile":"together",
		"tile_reason":"every video is named like the folder","default_version":"copy",
		"default_reason":"the copy's name sorts first","server_version":""}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"copy name: Film (2023) - direct play.mkv (the original keeps its name)",
		"one title with the original", "every video is named like the folder", "plays by default: the copy",
		"media server version: unknown"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "to show it as one title") {
		t.Fatalf("advice line without tile_advice:\n%s", out.String())
	}

	// A file name keeps the copy apart: the advice follows the reason.
	out.Reset()
	err = printFixPreview(&out, []byte(`{"source_id":"s1","copy_name":"Sample Film (2021) - direct play.mkv","tile":"uncertain",
		"tile_reason":"after the folder's name, the file goes on with a bracketed tag","default_version":"original",
		"tile_advice":"\"Sample Film (2021) [Remux-2160p].mkv\" is what keeps the copy apart. This service never renames files.",
		"server_version":"10.11.0"}`))
	if err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "goes on with a bracketed tag\n           to show it as one title: \"Sample Film (2021) [Remux-2160p].mkv\" is what keeps the copy apart. This service never renames files.\nplays by default") {
		t.Fatalf("advice:\n%s", s)
	}

	// A library that replaces originals: the note replaces "the original keeps its name".
	out.Reset()
	err = printFixPreview(&out, []byte(`{"source_id":"s1","copy_name":"Film (2023) - direct play.mkv","tile":"together",
		"default_version":"copy","server_version":"",
		"original_note":"The original will be deleted 3 days after the copy is verified; the picture data this fix drops cannot come back."}`))
	if err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Contains(s, "keeps its name") || !strings.Contains(s, "takes the original's name") ||
		!strings.Contains(s, "original:  The original will be deleted 3 days") {
		t.Fatalf("replace preview:\n%s", s)
	}
}

func TestCLIUndoesOneFix(t *testing.T) {
	var posted []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/settings/placement":
			fmt.Fprint(w, `{"libraries":[{"root":"/media","settings":{"retention_days":14}},{"root":"/media/films/","settings":{"retention_days":30}},
				{"root":"/media/f","settings":{"retention_days":2}}]}`)
		case r.Method == "POST" && r.URL.Path == "/api/v1/fixes/f1/undo":
			posted = append(posted, r.URL.Path)
			w.WriteHeader(202)
			fmt.Fprint(w, `{"undo":{"job_id":"u1","op":"undo_keep_both","state":"done","note":"copy moved to its hidden name"},
				"fix":{"id":"f1","title":"A film","state":"undone","local_path":"/media/films/A film/A film.mkv",
					"result":{"sibling":"/media/films/A film/A film - direct play.mkv"}}}`)
		case r.Method == "POST" && r.URL.Path == "/api/v1/fixes/f2/undo":
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error":"refused","message":"the hidden name is gone; nothing was changed. A person may remove A film - direct play.mkv by hand"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)

	var out bytes.Buffer
	if err := fixUndo(&out, "f1"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"undone: A film", "the copy A film - direct play.mkv is hidden from the library at once",
		"until a retention purge a person starts deletes it, 30 days after the undo at the earliest (the automatic purge does not act on this library now, so nothing deletes it on its own; see playdocarr purge); the original is untouched", "journal u1: copy moved to its hidden name"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if len(posted) != 1 {
		t.Fatalf("posted %v", posted)
	}
	err := fixUndo(&out, "f2")
	if err == nil || !strings.Contains(err.Error(), "not undone: server answered 409") || !strings.Contains(err.Error(), "remove A film - direct play.mkv by hand") {
		t.Fatalf("refusal: %v", err)
	}
	if !strings.Contains(fixUsage, "playdocarr fix undo FIX_ID") || !strings.Contains(usage, "playdocarr fix undo FIX_ID") {
		t.Fatal("playdocarr fix undo missing from the help")
	}
	if err := fixCmd([]string{"undo"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("undo without an id: %v", err)
	}
	if got, _ := libraryRetention([]byte(`{"libraries":[{"root":"/media","settings":{"retention_days":14}}]}`), "/other/x.mkv"); got != -1 {
		t.Fatalf("a file outside every library: %d", got)
	}
	if got, auto := libraryRetention([]byte(`{"libraries":[{"root":"/media","settings":{"retention_days":0}}]}`), "/media/x.mkv"); got != 0 || auto {
		t.Fatalf("a library kept 0 days: %d %t", got, auto)
	}
	if got, auto := libraryRetention([]byte(`{"libraries":[{"root":"/media","undone_copies_purge":true,"delete_waits":true,"settings":{"retention_days":3,"auto_purge":true}}]}`), "/media/x.mkv"); got != 3 || !auto {
		t.Fatalf("a library with the purge consent: %d %t", got, auto)
	}
	if _, auto := libraryRetention([]byte(`{"libraries":[{"root":"/media","undone_copies_purge":false,"delete_waits":true,"settings":{"auto_purge":true}}]}`), "/media/x.mkv"); auto {
		t.Fatal("a purge consent that does not act yet is told as acting")
	}
	if a, b, c := waitsText(false, true), waitsText(true, true), waitsText(true, false); a != "" || !strings.Contains(b, "undone copies only") || !strings.Contains(c, "nothing is deleted") {
		t.Fatalf("%q %q %q", a, b, c)
	}
}

func TestCLIListsAnUndoneFix(t *testing.T) {
	var out bytes.Buffer
	printFixes(&out, []byte(`{"worker":{"on":true},"counts":{"undone":1,"done":1},
		"fixes":[{"id":"f1","title":"A film","state":"undone","undone_at":"2026-01-02T03:04:00Z","purge_at":"2026-01-16T12:04:00Z"},
			{"id":"f2","title":"B film","state":"done","result":{"sibling":"/m/B - direct play.mkv"},
			 "regression":{"reason":"HDR drops to SDR","checked":"2026-01-02T00:00:00Z"},"undoable":true}]}`))
	for _, want := range []string{"undone 1;", "[undone] f1  A film — copy undone", "the original is untouched", "a retention purge may delete it from 2026-01-16", "undo this copy: playdocarr fix undo f2"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}

// An SRT sidecar's undo is told as subtitles removed, in the list and after
// playdocarr fix undo: the subtitle file, the film untouched, never a copy undone.
func TestCLITellsASidecarsUndoAsSubtitlesRemoved(t *testing.T) {
	var out bytes.Buffer
	printFixes(&out, []byte(`{"worker":{"on":true},"counts":{"undone":1,"done":1},
		"fixes":[{"id":"f1","title":"A film","remedy":"srt_sidecar","state":"undone","undone_at":"2026-01-02T03:04:00Z"},
			{"id":"f2","title":"B film","remedy":"srt_sidecar","state":"done","result":{"sibling":"/m/B.eng.srt"},
			 "regression":{"reason":"not right","checked":"2026-01-02T00:00:00Z"},"undoable":true}]}`))
	got := out.String()
	for _, want := range []string{"[undone] f1  A film — subtitles removed ", "hidden from the library; the film is untouched",
		"remove these subtitles: playdocarr fix undo f2"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "copy undone") || strings.Contains(got, "undo this copy") || strings.Contains(got, "original") {
		t.Errorf("a sidecar told as a copy:\n%s", got)
	}
	out.Reset()
	f := fixqueue.Record{ID: "f2", Title: "B film", Remedy: fixqueue.RemedySRTSidecar, Result: &fix.Result{Sibling: "/m/B.eng.srt"}}
	if err := printFixUndo(&out, f, swap.Record{JobID: "u1"}, 30, false); err != nil {
		t.Fatal(err)
	}
	got = out.String()
	for _, want := range []string{"subtitles removed: B film", "the subtitle file B.eng.srt is hidden from the library at once", "; the film is untouched"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "copy") || strings.Contains(got, "original") || strings.HasPrefix(got, "undone") {
		t.Errorf("a sidecar's undo told as a copy's:\n%s", got)
	}
	// On a library without a no-replace rename the journal's note says a
	// visible name was unlinked: of a sidecar, the subtitle file's.
	out.Reset()
	linkOnly := swap.Record{JobID: "u2", Note: "this filesystem has no no-replace rename, so the copy's visible name /m/B.eng.srt" +
		" was unlinked; its data stays under the hidden name /m/.B.eng.srt.dpd until a retention purge a person starts removes it"}
	if err := printFixUndo(&out, f, linkOnly, 30, false); err != nil {
		t.Fatal(err)
	}
	got = out.String()
	if !strings.Contains(got, "journal u2: this filesystem has no no-replace rename, so the subtitle file's visible name /m/B.eng.srt was removed;"+
		" its hidden link stays as /m/.B.eng.srt.dpd until a retention purge a person starts removes it") ||
		strings.Contains(got, "copy") || strings.Contains(got, "unlinked") {
		t.Errorf("a sidecar's link-only undo note:\n%s", got)
	}
	// A film copy's note keeps its own words.
	out.Reset()
	film := fixqueue.Record{ID: "f3", Title: "C film", Result: &fix.Result{Sibling: "/m/C - direct play.mkv"}}
	if err := printFixUndo(&out, film, linkOnly, 30, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "so the copy's visible name") {
		t.Errorf("a copy's link-only undo note:\n%s", out.String())
	}
}

// A replace that stopped says why and where the original is, offers no undo
// the server would refuse, and no undo calls its original untouched.
func TestCLISaysWhereAStoppedReplaceLeftTheFiles(t *testing.T) {
	var out bytes.Buffer
	printFixes(&out, []byte(`{"worker":{"on":true},"counts":{"done":3,"undone":3},"fixes":[
		{"id":"f1","title":"A","state":"done","undoable":false,"result":{"sibling":"/m/A - copy.mkv","replaced":true,"original_at":"/m/.held-a"},
		 "later_replace":{"stopped":"the two names do not hold what the exchange left"},
		 "regression":{"reason":"HDR drops to SDR","checked":"2026-01-02T00:00:00Z"}},
		{"id":"f2","title":"B","state":"done","undoable":false,"result":{"sibling":"/m/B - copy.mkv","replaced":true,"original_at":"/m/.held-b","original_unsure":true},
		 "delete_original":{"note":"the original could not be moved yet"}},
		{"id":"f3","title":"C","state":"done","undoable":true,"result":{"sibling":"/m/C - copy.mkv","original_unsure":true}},
		{"id":"f4","title":"D","state":"undone","undone_at":"2026-01-02T03:04:00Z","result":{"replaced":true}},
		{"id":"f5","title":"E","state":"undone","undone_at":"2026-01-02T03:04:00Z","result":{"original_at":"/m/.held-e"}},
		{"id":"f6","title":"F","state":"undone","undone_at":"2026-01-02T03:04:00Z","result":{},"later_replace":{"stopped":"the film changed"}}]}`))
	got := out.String()
	for _, want := range []string{
		"      replacing the original stopped: the two names do not hold what the exchange left\n      the original is at /m/.held-a\n",
		"      the original could not be moved yet\n      the original may be at /m/.held-b\n",
		"      the original was not found, so where it is now is not known\n",
		"hidden from the library; the original has its name back",
		"hidden from the library; this did not bring the original back: the original is at /m/.held-e",
		"hidden from the library; this did not touch the original",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "untouched") || strings.Contains(got, "playdocarr fix undo f1") {
		t.Errorf("an original called untouched, or a refused undo offered:\n%s", got)
	}
}

// confirm and reject say what happened to a test of a kind (its films wait
// for their own release; the kind waits on the device and a wrong decision
// asks what now) apart from a whole-batch canary.
func TestCLIConfirmAndRejectSayWhatHappensToTheKind(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/fixes/k1/confirm":
			fmt.Fprint(w, `{"id":"k1","title":"A film","batch":"pl1/p7_to_p81","plan_id":"pl1","state":"done"}`)
		case "/api/v1/fixes/b1/confirm":
			fmt.Fprint(w, `{"id":"b1","title":"B film","batch":"pl2","plan_id":"pl2","state":"done"}`)
		case "/api/v1/fixes/k1/reject":
			fmt.Fprint(w, `{"fix":{"id":"k1","title":"A film"},"cancelled":0,"wrong_decision":"dw1"}`)
		case "/api/v1/fixes/b1/reject":
			fmt.Fprint(w, `{"fix":{"id":"b1","title":"B film"},"cancelled":2,"regression_decision":"dr1"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	var out bytes.Buffer
	for _, c := range []struct {
		do      func(io.Writer, string) error
		id      string
		want    string
		notWant string
	}{
		{fixConfirm, "k1", "released by your own answer: playdocarr decision list", "rest of its batch"},
		{fixConfirm, "b1", "the rest of its batch may run", "remembers"},
		{fixReject, "k1", "this kind of fix now waits on the device, in every open plan; what may help: playdocarr decision list (decision dw1)", "no other batch touched"},
		{fixReject, "b1", "2 fixes of its batch cancelled, no other batch touched", "waits on the device"},
	} {
		out.Reset()
		if err := c.do(&out, c.id); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), c.want) || strings.Contains(out.String(), c.notWant) {
			t.Errorf("%s: %s", c.id, out.String())
		}
	}
}
