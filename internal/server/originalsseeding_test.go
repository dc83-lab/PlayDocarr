package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func seedingCounts(m map[string]any) [4]any {
	return [4]any{m["films"], m["not_seeding"], m["seeding"], m["not_known"]}
}

// The films the latest report says a fix may help are counted by what is read of
// each now: one name = not seeding, another link = seeding, unreadable = not
// known. A film that has its copy waits for nothing. Without a report nothing is
// known, and no number is made up.
func TestOriginalsSeedingCountsWhatIsRead(t *testing.T) {
	ff := &fakeFixer{}
	rig := newRigWithFixes(t, "", ff.run)
	url := rig.url + "/api/v1/settings/originals/" + LibraryID(rig.root) + "/seeding"
	resp, m := do(t, "GET", url, "", "")
	if resp.StatusCode != 200 || m["known"] != false || m["reason"] == nil || seedingCounts(m) != [4]any{0.0, 0.0, 0.0, 0.0} {
		t.Fatalf("no report: %d %v", resp.StatusCode, m)
	}

	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	_, m = do(t, "GET", url, "", "")
	if m["known"] != true || m["report_at"] == nil || seedingCounts(m) != [4]any{2.0, 2.0, 0.0, 0.0} {
		t.Fatalf("two films with one name each: %v", m)
	}

	var films []string
	was := linkCount
	t.Cleanup(func() { linkCount = was })
	linkCount = func(p string) (int, error) { films = append(films, p); return was(p) }
	do(t, "GET", url, "", "")
	if len(films) != 2 {
		t.Fatalf("read %v", films)
	}
	linkCount = was
	if err := os.Link(films[0], filepath.Join(t.TempDir(), "torrent.mkv")); err != nil {
		t.Fatal(err)
	}
	if _, m := do(t, "GET", url, "", ""); seedingCounts(m) != [4]any{2.0, 1.0, 1.0, 0.0} {
		t.Fatalf("one linked elsewhere: %v", m)
	}
	linkCount = func(p string) (int, error) {
		if p == films[1] {
			return 0, errors.New("permission denied")
		}
		return was(p)
	}
	if _, m := do(t, "GET", url, "", ""); seedingCounts(m) != [4]any{2.0, 0.0, 1.0, 1.0} {
		t.Fatalf("one unreadable: %v", m)
	}
	linkCount = was

	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+rep["id"].(string)+`"}`)
	waitDone(t, rig.url, 2)
	do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	if _, m := do(t, "GET", url, "", ""); m["films"] != 1.0 {
		t.Fatalf("a film with its copy is still counted: %v", m)
	}
	if resp, _ := do(t, "GET", rig.url+"/api/v1/settings/originals/000000000000/seeding", "", ""); resp.StatusCode != 404 {
		t.Fatalf("unknown library: %d", resp.StatusCode)
	}
}

// The page offers the two ways, the recommended one marked, and reads the counts
// only once Replace is picked. It never promises a film takes no double space.
func TestUIReplaceWays(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	block := slice(t, js, "const REPLACE_WAYS = [", "// Replacing needs one fact first")
	for _, w := range replaceWays {
		mustContain(t, "REPLACE_WAYS", block, "['"+w.Way+"', '"+w.Text+"', "+map[bool]string{true: "true", false: "false"}[w.Recommended]+"]")
	}
	mustContain(t, "app.js", js, "${torrentQuestionHTML(o)}\n      ${replaceWaysHTML(o)}", "if (rep) loadSeedingCount(fs);",
		"json.replace_when = (picked('ow') || {}).value || 'per_film';")
	mustContain(t, "seedingCountText", block, "if (!n.known) return", "Not known: ${n.not_known} — treated as still seeding.",
		"Each takes twice its space until its original is deleted, after the time you choose below at the earliest")
	if low := strings.ToLower(block); strings.Contains(low, "no double") || strings.Contains(low, "no extra space") {
		t.Error("the page promises that no double space appears")
	}
}
