package server

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// poolProbe is a pool's answer: the exchange refused, the disks qualified, or
// not for the reason why.
func poolProbe(why string) fsops.Capabilities {
	c := linkOnly
	c.Member = &fsops.MemberProbe{Qualified: why == "", Reason: why}
	return c
}

// library is the only library of GET /settings/placement.
func (r *prefsRig) library() map[string]any {
	r.t.Helper()
	code, m := r.call("GET", "/settings/placement", "")
	if code != 200 {
		r.t.Fatalf("%d %v", code, m)
	}
	return m["libraries"].([]any)[0].(map[string]any)
}

// The opt-in turns on only with a stored probe that qualifies the pool; every
// other answer refuses it with its reason and saves nothing.
func TestMemberOptInRefusedWithoutQualifiedProbe(t *testing.T) {
	const root = "/pool/films"
	for name, c := range map[string]struct {
		caps *fsops.Capabilities
		want string
	}{
		"not probed":          {nil, "has not run yet"},
		"an ordinary library": {&fullCaps, "not needed here"},
		"not a pool":          {&linkOnly, "only a mergerfs pool"},
		"a pool not qualified": {func() *fsops.Capabilities { c := poolProbe("/disks/2 is not mounted here"); return &c }(),
			"/disks/2 is not mounted here"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPrefsRig(t, root)
			if c.caps != nil {
				r.probe(root, *c.caps)
			}
			code, m := r.call("PUT", "/settings/placement/"+LibraryID(root), `{"member_disk_replace":true}`)
			if code != 409 || m["error"] != "member_disk_not_possible" || fmt.Sprint(fieldsOf(m)) != "[member_disk_replace]" ||
				!strings.Contains(m["message"].(string), c.want) {
				t.Fatalf("%d %v", code, m)
			}
			if sub(r.library(), "settings")["member_disk_replace"] != false {
				t.Fatal("saved")
			}
		})
	}
}

// Once on it stays through other saves and a pool that stops qualifying, and can
// always be turned off.
func TestMemberOptInStaysAndCanAlwaysBeTurnedOff(t *testing.T) {
	const root = "/pool/films"
	r := newPrefsRig(t, root)
	place := "/settings/placement/" + LibraryID(root)
	r.probe(root, poolProbe(""))
	if code, m := r.call("PUT", place, `{"member_disk_replace":true}`); code != 200 || sub(m, "settings")["member_disk_replace_since"] != "2026-01-05T12:00:00Z" {
		t.Fatalf("%d %v", code, m)
	}
	r.probe(root, poolProbe("a disk is gone"))
	if code, m := r.call("PUT", place, `{"retention_days":3}`); code != 200 || sub(m, "settings")["member_disk_replace"] != true {
		t.Fatalf("another save: %d %v", code, m)
	}
	if md := sub(r.library(), "member_disk"); md["available"] != false || md["reason"] != "a disk is gone" {
		t.Fatalf("%v", md)
	}
	if code, m := r.call("PUT", place, `{"member_disk_replace":false}`); code != 200 || sub(m, "settings")["member_disk_replace_since"] != nil {
		t.Fatalf("off: %d %v", code, m)
	}
}

// The opt-in is the owner's in person, stamped by the server and audited.
func TestMemberOptInRefusedFromMCP(t *testing.T) {
	rig := newAuditRig(t, "")
	place := rig.url + "/api/v1/settings/placement/" + LibraryID("/library")
	status, m := call(t, "PUT", place, rig.secrets["admin"], "mcp", `{"member_disk_replace":true}`)
	if status != 403 || m["error"] != "person_only" || fmt.Sprint(fieldsOf(m)) != "[member_disk_replace]" {
		t.Fatalf("through mcp: %d %v", status, m)
	}
	// The refusal is about who asks: it comes before the probe is looked at, and
	// the same request from a person gets as far as the probe.
	if status, m := call(t, "PUT", place, rig.secrets["admin"], "web", `{"member_disk_replace":true}`); status != 409 || m["error"] != "member_disk_not_possible" {
		t.Fatalf("by a person: %d %v", status, m)
	}
	if row := auditRows(t, rig)[0]; row.Outcome == store.AuditOK {
		t.Fatalf("audit row: %+v", row)
	}
}

// The library view carries what to know before the opt-in, only for a library on
// a pool.
func TestCaveatsServedWithLibraryView(t *testing.T) {
	const root = "/pool/films"
	r := newPrefsRig(t, root)
	if l := r.library(); l["member_disk"] != nil {
		t.Fatalf("not probed: %v", l["member_disk"])
	}
	r.probe(root, linkOnly)
	if l := r.library(); l["member_disk"] != nil {
		t.Fatalf("not a pool: %v", l["member_disk"])
	}
	r.probe(root, poolProbe(""))
	md := sub(r.library(), "member_disk")
	caveats, _ := md["caveats"].([]any)
	if md["available"] != true || md["reason"] != nil || len(caveats) != len(memberDiskCaveats) {
		t.Fatalf("%v", md)
	}
	all := fmt.Sprint(caveats)
	for _, want := range []string{"periodic library scan", "inodecalc=path-hash", "SnapRAID", "mover or a balancer", "keeps the old file open"} {
		if !strings.Contains(all, want) {
			t.Errorf("no caveat about %q in %s", want, all)
		}
	}
}

// With the gate open the replace presets need the opt-in on a pool, and a
// library that will get side-by-side copies instead says so.
func TestReplacePresetsOnAPoolNeedTheOptIn(t *testing.T) {
	openGate(t)
	p := RootProbe{Capabilities: poolProbe("")}
	allowed := func(ps placement.Settings) bool {
		for _, a := range allowedPresets(&p, ps) {
			if a.Preset == placement.ReplaceKeep {
				return a.Allowed
			}
		}
		return false
	}
	ps := placement.Defaults()
	if allowed(ps) {
		t.Fatal("allowed without the opt-in")
	}
	ps.MemberDiskReplace = true
	if !allowed(ps) {
		t.Fatal("not allowed with the opt-in")
	}
	p.Capabilities = poolProbe("a disk is gone")
	if allowed(ps) {
		t.Fatal("allowed on a pool that does not qualify")
	}

	const root = "/pool/films"
	r := newPrefsRig(t, root)
	place := "/settings/placement/" + LibraryID(root)
	r.probe(root, poolProbe(""))
	if code, m := r.call("PUT", place, `{"shared_path":false,"preset":"replace_keep_seeding"}`); code != 409 || m["error"] != "preset_not_allowed" {
		t.Fatalf("without the opt-in: %d %v", code, m)
	}
	if code, m := r.call("PUT", place, `{"shared_path":false,"preset":"replace_keep_seeding","member_disk_replace":true}`); code != 200 || m["placement_note"] != nil {
		t.Fatalf("with it: %d %v", code, m)
	}
	if code, m := r.call("PUT", place, `{"member_disk_replace":false}`); code != 200 || m["placement_note"] != placement.MemberOptInOff {
		t.Fatalf("turned off: %d %v", code, m)
	}
	if _, m := r.call("GET", "/settings/originals/"+LibraryID(root), ""); m["replace_note"] != placement.MemberOptInOff {
		t.Fatalf("originals: %v", m)
	}
}

// A journal row of a job on a pool's disk names the film as the library has it,
// and the disk.
func TestJournalRowNamesThePoolPathAndDisk(t *testing.T) {
	s := New(Config{})
	rows := s.journalView([]swap.Record{
		{JobID: "a-1", Op: swap.OpReplace, Path: "/disks/1/films/A/A.mkv", Member: &swap.MemberRoute{PoolDir: "/pool/films/A", Branch: "/disks/1"}},
		{JobID: "b-1", Op: swap.OpReplace, Path: "/library/B.mkv"},
	})
	if rows[0].PoolPath != "/pool/films/A/A.mkv" || rows[0].Disk != "/disks/1" || rows[1].PoolPath != "" || rows[1].Disk != "" {
		t.Fatalf("%+v", rows)
	}
}

// The web page shows the server's own list beside the switch, sends the switch
// only when a person can move it, and names the pool's disk in the lists.
func TestUIMemberDiskSwitch(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	sw := slice(t, js, "function memberDiskHTML(l, replaceOn) {", "\n}\n")
	for _, want := range []string{`data-f="member_disk_replace"`, "(m.caveats || []).map(c => `<li>${esc(c)}</li>`)", "if (!m) return '';",
		"!m.available && !on ?", "so it changes nothing yet."} {
		if !strings.Contains(sw, want) {
			t.Errorf("memberDiskHTML does not contain %q", want)
		}
	}
	// A pool that does not qualify can be tested again where it is said, in the first run too.
	for _, want := range []string{"data-mprobe=", "querySelectorAll('button[data-mprobe]')", "root: o.root}, o.replace_enabled)"} {
		if !strings.Contains(js, want) {
			t.Errorf("no way to check a pool's disks again: %q", want)
		}
	}
	for _, want := range []string{"${memberDiskHTML({settings: o, member_disk: o.member_disk, root: o.root}, o.replace_enabled)}", "if (md && !md.disabled) json.member_disk_replace = md.checked;",
		"${esc(cap1(l.placement_note))}", "${poolPlace(r)}", "${poolPendingLine(wk)}", "const v = wk.pool_visibility;",
		"${poolPlace(x)}", "esc(cap1(x.placement_note))", "On the pool's disk ${esc(r.disk)}."} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
}

// A replace on a pool's disk says on its own row while the pool was not seen
// to serve it, and the undo's answer is the undo's; a confirmed one says
// nothing.
func TestFixRowSaysThePoolIsPending(t *testing.T) {
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	save := func(job, undoes string, v swap.Visibility, since time.Time) {
		op := swap.OpReplace
		if undoes != "" {
			op = swap.OpUndoReplace
		}
		if err := db.Save(swap.Record{JobID: job, Op: op, Undoes: undoes, Path: "/disks/1/" + job, State: swap.StateDone, UpdatedAt: since,
			Member: &swap.MemberRoute{PoolDir: "/pool", Branch: "/disks/1", Visibility: v, PendingSince: since}}); err != nil {
			t.Fatal(err)
		}
	}
	save("undone-1", "", swap.VisibilityPending, at) // never seen served, then undone, and the undo was seen
	save("undone-1-undo-x", "undone-1", swap.VisibilityConfirmed, at.Add(time.Hour))
	save("open-1", "", swap.VisibilityPending, at)
	save("seen-1", "", swap.VisibilityConfirmed, at)
	save("back-1", "", swap.VisibilityConfirmed, at)
	save("back-1-undo-x", "back-1", swap.VisibilityPending, at.Add(time.Hour))
	s := New(Config{Journal: db})
	got, err := s.poolPending([]fixqueue.Record{{ID: "open", Attempts: 1, Result: &fix.Result{Disk: "/disks/1"}}})
	if err != nil || len(got) != 2 || !got["open-1"].Equal(at) || !got["back-1"].Equal(at.Add(time.Hour)) {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := s.poolPending([]fixqueue.Record{{ID: "open", Attempts: 1}}); err != nil || got != nil {
		t.Fatalf("no fix on a pool's disk: %v %v", got, err)
	}
}

// What the page says about originals follows the server's answer, so opening
// the replace gate changes the words with it.
func TestHealthSaysWhatMayHappenToOriginals(t *testing.T) {
	s := New(Config{})
	for _, open := range []bool{false, true} {
		gate(t, open)
		if h := s.healthFixes(); h["replace_enabled"] != open || h["held_purge_enabled"] != true {
			t.Errorf("gate open %v: %v", open, h)
		}
	}
	sv := srv("")
	defer sv.Close()
	js := get(t, sv.URL, "/app.js")
	mustContain(t, "app.js", js, "const replaceOn = () => !!(((S.health || {}).fixes || {}).replace_enabled);",
		"const heldPurgeOn = () => !!(((S.health || {}).fixes || {}).held_purge_enabled);", "poolPendingHTML(x)", "The original is kept aside for undo.")
	for _, line := range strings.Split(js, "\n") {
		if strings.Contains(line, "not offered in this version") && strings.Contains(strings.ToLower(line), "replacing originals") &&
			!strings.HasPrefix(strings.TrimSpace(line), "//") && !strings.Contains(line, "eplaceOn") {
			t.Errorf("a line says replacing is not offered whatever the server answers: %.160s", line)
		}
	}
}
