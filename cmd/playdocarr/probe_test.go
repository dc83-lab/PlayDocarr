package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCLIPrintsTheMemberDiskProbe(t *testing.T) {
	var out bytes.Buffer
	err := printProbes(&out, []byte(`{"probes":[{"id":"aaa","root":"/pool/films","probe":{"probed_at":"2026-01-05T12:00:00Z",
		"capabilities":{"link_no_replace":true,"member":{"qualified":false,"reason":"1 of 2 disks of the pool do not qualify","mount_point":"/pool",
			"pool":{"version":"2.42.0","cache_files":"off","cache_writeback":"false","cache_attr":1,"cache_entry":2,"inodecalc":"hybrid-hash"},
			"branches":[{"path":"/disks/1","mode":"RW","fs_type":"xfs","qualified":true},
				{"path":"/disks/2","mode":"RW","qualified":false,"reason":"this service does not see it"}]}}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"replace via member disk: no  (1 of 2 disks of the pool do not qualify)",
		"mergerfs 2.42.0 at /pool; cache.files=off cache.writeback=false cache.attr=1 cache.entry=2 inodecalc=hybrid-hash",
		"/disks/1 (RW, xfs): ok", "/disks/2 (RW, unknown): no  (this service does not see it)"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestCLIPrintsEachRootsProbeAndAllowedPresets(t *testing.T) {
	var out bytes.Buffer
	err := printProbes(&out, []byte(`{"probes":[
		{"id":"aaa","root":"/media/films","probe":{"probed_at":"2026-01-05T12:00:00Z",
			"capabilities":{"dir":"/media/films","exchange":false,"exchange_error":"refused","move_no_replace":false,"move_error":"refused",
				"link_no_replace":true,"exchange_dpd":false,"fs_type":"fuse"}},
		 "allowed_presets":[{"preset":"report_only","allowed":true},{"preset":"side_by_side","allowed":true},
			{"preset":"replace_keep_seeding","allowed":false,"reason":"replace gate not passed"}],"strongest_policy":"keep-both"},
		{"id":"bbb","root":"/media/shows","probe":null,"allowed_presets":[{"preset":"side_by_side","allowed":false,"reason":"probe has not run yet"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"aaa  /media/films", "filesystem fuse (shown only, never decides)",
		"move without replace: no  (refused)", "link without replace: yes", "side_by_side           allowed",
		"replace_keep_seeding   not allowed: replace gate not passed", "not probed yet: playdocarr probe /media/shows",
		"side_by_side           not allowed: probe has not run yet"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}
