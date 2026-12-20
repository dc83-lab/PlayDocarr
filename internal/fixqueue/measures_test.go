package fixqueue

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// The attempt's stages and space reach the record, done or failed, and a
// retry starts without the earlier attempt's.
func TestTheRecordKeepsTheAttemptsStagesAndSpace(t *testing.T) {
	r := newRig(t)
	stages := []fix.StageTime{{Name: fix.StageConvert, Seconds: 600}, {Name: fix.StageRead, Seconds: 30},
		{Name: fix.StageMux, Seconds: 1860}, {Name: fix.StageVerify, Seconds: 720}, {Name: fix.StagePublish, Seconds: 0.2}}
	fail := false
	r.run = func(_ context.Context, j fix.Job) (fix.Result, error) {
		if fail {
			return fix.Result{Stages: stages[:3], PeakScratchBytes: 7e9, PeakLibraryBytes: 3e9}, errors.New("mkvmerge: exit 2")
		}
		return fix.Result{Sibling: filepath.Join(filepath.Dir(j.Original), "copy.mkv"),
			Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}},
			Stages: stages, PeakScratchBytes: 8e9, PeakLibraryBytes: 9e9, CopyBytes: 9e9}, nil
	}
	r.start()
	film := func(name string) string {
		tg := r.film(name, 10)
		tg.NoCanary = true
		return r.enqueue(tg).FixIDs[tg.SourceID]
	}
	id := film("A")
	r.until("done", func() bool { return r.state(id).State == StateDone })
	rec := r.state(id)
	if !slices.Equal(rec.Stages, stages) || rec.PeakScratchBytes != 8e9 || rec.PeakLibraryBytes != 9e9 || rec.CopyBytes != 9e9 {
		t.Fatalf("measures not kept: %+v", rec)
	}
	// The API shows them under their own names, not inside the result.
	b, _ := json.Marshal(rec)
	for _, k := range []string{`"stages":[{"name":"convert","seconds":600}`, `"peak_scratch_bytes":8000000000`,
		`"peak_library_bytes":9000000000`, `"copy_bytes":9000000000`, `"attempts":1`, `"seconds":`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("%s missing from %s", k, b)
		}
	}
	if rb, _ := json.Marshal(rec.Result); strings.Contains(string(rb), "stages") || strings.Contains(string(rb), "bytes") {
		t.Fatalf("the stored result repeats the measures: %s", rb)
	}

	fail = true
	id = film("B")
	r.until("failed", func() bool { return r.state(id).State == StateFailed })
	rec = r.state(id)
	if !slices.Equal(rec.Stages, stages[:3]) || rec.PeakScratchBytes != 7e9 || rec.CopyBytes != 0 {
		t.Fatalf("a failed attempt's measures: %+v", rec)
	}
	if rec, err := r.w.Requeue(id); err != nil || rec.Stages != nil || rec.PeakScratchBytes != 0 || rec.PeakLibraryBytes != 0 {
		t.Fatalf("retry kept the old attempt's measures: %+v %v", rec, err)
	}
}

// A record stored before the measures were kept reads with none.
func TestARecordWithoutMeasuresDecodes(t *testing.T) {
	var rec Record
	old := `{"id":"f1","batch":"b","source_id":"s","remedy":"dv_p7_mel_to_p81","state":"done","attempts":2,
		"seconds":3600,"result":{"sibling":"/films/A/A - direct play.mkv","report":{"checks":[]}}}`
	if err := json.Unmarshal([]byte(old), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Stages != nil || rec.PeakScratchBytes != 0 || rec.PeakLibraryBytes != 0 || rec.CopyBytes != 0 ||
		rec.Attempts != 2 || rec.Seconds != 3600 || rec.Result == nil {
		t.Fatalf("%+v", rec)
	}
}
