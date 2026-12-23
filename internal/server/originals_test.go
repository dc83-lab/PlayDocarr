package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// openGate has the replace gate open for one test, as a release has it.
func openGate(t *testing.T) { gate(t, true) }

// shutGate shuts it for one test through the package's test hook.
func shutGate(t *testing.T) { gate(t, false) }

func gate(t *testing.T, open bool) {
	t.Helper()
	was := gateShutForTests
	gateShutForTests = !open
	t.Cleanup(func() { gateShutForTests = was })
}

// Retention 0 is a valid choice: at the first idle moment after the copy is
// verified and published.
func TestPlacementAcceptsRetentionZero(t *testing.T) {
	r := newPrefsRig(t, "/library/films")
	id := LibraryID("/library/films")
	code, m := r.call("PUT", "/settings/placement/"+id, `{"preset":"side_by_side","retention_days":0}`)
	if code != 200 || sub(m, "settings")["retention_days"] != 0.0 {
		t.Fatalf("%d %v", code, m)
	}
	r.restart()
	if _, m := r.call("GET", "/settings/placement", ""); sub(m["libraries"].([]any)[0].(map[string]any), "settings")["retention_days"] != 0.0 {
		t.Fatalf("after restart: %v", m)
	}
}

// The purge consent's time is the server's: stamped when it turns on, kept
// while it stays on, cleared when it turns off; a date a client sends is not
// taken.
func TestPlacementStampsThePurgeConsent(t *testing.T) {
	r := newPrefsRig(t, "/library/films")
	id := LibraryID("/library/films")
	_, m := r.call("GET", "/settings/placement", "")
	if ps := sub(m["libraries"].([]any)[0].(map[string]any), "settings"); ps["auto_purge"] != false || ps["auto_purge_since"] != nil {
		t.Fatalf("default: %v", ps)
	}
	code, m := r.call("PUT", "/settings/placement/"+id, `{"auto_purge":true,"auto_purge_since":"2020-01-01T00:00:00Z"}`)
	if ps := sub(m, "settings"); code != 200 || ps["auto_purge"] != true || ps["auto_purge_since"] != "2026-01-05T12:00:00Z" {
		t.Fatalf("on: %d %v", code, m)
	}
	r.now = r.now.Add(72 * time.Hour)
	_, m = r.call("PUT", "/settings/placement/"+id, `{"retention_days":3}`)
	if ps := sub(m, "settings"); ps["auto_purge_since"] != "2026-01-05T12:00:00Z" {
		t.Fatalf("re-dated: %v", ps)
	}
	_, m = r.call("PUT", "/settings/placement/"+id, `{"auto_purge":false}`)
	if ps := sub(m, "settings"); ps["auto_purge"] != false || ps["auto_purge_since"] != nil {
		t.Fatalf("off: %v", ps)
	}
}

func TestOriginalsChoiceWhileTheGateIsShut(t *testing.T) {
	shutGate(t)
	r := newPrefsRig(t, "/library/films", "/library/series")
	code, m := r.call("GET", "/settings/originals", "")
	libs, _ := m["libraries"].([]any)
	if code != 200 || len(libs) != 2 || m["replace_enabled"] != false || len(m["suggested_keep_days"].([]any)) != 3 {
		t.Fatalf("list: %d %v", code, m)
	}
	films := libs[0].(map[string]any)
	if o := sub(films, "originals"); o["choice"] != "report_only" || o["keep_original_days"] != 14.0 || o["auto_purge"] != false ||
		films["replace_note"] == nil {
		t.Fatalf("defaults: %v", films)
	}
	id := films["id"].(string)

	// Replace is refused with the plain reason; nothing is saved.
	code, m = r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","keep_original_days":3}`)
	if code != 409 || m["error"] != "replace_gate_closed" || m["message"] == "" {
		t.Fatalf("replace while shut: %d %v", code, m)
	}
	if _, m := r.call("GET", "/settings/originals/"+id, ""); m["saved"] != false {
		t.Fatalf("a refused replace saved: %v", m)
	}

	// Keep both works and is side by side.
	code, m = r.call("PUT", "/settings/originals/"+id, `{"choice":"keep_both"}`)
	if o := sub(m, "originals"); code != 200 || o["choice"] != "keep_both" || o["auto_purge"] != false || m["preset"] != "side_by_side" {
		t.Fatalf("keep both: %d %v", code, m)
	}
	if _, m := r.call("GET", "/settings/placement", ""); sub(m["libraries"].([]any)[0].(map[string]any), "settings")["preset"] != "side_by_side" {
		t.Fatalf("placement after keep both: %v", m)
	}

	// The library card's two saves never change each other's fields (product
	// surface §3: no setting silently changes another). The library's own save
	// sends no preset, so the choice stays; the choice keeps the days, floor
	// and label the library's save made.
	if code, m := r.call("PUT", "/settings/placement/"+id, `{"retention_days":5,"label":"dp","floor_bytes":7}`); code != 200 ||
		sub(m, "settings")["preset"] != "side_by_side" {
		t.Fatalf("library save moved the choice: %d %v", code, m)
	}
	// Report only is the third choice: it stops fixing, nothing else moves.
	code, m = r.call("PUT", "/settings/originals/"+id, `{"choice":"report_only"}`)
	if o := sub(m, "originals"); code != 200 || o["choice"] != "report_only" || o["auto_purge"] != false || m["preset"] != "report_only" ||
		o["keep_original_days"] != 5.0 {
		t.Fatalf("report only: %d %v", code, m)
	}
	if _, m := r.call("GET", "/settings/placement", ""); func() bool {
		ps := sub(m["libraries"].([]any)[0].(map[string]any), "settings")
		return ps["label"] != "dp" || ps["floor_bytes"] != 7.0 || ps["retention_days"] != 5.0
	}() {
		t.Fatalf("the choice changed the library's other fields: %v", m)
	}
	if _, m := r.call("GET", "/settings/originals", ""); len(m["choices"].([]any)) != 3 || m["choices"].([]any)[0] != "report_only" {
		t.Fatalf("choices: %v", m["choices"])
	}

	for _, c := range []struct {
		body string
		code int
	}{
		{`{"choice":"delete_everything"}`, 400},
		{`{"choice":"keep_both","colour":"blue"}`, 400},
		{`not json`, 400},
	} {
		if code, m := r.call("PUT", "/settings/originals/"+id, c.body); code != c.code {
			t.Errorf("%s: %d %v", c.body, code, m)
		}
	}
	if code, m := r.call("PUT", "/settings/originals/000000000000", `{"choice":"keep_both"}`); code != 404 || m["error"] != "unknown_library" {
		t.Fatalf("unknown library: %d %v", code, m)
	}
	if code, _ := r.call("GET", "/settings/originals/000000000000", ""); code != 404 {
		t.Fatalf("unknown library read: %d", code)
	}
}

func TestOriginalsChoiceReplaceWithTheGateOpen(t *testing.T) {
	openGate(t)
	r := newPrefsRig(t, "/library/films")
	r.probe("/library/films", fullCaps)
	id := LibraryID("/library/films")

	// Replace needs the seeding question answered first.
	code, m := r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","keep_original_days":3}`)
	if f := fieldsOf(m); code != 400 || m["error"] != "invalid_settings" || len(f) != 1 || f[0] != "shared_path" {
		t.Fatalf("unanswered: %d %v", code, m)
	}
	if code, _ := r.call("PUT", "/settings/placement/"+id, `{"shared_path":false}`); code != 200 {
		t.Fatal(code)
	}
	code, m = r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","keep_original_days":3}`)
	o := sub(m, "originals")
	if code != 200 || o["choice"] != "replace" || o["keep_original_days"] != 3.0 || o["auto_purge"] != true ||
		o["auto_purge_since"] != "2026-01-05T12:00:00Z" || m["preset"] != "wait_for_one_link" || m["replace_note"] != nil {
		t.Fatalf("replace: %d %v", code, m)
	}
	// Days absent: the library's days stay; 0 is accepted.
	r.now = r.now.Add(time.Hour)
	_, m = r.call("PUT", "/settings/originals/"+id, `{"choice":"replace"}`)
	if o := sub(m, "originals"); o["keep_original_days"] != 3.0 || o["auto_purge_since"] != "2026-01-05T12:00:00Z" {
		t.Fatalf("days absent: %v", m)
	}
	_, m = r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","keep_original_days":0}`)
	if o := sub(m, "originals"); o["keep_original_days"] != 0.0 {
		t.Fatalf("0 days: %v", m)
	}
	if code, m := r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","keep_original_days":-1}`); code != 400 || fieldsOf(m)[0] != "keep_original_days" {
		t.Fatalf("negative days: %d %v", code, m)
	}
	// The two ways to replace: named, kept by a save that names none, and only with replace.
	if o := sub(m, "originals"); o["replace_when"] != "per_film" {
		t.Fatalf("the default way: %v", o)
	}
	code, m = r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","replace_when":"at_once"}`)
	if o := sub(m, "originals"); code != 200 || o["replace_when"] != "at_once" || m["preset"] != "replace_keep_seeding" {
		t.Fatalf("at once: %d %v", code, m)
	}
	if _, m := r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","keep_original_days":3}`); m["preset"] != "replace_keep_seeding" {
		t.Fatalf("a save of the days changed the way: %v", m)
	}
	for _, body := range []string{`{"choice":"replace","replace_when":"later"}`, `{"choice":"keep_both","replace_when":"per_film"}`} {
		if code, m := r.call("PUT", "/settings/originals/"+id, body); code != 400 || fieldsOf(m)[0] != "replace_when" {
			t.Errorf("%s: %d %v", body, code, m)
		}
	}
	if _, m := r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","replace_when":"per_film"}`); m["preset"] != "wait_for_one_link" {
		t.Fatalf("back to per film: %v", m)
	}
	_, m = r.call("GET", "/settings/originals", "")
	ways, _ := m["replace_ways"].([]any)
	if len(ways) != 2 || ways[0].(map[string]any)["way"] != "per_film" || ways[0].(map[string]any)["recommended"] != true ||
		ways[1].(map[string]any)["recommended"] != false {
		t.Fatalf("ways: %v", ways)
	}
	// A library a torrent client seeds from directly cannot replace.
	if code, _ := r.call("PUT", "/settings/originals/"+id, `{"choice":"keep_both"}`); code != 200 {
		t.Fatal(code)
	}
	if code, _ := r.call("PUT", "/settings/placement/"+id, `{"shared_path":true}`); code != 200 {
		t.Fatal(code)
	}
	if code, m := r.call("PUT", "/settings/originals/"+id, `{"choice":"replace"}`); code != 400 || fieldsOf(m)[0] != "shared_path" {
		t.Fatalf("seeded library: %d %v", code, m)
	}
}

// A replace choice is stored only where the root's stored probe allows it:
// refused with the reason when the root was not probed, the filesystem cannot
// exchange or the probe could not run, on the originals route and on the
// placement route alike. Nothing of a refused choice is kept.
func TestReplaceChoiceFollowsTheProbe(t *testing.T) {
	openGate(t)
	const root = "/library/films"
	id := LibraryID(root)
	r := newPrefsRig(t, root)
	if code, m := r.call("PUT", "/settings/placement/"+id, `{"shared_path":false}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	refused := func(when, reason string) {
		t.Helper()
		for _, c := range []struct{ path, body string }{
			{"/settings/originals/" + id, `{"choice":"replace","keep_original_days":3}`},
			{"/settings/placement/" + id, `{"preset":"wait_for_one_link","retention_days":3}`},
			{"/settings/placement/" + id, `{"preset":"replace_keep_seeding","retention_days":3}`},
		} {
			code, m := r.call("PUT", c.path, c.body)
			if msg, _ := m["message"].(string); code != 409 || m["error"] != "preset_not_allowed" || !strings.Contains(msg, reason) ||
				len(fieldsOf(m)) != 1 || fieldsOf(m)[0] != "preset" {
				t.Errorf("%s, %s: %d %v", when, c.body, code, m)
			}
		}
		_, m := r.call("GET", "/settings/originals/"+id, "")
		if o := sub(m, "originals"); m["preset"] != "report_only" || o["keep_original_days"] != 14.0 || o["auto_purge"] != false {
			t.Errorf("%s: a refused choice was stored: %v", when, m)
		}
	}
	refused("not probed", "has not run yet")
	r.probe(root, linkOnly)
	refused("no exchange", "refused the trial exchange")
	// The stored probe of an earlier run counts too.
	r.restart()
	refused("no exchange, after a restart", "refused the trial exchange")

	r.probe(root, fullCaps)
	code, m := r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","keep_original_days":3}`)
	if code != 200 || m["preset"] != "wait_for_one_link" || sub(m, "originals")["keep_original_days"] != 3.0 {
		t.Fatalf("a good probe: %d %v", code, m)
	}

	// The filesystem stops exchanging: choosing replace again is refused, while
	// the consent to delete can still be withdrawn and the library set back.
	r.probe(root, linkOnly)
	if code, m := r.call("PUT", "/settings/originals/"+id, `{"choice":"replace","keep_original_days":0}`); code != 409 || m["error"] != "preset_not_allowed" {
		t.Errorf("chosen again: %d %v", code, m)
	}
	if code, m := r.call("PUT", "/settings/placement/"+id, `{"auto_purge":false}`); code != 200 || sub(m, "settings")["auto_purge"] != false {
		t.Errorf("withdrawing the consent: %d %v", code, m)
	}
	if code, m := r.call("PUT", "/settings/originals/"+id, `{"choice":"keep_both"}`); code != 200 || m["preset"] != "side_by_side" {
		t.Errorf("back to keep both: %d %v", code, m)
	}
}

// With the gate shut the placement route still stores a replace preset on a
// root not probed yet (it cannot act), but not where the probe said no.
func TestReplacePresetWithTheGateShutStillFollowsABadProbe(t *testing.T) {
	const root = "/library/films"
	id, body := LibraryID(root), `{"preset":"wait_for_one_link","shared_path":false}`
	r := newPrefsRig(t, root)
	r.probe(root, linkOnly)
	if code, m := r.call("PUT", "/settings/placement/"+id, body); code != 409 || m["error"] != "preset_not_allowed" {
		t.Fatalf("a bad probe: %d %v", code, m)
	}
	r.probe(root, fullCaps)
	if code, m := r.call("PUT", "/settings/placement/"+id, body); code != 200 {
		t.Fatalf("a good probe: %d %v", code, m)
	}
}

func TestReplaceRefusalSaysWhyTheProbeCouldNotRun(t *testing.T) {
	openGate(t)
	p := &RootProbe{Error: "read-only file system"}
	if why := replaceRefusal(p, placement.Defaults()); !strings.Contains(why, "could not run: read-only file system") {
		t.Errorf("reason %q", why)
	}
	for _, a := range allowedPresets(p, placement.Defaults()) {
		if a.Preset.IsReplace() && (a.Allowed || a.Reason != replaceRefusal(p, placement.Defaults())) {
			t.Errorf("%+v", a)
		}
	}
	for _, a := range allowedPresets(&RootProbe{Capabilities: fullCaps}, placement.Defaults()) {
		if !a.Allowed || a.Reason != "" {
			t.Errorf("a good probe: %+v", a)
		}
	}
}

// The library card takes 0 days, says what 0 means, and shows whether the
// purge runs by itself; undo words tell 0 days from an unknown period.
func TestUIRetentionZeroAndConsent(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		`type="number" min="0" max="36500" step="1" data-f="retention_days"`,
		"0 = no wait: it may go at the first quiet moment after the copy is verified and published",
		"Automatic purge: ${s.auto_purge && l.delete_waits ? purgeWaits(l)", ": s.auto_purge ?", "only a purge you start deletes anything",
		"days === 0 ? 'as soon as the undo is done", "{days: Number.isInteger(d) && d >= 0 ? d : -1, auto: !!lib && lib.undone_copies_purge === true}",
		"esc(purgeWords(-1))", "await retentionDays(fx) : {days: -1}",
		// With the library's purge consent the undo words say it goes by itself.
		"this library deletes it by itself (the automatic purge you allowed in Settings)",
		"purgeWords(u.days, u.auto)", "purgeWords(DUNDO[d.id].days, DUNDO[d.id].auto)")
	if strings.Contains(js, "(nothing deletes it on its own)'") {
		t.Error("the undo words still say nothing deletes the copy, whatever the library's consent")
	}
	if strings.Contains(js, `min="1" step="1" data-f="retention_days"`) {
		t.Error("the retention field still refuses 0")
	}
}

// Only the owner chooses: an agent or a read token is refused, and every
// change of the consent is in the audit with who made it.
func TestOriginalsChoiceIsTheOwnersAndAudited(t *testing.T) {
	openGate(t)
	rig := newAuditRig(t, "")
	probeLibrary(t, rig)
	lib := rig.url + "/api/v1/settings/originals/" + LibraryID("/library")
	for _, who := range []string{"bot", "viewer"} {
		if status, _ := call(t, "PUT", lib, rig.secrets[who], "", `{"choice":"keep_both"}`); status != 403 {
			t.Fatalf("%s: %d", who, status)
		}
		if status, _ := call(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID("/library"), rig.secrets[who], "",
			`{"auto_purge":true}`); status != 403 {
			t.Fatalf("%s set auto_purge: %d", who, status)
		}
	}
	if status, _ := call(t, "GET", lib, rig.secrets["viewer"], "", ""); status != 200 {
		t.Fatalf("read: %d", status)
	}
	if status, m := call(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID("/library"), rig.secrets["admin"], "web",
		`{"shared_path":false}`); status != 200 {
		t.Fatalf("%d %v", status, m)
	}
	if status, m := call(t, "PUT", lib, rig.secrets["admin"], "web", `{"choice":"replace","keep_original_days":3}`); status != 200 {
		t.Fatalf("%d %v", status, m)
	}
	row := auditRows(t, rig)[0]
	if row.Route != "PUT /api/v1/settings/originals/{root}" || row.TokenName != "admin" || row.Role != store.RoleOwner ||
		row.Fields != "auto_purge,choice,keep_original_days" || row.Outcome != store.AuditOK || row.At.IsZero() {
		t.Fatalf("consent row: %+v", row)
	}
	// Changing only the days records no consent change.
	call(t, "PUT", lib, rig.secrets["admin"], "web", `{"choice":"replace","keep_original_days":14}`)
	if row := auditRows(t, rig)[0]; row.Fields != "choice,keep_original_days" {
		t.Fatalf("days only: %+v", row)
	}
	// Withdrawing it is recorded too.
	call(t, "PUT", lib, rig.secrets["admin"], "web", `{"choice":"keep_both"}`)
	if row := auditRows(t, rig)[0]; row.Fields != "auto_purge,choice" {
		t.Fatalf("withdrawn: %+v", row)
	}
}

// How long what may be deleted is kept, and the consent to delete by itself,
// are the owner's in person: an owner token used through the MCP bridge
// cannot change either (an agent could otherwise make a deletion come
// sooner), on the placement route or the originals route. Its other
// placement fields still change.
func TestRetentionAndConsentArePersonOnly(t *testing.T) {
	openGate(t)
	rig := newAuditRig(t, "")
	place := rig.url + "/api/v1/settings/placement/" + LibraryID("/library")
	lib := rig.url + "/api/v1/settings/originals/" + LibraryID("/library")
	admin := rig.secrets["admin"]
	if status, m := call(t, "PUT", place, admin, "web", `{"shared_path":false}`); status != 200 {
		t.Fatalf("%d %v", status, m)
	}
	for _, c := range []struct{ url, body, field string }{
		{place, `{"retention_days":0}`, "retention_days"},
		{place, `{"retention_days":30}`, "retention_days"},
		{place, `{"auto_purge":true}`, "auto_purge"},
		{lib, `{"choice":"replace","keep_original_days":0}`, "auto_purge"},
	} {
		status, m := call(t, "PUT", c.url, admin, "mcp", c.body)
		fields, _ := m["fields"].([]any)
		found := false
		for _, f := range fields {
			found = found || f == c.field
		}
		if status != 403 || m["error"] != "person_only" || !found {
			t.Fatalf("%s through mcp: %d %v", c.body, status, m)
		}
	}
	_, v := call(t, "GET", rig.url+"/api/v1/settings/placement", admin, "web", "")
	for _, l := range v["libraries"].([]any) {
		st := l.(map[string]any)["settings"].(map[string]any)
		if st["retention_days"] != 14.0 || st["auto_purge"] != false {
			t.Fatalf("changed through mcp: %v", st)
		}
	}
	// The same days sent again change nothing, and other fields still change.
	if status, m := call(t, "PUT", place, admin, "mcp", `{"retention_days":14,"label":"fixed"}`); status != 200 {
		t.Fatalf("%d %v", status, m)
	}
	// The person changes them.
	if status, m := call(t, "PUT", place, admin, "web", `{"retention_days":0}`); status != 200 {
		t.Fatalf("%d %v", status, m)
	}

	// The consent time is stamped by the server: a value a client sends,
	// person or agent, while the consent stays on changes nothing.
	_, m := call(t, "PUT", place, admin, "web", `{"auto_purge":true}`)
	since := m["settings"].(map[string]any)["auto_purge_since"]
	if since == nil {
		t.Fatalf("no consent time: %v", m)
	}
	for _, client := range []string{"web", "mcp"} {
		status, m := call(t, "PUT", place, admin, client, `{"auto_purge_since":"2000-01-01T00:00:00Z","label":"x"}`)
		if status != 200 || m["settings"].(map[string]any)["auto_purge_since"] != since {
			t.Fatalf("%s rewrote the consent time: %d %v", client, status, m)
		}
		_, v := call(t, "GET", rig.url+"/api/v1/settings/placement", admin, "web", "")
		for _, l := range v["libraries"].([]any) {
			if got := l.(map[string]any)["settings"].(map[string]any)["auto_purge_since"]; got != since {
				t.Fatalf("%s: stored %v, want %v", client, got, since)
			}
		}
	}
}

// The originals list and a fix waiting to replace its original say which
// signal held it: qBittorrent through the import record, the same-name hint,
// or another link (seeding decision 2026-12-09).
func TestUISaysWhichSignalHeldTheOriginal(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"qbittorrent: t => 'qBittorrent: still seeding as ' + t",
		"'may still be seeding: qBittorrent has a file of the same name and size'",
		"links: () => 'another link to this file exists'",
		"${heldByHTML(k)}", "k.seeding_notes", "k.hold_source",
		"laterHTML(x) + arrRescanHTML(x) + undoHTML(x)", "Replaces the original once seeding ends", "lr.seeding")
}

// A fix row says what Radarr or Sonarr found after its rescan: a mismatch as a
// warning, anything else as a quiet line.
func TestUIShowsTheArrRescanOnAFix(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	fn := slice(t, js, "function arrRescanHTML(x) {", "\n}\n")
	mustContain(t, "arrRescanHTML", fn, "x.arr_rescan", "a.state === 'mismatch'", `class="warn small"`, "a.kind === 'sonarr' ? 'Sonarr' : 'Radarr'", "a.note")
	mustContain(t, "app.js", js, "fix: 'after the fix'", "replace: 'after the copy took the original\\'s place'", "undo: 'after the undo'")
	// Help says what to do when Radarr or Sonarr still describes the old file.
	mustContain(t, "app.js", js, "still describes the old file: use Refresh &amp; Scan on the film or series there")
	// An undone fix shows the undo's own rescan.
	undone := slice(t, js, "else if (x.state === 'undone') res =", "const fn = FIXNAME")
	mustContain(t, "undone fix row", undone, "(x.arr_rescan || {}).event === 'undo' ? arrRescanHTML(x) : ''")
}
