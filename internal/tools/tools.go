// Package tools runs the media tools (ffmpeg, ffprobe, dovi_tool, mkvmerge,
// hdr10plus_tool) the doctor depends on.
// They are separate executables found at run time, never linked or vendored.
// Every invocation is a Go function in this package with a fixed argument list;
// nothing here takes a command string, an argument or an expression from data
// or from an API request, and no shell is ever involved.
package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Environment variables that name the executables. A bare name is looked up
// on PATH; a value with a slash is used as a path.
const (
	EnvFFmpeg   = "PLAYDOCARR_FFMPEG"
	EnvDoviTool = "PLAYDOCARR_DOVI_TOOL"
	EnvFFprobe  = "PLAYDOCARR_FFPROBE"
	EnvMKVMerge = "PLAYDOCARR_MKVMERGE"
	// EnvMKVPropEdit names mkvpropedit, from the same MKVToolNix release.
	EnvMKVPropEdit = "PLAYDOCARR_MKVPROPEDIT"
	// EnvHDR10PlusTool names hdr10plus_tool, which only the HDR10+ fix runs.
	EnvHDR10PlusTool = "PLAYDOCARR_HDR10PLUS_TOOL"
)

// Tool names as reported by the API.
const (
	FFmpeg      = "ffmpeg"
	DoviTool    = "dovi_tool"
	FFprobe     = "ffprobe"
	MKVMerge    = "mkvmerge"
	MKVPropEdit = "mkvpropedit"
	// HDR10PlusTool is optional: without it every other fix still runs.
	HDR10PlusTool = "hdr10plus_tool"
)

// Set holds the executables found at start-up. An empty path means the tool
// was not found; that is a state to report, never a crash.
type Set struct {
	FFmpegPath   string
	DoviToolPath string
	FFprobePath  string // reads a finished file back; verification needs it
	MKVMergePath string // writes the converted copy; only fixes need it
	// MKVPropEditPath corrects the copy's frame-duration header after the
	// mux; only fixes need it.
	MKVPropEditPath string
	// HDR10PlusToolPath removes HDR10+ metadata; only the HDR10+ fix needs
	// it, and it is optional (see HDR10PlusReady).
	HDR10PlusToolPath string
	// lookErr keeps why a tool was not found, by tool name.
	lookErr map[string]string
}

// Status is what the API reports about one tool.
type Status struct {
	Name    string `json:"name"`
	Found   bool   `json:"found"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Locate finds the tools named by the environment (getenv is os.Getenv in
// production, a map lookup in tests).
func Locate(getenv func(string) string) *Set {
	s := &Set{lookErr: map[string]string{}}
	s.FFmpegPath = s.look(FFmpeg, getenv(EnvFFmpeg))
	s.DoviToolPath = s.look(DoviTool, getenv(EnvDoviTool))
	s.FFprobePath = s.look(FFprobe, getenv(EnvFFprobe))
	s.MKVMergePath = s.look(MKVMerge, getenv(EnvMKVMerge))
	s.MKVPropEditPath = s.look(MKVPropEdit, getenv(EnvMKVPropEdit))
	s.HDR10PlusToolPath = s.look(HDR10PlusTool, getenv(EnvHDR10PlusTool))
	return s
}

func (s *Set) look(name, configured string) string {
	if configured == "" {
		configured = name
	}
	p, err := exec.LookPath(configured)
	if err != nil {
		s.lookErr[name] = fmt.Sprintf("%s not found (%s=%q)", name, envFor(name), configured)
		return ""
	}
	return p
}

func envFor(name string) string {
	switch name {
	case FFmpeg:
		return EnvFFmpeg
	case FFprobe:
		return EnvFFprobe
	case MKVMerge:
		return EnvMKVMerge
	case MKVPropEdit:
		return EnvMKVPropEdit
	case HDR10PlusTool:
		return EnvHDR10PlusTool
	}
	return EnvDoviTool
}

// Ready reports whether every tool the analysis needs was found.
func (s *Set) Ready() bool {
	return s != nil && s.FFmpegPath != "" && s.DoviToolPath != ""
}

// FixReady reports whether every tool a fix runs was found: the analysis
// tools, mkvmerge and mkvpropedit.
func (s *Set) FixReady() bool { return s.Ready() && s.MKVMergePath != "" && s.MKVPropEditPath != "" }

// HDR10PlusReady reports whether the HDR10+ → HDR10 fix can run: every fix
// tool and hdr10plus_tool. FixReady does not require hdr10plus_tool, so its
// absence disables this one fix and nothing else.
func (s *Set) HDR10PlusReady() bool { return s.FixReady() && s.HDR10PlusToolPath != "" }

// Available reports, per tool, whether it was found, its path and the first
// line of its version output. It never fails: a tool that cannot be run is
// reported with an error text.
func (s *Set) Available(ctx context.Context) []Status {
	out := []Status{
		s.status(ctx, FFmpeg, s.FFmpegPath, ffmpegVersionArgs()),
		s.status(ctx, DoviTool, s.DoviToolPath, doviToolVersionArgs()),
		s.status(ctx, FFprobe, s.FFprobePath, ffprobeVersionArgs()),
		s.status(ctx, MKVMerge, s.MKVMergePath, mkvmergeVersionArgs()),
		s.status(ctx, MKVPropEdit, s.MKVPropEditPath, mkvpropeditVersionArgs()),
		s.status(ctx, HDR10PlusTool, s.HDR10PlusToolPath, hdr10plusToolVersionArgs()),
	}
	return out
}

// ToolVersions is the version line of every tool that was found, by tool
// name, for a record that must notice a tool being upgraded or swapped (a
// fix's kept conversion). A tool that was found but whose version cannot be
// read is an error: an unknown version must never match a known one, nor
// another unknown one.
func (s *Set) ToolVersions(ctx context.Context) (map[string]string, error) {
	if s == nil {
		return nil, ErrToolMissing
	}
	out := map[string]string{}
	for _, st := range s.Available(ctx) {
		if !st.Found {
			continue
		}
		if st.Error != "" || st.Version == "" {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("the version of %s cannot be read: %s", st.Name, st.Error)
		}
		out[st.Name] = st.Version
	}
	return out, nil
}

func (s *Set) status(ctx context.Context, name, path string, args []string) Status {
	st := Status{Name: name, Path: path}
	if path == "" {
		st.Error = s.lookErr[name]
		if st.Error == "" {
			st.Error = name + " not found"
		}
		return st
	}
	st.Found = true
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = nil
	var stdout bytes.Buffer
	cmd.Stdout = &limitWriter{w: &stdout, n: 4096}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		st.Error = fmt.Sprintf("%s does not run: %v", name, err)
		return st
	}
	line, _, _ := strings.Cut(stdout.String(), "\n")
	st.Version = strings.TrimSpace(line)
	return st
}

// ToolError is a failed tool invocation: which tool, how it ended and the
// last lines it wrote to stderr (bounded to stderrLimit bytes).
type ToolError struct {
	Tool   string
	Err    error
	Stderr string
}

func (e *ToolError) Error() string {
	if e.Stderr == "" {
		return fmt.Sprintf("%s: %v", e.Tool, e.Err)
	}
	return fmt.Sprintf("%s: %v: %s", e.Tool, e.Err, e.Stderr)
}

func (e *ToolError) Unwrap() error { return e.Err }

// stderrLimit bounds the stderr text kept from one tool.
const stderrLimit = 2048

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	mu        sync.Mutex
	buf       []byte
	limit     int
	truncated bool
}

func newTail() *tailBuffer { return &tailBuffer{limit: stderrLimit} }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.limit; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
		t.truncated = true
	}
	return len(p), nil
}

// String returns the kept lines; when the start was cut off, the partial
// first line is dropped so only whole lines remain.
func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.buf
	if t.truncated {
		if i := bytes.IndexByte(b, '\n'); i >= 0 && i+1 < len(b) {
			b = b[i+1:]
		}
	}
	return strings.TrimSpace(string(b))
}

// limitWriter writes at most n bytes to w and silently drops the rest, so a
// chatty tool cannot grow memory without bound.
type limitWriter struct {
	w interface{ Write([]byte) (int, error) }
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		if _, err := l.w.Write(p[:k]); err != nil {
			return 0, err
		}
		l.n -= k
	}
	return len(p), nil
}

// regularFile refuses anything but an existing regular file (symlinks are
// followed: the target is what the tool will read).
func regularFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("media file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("media file: %s is not a regular file", path)
	}
	return nil
}
