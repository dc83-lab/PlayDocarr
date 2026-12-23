package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// doAs is do with the client label a request carries (X-DPD-Client).
func doAs(t *testing.T, method, url, client, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewBufferString(body))
	if client != "" {
		req.Header.Set("X-DPD-Client", client)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	json.NewDecoder(resp.Body).Decode(&m)
	return resp, m
}

// shiftedClock is the real clock moved forward by a test; waits are real.
type shiftedClock struct{ by atomic.Int64 }

func (c *shiftedClock) Now() time.Time { return time.Now().Add(time.Duration(c.by.Load())) }
func (c *shiftedClock) After(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

var _ analysis.Clock = (*shiftedClock)(nil)

// A copy is published, undone, listed as waiting with its purge_at, and
// removed by a person's run once the retention days have passed; the
// original stays, the run is kept, and an agent's request is refused.
func TestRetentionPurgeThroughTheAPI(t *testing.T) {
	pf := &publishingFixer{release: make(chan struct{})}
	t.Cleanup(func() { pf.once.Do(func() { close(pf.release) }) })
	clk := &shiftedClock{}
	var db *store.Store
	rig := newRigWithFixWorker(t, "", pf.run, func(c *fixqueue.Config, s *store.Store) {
		db, c.Journal, c.Swapper, c.Clock = s, s, renameSwapper{j: s}, clk
	}, func(c *Config) { c.Journal, c.PurgeRuns = db, db })
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+rep["id"].(string)+`"}`)
	waitDone(t, rig.url, 2)

	if resp, m := do(t, "GET", rig.url+"/api/v1/purge", "", ""); resp.StatusCode != 200 || m["on"] != true ||
		m["last_run"] != nil || len(m["items"].([]any)) != 0 || len(m["off_reasons"].([]any)) != 0 {
		t.Fatalf("an empty list: %d %v", resp.StatusCode, m)
	}

	do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	list := waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	mel := fixOf(t, list, "s-mel")
	id := mel["id"].(string)
	original := mel["local_path"].(string)
	before, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	if mel["purge_at"] != nil {
		t.Fatalf("a live copy has a purge date: %v", mel)
	}
	// The test's fixer measures nothing (no copy_bytes), so the published
	// total falls back to the size the publication journaled (the test's
	// swapper journals none; fixqueue's own tests check non-zero sums).
	_, j := do(t, "GET", rig.url+"/api/v1/journal", "", "")
	pub := j["records"].([]any)[0].(map[string]any)
	copyBytes := pub["new_file"].(map[string]any)["size"].(float64)
	if got := keptOf(t, list, "published_copies"); mel["copy_bytes"] != nil || got[0] != 1 || got[1] != copyBytes {
		t.Fatalf("published copies %v, journaled %v (%v): %v", got, copyBytes, pub["op"], list["totals"])
	}
	if got := keptOf(t, list, "hidden_undone"); got != [2]float64{} {
		t.Fatalf("hidden copies before any undo: %v", got)
	}
	do(t, "POST", rig.url+"/api/v1/fixes/"+id+"/confirm", "", "")
	resp, m := do(t, "POST", rig.url+"/api/v1/fixes/"+id+"/undo", "", "")
	if resp.StatusCode != 202 {
		t.Fatalf("undo: %d %v", resp.StatusCode, m)
	}
	hidden := m["undo"].(map[string]any)["quarantine"].(string)

	_, list = do(t, "GET", rig.url+"/api/v1/fixes", "", "")
	mel = fixOf(t, list, "s-mel")
	undoneAt, _ := time.Parse(time.RFC3339Nano, mel["undone_at"].(string))
	purgeAt, err := time.Parse(time.RFC3339Nano, fmt.Sprint(mel["purge_at"]))
	if err != nil || purgeAt.Before(undoneAt.Add(14*24*time.Hour)) || purgeAt.After(undoneAt.Add(14*24*time.Hour+time.Minute)) {
		t.Fatalf("purge_at %v after an undo at %v: %v", mel["purge_at"], undoneAt, err)
	}

	_, m = do(t, "GET", rig.url+"/api/v1/purge", "", "")
	items := m["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("the list after the undo: %v", m)
	}
	it := items[0].(map[string]any)
	if it["state"] != "waiting" || it["name"] != hidden || it["fix_id"] != id || it["kind"] != "undone_copy" || it["reason"] == "" {
		t.Fatalf("the undone copy before its retention days: %v", it)
	}
	// The undone copy moved from the published total to the hidden one, in
	// both answers.
	for _, ans := range []map[string]any{m, list} {
		if got := keptOf(t, ans, "hidden_undone"); got[0] != 1 || got[1] != it["size"].(float64) {
			t.Fatalf("hidden copies after the undo %v: %v", got, ans["totals"])
		}
		if got := keptOf(t, ans, "published_copies"); got != [2]float64{} {
			t.Fatalf("published copies after the undo: %v", got)
		}
	}

	for _, body := range []string{"", "{}", `{"dry_run":"no"}`, `{"dry_run":false,"all":true}`, `{"dry_run":null}`, `{"dry_run":false}`} {
		if resp, m := do(t, "POST", rig.url+"/api/v1/purge/runs", "", body); resp.StatusCode != 400 || m["error"] != "bad_request" {
			t.Fatalf("body %q: %d %v", body, resp.StatusCode, m)
		}
	}
	for _, body := range []string{`{"dry_run":false,"plan_hash":"x"}`, `{"dry_run":true}`} {
		if resp, m := doAs(t, "POST", rig.url+"/api/v1/purge/runs", "mcp", body); resp.StatusCode != 403 || m["error"] != "agents_cannot_purge" {
			t.Fatalf("an agent's run %s: %d %v", body, resp.StatusCode, m)
		}
	}

	clk.by.Store(int64(15 * 24 * time.Hour))
	resp, m = do(t, "POST", rig.url+"/api/v1/purge/runs", "", `{"dry_run":true}`)
	if resp.StatusCode != 200 || m["run"] != nil || m["items"].([]any)[0].(map[string]any)["state"] != "eligible" {
		t.Fatalf("the dry run: %d %v", resp.StatusCode, m)
	}
	if _, err := os.Stat(hidden); err != nil {
		t.Fatalf("the dry run removed the copy: %v", err)
	}
	plan := m["plan_hash"].(string)
	if plan == "" {
		t.Fatalf("the dry run names no plan: %v", m)
	}
	if _, m := doAs(t, "POST", rig.url+"/api/v1/purge/runs", "mcp", `{"dry_run":false,"plan_hash":"`+plan+`"}`); m["error"] != "agents_cannot_purge" {
		t.Fatalf("an agent's run: %v", m)
	}
	if _, err := os.Stat(hidden); err != nil {
		t.Fatalf("an agent's request removed the copy: %v", err)
	}

	// A list other than the one shown is refused, and nothing goes.
	resp, m = doAs(t, "POST", rig.url+"/api/v1/purge/runs", "web", `{"dry_run":false,"plan_hash":"0000000000000000"}`)
	if resp.StatusCode != 409 || m["error"] != "plan_changed" || m["plan_hash"] != plan {
		t.Fatalf("a stale plan: %d %v", resp.StatusCode, m)
	}
	if _, err := os.Stat(hidden); err != nil {
		t.Fatalf("a stale plan removed the copy: %v", err)
	}

	resp, m = doAs(t, "POST", rig.url+"/api/v1/purge/runs", "web", `{"dry_run":false,"plan_hash":"`+plan+`"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("the run: %d %v", resp.StatusCode, m)
	}
	run := m["run"].(map[string]any)
	if run["removed"] != float64(1) || run["conflict"] != false || run["items"] != nil ||
		run["acted"].([]any)[0].(map[string]any)["outcome"] != fixqueue.PurgeRemoved {
		t.Fatalf("the run: %v", run)
	}
	if got := m["items"].([]any)[0].(map[string]any); got["state"] != "gone" {
		t.Fatalf("the list after the run: %v", got)
	}
	if _, err := os.Stat(hidden); !os.IsNotExist(err) {
		t.Fatalf("the hidden copy is still there: %v", err)
	}
	if after, err := os.ReadFile(original); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("the original changed: %v", err)
	}

	_, m = do(t, "GET", rig.url+"/api/v1/purge", "", "")
	last := m["last_run"].(map[string]any)
	if last["who"] != "web" || last["removed"] != float64(1) || last["freed_bytes"] != run["freed_bytes"] || last["conflict"] != false {
		t.Fatalf("last_run: %v", m)
	}
	if got := keptOf(t, m, "hidden_undone"); got != [2]float64{} {
		t.Fatalf("hidden copies after the purge: %v", got)
	}
	_, list = do(t, "GET", rig.url+"/api/v1/fixes", "", "")
	if mel := fixOf(t, list, "s-mel"); mel["purge_at"] != nil || mel["state"] != "undone" {
		t.Fatalf("a purged copy still has a purge date: %v", mel)
	}
	_, j = do(t, "GET", rig.url+"/api/v1/journal", "", "")
	if top := j["records"].([]any)[0].(map[string]any); top["op"] != "purge" || top["state"] != "done" || top["path"] != hidden {
		t.Fatalf("the journal does not show the purge first: %v", top)
	}
}

// keptOf is one kept total of an answer (GET /fixes or GET /purge) as
// {count, bytes}.
func keptOf(t *testing.T, ans map[string]any, sort string) [2]float64 {
	t.Helper()
	tot, ok := ans["totals"].(map[string]any)
	if !ok {
		t.Fatalf("no totals: %v", ans)
	}
	k, ok := tot[sort].(map[string]any)
	if !ok {
		t.Fatalf("no %s in the totals: %v", sort, tot)
	}
	return [2]float64{k["count"].(float64), k["bytes"].(float64)}
}

// purgeStub answers the purge as told; nothing else is asked of it but the
// status.
type purgeStub struct {
	Fixer
	off   bool
	plan  func() ([]purge.Candidate, error)
	purge func() (fixqueue.PurgeRun, error)
	runs  atomic.Int32
}

func (p *purgeStub) Status() fixqueue.Status {
	if p.off {
		return fixqueue.Status{Off: []fixqueue.OffReason{{Code: fixqueue.OffDisabled, Reason: "fixes are switched off (PLAYDOCARR_FIX=off)"}}}
	}
	return fixqueue.Status{On: true}
}

func (p *purgeStub) PurgePlan() ([]purge.Candidate, error) { return p.plan() }

func (p *purgeStub) KeptTotals() (fixqueue.KeptTotals, error) { return fixqueue.KeptTotals{}, nil }

func (p *purgeStub) Purge(context.Context, string) (fixqueue.PurgeRun, error) {
	p.runs.Add(1)
	return p.purge()
}

// memPurgeRuns keeps runs in memory, or fails as told.
type memPurgeRuns struct {
	mu   sync.Mutex
	rows []store.PurgeRunRow
	err  error
}

func (m *memPurgeRuns) SavePurgeRun(r store.PurgeRunRow) (store.PurgeRunRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return r, m.err
	}
	r.ID = int64(len(m.rows) + 1)
	m.rows = append(m.rows, r)
	return r, nil
}

func (m *memPurgeRuns) LastPurgeRun() (store.PurgeRunRow, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return store.PurgeRunRow{}, false, m.err
	}
	if len(m.rows) == 0 {
		return store.PurgeRunRow{}, false, nil
	}
	return m.rows[len(m.rows)-1], true, nil
}

func TestPurgeRunAnswersEveryOutcome(t *testing.T) {
	item := purge.Candidate{Kind: swap.PurgeUndoneCopy, FixID: "a", Job: "a-1", Name: "/lib/a/.a - copy.mkv.dpd-undone-a-1",
		Size: 7, State: purge.Eligible, Reason: "kept 14 days after the undo"}
	acted := fixqueue.PurgeRun{At: time.Date(2026, 1, 20, 3, 0, 0, 0, time.UTC), Removed: 1, FreedBytes: 7,
		Acted: []fixqueue.PurgeAction{{Item: item, JobID: "a-1-purge-x", Outcome: fixqueue.PurgeRemoved}}, Items: []purge.Candidate{item}}
	for name, c := range map[string]struct {
		run     fixqueue.PurgeRun
		err     error
		saveErr error
		code    int
		want    string
		in      string
		kept    int
	}{
		"removed":    {run: acted, code: 200, kept: 1},
		"nothing":    {run: fixqueue.PurgeRun{At: acted.At, Acted: []fixqueue.PurgeAction{}}, code: 200, kept: 1},
		"fixes off":  {err: fixqueue.ErrPurgeOff, code: 409, want: "fixes_off", in: "switched off"},
		"busy":       {err: fixqueue.ErrPurgeRunning, code: 409, want: "busy", in: "in progress"},
		"waiting":    {run: fixqueue.PurgeRun{Waiting: &fixqueue.Waiting{Reason: analysis.WaitPlayback}, Items: []purge.Candidate{item}}, err: fmt.Errorf("%w: something is playing", fixqueue.ErrPurgeWaiting), code: 409, want: "waiting_idle", in: "nothing plays"},
		"failed":     {err: errors.New("fixes: no journal is configured"), code: 500, want: "purge_failed", in: "no journal"},
		"failed mid": {run: acted, err: errors.New("database is locked"), code: 500, want: "purge_failed", in: "locked", kept: 1},
		"not saved":  {run: acted, saveErr: errors.New("disk I/O error"), code: 500, want: "store_error", in: "records every name"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := &purgeStub{plan: func() ([]purge.Candidate, error) { return []purge.Candidate{item}, nil },
				purge: func() (fixqueue.PurgeRun, error) { return c.run, c.err }}
			runs := &memPurgeRuns{err: c.saveErr}
			rig := newRigWithFixes(t, "", nil, func(cfg *Config) { cfg.Fixes, cfg.PurgeRuns = stub, runs })
			resp, m := doAs(t, "POST", rig.url+"/api/v1/purge/runs", "cli", `{"dry_run":false,"plan_hash":"p"}`)
			if resp.StatusCode != c.code || (c.want != "" && m["error"] != c.want) || !strings.Contains(fmt.Sprint(m["message"]), c.in) {
				t.Fatalf("%d %v", resp.StatusCode, m)
			}
			if len(runs.rows) != c.kept || (c.kept == 1 && (runs.rows[0].Who != "cli" || runs.rows[0].Removed != c.run.Removed)) {
				t.Fatalf("kept runs: %+v", runs.rows)
			}
			if len(c.run.Acted) > 0 && (m["run"] == nil || len(m["items"].([]any)) != 1) {
				t.Fatalf("a run that acted is not in the body: %v", m)
			}
			switch name {
			case "fixes off":
				// The stub's status says on; the run's own refusal is what counts.
			case "waiting":
				if m["waiting"].(map[string]any)["reason"] != "playback" || len(m["items"].([]any)) != 1 {
					t.Fatalf("the wait: %v", m)
				}
			}
		})
	}

	t.Run("list", func(t *testing.T) {
		runs := &memPurgeRuns{}
		runs.SavePurgeRun(store.PurgeRunRow{At: acted.At, Who: "web", Removed: 2, FreedBytes: 9})
		stub := &purgeStub{off: true, plan: func() ([]purge.Candidate, error) { return []purge.Candidate{item}, nil }}
		rig := newRigWithFixes(t, "", nil, func(cfg *Config) { cfg.Fixes, cfg.PurgeRuns = stub, runs })
		resp, m := do(t, "GET", rig.url+"/api/v1/purge", "", "")
		if resp.StatusCode != 200 || m["on"] != false || m["off_reasons"].([]any)[0].(map[string]any)["code"] != "disabled" ||
			m["last_run"].(map[string]any)["removed"] != float64(2) || m["items"].([]any)[0].(map[string]any)["state"] != "eligible" {
			t.Fatalf("the list: %d %v", resp.StatusCode, m)
		}
		if resp, m := do(t, "POST", rig.url+"/api/v1/purge/runs", "", `{"dry_run":true}`); resp.StatusCode != 200 || m["run"] != nil ||
			len(m["items"].([]any)) != 1 {
			t.Fatalf("a dry run while fixes are off: %d %v", resp.StatusCode, m)
		}
		if stub.runs.Load() != 0 {
			t.Fatal("a dry run ran the purge")
		}
	})
	t.Run("store errors", func(t *testing.T) {
		stub := &purgeStub{plan: func() ([]purge.Candidate, error) { return nil, errors.New("database is locked") }}
		rig := newRigWithFixes(t, "", nil, func(cfg *Config) { cfg.Fixes, cfg.PurgeRuns = stub, &memPurgeRuns{} })
		for _, c := range [][3]string{{"GET", "/purge", ""}, {"POST", "/purge/runs", `{"dry_run":true}`}} {
			if resp, m := do(t, c[0], rig.url+"/api/v1"+c[1], "", c[2]); resp.StatusCode != 500 || m["error"] != "store_error" {
				t.Fatalf("%v: %d %v", c, resp.StatusCode, m)
			}
		}
		stub.plan = func() ([]purge.Candidate, error) { return nil, nil }
		rig2 := newRigWithFixes(t, "", nil, func(cfg *Config) { cfg.Fixes, cfg.PurgeRuns = stub, &memPurgeRuns{err: errors.New("disk I/O error")} })
		if resp, m := do(t, "GET", rig2.url+"/api/v1/purge", "", ""); resp.StatusCode != 500 || m["error"] != "store_error" {
			t.Fatalf("last run unreadable: %d %v", resp.StatusCode, m)
		}
	})
	t.Run("agents", func(t *testing.T) {
		stub := &purgeStub{purge: func() (fixqueue.PurgeRun, error) { return acted, nil }}
		rig := newRigWithFixes(t, "", nil, func(cfg *Config) { cfg.Fixes = stub })
		if resp, m := doAs(t, "POST", rig.url+"/api/v1/purge/runs", "mcp", `{"dry_run":false,"plan_hash":"p"}`); resp.StatusCode != 403 ||
			m["error"] != "agents_cannot_purge" || stub.runs.Load() != 0 {
			t.Fatalf("an agent's run: %d %v", resp.StatusCode, m)
		}
	})
	t.Run("without fixes", func(t *testing.T) {
		plain := newAnalysisRig(t, "")
		for _, c := range [][3]string{{"GET", "/purge", ""}, {"POST", "/purge/runs", `{"dry_run":true}`}} {
			if resp, m := do(t, c[0], plain.url+"/api/v1"+c[1], "", c[2]); resp.StatusCode != 503 || m["error"] != "fixes_unavailable" {
				t.Fatalf("%v: %d %v", c, resp.StatusCode, m)
			}
		}
	})
}

// A person's run that got past the refusals is told once, as counts only —
// even with paths allowed; a dry run and a refused run are not news, and the
// kind follows the event filter like any other.
func TestAPurgeRunIsNotifiedAsCountsOnly(t *testing.T) {
	nr := newNotifyRig(t, "")
	rc := newReceiver(t)
	nr.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["purge"],"include_paths":true,"external_base_url":"https://dpd.example"}`)
	item := purge.Candidate{Kind: swap.PurgeUndoneCopy, FixID: "a", Job: "a-1", Name: "/lib/a/.a - copy.mkv.dpd-undone-a-1",
		Size: 4_200_000_000, State: purge.Eligible}
	run := fixqueue.PurgeRun{At: time.Date(2026, 1, 20, 3, 0, 0, 0, time.UTC), Removed: 1, FreedBytes: 4_200_000_000,
		Conflict: true, Stopped: "conflict on /lib/b/.b - copy.mkv.dpd-undone-b-1",
		Acted: []fixqueue.PurgeAction{{Item: item, JobID: "a-1-purge-x", Outcome: fixqueue.PurgeRemoved}}}
	var refuse atomic.Bool
	stub := &purgeStub{plan: func() ([]purge.Candidate, error) { return []purge.Candidate{item}, nil },
		purge: func() (fixqueue.PurgeRun, error) {
			if refuse.Load() {
				return fixqueue.PurgeRun{Waiting: &fixqueue.Waiting{Reason: analysis.WaitPlayback}}, fixqueue.ErrPurgeWaiting
			}
			return run, nil
		}}
	rig := newRigWithFixes(t, "", nil, func(cfg *Config) { cfg.Fixes, cfg.PurgeRuns, cfg.Notifier = stub, &memPurgeRuns{}, nr.n })

	if resp, m := do(t, "POST", rig.url+"/api/v1/purge/runs", "", `{"dry_run":true}`); resp.StatusCode != 200 {
		t.Fatalf("dry run: %d %v", resp.StatusCode, m)
	}
	refuse.Store(true)
	if resp, m := do(t, "POST", rig.url+"/api/v1/purge/runs", "", `{"dry_run":false,"plan_hash":"p"}`); resp.StatusCode != 409 {
		t.Fatalf("waiting: %d %v", resp.StatusCode, m)
	}
	refuse.Store(false)
	if resp, m := do(t, "POST", rig.url+"/api/v1/purge/runs", "", `{"dry_run":false,"plan_hash":"p"}`); resp.StatusCode != 200 {
		t.Fatalf("run: %d %v", resp.StatusCode, m)
	}
	eventuallyTrue(t, "the summary", func() bool { return len(rc.got()) == 1 })
	time.Sleep(20 * time.Millisecond) // nothing else may follow
	got := rc.got()
	if len(got) != 1 || got[0]["kind"] != "purge" || got[0]["title"] != "Retention purge: 1 hidden name deleted, stopped at a conflict" {
		t.Fatalf("%v", got)
	}
	if text := got[0]["text"].(string); !strings.Contains(text, "4.2 GB freed") || strings.Contains(text, "/lib/") {
		t.Fatalf("text %q", text)
	}
	// The link opens the purge where the page has it: Settings → Cleanup.
	if got[0]["link"] != "https://dpd.example/#/settings?a=s-cleanup" {
		t.Errorf("link %v", got[0]["link"])
	}

	nr.put(`{"events":["job_done"]}`)
	do(t, "POST", rig.url+"/api/v1/purge/runs", "", `{"dry_run":false}`)
	time.Sleep(20 * time.Millisecond)
	if len(rc.got()) != 1 {
		t.Fatalf("a filtered-out kind was sent: %v", rc.got())
	}
}

// The purge's routes and its agent rule are in the API document, and no path
// other than the two reaches the purge.
func TestThePurgeIsInTheOpenAPIDocument(t *testing.T) {
	doc, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\n  /purge:\n", "\n  /purge/runs:\n", "agents_cannot_purge", "waiting_idle", "fixes_off",
		"enforcement comes\n        with roles", "required: [dry_run]", "purge_at:", "PurgeItem:", "PurgeRun:", "PurgeRunSummary:",
		"undo_keep_both, purge]"} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("openapi.yaml lacks %q", want)
		}
	}
	for _, line := range strings.Split(string(doc), "\n") {
		if strings.HasPrefix(line, "  /") && strings.Contains(line, "purge") && line != "  /purge:" && line != "  /purge/runs:" {
			t.Errorf("another purge path: %q", line)
		}
	}
}

// Settings → Cleanup carries the purge (Activity no longer does): one line, the
// list with states and reasons, and a person's button behind a confirm row
// naming count and size, off with the reason for anyone but the owner; no page
// text still says that nothing is ever deleted.
func TestThePageCarriesThePurge(t *testing.T) {
	s := srv("")
	defer s.Close()
	resp, err := http.Get(s.URL + "/app.js")
	if err != nil {
		t.Fatal(err)
	}
	b := new(bytes.Buffer)
	b.ReadFrom(resp.Body)
	resp.Body.Close()
	js := b.String()
	for _, want := range []string{"box.innerHTML = autoPurgeHTML(ov) + (p || ", "wirePurge(() => drawCleanup(ov));", "await drawCleanup(ov);", "api('/purge')",
		"api('/purge/runs', {method: 'POST', json: {dry_run: false, plan_hash: PURGE.plan || ''}})", "data-plan=", "plan_changed", "Retention purge: ${plural(copies, 'hidden copy', 'hidden copies')}, ${gb(el.size)} eligible; ${last}.",
		"Delete ${el.orig ? 'what is eligible' : 'the eligible copies'} now</button>${disabledHint(pOff)}", "Delete ${plural(u.n, 'hidden name')} (${gb(u.size)}) now?", "Keep them", "This cannot be undone.",
		"x.kind !== 'second_name'", "The run failed: ", "needs_person: ['bad', 'Needs you']", "${esc(x.reason || '')}", "waiting_idle",
		"A retention purge you start may delete it from", "purge: 'A retention purge you started ended",
		// An original the run deletes is named as one, never called untouched.
		"released_original: 'Original you asked to delete'", "orig: e.filter(x => x.kind === 'released_original' || x.kind === 'held_original').length",
		"(one you asked to delete, or a replaced one whose keep time is up): a deleted original cannot come back.", "${u.orig ? '' : ' The originals are untouched.'}",
		"const pOff = S.me.role === 'owner' ? '' : 'Only the owner in person starts a purge.';",
		`<section id="s-cleanup"><h2>Cleanup</h2><div id="cleanup" class="card mut">Loading…</div></section>`,
		"(Settings → Cleanup lists it until then)"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if act := slice(t, js, "const ACTIVITY = {", "\n};\n"); strings.Contains(act, "purgeHTML") {
		t.Error("Activity still carries the purge; it moved to Settings → Cleanup")
	}
	for _, stale := range []string{"deletes nothing", "never deletes a file", "removes it by hand"} {
		if strings.Contains(js, stale) {
			t.Errorf("app.js still says %q", stale)
		}
	}
}

// Another site's page cannot make the browser change anything here, a purge
// above all; the service's own page, the CLI and agents still can.
func TestACrossSiteWriteIsRefused(t *testing.T) {
	h := (&Server{}).auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	behind := httptest.NewRequest("POST", "http://127.0.0.1:8787/api/v1/purge/runs", strings.NewReader("{}"))
	behind.Header.Set("Origin", "http://dpd.lan")
	behind.Header.Set("X-Forwarded-Host", "dpd.lan")
	if rec := httptest.NewRecorder(); func() int { h.ServeHTTP(rec, behind); return rec.Code }() != 204 {
		t.Fatal("the page behind a proxy that rewrites Host was refused")
	}
	withToken := (&Server{cfg: Config{Token: "t"}}).auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	tok := httptest.NewRequest("POST", "http://127.0.0.1:8787/api/v1/purge/runs", strings.NewReader("{}"))
	tok.Header.Set("Origin", "http://dpd.example")
	tok.Header.Set("Authorization", "Bearer t")
	if rec := httptest.NewRecorder(); func() int { withToken.ServeHTTP(rec, tok); return rec.Code }() != 204 {
		t.Fatal("with a token the token decides, not the origin")
	}
	for _, c := range []struct {
		method, site, origin string
		want                 int
	}{
		{"POST", "", "http://localhost:9999", 204},
		{"POST", "cross-site", "https://evil.example", 403},
		{"POST", "same-site", "http://other.local:8787", 403},
		{"DELETE", "", "https://evil.example", 403},
		{"PUT", "", "null", 403},
		{"POST", "same-origin", "http://localhost:8787", 204},
		{"POST", "", "http://localhost:8787", 204},
		{"POST", "", "", 204},
		{"GET", "cross-site", "https://evil.example", 204},
	} {
		r := httptest.NewRequest(c.method, "http://localhost:8787/api/v1/purge/runs", strings.NewReader("{}"))
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != c.want {
			t.Errorf("%+v: %d", c, rec.Code)
		}
	}
}
