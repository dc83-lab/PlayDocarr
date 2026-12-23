package server

import (
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
)

// The replace choice carries the two answers it may need, saved in one step:
// whether a torrent client seeds from the files, and the pool-disk opt-in.
// A refused save stores none of them.
func TestReplaceChoiceSavesItsAnswersTogether(t *testing.T) {
	pool := linkOnly
	pool.Member = &fsops.MemberProbe{Qualified: true}
	f := &fakeFS{caps: map[string]fsops.Capabilities{"/lib/p": pool}, calls: map[string]int{}}
	s, h := newProbeServer(t, nil, f, "/lib/p")
	s.ProbeRoots(func(string, ...any) {})
	url := h.URL + "/api/v1/settings/originals/" + LibraryID("/lib/p")

	_, m := do(t, "GET", url, "", "")
	if m["shared_path"] != nil || m["member_disk_replace"] != false || sub(m, "member_disk")["available"] != true {
		t.Fatalf("before: %v", m)
	}
	if resp, m := do(t, "PUT", url, "", `{"choice":"replace","keep_original_days":3,"member_disk_replace":true}`); resp.StatusCode != 400 || fieldsOf(m)[0] != "shared_path" {
		t.Fatalf("the torrent question unanswered: %d %v", resp.StatusCode, m)
	}
	if resp, m := do(t, "PUT", url, "", `{"choice":"replace","keep_original_days":3,"shared_path":true,"member_disk_replace":true}`); resp.StatusCode != 400 || fieldsOf(m)[0] != "shared_path" {
		t.Fatalf("a client seeds from these files: %d %v", resp.StatusCode, m)
	}
	if _, m := do(t, "GET", url, "", ""); m["shared_path"] != nil || m["member_disk_replace"] != false || sub(m, "originals")["choice"] != "report_only" {
		t.Fatalf("a refused save left something: %v", m)
	}
	resp, m := do(t, "PUT", url, "", `{"choice":"replace","keep_original_days":3,"shared_path":false,"member_disk_replace":true}`)
	if resp.StatusCode != 200 || m["shared_path"] != false || m["member_disk_replace"] != true || sub(m, "originals")["choice"] != "replace" {
		t.Fatalf("saved: %d %v", resp.StatusCode, m)
	}
}

// A replace preset stored by a version that could not replace never acts by
// itself after the upgrade: the library is report only, says why, and replaces
// only once the owner chooses again.
func TestAReplaceStoredBeforeItWorkedIsConfirmedOnce(t *testing.T) {
	f := &fakeFS{caps: map[string]fsops.Capabilities{"/lib/p": fullCaps}, calls: map[string]int{}}
	s, h := newProbeServer(t, nil, f, "/lib/p")
	s.ProbeRoots(func(string, ...any) {})
	no := false
	old := placement.Defaults()
	old.Preset, old.SharedPath, old.RetentionDays = placement.ReplaceKeep, &no, 3
	if err := s.saveDoc(settingPlacementPrefix+"/lib/p", old); err != nil {
		t.Fatal(err)
	}
	if ps, _, err := s.PlacementSettings("/lib/p"); err != nil || ps.Preset != placement.ReportOnly || !ps.ReplaceUnconfirmed {
		t.Fatalf("what the fixes read: %+v %v", ps, err)
	}
	url := h.URL + "/api/v1/settings/originals/" + LibraryID("/lib/p")
	if _, m := do(t, "GET", url, "", ""); sub(m, "originals")["choice"] != "report_only" || m["replace_note"] != placement.ReplaceUnconfirmedNote {
		t.Fatalf("before: %v", m)
	}
	// A client cannot confirm it by sending the server's own marks.
	place := h.URL + "/api/v1/settings/placement/" + LibraryID("/lib/p")
	do(t, "PUT", place, "", `{"replace_since":"2026-12-01T00:00:00Z"}`)
	if ps, _, _ := s.PlacementSettings("/lib/p"); ps.Preset != placement.ReportOnly {
		t.Fatalf("a sent mark confirmed it: %+v", ps)
	}
	resp, m := do(t, "PUT", url, "", `{"choice":"replace","keep_original_days":3,"shared_path":false}`)
	if resp.StatusCode != 200 || sub(m, "originals")["choice"] != "replace" || m["replace_note"] != nil {
		t.Fatalf("chosen again: %d %v", resp.StatusCode, m)
	}
	if ps, _, _ := s.PlacementSettings("/lib/p"); !ps.Preset.IsReplace() || ps.ReplaceSince == nil || ps.ReplaceUnconfirmed {
		t.Fatalf("after: %+v", ps)
	}
}
