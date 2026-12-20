package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCLIPrintsTheJournal(t *testing.T) {
	var out bytes.Buffer
	err := printJournal(&out, []byte(`{"records":[
		{"job_id":"f2-1","op":"keep_both","path":"/library/b - direct play.mkv","state":"conflict",
			"note":"the sibling name holds a different file; nothing was touched","updated_at":"2026-01-02T03:05:05Z"},
		{"job_id":"j0","path":"/library/a.mkv","state":"done","updated_at":"2026-01-02T03:04:05Z"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[conflict] keep_both f2-1  /library/b - direct play.mkv — the sibling name holds a different file; nothing was touched",
		"[done] replace j0  /library/a.mkv"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	// A subtitle file's link-only undo is told in subtitle words; a copy's
	// identical note keeps its own.
	out.Reset()
	note := `this filesystem has no no-replace rename, so the copy's visible name /library/B.eng.srt was unlinked;` +
		` its data stays under the hidden name /library/.B.eng.srt.dpd until a retention purge a person starts removes it`
	err = printJournal(&out, []byte(`{"records":[
		{"job_id":"u1","op":"undo_keep_both","undoes":"f5-1","path":"/library/B.eng.srt","state":"done","subtitle_file":true,
			"note":"`+note+`","updated_at":"2026-01-02T03:05:05Z"},
		{"job_id":"u2","op":"undo_keep_both","undoes":"f6-1","path":"/library/C - direct play.mkv","state":"done",
			"note":"`+note+`","updated_at":"2026-01-02T03:04:05Z"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("two lines: %q", out.String())
	}
	if want := "undo_keep_both (subtitle file) u1  /library/B.eng.srt (undoes f5-1) — this filesystem has no no-replace rename," +
		" so the subtitle file's visible name /library/B.eng.srt was removed; its hidden link stays as /library/.B.eng.srt.dpd" +
		" until a retention purge a person starts removes it"; !strings.Contains(lines[0], want) ||
		strings.Contains(lines[0], "copy") || strings.Contains(lines[0], "unlinked") {
		t.Errorf("a subtitle file's link-only undo:\n%s\nwant %q", lines[0], want)
	}
	if !strings.Contains(lines[1], "undo_keep_both u2") || !strings.Contains(lines[1], "so the copy's visible name") {
		t.Errorf("a copy's note keeps its words:\n%s", lines[1])
	}
	out.Reset()
	printJournal(&out, []byte(`{"records":[]}`))
	if !strings.Contains(out.String(), "no placements") {
		t.Fatalf("empty journal: %q", out.String())
	}
	for in, want := range map[[2]any]string{{"", 0}: "/journal", {"done", 0}: "/journal?state=done", {"conflict", 5}: "/journal?limit=5&state=conflict"} {
		if got := journalPath(in[0].(string), in[1].(int)); got != want {
			t.Fatalf("journalPath(%v) = %s, want %s", in, got, want)
		}
	}
}
