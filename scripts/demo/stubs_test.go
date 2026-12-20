package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/tools"
)

// runShEnv reads the PLAYDOCARR_* settings run.sh starts playdocarr with, with $bin/tools
// replaced by toolsDir and $dir by dataDir.
func runShEnv(t *testing.T, toolsDir, dataDir string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"$bin/demo" -stubs "$bin/tools"`) {
		t.Fatal(`run.sh does not write its stand-in tools with "$bin/demo" -stubs "$bin/tools"`)
	}
	line := regexp.MustCompile(`^(PLAYDOCARR_[A-Z0-9_]+)=(\S+) \\$`)
	env := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		m := line.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		v := strings.Trim(m[2], `"`)
		v = strings.ReplaceAll(v, "$bin/tools", toolsDir)
		v = strings.ReplaceAll(v, "$dir", dataDir)
		env[m[1]] = v
	}
	if env[tools.EnvFFmpeg] == "" {
		t.Fatalf("run.sh sets no %s: %v", tools.EnvFFmpeg, env)
	}
	return env
}

// The stand-in tools answer only the version question and ffmpeg's encoder
// list; every other call fails.
func TestStubsFailEveryRealCall(t *testing.T) {
	dir := t.TempDir()
	if err := writeStubs(dir); err != nil {
		t.Fatal(err)
	}
	for _, tool := range stubTools {
		p := filepath.Join(dir, tool)
		for _, args := range [][]string{{"-version"}, {"--version"}} {
			if out, err := exec.Command(p, args...).Output(); err != nil || !strings.Contains(string(out), "demo-stub") {
				t.Errorf("%s %v: %q, %v", tool, args, out, err)
			}
		}
		for _, args := range [][]string{nil, {"-i", "film.mkv", "out.mkv"}, {"-version", "-i", "film.mkv"},
			{"-hide_banner", "-encoders", "-i", "film.mkv"}, {"-encoders"}} {
			if err := exec.Command(p, args...).Run(); err == nil {
				t.Errorf("%s %v succeeded; a stand-in must fail every real call", tool, args)
			}
		}
		if tool != "ffmpeg" {
			if err := exec.Command(p, "-hide_banner", "-encoders").Run(); err == nil {
				t.Errorf("%s lists encoders; only ffmpeg's stand-in does", tool)
			}
		}
	}
}

// runShFixer is the fix worker as playdocarr builds it with the stand-ins and the
// environment run.sh starts it with, over a seeded database in dir. The
// wiring is cmd/playdocarr's: the encoder asked once at start, the switches read
// from the environment. The caller closes the store.
func runShFixer(t *testing.T, dir string) (*fixqueue.Worker, *store.Store) {
	t.Helper()
	toolsDir := filepath.Join(dir, "bin", "tools")
	if err := writeStubs(toolsDir); err != nil {
		t.Fatal(err)
	}
	env := runShEnv(t, toolsDir, dir)
	if env[fixqueue.EnvSRTFix] != "on" {
		t.Fatalf("run.sh starts playdocarr with %s=%q, want on", fixqueue.EnvSRTFix, env[fixqueue.EnvSRTFix])
	}
	getenv := func(k string) string { return env[k] }
	ts := tools.Locate(getenv)
	if !ts.FixReady() {
		t.Fatal("the stand-in tools are not all found")
	}
	audioOn, err := fixqueue.AudioEnv(getenv)
	if err != nil || !audioOn {
		t.Fatalf("added audio track switch: %v, %v", audioOn, err)
	}
	srtOn, err := fixqueue.SRTEnv(getenv)
	if err != nil || !srtOn {
		t.Fatalf("SRT switch: %v, %v", srtOn, err)
	}
	encoder, err := ts.HasEncoder(context.Background(), "eac3")
	if err != nil || !encoder {
		t.Fatalf("the ffmpeg stand-in's eac3 encoder: %v, %v", encoder, err)
	}
	if err := seed(dir); err != nil {
		t.Fatal(err)
	}
	hdr10PlusOn, err := fixqueue.HDR10PlusEnv(getenv)
	if err != nil {
		t.Fatal(err)
	}
	remuxOn, err := fixqueue.RemuxEnv(getenv)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	return fixqueue.New(fixqueue.Config{Store: db, Journal: db, ToolsReady: ts.FixReady(),
		Disabled:    getenv(fixqueue.EnvFix) == "off",
		HDR10PlusOn: hdr10PlusOn, HDR10PlusToolReady: ts.HDR10PlusToolPath != "",
		RemuxOn: remuxOn, AudioOn: audioOn, AudioEncoderReady: encoder, SRTOn: srtOn}), db
}

// With the stand-ins and the environment run.sh starts playdocarr with, the fix
// worker refuses no stage 3 remedy: Activity → Queue and Settings →
// Fixing/Libraries show no "off" line for the added audio track or the SRT
// sidecar.
func TestStage3FixesShowAsOn(t *testing.T) {
	fixer, db := runShFixer(t, t.TempDir())
	defer db.Close()

	w := httptest.NewRecorder()
	server.New(server.Config{Fixes: fixer, Prefs: db}).Handler().ServeHTTP(w,
		httptest.NewRequest("GET", "http://127.0.0.1:8787/api/v1/fixes", nil))
	var got struct {
		Worker fixqueue.Status `json:"worker"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("fixes: %d %s", w.Code, w.Body)
	}
	for _, o := range got.Worker.RemediesOff {
		switch o.Remedy {
		case fixqueue.RemedyAddEAC3Track, fixqueue.RemedySRTSidecar, fixqueue.RemedyRemuxToMKV:
			t.Errorf("%s shows as off: %s", o.Remedy, o.Reason)
		}
	}
}
