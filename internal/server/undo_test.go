package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// renameSwapper journals like swap.Swapper and moves files with plain
// renames: the swap primitives are Linux-only, the API's handling of their
// answers is not.
type renameSwapper struct {
	j fixqueue.Journal
}

// journalTick stamps each save one whole second after the last, as
// swap.Swapper stamps UpdatedAt, so the journal's newest-first order is
// decided by time and not by a tie between random job ids.
var journalTick atomic.Int64

func (s renameSwapper) save(r swap.Record) error {
	r.UpdatedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(journalTick.Add(1)) * time.Second)
	return s.j.Save(r)
}

func (s renameSwapper) PublishSibling(jobID, converted, sibling, _ string) (swap.Record, error) {
	r := swap.Record{JobID: jobID, Op: swap.OpKeepBoth, Path: sibling, Converted: converted, State: swap.StatePlanned}
	s.save(r)
	if err := os.Rename(converted, sibling); err != nil {
		return r, err
	}
	r.State = swap.StateDone
	return r, s.save(r)
}

func (s renameSwapper) PublishSiblingOnDisk(jobID, converted, sibling, hash string, _ swap.DiskFolder) (swap.Record, error) {
	return s.PublishSibling(jobID, converted, sibling, hash)
}

func (s renameSwapper) Resume(r swap.Record) (swap.Record, error) { return r, nil }

func (s renameSwapper) ResumeSettled(r swap.Record, _ func(swap.Record) error) (swap.Record, error) {
	return r, nil
}

func (s renameSwapper) Purge(jobID string, c swap.PurgeCandidate) (swap.Record, error) {
	r := swap.Record{JobID: jobID, Op: swap.OpPurge, Purges: c.Job, Kind: c.Kind, Path: c.Path, Keep: c.Keep,
		NewFile: c.Identity, State: swap.StatePlanned}
	s.save(r)
	if err := os.Remove(c.Path); err != nil {
		return r, err
	}
	r.State, r.Note = swap.StateDone, "removed "+c.Path
	return r, s.save(r)
}

func (s renameSwapper) UndoKeepBoth(undoID string, done swap.Record, source string) (swap.Record, error) {
	r := swap.Record{JobID: undoID, Op: swap.OpUndoKeepBoth, Undoes: done.JobID, Path: done.Path,
		Quarantine: swap.UndoneName(done.Path, done.JobID), Converted: done.Converted, Source: source, State: swap.StatePlanned}
	s.save(r)
	if err := os.Rename(r.Path, r.Quarantine); err != nil {
		return r, err
	}
	r.State, r.Note = swap.StateDone, ""
	return r, s.save(r)
}

// Replace stands in for the exchange with two renames (the server's tests
// never open the replace gate; it exists so the fake is a whole Swapper).
func (s renameSwapper) Replace(jobID, path, converted string, original, verified fsops.Identity) (swap.Record, error) {
	r := swap.Record{JobID: jobID, Op: swap.OpReplace, Path: path, Converted: converted, Original: original, NewFile: verified, State: swap.StatePlanned}
	r.Retention, r.Quarantine = swap.Names(path, jobID)
	s.save(r)
	if err := os.Rename(path, r.Retention); err != nil {
		return r, err
	}
	if err := os.Rename(converted, path); err != nil {
		return r, err
	}
	r.State = swap.StateDone
	return r, s.save(r)
}

func (s renameSwapper) ReplaceOnMember(jobID, path, converted string, original, verified fsops.Identity, _ swap.MemberRoute) (swap.Record, error) {
	return s.Replace(jobID, path, converted, original, verified)
}

func (s renameSwapper) PublishWaiting(p swap.Waiting) (swap.Record, error) {
	return s.PublishSibling(p.JobID, p.Converted, p.Sibling, p.FullHash)
}

func (s renameSwapper) ProveRenumbered(context.Context, swap.Renumbered) (swap.Proven, error) {
	return nil, errors.New("the server's tests prove nothing")
}

func (s renameSwapper) ConfirmVisible(_ context.Context, r swap.Record) (swap.Record, error) {
	return r, nil
}

func (s renameSwapper) UndoReplace(undoID string, done swap.Record) (swap.Record, error) {
	r := swap.Record{JobID: undoID, Op: swap.OpUndoReplace, Undoes: done.JobID, Path: done.Path, Retention: done.Retention,
		Quarantine: swap.UndoneName(done.Path, done.JobID), State: swap.StatePlanned}
	s.save(r)
	if err := os.Rename(r.Path, r.Quarantine); err != nil {
		return r, err
	}
	if err := os.Rename(r.Retention, r.Path); err != nil {
		return r, err
	}
	r.State = swap.StateDone
	return r, s.save(r)
}

// publishingFixer writes a verified copy and publishes it through the job's
// journaled publisher; a fix of the "fel" file waits until released.
type publishingFixer struct {
	release chan struct{}
	once    sync.Once
}

func (p *publishingFixer) run(ctx context.Context, j fix.Job) (fix.Result, error) {
	if strings.Contains(filepath.Base(j.Original), "fel") {
		select {
		case <-p.release:
		case <-ctx.Done():
			return fix.Result{}, ctx.Err()
		}
	}
	sib := strings.TrimSuffix(j.Original, ".mkv") + " - " + j.Label + ".mkv"
	partial := filepath.Join(filepath.Dir(sib), "."+filepath.Base(sib)+"."+j.ID+".dpd-partial")
	if err := os.WriteFile(partial, []byte("the verified copy"), 0o644); err != nil {
		return fix.Result{}, err
	}
	res := fix.Result{Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}
	if _, err := j.Publish(j.ID, partial, sib, fsops.Identity{}); err != nil {
		return res, err
	}
	res.Sibling = sib
	return res, nil
}

func fixOf(t *testing.T, list map[string]any, sourceID string) map[string]any {
	t.Helper()
	for _, x := range list["fixes"].([]any) {
		if r := x.(map[string]any); r["source_id"] == sourceID {
			return r
		}
	}
	t.Fatalf("no fix of %s: %v", sourceID, list)
	return nil
}

func TestUndoOneFixThroughTheAPI(t *testing.T) {
	pf := &publishingFixer{release: make(chan struct{})}
	t.Cleanup(func() { pf.once.Do(func() { close(pf.release) }) })
	var journal *store.Store
	rig := newRigWithFixWorker(t, "", pf.run, func(c *fixqueue.Config, db *store.Store) {
		journal, c.Journal, c.Swapper = db, db, renameSwapper{j: db}
	}, func(c *Config) { c.Journal = journal })
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	repID := rep["id"].(string)
	do(t, "PUT", rig.url+"/api/v1/settings/work", "", openWork())
	do(t, "PUT", rig.url+"/api/v1/settings/placement/"+LibraryID(rig.root), "", `{"preset":"side_by_side"}`)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`)
	waitDone(t, rig.url, 2)

	do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	list := waitFixes(t, rig.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	mel := fixOf(t, list, "s-mel")
	id := mel["id"].(string)
	copyPath := mel["result"].(map[string]any)["sibling"].(string)
	if _, err := os.Stat(copyPath); err != nil {
		t.Fatalf("the copy was not published: %v", err)
	}

	if resp, m := do(t, "POST", rig.url+"/api/v1/fixes/nope/undo", "", ""); resp.StatusCode != 404 || m["error"] != "not_found" {
		t.Fatalf("unknown fix: %d %v", resp.StatusCode, m)
	}

	// A fix running on the same library root holds the undo off.
	do(t, "POST", rig.url+"/api/v1/fixes/"+id+"/confirm", "", "")
	do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-fel"],"approve_lossy":true}`)
	waitFixes(t, rig.url, func(m map[string]any) bool { return m["worker"].(map[string]any)["running"] != nil })
	if resp, m := do(t, "POST", rig.url+"/api/v1/fixes/"+id+"/undo", "", ""); resp.StatusCode != 409 || m["error"] != "busy" {
		t.Fatalf("undo while a fix runs on the root: %d %v", resp.StatusCode, m)
	}
	if _, err := os.Stat(copyPath); err != nil {
		t.Fatalf("a busy undo moved the copy: %v", err)
	}
	pf.once.Do(func() { close(pf.release) })
	waitFixes(t, rig.url, func(m map[string]any) bool { return fixOf(t, m, "s-fel")["state"] == "done" })

	resp, m := do(t, "POST", rig.url+"/api/v1/fixes/"+id+"/undo", "", "")
	if resp.StatusCode != 202 {
		t.Fatalf("undo: %d %v", resp.StatusCode, m)
	}
	u, f := m["undo"].(map[string]any), m["fix"].(map[string]any)
	if u["op"] != "undo_keep_both" || u["state"] != "done" || u["path"] != copyPath || f["state"] != "undone" || f["undo_journal_id"] != u["job_id"] {
		t.Fatalf("undo body: %v", m)
	}
	if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
		t.Fatalf("the copy is still visible: %v", err)
	}
	if _, err := os.Stat(u["quarantine"].(string)); err != nil {
		t.Fatalf("the hidden copy: %v", err)
	}

	_, list = do(t, "GET", rig.url+"/api/v1/fixes", "", "")
	mel = fixOf(t, list, "s-mel")
	if mel["state"] != "undone" || mel["undone_at"] == nil || mel["undo_journal_id"] != u["job_id"] || mel["tile"] != nil ||
		list["counts"].(map[string]any)["undone"] != float64(1) || list["counts"].(map[string]any)["done"] != float64(1) {
		t.Fatalf("the fix list after the undo: %v", list)
	}
	_, j := do(t, "GET", rig.url+"/api/v1/journal", "", "")
	if recs := j["records"].([]any); recs[0].(map[string]any)["job_id"] != u["job_id"] {
		t.Fatalf("the journal does not show the undo first: %v", j)
	}

	if resp, m := do(t, "POST", rig.url+"/api/v1/fixes/"+id+"/undo", "", ""); resp.StatusCode != 409 || m["error"] != "not_undoable" {
		t.Fatalf("a second undo: %d %v", resp.StatusCode, m)
	}
}

// stubFixer answers Undo as told; nothing else is asked of it.
type stubFixer struct {
	Fixer
	undo func(id string) (fixqueue.Record, swap.Record, error)
}

func (s stubFixer) Undo(id string) (fixqueue.Record, swap.Record, error) { return s.undo(id) }

func (s stubFixer) UndoAs(id string, _ bool) (fixqueue.Record, swap.Record, error) { return s.undo(id) }

func TestUndoAnswersEveryOutcome(t *testing.T) {
	refused := swap.Record{JobID: "a-1-undo-x", Op: swap.OpUndoKeepBoth, State: swap.StateRefused,
		Note: "this filesystem has no no-replace rename and the copy could not be taken out of view safely: the hidden name is gone; nothing was changed; a person may remove /lib/a - copy.mkv by hand"}
	for name, c := range map[string]struct {
		rec  swap.Record
		err  error
		code int
		want string
		in   string
	}{
		"not undoable": {err: fmt.Errorf("%w: replace is disabled in this release", fixqueue.ErrNotUndoable), code: 409, want: "not_undoable", in: "replace is disabled"},
		"busy":         {err: fmt.Errorf("%w: x", fixqueue.ErrBusy), code: 409, want: "busy"},
		"fixes off":    {err: fixqueue.ErrUndoOff, code: 409, want: "fixes_off"},
		"refused":      {rec: refused, err: fmt.Errorf("%w: %s", swap.ErrNoReplaceUnavailable, refused.Note), code: 409, want: "refused", in: "by hand"},
		"conflict": {rec: swap.Record{JobID: "u", State: swap.StateConflict, Note: "the sibling name does not hold the published file; nothing was touched"},
			err: swap.ErrConflict, code: 409, want: "refused", in: "nothing was touched"},
		"store":     {err: fmt.Errorf("%w: disk I/O error", fixqueue.ErrStore), code: 500, want: "store_error", in: "disk I/O error"},
		"undo step": {rec: swap.Record{JobID: "u", State: swap.StatePlanned}, err: errors.New("swap: hiding the sibling: input/output error"), code: 500, want: "undo_failed", in: "input/output"},
		"not found": {err: fixqueue.ErrNotFound, code: 404, want: "not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			stub := stubFixer{undo: func(string) (fixqueue.Record, swap.Record, error) { return fixqueue.Record{}, c.rec, c.err }}
			rig := newRigWithFixes(t, "", nil, func(cfg *Config) { cfg.Fixes = stub })
			resp, m := do(t, "POST", rig.url+"/api/v1/fixes/a/undo", "", "")
			if resp.StatusCode != c.code || m["error"] != c.want || !strings.Contains(fmt.Sprint(m["message"]), c.in) {
				t.Fatalf("%d %v", resp.StatusCode, m)
			}
			if c.rec.JobID != "" && (m["undo"] == nil || m["undo"].(map[string]any)["job_id"] != c.rec.JobID) {
				t.Fatalf("the journal record is missing: %v", m)
			}
		})
	}
	plain := newAnalysisRig(t, "")
	if resp, _ := do(t, "POST", plain.url+"/api/v1/fixes/a/undo", "", ""); resp.StatusCode != 503 {
		t.Fatalf("without fixes: %d", resp.StatusCode)
	}
}

func TestThereIsNoUndoAll(t *testing.T) {
	rig := newRigWithFixes(t, "", (&fakeFixer{}).run)
	for _, c := range [][2]string{{"POST", "/fixes/undo"}, {"POST", "/fixes/queue/undo"}, {"DELETE", "/fixes"}, {"POST", "/journal/undo"}} {
		if resp, m := do(t, c[0], rig.url+"/api/v1"+c[1], "", `{}`); resp.StatusCode != 404 && resp.StatusCode != 405 {
			t.Fatalf("%v answers: %d %v", c, resp.StatusCode, m)
		}
	}
	doc, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(doc), "\n") {
		if strings.HasPrefix(line, "  /") && strings.Contains(line, "undo") && line != "  /fixes/{id}/undo:" &&
			line != "  /agent/fixes/{id}/undo:" {
			t.Fatalf("an undo path other than one fix: %q", line)
		}
	}
}
