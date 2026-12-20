package fix

// Real-file test of the HDR10+ → HDR10 copy's mux path for an original whose
// HDR10 static metadata lives only in its Matroska track header: an HEVC PQ
// sample built with ffmpeg (libx265, no mastering display or content light
// level SEI), its colour description and static metadata written into the
// track header by mkvmerge, then muxed and checked by the recipe's own
// conversionWriter. It skips when ffmpeg, ffprobe, mkvmerge or mkvpropedit is
// not found, or the sample builder has no libx265.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// headerOnlyHDR10 are the test's mkvmerge options for the original's track
// header: BT.2020 matrix, limited range, PQ, BT.2020 primaries, content light
// level 1000/400 cd/m², a P3-D65 mastering display of 0.005–1000 cd/m².
var headerOnlyHDR10 = []string{
	"--colour-matrix-coefficients", "0:9", "--colour-range", "0:1",
	"--colour-transfer-characteristics", "0:16", "--colour-primaries", "0:9",
	"--max-content-light", "0:1000", "--max-frame-light", "0:400",
	"--chromaticity-coordinates", "0:0.68,0.32,0.265,0.69,0.15,0.06",
	"--white-colour-coordinates", "0:0.3127,0.329",
	"--max-luminance", "0:1000", "--min-luminance", "0:0.005",
}

// samplePQStream writes a raw HEVC PQ stream: colour in its VUI only, no
// static metadata SEI.
func samplePQStream(t *testing.T, s *tools.Set, dir string) string {
	t.Helper()
	requireEncoders(t, s, "libx265")
	raw := filepath.Join(dir, "pq.hevc")
	ffmpegRun(t, s, concat(genVideo, []string{
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "keyint=25:log-level=error",
		"-pix_fmt", "yuv420p10le", "-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc",
		"-f", "hevc", raw,
	})...)
	return raw
}

// partialHeaderHDR10 are the options for a header ffprobe cannot show in
// full: MaxCLL without MaxFALL (ffprobe drops the content light entry) and a
// mastering block with luminance only (ffprobe's entry has no
// chromaticities).
var partialHeaderHDR10 = []string{
	"--colour-matrix-coefficients", "0:9", "--colour-range", "0:1",
	"--colour-transfer-characteristics", "0:16", "--colour-primaries", "0:9",
	"--max-content-light", "0:1000",
	"--max-luminance", "0:1000", "--min-luminance", "0:0.005",
}

// sampleHeaderOnlyHDR10 writes the Matroska original of raw that adds the
// static metadata in its track header.
func sampleHeaderOnlyHDR10(t *testing.T, s *tools.Set, dir, raw string) string {
	return sampleWithHeader(t, s, filepath.Join(dir, "Film (2020).mkv"), raw, headerOnlyHDR10)
}

// sampleWithHeader writes orig, a Matroska file of raw with the given track
// header options.
func sampleWithHeader(t *testing.T, s *tools.Set, orig, raw string, header []string) string {
	t.Helper()
	args := append([]string{"--quiet", "--output", orig, "--default-duration", "0:25fps"}, header...)
	cmd := exec.Command(s.MKVMergePath, append(args, raw)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 { // 1 is warnings only
			t.Fatalf("mkvmerge: %v\n%s", err, out.String())
		}
	}
	return orig
}

// seiStaticMetadata reports whether the first picture of a raw HEVC stream
// carries a mastering display or content light level SEI (ffprobe's frame
// side data, test-only).
func seiStaticMetadata(t *testing.T, s *tools.Set, raw string) bool {
	t.Helper()
	out, err := exec.Command(s.FFprobePath, "-v", "error", "-select_streams", "v:0", "-read_intervals", "%+#1",
		"-show_frames", "-show_entries", "frame=side_data_list", "-of", "json", raw).Output()
	if err != nil {
		t.Fatalf("ffprobe frames: %v", err)
	}
	var v struct {
		Frames []struct {
			SideData []tools.SideData `json:"side_data_list"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(out, &v); err != nil || len(v.Frames) == 0 {
		t.Fatalf("ffprobe frames: %v %s", err, out)
	}
	for _, sd := range v.Frames[0].SideData {
		if sd.Type == tools.MasteringDisplayType || sd.Type == tools.ContentLightType {
			return true
		}
	}
	return false
}

func TestRealHDR10CopyKeepsStaticMetadataFromTheMatroskaHeader(t *testing.T) {
	s := realTools(t)
	ctx := realCtx(t)
	dir := t.TempDir()
	raw := samplePQStream(t, s, dir)
	if seiStaticMetadata(t, s, raw) {
		t.Fatal("the sample's stream carries static metadata SEI; the test needs it only in the track header")
	}
	if s.MKVMergePath == "" || s.MKVPropEditPath == "" {
		t.Skip("mkvmerge and mkvpropedit are needed for the mux test")
	}
	h := hdr10Sample{s: s, ctx: ctx, dir: dir, raw: raw}
	h.open(t, sampleHeaderOnlyHDR10(t, s, dir, raw))
	if _, ok := h.video.MasteringDisplay(); !ok {
		t.Fatalf("the original declares no mastering display: %+v", h.video)
	}
	if _, ok := h.video.ContentLight(); !ok {
		t.Fatalf("the original declares no content light level: %+v", h.video)
	}
	// mkvmerge's identification names every header field this service
	// reads: each one the original's header carries reads back.
	hdr, err := s.VideoHeaderColour(ctx, h.original)
	if err != nil {
		t.Fatal(err)
	}
	v := tools.ColourValuesOf(tools.Stream{}, hdr)
	for f := range tools.NumColourFields {
		if r := v.Read(f); r.Value == nil {
			t.Errorf("the header's %s does not read: %+v (%+v)", tools.ColourFieldName(f), r, hdr)
		}
	}

	t.Run("kept", func(t *testing.T) {
		r, _ := h.mux(t, recipes[RecipeHDR10PlusToHDR10])
		if !hdr10StaticPassed(r) {
			t.Fatalf("HDR10 static check failed: %+v", r.Failed())
		}
	})
	t.Run("lost without the header options", func(t *testing.T) {
		old := recipes[RecipeHDR10PlusToHDR10]
		old.headerColour = false // the argv before the header options
		_, partial := h.mux(t, old)
		c := h.staticCheck(t, partial)
		if c.OK {
			t.Fatalf("the copy kept the header-only values without the options; the test proves nothing: %+v", c)
		}
		if !strings.Contains(c.Detail, "lost") {
			t.Fatalf("refused for another reason: %s", c.Detail)
		}
	})
}

// A header ffprobe shows only in part: MaxCLL without MaxFALL and a
// luminance-only mastering block. The copy keeps both and passes; a copy
// muxed without the header options lacks them and is refused.
func TestRealHDR10CopyKeepsAPartialMatroskaHeader(t *testing.T) {
	s := realTools(t)
	ctx := realCtx(t)
	dir := t.TempDir()
	raw := samplePQStream(t, s, dir)
	if s.MKVMergePath == "" || s.MKVPropEditPath == "" {
		t.Skip("mkvmerge and mkvpropedit are needed for the mux test")
	}
	h := hdr10Sample{s: s, ctx: ctx, dir: dir, raw: raw}
	h.open(t, sampleWithHeader(t, s, filepath.Join(dir, "Partial (2020).mkv"), raw, partialHeaderHDR10))
	if _, ok := h.video.ContentLight(); ok {
		t.Logf("ffprobe now shows a content light entry without MaxFALL: %+v", h.video.SideData)
	}
	want := tools.HeaderColour{Matrix: "9", Range: "1", Transfer: "16", Primaries: "9", MaxCLL: "1000"}

	t.Run("kept", func(t *testing.T) {
		r, partial := h.mux(t, recipes[RecipeHDR10PlusToHDR10])
		if !hdr10StaticPassed(r) {
			t.Fatalf("HDR10 static check failed: %+v", r.Failed())
		}
		got, err := s.VideoHeaderColour(ctx, partial)
		if err != nil {
			t.Fatal(err)
		}
		v := tools.ColourValuesOf(tools.Stream{}, got)
		if got.Matrix != want.Matrix || got.Range != want.Range || got.Transfer != want.Transfer || got.Primaries != want.Primaries ||
			got.MaxCLL != want.MaxCLL || got.MaxFALL != "" || got.Chromaticity != ([6]string{}) || got.White != ([2]string{}) ||
			v.Read(tools.ColourMaxLuminance).Text() != "1000" || v.Read(tools.ColourMinLuminance).Text() != "0.005" {
			t.Fatalf("the copy's header %+v", got)
		}
	})
	t.Run("refused without the header options", func(t *testing.T) {
		old := recipes[RecipeHDR10PlusToHDR10]
		old.headerColour = false
		_, partial := h.mux(t, old)
		c := h.staticCheck(t, partial)
		if c.OK || !strings.Contains(c.Detail, "lost in the copy") || !strings.Contains(c.Detail, "MaxCLL 1000") {
			t.Fatalf("a copy without the original's MaxCLL: %+v", c)
		}
	})
}

// hdr10Sample is one Matroska original of a raw PQ stream and the recipe's
// mux and checks over it; only the conversion is stood in for (the sample
// holds no HDR10+ to remove, so its raw stream is the converted stream as
// is).
type hdr10Sample struct {
	s        *tools.Set
	ctx      context.Context
	dir, raw string
	original string
	orig     tools.Probe
	video    tools.Stream
	frame    int64
}

func (h *hdr10Sample) open(t *testing.T, original string) {
	t.Helper()
	orig, err := h.s.ProbeFile(h.ctx, original)
	if err != nil {
		t.Fatal(err)
	}
	video, frame, err := convertible(orig, recipes[RecipeHDR10PlusToHDR10].video)
	if err != nil {
		t.Fatalf("the sample is not convertible: %v", err)
	}
	h.original, h.orig, h.video, h.frame = original, orig, video, frame
}

func (h *hdr10Sample) mux(t *testing.T, rc recipe) (verify.Report, string) {
	t.Helper()
	rc.convert = func(_ Toolbox, _ context.Context, _, out string) error {
		b, err := os.ReadFile(h.raw)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o600)
	}
	rc.original = nil
	m := startMeter()
	t.Cleanup(func() { m.finish(&Result{}) })
	w, err := conversionWriter(h.ctx, h.s, m, nil, rc, h.original, h.orig, h.video, h.frame, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(h.dir, ".copy-"+strings.ReplaceAll(t.Name(), "/", "-")+".dpd-partial")
	if err := os.WriteFile(partial, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.write(h.ctx, partial); err != nil {
		t.Fatalf("mux: %v", err)
	}
	r, err := w.check(h.ctx, partial)
	if err != nil {
		t.Fatal(err)
	}
	return r, partial
}

// staticCheck runs the HDR10 static check, reading both track headers, on a
// copy however it was muxed.
func (h *hdr10Sample) staticCheck(t *testing.T, partial string) verify.Check {
	t.Helper()
	conv, err := h.s.ProbeFile(h.ctx, partial)
	if err != nil || len(conv.Streams) == 0 {
		t.Fatalf("probe the copy: %v", err)
	}
	origHeader, err := h.s.VideoHeaderColour(h.ctx, h.original)
	if err != nil {
		t.Fatal(err)
	}
	convHeader, err := h.s.VideoHeaderColour(h.ctx, partial)
	if err != nil {
		t.Fatal(err)
	}
	var r verify.Report
	verify.HDR10Static(&r, h.video, conv.Streams[0], origHeader, convHeader)
	return r.Checks[0]
}

func hdr10StaticPassed(r verify.Report) bool {
	for _, c := range r.Checks {
		if c.Name == verify.CheckHDR10Static {
			return c.OK
		}
	}
	return false
}
