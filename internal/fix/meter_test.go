package fix

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"
)

func stageNames(st []StageTime) []string {
	var out []string
	for _, s := range st {
		out = append(out, s.Name)
	}
	return out
}

func assertStages(t *testing.T, res Result, want ...string) {
	t.Helper()
	if got := stageNames(res.Stages); !slices.Equal(got, want) {
		t.Fatalf("stages %v, want %v", got, want)
	}
	for _, s := range res.Stages {
		if s.Seconds < 0 {
			t.Fatalf("stage %s took %v s", s.Name, s.Seconds)
		}
	}
}

// A conversion reports every stage it passed, in order, and the space it
// used: the converted stream and the timestamps on scratch, the partial
// beside the original, and the published copy's size.
func TestRunReportsItsStagesAndPeakSpace(t *testing.T) {
	f, j := setup(t)
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	assertStages(t, res, StageConvert, StageRead, StageMux, StageVerify, StageHash, StagePublish)
	final := int64(len("converted film"))
	if res.PeakLibraryBytes < final || res.CopyBytes != final {
		t.Fatalf("peak beside the original %d, copy %d; want ≥ %d and %d", res.PeakLibraryBytes, res.CopyBytes, final, final)
	}
	if res.PeakScratchBytes < int64(len("P81")) {
		t.Fatalf("peak on scratch %d: the converted stream was not seen", res.PeakScratchBytes)
	}
}

// A file a tool grows and shrinks again while it runs is seen at its
// largest by the ticker, not only at the stage's end.
func TestRunPeakIsSampledWhileAToolRuns(t *testing.T) {
	was := sampleEvery
	sampleEvery = time.Millisecond
	defer func() { sampleEvery = was }()
	f, j := setup(t)
	big := make([]byte, 64<<10)
	f.muxHook = func(out string) {
		os.WriteFile(out, big, 0o600)
		time.Sleep(100 * time.Millisecond)
		os.WriteFile(out, []byte("converted film"), 0o600)
	}
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	if res.PeakLibraryBytes < int64(len(big)) {
		t.Fatalf("peak %d: the partial at its largest (%d) was not seen", res.PeakLibraryBytes, len(big))
	}
	if res.CopyBytes != int64(len("converted film")) {
		t.Fatalf("copy %d", res.CopyBytes)
	}
}

// A failed attempt reports the stages it reached, and no copy.
func TestRunReportsTheStagesOfAFailedAttempt(t *testing.T) {
	f, j := setup(t)
	f.muxErr = errors.New("mkvmerge: exit 2")
	res, err := Run(context.Background(), f, j)
	if err == nil {
		t.Fatal("a failed mux was published")
	}
	assertStages(t, res, StageConvert, StageRead, StageMux)
	if res.CopyBytes != 0 || res.PeakLibraryBytes < int64(len("HALF")) {
		t.Fatalf("copy %d, peak beside the original %d", res.CopyBytes, res.PeakLibraryBytes)
	}
}

// A refusal before anything is written passes no stage.
func TestRunRefusedBeforeWritingHasNoStages(t *testing.T) {
	f, j := setup(t)
	j.Reserve = 1e12
	res, err := Run(context.Background(), f, j)
	if err == nil {
		t.Fatal("no room, yet it ran")
	}
	if len(res.Stages) != 0 || res.PeakLibraryBytes != 0 || res.PeakScratchBytes != 0 {
		t.Fatalf("measured a run that never started: %+v", res)
	}
}

// A stream copy has no scratch folder and no convert stage.
func TestRunReportsTheStagesOfAStreamCopy(t *testing.T) {
	f, j := setupRemux(t)
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	assertStages(t, res, StageRead, StageRemux, StageVerify, StageHash, StagePublish)
	if res.PeakScratchBytes != 0 || res.CopyBytes != int64(len("remuxed film")) || res.PeakLibraryBytes < res.CopyBytes {
		t.Fatalf("scratch %d, copy %d, beside %d", res.PeakScratchBytes, res.CopyBytes, res.PeakLibraryBytes)
	}

	a, ja := setupAddEAC3(t)
	res, err = Run(context.Background(), a, ja)
	if err != nil {
		t.Fatal(err)
	}
	assertStages(t, res, StageRead, StageAddAudio, StageVerify, StageHash, StagePublish)
}
