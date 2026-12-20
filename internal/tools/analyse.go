package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/dovi"
)

// ErrToolMissing is returned when a tool the primitive needs was not found.
var ErrToolMissing = errors.New("tool not found")

// ScratchGlob matches every file AnalyseDV writes into its scratch directory
// (filepath.Match syntax). A start-up cleanup removes exactly these leftovers.
const ScratchGlob = "dpd-*.rpu.bin"

// waitDelay bounds how long Wait waits for a killed tool's output pipes.
const waitDelay = 5 * time.Second

// AnalyseDV reads the Dolby Vision metadata of mediaPath and returns the
// tool's summary of it:
//
//	ffmpeg (first video stream, copied) | dovi_tool extract-rpu → <scratch>/<random>.rpu.bin
//	dovi_tool info --summary <scratch>/<random>.rpu.bin → dovi.ParseSummary
//
// The media file is only ever read. The one file written is the RPU file in
// scratchDir, and it is removed on every exit path. When ctx is cancelled, or
// either end of the pipe fails, both processes are killed. A non-zero exit of
// either end is an error even if an RPU file was produced. Child processes run
// at the lowest CPU priority the OS offers.
func (s *Set) AnalyseDV(ctx context.Context, mediaPath, scratchDir string) (dovi.Summary, error) {
	var none dovi.Summary
	if s == nil || s.FFmpegPath == "" {
		return none, fmt.Errorf("%s: %w", FFmpeg, ErrToolMissing)
	}
	if s.DoviToolPath == "" {
		return none, fmt.Errorf("%s: %w", DoviTool, ErrToolMissing)
	}
	media, err := filepath.Abs(mediaPath)
	if err != nil {
		return none, fmt.Errorf("media file: %w", err)
	}
	if err := regularFile(media); err != nil {
		return none, err
	}
	scratch, err := filepath.Abs(scratchDir)
	if err != nil {
		return none, fmt.Errorf("scratch directory: %w", err)
	}
	if fi, err := os.Stat(scratch); err != nil || !fi.IsDir() {
		return none, fmt.Errorf("scratch directory %s is not a directory", scratch)
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}

	name, err := randomName()
	if err != nil {
		return none, err
	}
	rpu := filepath.Join(scratch, name+".rpu.bin")
	defer os.Remove(rpu) // every exit path; a missing file is fine

	if err := s.extractRPU(ctx, media, rpu); err != nil {
		return none, err
	}
	if fi, err := os.Stat(rpu); err != nil || !fi.Mode().IsRegular() {
		return none, &ToolError{Tool: DoviTool, Err: errors.New("exited cleanly but wrote no metadata file")}
	}
	text, err := s.output(ctx, DoviTool, s.DoviToolPath, doviInfoSummaryArgs(rpu))
	if err != nil {
		return none, err
	}
	sum, err := dovi.ParseSummary(text)
	if err != nil {
		return none, fmt.Errorf("%s summary unreadable: %w", DoviTool, err)
	}
	return sum, nil
}

// extractRPU runs ffmpeg | dovi_tool extract-rpu, joined by an OS pipe.
func (s *Set) extractRPU(parent context.Context, media, rpu string) error {
	return s.hevcPipe(parent, "analysis", media, DoviTool, s.DoviToolPath, doviExtractRPUArgs(rpu))
}

// hevcPipe runs ffmpeg (first video stream of media, copied as Annex B) into
// a second tool (tool names it, toolPath runs it: dovi_tool or
// hdr10plus_tool) with dvArgs, joined by an OS pipe. job names the work in
// the cancellation error.
func (s *Set) hevcPipe(parent context.Context, job, media, tool, toolPath string, dvArgs []string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	ffErr, dvErr := newTail(), newTail()

	ff := exec.CommandContext(ctx, s.FFmpegPath, ffmpegExtractHEVCArgs(media)...)
	ff.Stdout = pw
	ff.Stderr = ffErr
	ff.WaitDelay = waitDelay

	dv := exec.CommandContext(ctx, toolPath, dvArgs...)
	dv.Stdin = pr
	dv.Stderr = dvErr
	dv.WaitDelay = waitDelay

	if err := startLowPriority(ff); err != nil {
		pr.Close()
		pw.Close()
		return &ToolError{Tool: FFmpeg, Err: err}
	}
	if err := startLowPriority(dv); err != nil {
		pr.Close()
		pw.Close()
		cancel()
		_ = ff.Wait()
		return &ToolError{Tool: tool, Err: err}
	}
	// The children hold their own copies; closing ours lets each end see
	// EOF / a broken pipe when the other one exits.
	pr.Close()
	pw.Close()

	done := make(chan pipeResult, 2)
	wait := func(tool string, c *exec.Cmd, tail *tailBuffer) {
		err := c.Wait()
		if err != nil {
			cancel() // one end failed: kill the other one too
		}
		done <- pipeResult{tool, err, tail}
	}
	go wait(FFmpeg, ff, ffErr)
	go wait(tool, dv, dvErr)

	results := map[string]pipeResult{}
	for range 2 {
		r := <-done
		results[r.tool] = r
	}
	if err := parent.Err(); err != nil {
		return fmt.Errorf("%s cancelled: %w", job, err)
	}
	return pipeError(results[FFmpeg], results[tool], ff.ProcessState)
}

// pipeResult is how one end of the pipe ended.
type pipeResult struct {
	tool string
	err  error
	tail *tailBuffer
}

// pipeError orders the failures of ffmpeg | dovi_tool (or hdr10plus_tool;
// "dovi_tool" below stands for whichever reads the pipe) so that the cause comes
// first. The order in which the two Wait calls return says nothing: ffmpeg's
// long stderr can still be draining when dovi_tool, starved by ffmpeg's exit,
// has already been reaped. In a pipe an upstream failure explains a downstream
// one, so ffmpeg is the cause whenever it failed on its own; it did not when it
// was killed (our cancel, or SIGPIPE) or reported the broken pipe itself.
func pipeError(ff, dv pipeResult, ffState *os.ProcessState) error {
	toErr := func(r pipeResult) error {
		return &ToolError{Tool: r.tool, Err: r.err, Stderr: r.tail.String()}
	}
	switch {
	case ff.err == nil && dv.err == nil:
		return nil
	case dv.err == nil:
		return toErr(ff)
	case ff.err == nil:
		return toErr(dv)
	case ffmpegFailedOnItsOwn(ffState, ff.err, ff.tail.String()):
		return errors.Join(toErr(ff), toErr(dv))
	default:
		return errors.Join(toErr(dv), toErr(ff))
	}
}

// ffmpegFailedOnItsOwn reports whether a failed ffmpeg exited with its own
// error rather than because its reader went away.
func ffmpegFailedOnItsOwn(st *os.ProcessState, err error, stderr string) bool {
	if st == nil || !st.Exited() { // never started, or ended by a signal
		return false
	}
	// exec reports the context's error when our cancel (sent once dovi_tool
	// failed) reached ffmpeg, even if ffmpeg then exited with a status of
	// its own: it was stopped, it did not fail.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return !strings.Contains(stderr, "Broken pipe")
}

// output runs one tool and returns its stdout (bounded to 64 kB).
func (s *Set) output(ctx context.Context, tool, path string, args []string) (string, error) {
	return s.outputLimit(ctx, tool, path, args, 64<<10)
}

// outputLimit is output with a caller-chosen bound on stdout.
func (s *Set) outputLimit(ctx context.Context, tool, path string, args []string, limit int) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	var stdout bytes.Buffer
	stderr := newTail()
	cmd.Stdout = &limitWriter{w: &stdout, n: limit}
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	if err := startLowPriority(cmd); err != nil {
		return "", &ToolError{Tool: tool, Err: err}
	}
	if err := cmd.Wait(); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return "", fmt.Errorf("analysis cancelled: %w", cerr)
		}
		return "", &ToolError{Tool: tool, Err: err, Stderr: stderr.String()}
	}
	return stdout.String(), nil
}

func randomName() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "dpd-" + hex.EncodeToString(b[:]), nil
}
