package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/grouping"
)

const (
	scanOrig = "/media/Sample Film (2020)/Sample Film (2020).mkv"
	scanCopy = "/media/Sample Film (2020)/Sample Film (2020) - direct play.mkv"
)

// scanRecord is a finished side-by-side fix of scanOrig.
func scanRecord(fc *grouping.Forecast) fixqueue.Record {
	return fixqueue.Record{ID: "f1", SourceID: "s-orig", ItemID: "i-orig", State: fixqueue.StateDone, ServerPath: scanOrig,
		Result: &fix.Result{Sibling: "/library/Sample Film (2020)/Sample Film (2020) - direct play.mkv"}, Grouping: fc}
}

// scanListing is a report listing: each row is item id, source id, path and
// the source's place in the item's versions.
func scanListing(rows ...diagnose.File) listed {
	l := listed{byPath: map[string]listedFile{}, byItem: map[string][]listedFile{}}
	for _, f := range rows {
		x := listedFile{itemID: f.ItemID, sourceID: f.SourceID, order: f.SourceOrder}
		l.byPath[f.Path] = x
		l.byItem[f.ItemID] = append(l.byItem[f.ItemID], x)
	}
	return l
}

func TestAfterScanTileAndDefaultVersion(t *testing.T) {
	orig := diagnose.File{ItemID: "i-orig", SourceID: "s-orig", Path: scanOrig}
	together := &grouping.Forecast{Tile: grouping.Together, TileReason: "every file name starts with the folder's name."}
	for name, c := range map[string]struct {
		fc         *grouping.Forecast
		rows       []diagnose.File
		tile, def  string
		noteWanted bool
	}{
		"not listed yet": {together, []diagnose.File{orig}, TileNotScanned, "", false},
		"no report":      {together, nil, TileNotScanned, "", false},
		"together, the original first": {together, []diagnose.File{orig,
			{ItemID: "i-orig", SourceID: "s-copy", Path: scanCopy, SourceOrder: 1}}, grouping.Together, grouping.Original, false},
		"together, the copy first": {together, []diagnose.File{{ItemID: "i-orig", SourceID: "s-orig", Path: scanOrig, SourceOrder: 1},
			{ItemID: "i-orig", SourceID: "s-copy", Path: scanCopy}}, grouping.Together, grouping.Copy, false},
		"together, a report from before the order was kept": {together, []diagnose.File{orig,
			{ItemID: "i-orig", SourceID: "s-copy", Path: scanCopy}}, grouping.Together, DefaultUnknown, false},
		"together, a third version first": {together, []diagnose.File{{ItemID: "i-orig", SourceID: "s-orig", Path: scanOrig, SourceOrder: 1},
			{ItemID: "i-orig", SourceID: "s-copy", Path: scanCopy, SourceOrder: 2},
			{ItemID: "i-orig", SourceID: "s-ext", Path: "/media/Sample Film (2020)/Sample Film (2020) - Extended.mkv"}},
			grouping.Together, DefaultUnknown, false},
		"separate against the forecast": {together, []diagnose.File{orig,
			{ItemID: "i-copy", SourceID: "s-copy", Path: scanCopy}}, grouping.Separate, grouping.Original, true},
		"separate as forecast": {&grouping.Forecast{Tile: grouping.Separate}, []diagnose.File{orig,
			{ItemID: "i-copy", SourceID: "s-copy", Path: scanCopy}}, grouping.Separate, grouping.Original, false},
		"separate, no forecast kept": {nil, []diagnose.File{orig,
			{ItemID: "i-copy", SourceID: "s-copy", Path: scanCopy}}, grouping.Separate, grouping.Original, false},
	} {
		t.Run(name, func(t *testing.T) {
			tile, def, note := afterScan(scanRecord(c.fc), scanListing(c.rows...))
			if tile != c.tile || def != c.def || (note != "") != c.noteWanted {
				t.Fatalf("got %q %q %q, want %q %q note=%v", tile, def, note, c.tile, c.def, c.noteWanted)
			}
			if c.noteWanted && (!strings.Contains(note, "every file name starts with the folder's name") ||
				!strings.Contains(note, "scan decides")) {
				t.Fatalf("note: %s", note)
			}
		})
	}

	// Apart, after an uncertain forecast, and the forecast said which name keeps it apart:
	// the note carries that advice. Together as forecast: no note.
	advised := &grouping.Forecast{Tile: grouping.Uncertain, TileAdvice: `"Sample Film (2020) [Remux-2160p].mkv" is what keeps the copy apart. This service never renames files.`}
	apart := scanListing(orig, diagnose.File{ItemID: "i-copy", SourceID: "s-copy", Path: scanCopy})
	if tile, _, note := afterScan(scanRecord(advised), apart); tile != grouping.Separate ||
		note != "The library scan listed the copy as a title of its own. "+advised.TileAdvice {
		t.Fatalf("advised, separate: %q %q", tile, note)
	}
	joined := scanListing(orig, diagnose.File{ItemID: "i-orig", SourceID: "s-copy", Path: scanCopy, SourceOrder: 1})
	if tile, _, note := afterScan(scanRecord(advised), joined); tile != grouping.Together || note != "" {
		t.Fatalf("advised, together: %q %q", tile, note)
	}

	// Not a copy, or a copy with the original's own path: nothing to show.
	queued := fixqueue.Record{ID: "f2", SourceID: "s-orig", State: fixqueue.StateQueued, ServerPath: scanOrig}
	if tile, def, note := afterScan(queued, scanListing(orig)); tile+def+note != "" {
		t.Fatalf("queued fix: %q %q %q", tile, def, note)
	}
}

// The tile shows through the API with forecasts off: it reads only the report.
func TestFixListShowsTheScannedTile(t *testing.T) {
	r := newForecastRig(t)
	r.cfg.ForecastEnv = "off"
	r.now = r.now.Add(time.Minute)
	together := &grouping.Forecast{Tile: grouping.Together, TileReason: "every file name starts with the folder's name"}
	r.cfg.Fixes = doneFixes{recs: []fixqueue.Record{scanRecord(together)}}
	if err := r.cfg.Reports.SaveReport(Report{ID: "listed", CreatedAt: r.now, Results: []diagnose.Result{
		{File: diagnose.File{ItemID: "i-orig", SourceID: "s-orig", Path: scanOrig}},
		{File: diagnose.File{ItemID: "i-copy", SourceID: "s-copy", Path: scanCopy}}}}); err != nil {
		t.Fatal(err)
	}
	r.api = New(r.cfg)
	w := httptest.NewRecorder()
	r.api.Handler().ServeHTTP(w, localRequest("GET", "/api/v1/fixes", nil))
	var a struct {
		Fixes []struct {
			Tile           string `json:"tile"`
			DefaultVersion string `json:"default_version"`
			TileNote       string `json:"tile_note"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 || len(a.Fixes) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f := a.Fixes[0]; f.Tile != "separate" || f.DefaultVersion != "original" || !strings.Contains(f.TileNote, "title of its own") {
		t.Fatalf("%s", w.Body)
	}
}
