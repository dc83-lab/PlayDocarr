package fix

// TestRealAddEAC3OnGivenFile runs the whole added-track fix — AudioSource,
// Run (AddAudio, StreamIdentityAdded, the decoded sound, the sample
// pictures) and the keep-both publish — on a file a tester names, for the
// sources ffmpeg cannot generate (DTS-HD MA, DTS:X, TrueHD from a disc). It
// skips unless PLAYDOCARR_TEST_ADD_AUDIO_FILE names a Matroska file; the copy is
// published beside it ("<name> - direct play.mkv"), so point it at a
// throwaway file in a folder of its own, never at a library. The original's
// bytes are hashed before and after. PLAYDOCARR_TEST_ADD_AUDIO_MINUTES (default 60)
// bounds the run.

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/verify"
)

func TestRealAddEAC3OnGivenFile(t *testing.T) {
	orig := os.Getenv("PLAYDOCARR_TEST_ADD_AUDIO_FILE")
	if orig == "" {
		t.Skip("PLAYDOCARR_TEST_ADD_AUDIO_FILE names no file")
	}
	s := realTools(t)
	minutes := 60
	if v := os.Getenv("PLAYDOCARR_TEST_ADD_AUDIO_MINUTES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("PLAYDOCARR_TEST_ADD_AUDIO_MINUTES=%q", v)
		}
		minutes = n
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(minutes)*time.Minute)
	defer cancel()

	fi, err := os.Stat(orig)
	if err != nil {
		t.Fatal(err)
	}
	op, err := s.ProbeFile(ctx, orig)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := AudioSource(op)
	if err != nil {
		t.Fatalf("AudioSource refused the file: %v", err)
	}
	src := op.Streams[plan.Source]
	t.Logf("source stream %d: %s %q %s %s Hz, new track at %d: %s %d Hz %s",
		plan.Source, src.CodecName, src.Profile, src.ChannelLayout, src.SampleRate, plan.After, plan.Layout, plan.Rate, plan.Title)

	before := fileSum(t, orig)
	j := Job{ID: "given1", Recipe: RecipeAddEAC3, Original: orig, Label: "direct play", ScratchRoot: t.TempDir(),
		Reserve: 1.75, ExpectSize: fi.Size(), ExpectModTime: fi.ModTime(), Publish: keepBoth}
	start := time.Now()
	res, err := Run(ctx, s, j)
	t.Logf("run took %s", time.Since(start).Round(time.Second))
	for _, c := range res.Report.Checks {
		t.Logf("%s ok=%v %s", c.Name, c.OK, c.Detail)
	}
	if err != nil {
		t.Fatalf("add track: %v", err)
	}
	if fileSum(t, orig) != before {
		t.Fatal("the original's bytes changed")
	}
	names := map[string]int{}
	for _, c := range res.Report.Checks {
		if !c.OK {
			t.Errorf("check %s did not pass: %s", c.Name, c.Detail)
		}
		names[c.Name]++
	}
	if !res.Report.OK() || names[verify.CheckStreamIdentity] != len(op.Streams) || names[verify.CheckAddedTrack] != 1 ||
		names[verify.CheckAddedTimeline] != 1 || names[verify.CheckAddedSound] != 5 || names[verify.CheckFrames] != 1 ||
		names[verify.CheckMatroskaLayout] != 1 {
		t.Fatalf("checks run: %v", names)
	}
	cp, err := s.ProbeFile(ctx, res.Sibling)
	if err != nil || len(cp.Streams) != len(op.Streams)+1 {
		t.Fatalf("the copy: %+v %v", cp.Streams, err)
	}
	added := cp.Streams[plan.After]
	if added.CodecName != "eac3" || added.Disposition["default"] != 1 || added.Tags["title"] != plan.Title {
		t.Fatalf("the new track: %+v", added)
	}
	if c := cp.Streams[plan.Source]; c.CodecName != src.CodecName || c.Profile != src.Profile {
		t.Fatalf("the source's copy: %+v", c)
	}
	t.Logf("published %s (%s)", filepath.Base(res.Sibling), res.Sibling)
}
