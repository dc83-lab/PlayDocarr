package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCLISetsTheMemberDiskOptIn(t *testing.T) {
	for arg, want := range map[string]bool{"on": true, "off": false} {
		_, body, err := placementBody([]string{"--root", "abc", "--member-disk-replace", arg})
		if err != nil || body["member_disk_replace"] != want || len(body) != 1 {
			t.Fatalf("%s: %v %v", arg, body, err)
		}
	}
	if _, _, err := placementBody([]string{"--root", "abc", "--member-disk-replace", "yes"}); err == nil {
		t.Fatal("--member-disk-replace yes was taken")
	}
}

// The library's lines say whether replacing through the pool's disk is on, why it
// cannot be, and the server's own list of what to know; a library that is not on
// a pool says nothing of it.
func TestCLIPrintsTheMemberDiskOptIn(t *testing.T) {
	for name, c := range map[string]struct {
		lib       string
		want, not []string
	}{
		"off, possible": {`"settings":{},"member_disk":{"available":true,"caveats":["keep the scan on"]}`,
			[]string{"replace through the pool's disk: off\n", "- keep the scan on"}, nil},
		"off, not possible": {`"settings":{},"member_disk":{"available":false,"reason":"a disk is gone","caveats":["keep the scan on"]}`,
			[]string{"off, not possible here: a disk is gone"}, []string{"keep the scan on"}},
		"on, stopped qualifying": {`"settings":{"member_disk_replace":true},"member_disk":{"available":false,"reason":"a disk is gone","caveats":["keep the scan on"]}`,
			[]string{"on, but it cannot act now: a disk is gone", "- keep the scan on"}, nil},
		"not a pool": {`"settings":{},"placement_note":"the copy goes side by side"`,
			[]string{"note: the copy goes side by side"}, []string{"pool's disk"}},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := printPlacement(&out, []byte(`{"libraries":[{"id":"abc","root":"/pool/films",`+c.lib+`}]}`)); err != nil {
				t.Fatal(err)
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("missing %q in:\n%s", w, out.String())
				}
			}
			for _, w := range c.not {
				if strings.Contains(out.String(), w) {
					t.Errorf("says %q in:\n%s", w, out.String())
				}
			}
		})
	}
}

// The journal, the purge list and the fix list name a job on a pool's disk by the
// library's path and the disk.
func TestCLINamesThePoolPathAndDisk(t *testing.T) {
	var out bytes.Buffer
	if err := printJournal(&out, []byte(`{"records":[{"job_id":"a-1","op":"replace","path":"/disks/1/films/A.mkv","state":"done",
		"pool_path":"/pool/films/A.mkv","disk":"/disks/1","updated_at":"2026-01-02T03:04:05Z"}]}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "a-1  /pool/films/A.mkv (on the pool's disk /disks/1)") {
		t.Errorf("journal:\n%s", out.String())
	}
	out.Reset()
	if err := printPurgeList(&out, []byte(`{"items":[{"kind":"held_original","state":"kept","job_id":"a-1",
		"name":"/disks/1/films/.A.mkv.dpd","pool_name":"/pool/films/.A.mkv.dpd","disk":"/disks/1"}]}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "/pool/films/.A.mkv.dpd (on the pool's disk /disks/1)") {
		t.Errorf("purge list:\n%s", out.String())
	}
	out.Reset()
	if err := printFixes(&out, []byte(`{"worker":{"on":true},"counts":{"done":2},"fixes":[
		{"id":"f1","title":"A","state":"done","result":{"replaced":true,"disk":"/disks/1"}},
		{"id":"f2","title":"B","state":"done","placement_note":"the copy goes side by side","result":{}}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"on the pool's disk /disks/1", "the copy goes side by side"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}
