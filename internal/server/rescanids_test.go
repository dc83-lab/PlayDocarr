package server

import (
	"encoding/json"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// idFixes is a fix worker that keeps its records and stores new ids the way
// fixqueue.Worker.NewIDs does.
type idFixes struct {
	doneFixes
	now   func() time.Time
	mu    sync.Mutex
	byID  map[string]fixqueue.Record
	order []string
	calls int
}

func newIDFixes(now func() time.Time, recs ...fixqueue.Record) *idFixes {
	f := &idFixes{now: now, byID: map[string]fixqueue.Record{}}
	for _, r := range recs {
		f.byID[r.ID], f.order = r, append(f.order, r.ID)
	}
	return f
}

func (f *idFixes) Records() ([]fixqueue.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fixqueue.Record
	for _, id := range f.order {
		out = append(out, f.byID[id])
	}
	return out, nil
}

func (f *idFixes) NewIDs(id string, was, now fixqueue.FileIDs) (fixqueue.Record, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	rec := f.byID[id]
	if rec.IDs() != was || now == was {
		return rec, false, nil
	}
	changed := fixqueue.Renumbered(was, now)
	if changed {
		rec.PastIDs = append(rec.PastIDs, fixqueue.PastIDs{FileIDs: was, Until: f.now()})
	}
	rec.ItemID, rec.SourceID, rec.CopySourceID = now.ItemID, now.SourceID, now.CopySourceID
	f.byID[id] = rec
	return rec, changed, nil
}

const (
	renumberedOriginal = "/media/Sample Film (2020)/Sample Film.mkv"
	renumberedCopy     = "/media/Sample Film (2020)/Sample Film - direct play.mkv"
)

// rescanRig is a forecast rig with one finished copy, learnt under the ids
// i1/s-i1 (original) and s-i2 (copy), whose newest scan lists both files
// under new ids: item i7, sources s-i7 (first) and s-i8.
func rescanRig(t *testing.T) (*forecastRig, *idFixes) {
	t.Helper()
	r := newForecastRig(t)
	r.now = r.now.Add(time.Minute)
	fx := newIDFixes(func() time.Time { return r.now }, fixqueue.Record{ID: "f1", SourceID: "s-i1", ItemID: "i1", CopySourceID: "s-i2",
		Title: "Sample Film (2020)", State: fixqueue.StateDone, ServerPath: renumberedOriginal,
		Result: &fix.Result{Sibling: "/library/Sample Film (2020)/Sample Film - direct play.mkv"}})
	r.cfg.Fixes, r.cfg.Audit = fx, r.db
	if err := r.cfg.Reports.SaveReport(Report{ID: "rescanned", CreatedAt: r.now, Results: []diagnose.Result{
		{File: diagnose.File{ItemID: "i7", SourceID: "s-i7", SourceOrder: 0, Path: renumberedOriginal}},
		{File: diagnose.File{ItemID: "i7", SourceID: "s-i8", SourceOrder: 1, Path: renumberedCopy}}}}); err != nil {
		t.Fatal(err)
	}
	r.api = New(r.cfg)
	return r, fx
}

// rescanView is f1 as GET /fixes shows it.
type rescanView struct {
	ItemID         string `json:"item_id"`
	SourceID       string `json:"source_id"`
	CopySourceID   string `json:"copy_source_id"`
	Tile           string
	DefaultVersion string `json:"default_version"`
	Regression     *Regression
	PastIDs        []fixqueue.PastIDs `json:"past_ids"`
}

func (r *forecastRig) rescanView() rescanView {
	r.t.Helper()
	w := httptest.NewRecorder()
	New(r.cfg).Handler().ServeHTTP(w, localRequest("GET", "/api/v1/fixes", nil))
	var a struct{ Fixes []rescanView }
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 || len(a.Fixes) != 1 {
		r.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return a.Fixes[0]
}

func (r *forecastRig) idAuditRows() int {
	r.t.Helper()
	rows, err := r.db.AuditRows(50, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, x := range rows {
		if x.Route == IDsChangedRoute {
			if x.Target != "f1" || x.Code != "ids_changed" ||
				x.Fields != "ids changed after a rescan: item i1, source s-i1, copy source s-i2 → item i7, source s-i7, copy source s-i8" {
				r.t.Fatalf("audit row: %+v", x)
			}
			n++
		}
	}
	return n
}

func TestFixKeepsItsViewsWhenARescanRenumbersIDs(t *testing.T) {
	const transcodeReason = "Jellyfin would transcode the copy on Example, and it plays the original directly there"
	const seenReason = "Jellyfin would transcode the copy on Example, and the original was seen playing directly there"
	for name, c := range map[string]struct {
		set    func(*forecastRig) // before the rescan is seen, under the old ids
		reason string
	}{
		"answers under the old ids": {func(r *forecastRig) {
			r.answer("i1", plays)
			r.answer("i2", transcodes("VideoCodecNotSupported"))
		}, transcodeReason},
		"playback seen under the old id": {func(r *forecastRig) {
			r.answer("i2", transcodes("VideoCodecNotSupported"))
			if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example", Client: capClient, ClientVersion: capVersion,
				ItemID: "i1", SourceID: "s-i1", Method: "DirectPlay", LastSeen: r.now}); err != nil {
				r.t.Fatal(err)
			}
		}, seenReason},
		"nothing known": {func(*forecastRig) {}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, fx := rescanRig(t)
			c.set(r)
			r.now = r.now.Add(time.Minute)
			changedAt := r.now
			v := r.rescanView()
			if v.Tile != "together" || v.DefaultVersion != "original" {
				t.Fatalf("after-scan view lost the film: %+v", v)
			}
			if v.ItemID != "i7" || v.SourceID != "s-i7" || v.CopySourceID != "s-i8" || len(v.PastIDs) != 1 ||
				v.PastIDs[0].FileIDs != (fixqueue.FileIDs{ItemID: "i1", SourceID: "s-i1", CopySourceID: "s-i2"}) || !v.PastIDs[0].Until.Equal(changedAt) {
				t.Fatalf("ids: %+v", v)
			}
			got := ""
			if v.Regression != nil {
				got = v.Regression.Reason
			}
			if got != c.reason {
				t.Fatalf("regression %q, want %q", got, c.reason)
			}
			stored, _ := fx.Records()
			if stored[0].SourceID != "s-i7" || stored[0].ItemID != "i7" || stored[0].CopySourceID != "s-i8" || len(stored[0].PastIDs) != 1 {
				t.Fatalf("stored: %+v", stored[0])
			}
			if n := r.idAuditRows(); n != 1 {
				t.Fatalf("%d audit rows", n)
			}
			// A second look reads the stored ids: nothing changes, no new row.
			r.now = r.now.Add(time.Minute)
			if v2 := r.rescanView(); v2.Tile != v.Tile || v2.DefaultVersion != v.DefaultVersion || (v2.Regression == nil) != (v.Regression == nil) {
				t.Fatalf("second look: %+v", v2)
			}
			if n := r.idAuditRows(); n != 1 || fx.calls != 1 {
				t.Fatalf("%d audit rows, %d stores", n, fx.calls)
			}
		})
	}
}

// An old id counts only up to when it was replaced: answers stored under it
// later are about whatever file has it now.
func TestOldIDsCountOnlyUntilTheRescan(t *testing.T) {
	r, _ := rescanRig(t)
	r.rescanView()
	r.now = r.now.Add(time.Minute)
	r.answer("i1", plays)
	r.answer("i2", transcodes("VideoCodecNotSupported"))
	if v := r.rescanView(); v.Regression != nil {
		t.Fatalf("an answer under a replaced id, made after it was replaced, counted: %+v", v.Regression)
	}
}

// The copy's id is learnt from the first scan that lists it: no change of
// ids, no audit row.
func TestCopyIDIsLearntQuietly(t *testing.T) {
	r, fx := rescanRig(t)
	fx.byID["f1"] = func(x fixqueue.Record) fixqueue.Record {
		x.ItemID, x.SourceID, x.CopySourceID = "i7", "s-i7", ""
		return x
	}(fx.byID["f1"])
	v := r.rescanView()
	if v.CopySourceID != "s-i8" || len(v.PastIDs) != 0 || v.Tile != "together" {
		t.Fatalf("%+v", v)
	}
	if n := r.idAuditRows(); n != 0 {
		t.Fatalf("%d audit rows", n)
	}
}

// A path the newest scan does not list keeps the stored ids.
func TestUnlistedPathKeepsItsIDs(t *testing.T) {
	r, fx := rescanRig(t)
	r.now = r.now.Add(time.Minute)
	if err := r.cfg.Reports.SaveReport(Report{ID: "elsewhere", CreatedAt: r.now, Results: []diagnose.Result{
		{File: diagnose.File{ItemID: "i9", SourceID: "s-i9", Path: "/media/Other Film (2021)/Other Film.mkv"}}}}); err != nil {
		t.Fatal(err)
	}
	v := r.rescanView()
	if v.SourceID != "s-i1" || v.ItemID != "i1" || v.CopySourceID != "s-i2" || v.Tile != TileNotScanned || fx.calls != 0 {
		t.Fatalf("%+v (%d stores)", v, fx.calls)
	}
}
