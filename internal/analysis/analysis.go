// Package analysis reads files before a fix: a Dolby Vision profile 7 file to
// tell a lossless conversion from a lossy one, a plain HDR10+ file to confirm
// it carries HDR10+ dynamic metadata to remove, a file in another container to
// confirm a remux to Matroska can carry every stream by copy, a Matroska file
// to confirm a compatible audio track can be added beside its streams, a file
// with an ASS/SSA subtitle track to find the one an SRT sidecar may be made from. It
// keeps a queue of files to read, runs one at a time while nobody is
// watching, and stores what it learned.
//
// Everything here is read-only towards the library: a media file is only
// handed to the analyser, which opens it for reading; the one directory this
// package writes into is the scratch directory, which is never allowed to lie
// inside a library root.
package analysis

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/lane"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/tools"
)

// State is where one file is in its analysis.
type State string

const (
	StateQueued  State = "queued"
	StateRunning State = "running"
	StateDone    State = "done"
	StateFailed  State = "failed"
	StateRefused State = "refused" // the file may not be read here (see Reason)
)

// Record is one file's analysis: the queue entry and, once done, its result.
// It is keyed by the media server's source id. Size and ModTime are what the
// file was when it was read; the result is valid only while they still hold.
type Record struct {
	SourceID   string    `json:"source_id"`
	ItemID     string    `json:"item_id,omitempty"`
	Title      string    `json:"title,omitempty"`
	ServerPath string    `json:"server_path,omitempty"` // as the media server reports it
	LocalPath  string    `json:"local_path,omitempty"`  // resolved on this machine
	Size       int64     `json:"size,omitempty"`
	ModTime    time.Time `json:"mod_time,omitzero"`
	State      State     `json:"state"`
	// Kind is the question the analysis answers: diagnose.AnalysisDVProfile7,
	// diagnose.AnalysisHDR10Plus, diagnose.AnalysisRemux,
	// diagnose.AnalysisAudio or diagnose.AnalysisSubtitle. A record stored
	// before kinds were kept has none and is a profile 7 analysis (see
	// KindOf).
	Kind    string        `json:"kind,omitempty"`
	Summary *dovi.Summary `json:"summary,omitempty"`
	// HDR10Plus is the number of HDR10+ dynamic metadata messages in the
	// first video stream, and SEIMessages the other prefix SEI messages
	// beside them (an HDR10+ analysis only).
	HDR10Plus   int64 `json:"hdr10plus_messages,omitempty"`
	SEIMessages int64 `json:"sei_messages,omitempty"`
	// RemuxRefusal (a remux analysis only) is why a remux to Matroska may not
	// start from this file; "" with state done means it can be remuxed and
	// proved. A refusal is still state done: the question was answered.
	RemuxRefusal string `json:"remux_refusal,omitempty"`
	// AudioRefusal (an audio analysis only) is why a compatible audio track
	// may not be added to this file; "" with state done means it can be
	// added and proved. A refusal is still state done: the question was
	// answered.
	AudioRefusal string `json:"audio_refusal,omitempty"`
	// SubtitleRefusal (a subtitle analysis only) is why an SRT sidecar may
	// not be made from this file; "" with state done means the file has an
	// eligible track (the SRT itself is checked cue by cue when it is made,
	// and may still be refused then). A refusal is still state done: the
	// question was answered.
	SubtitleRefusal string `json:"subtitle_refusal,omitempty"`
	// SubtitleTrack (a subtitle analysis only) is the track that was asked
	// about; nil = the one the file's own flags choose. The answer is about
	// that track alone.
	SubtitleTrack *diagnose.SubtitleTrack `json:"subtitle_track,omitempty"`
	Loss          string                  `json:"loss,omitempty"`   // dovi.LossNone / LossPicture / LossUnknown
	Reason        string                  `json:"reason,omitempty"` // why that loss class, or why refused
	Error         string                  `json:"error,omitempty"`
	QueuedAt      time.Time               `json:"queued_at,omitzero"`
	StartedAt     time.Time               `json:"started_at,omitzero"`
	FinishedAt    time.Time               `json:"finished_at,omitzero"`
	Seconds       float64                 `json:"seconds,omitempty"`
}

// Store keeps the records. It is implemented by the service's database.
type Store interface {
	Analysis(sourceID string) (Record, bool, error)
	SaveAnalysis(Record) error
	DeleteAnalysis(sourceID string) error
	// NextQueuedAnalysis returns the oldest queued record.
	NextQueuedAnalysis() (Record, bool, error)
	// RequeueRunningAnalyses puts records left running by a dead process back
	// in the queue.
	RequeueRunningAnalyses() (int, error)
	// ClearAnalysisQueue deletes every queued record; results stay.
	ClearAnalysisQueue() (int, error)
	Analyses() ([]Record, error)
}

// Analyser reads one media file (read-only) and returns the tool's summary of
// its Dolby Vision metadata; tools.Set.AnalyseDV in production.
type Analyser func(ctx context.Context, mediaPath, scratchDir string) (dovi.Summary, error)

// HDR10PlusReader reads the first video stream of one media file (read-only)
// and returns its digest with the HDR10+ messages counted;
// tools.Set.HDR10PlusDigest in production. It hashes with the same function
// (hevc.WithoutHDR10Plus) as the fix's tools.Set.VideoPacketsDigest
// (DigestPictureStream), through a different read.
type HDR10PlusReader func(ctx context.Context, mediaPath string) (hevc.Digest, error)

// RemuxReader probes one media file (read-only) and answers whether a remux
// to Matroska may start from it: "" when it may, otherwise why not. An error
// is a probe that failed. In production tools.Set.ProbeFile followed by
// fix.RemuxRefusal, the rule the fix itself checks.
type RemuxReader func(ctx context.Context, mediaPath string) (refusal string, err error)

// AudioReader probes one media file (read-only) and answers whether a
// compatible audio track may be added beside its streams: "" when it may,
// otherwise why not. An error is a probe that failed. In production
// tools.Set.ProbeFile followed by fix.AudioRefusal, the rule the fix itself
// checks.
type AudioReader func(ctx context.Context, mediaPath string) (refusal string, err error)

// SubtitleReader probes one media file (read-only) and answers whether an SRT
// sidecar may be made from its ASS/SSA track (track, or with nil the one the
// file's own flags choose): "" when it may, otherwise why not. An error is a
// probe that failed. In production tools.Set.ProbeFile followed by
// fix.SRTRefusal, the rule the fix itself checks.
type SubtitleReader func(ctx context.Context, mediaPath string, track *diagnose.SubtitleTrack) (refusal string, err error)

// KindOf is a record's kind, a record stored before kinds were kept being a
// profile 7 analysis.
func KindOf(r Record) string {
	if r.Kind == "" {
		return diagnose.AnalysisDVProfile7
	}
	return r.Kind
}

// Playing says what the media server is playing right now. An error means the
// server could not be asked, which the worker treats like playback.
type Playing func(ctx context.Context) ([]diagnose.Observation, error)

// Clock is the time source; tests replace it so that no test sleeps.
type Clock interface {
	Now() time.Time
	// After fires once d has passed; stop releases it early.
	After(d time.Duration) (c <-chan time.Time, stop func())
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) After(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// Reasons the worker is off. The API shows the code and the sentence.
const (
	OffDisabled = "disabled"
	OffNoTools  = "tools_missing"
	OffNoRoots  = "no_library_roots"
	OffScratch  = "scratch_unusable"
)

// OffReason is one reason the worker does not run.
type OffReason struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// Config is what New needs. Zero durations take the production defaults.
type Config struct {
	Store   Store
	Analyse Analyser
	// AnalyseHDR10Plus reads an HDR10+ file; nil refuses HDR10+ analyses.
	AnalyseHDR10Plus HDR10PlusReader
	// AnalyseRemux probes a file for the remux fix; nil refuses remux
	// analyses (the remux is switched off, or ffprobe is missing), also
	// those queued before a restart.
	AnalyseRemux RemuxReader
	// AnalyseAudio probes a file for the added audio track fix; nil refuses
	// audio analyses (ffprobe is missing), also those queued before a
	// restart.
	AnalyseAudio AudioReader
	// AnalyseSubtitle probes a file for the SRT sidecar fix; nil refuses
	// subtitle analyses (the sidecar is switched off, or ffprobe is
	// missing), also those queued before a restart.
	AnalyseSubtitle SubtitleReader
	Playing         Playing
	PathMap         libpath.PathMap
	Roots           []string
	Scratch         string // PLAYDOCARR_SCRATCH_DIR, default <data dir>/scratch

	Disabled   bool // PLAYDOCARR_ANALYSE=off
	ToolsReady bool // ffmpeg and dovi_tool were both found

	Clock      Clock
	CheckEvery time.Duration // how often to ask what is playing; default 30 s
	QuietTurns int           // quiet checks needed after playback; default 2
	Logf       func(format string, args ...any)
	// OnFinish, when set, is told about every analysis that ended as done
	// or failed (not one stopped, put back in the queue or refused). It runs
	// on the worker's goroutine and must not block; the notifier only queues.
	OnFinish func(Record)
	// Lane is shared with the fix worker: one file at a time across both
	// (spec §2.10). nil = this worker is alone.
	Lane *lane.Lane
}

// Defaults.
const (
	DefaultCheckEvery = 30 * time.Second
	DefaultQuietTurns = 2
	EnvAnalyse        = "PLAYDOCARR_ANALYSE"
	EnvScratchDir     = "PLAYDOCARR_SCRATCH_DIR"
)

// Target names one file to analyse, as the media server reports it.
type Target struct {
	SourceID   string
	ItemID     string
	Title      string
	ServerPath string
	// Kind is what to find out (diagnose.AnalysisKind of the file's result,
	// diagnose.AnalysisRemux, diagnose.AnalysisAudio or
	// diagnose.AnalysisSubtitle); "" is a profile 7 analysis.
	Kind string
	// SubtitleTrack is the track a subtitle analysis is about
	// (diagnose.FixTrack); nil = the one the file's own flags choose.
	SubtitleTrack *diagnose.SubtitleTrack
}

// Refused is a target that may not be read here.
type Refused struct {
	SourceID string `json:"source_id"`
	Title    string `json:"title,omitempty"`
	Code     string `json:"code"`
	Reason   string `json:"reason"`
}

// EnqueueResult counts what Enqueue did with each target.
type EnqueueResult struct {
	Queued          int       `json:"queued"`
	AlreadyQueued   int       `json:"already_queued"`
	AlreadyAnalysed int       `json:"already_analysed"`
	Refused         []Refused `json:"refused"`
}

// offReasons lists every reason the worker cannot run, in a fixed order.
func offReasons(cfg Config) []OffReason {
	var out []OffReason
	if cfg.Disabled {
		out = append(out, OffReason{OffDisabled, "file analysis is switched off (" + EnvAnalyse + "=off)"})
	}
	if !cfg.ToolsReady {
		out = append(out, OffReason{OffNoTools, "ffmpeg and dovi_tool must both be installed (" + tools.EnvFFmpeg + ", " + tools.EnvDoviTool + ")"})
	}
	if len(usableRoots(cfg.Roots)) == 0 {
		out = append(out, OffReason{OffNoRoots, "no library root is configured (PLAYDOCARR_LIBRARY_ROOTS)"})
	}
	return out
}

func usableRoots(roots []string) []string {
	var out []string
	for _, r := range roots {
		if r != "" && filepath.IsAbs(r) {
			out = append(out, filepath.Clean(r))
		}
	}
	return out
}

// PrepareScratch makes dir ready for the analyser: it refuses a directory
// inside a library root (checked before anything is created), creates dir with
// mode 0700 when missing, and removes this service's leftovers from an earlier
// run — only files matching tools.ScratchGlob, only directly in dir.
func PrepareScratch(dir string, roots []string) error {
	if dir == "" {
		return errors.New("no scratch directory is configured")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	real := resolveExisting(abs)
	for _, r := range usableRoots(roots) {
		rr := resolveExisting(r)
		if inside(abs, r) || inside(real, rr) || inside(abs, rr) || inside(real, r) {
			return fmt.Errorf("scratch directory %s is inside library root %s: nothing may be written there", abs, r)
		}
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return fmt.Errorf("scratch directory: %w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("scratch directory: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("scratch directory %s is not a directory", abs)
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return fmt.Errorf("scratch directory: %w", err)
	}
	for _, e := range entries {
		if ok, _ := filepath.Match(tools.ScratchGlob, e.Name()); !ok || !e.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(abs, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("scratch directory: removing a leftover: %w", err)
		}
	}
	return nil
}

// resolveExisting follows symlinks in the longest existing prefix of p and
// appends the rest unchanged, so a path that does not exist yet is judged by
// where it would be created.
func resolveExisting(p string) string {
	p = filepath.Clean(p)
	var rest []string
	for cur := p; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{real}, rest...)...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

// inside reports whether p is dir or lies below it.
func inside(p, dir string) bool {
	if p == dir {
		return true
	}
	if dir == string(filepath.Separator) {
		return strings.HasPrefix(p, dir)
	}
	return strings.HasPrefix(p, dir+string(filepath.Separator))
}

// Fresh reports whether a done record still describes the file on disk: same
// resolved path, same size, same modification time.
func Fresh(r Record, localPath string) bool {
	if r.State != StateDone || r.LocalPath == "" || r.LocalPath != localPath {
		return false
	}
	fi, err := os.Stat(localPath)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	return fi.Size() == r.Size && fi.ModTime().Equal(r.ModTime)
}
