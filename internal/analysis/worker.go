package analysis

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/words"
)

// RefuseKind: the analysis asked for is one this worker cannot do.
const RefuseKind = "analysis_kind_unavailable"

// remuxOff is why a remux analysis cannot run: no reader was wired, because
// the remux is switched off or ffprobe is missing.
const remuxOff = "remux analysis is off on this server: the remux to MKV is switched off (PLAYDOCARR_REMUX_FIX) or ffprobe is missing"

// audioOff is why an audio analysis cannot run: no reader was wired, because
// the added audio track is switched off or ffprobe is missing.
const audioOff = "audio analysis is off on this server: adding a compatible audio track is switched off (PLAYDOCARR_AUDIO_FIX) or ffprobe is missing"

// subtitleOff is why a subtitle analysis cannot run: no reader was wired,
// because the SRT sidecar is switched off or ffprobe is missing.
const subtitleOff = "subtitle analysis is off on this server: making SRT subtitles is switched off (PLAYDOCARR_SRT_FIX) or ffprobe is missing"

// Why the worker is waiting instead of reading.
const (
	WaitPlayback    = "playback"                 // someone is watching
	WaitUnreachable = "media_server_unreachable" // cannot tell, so assume someone is
	WaitQuiet       = "quiet_period"             // playback ended; waiting for it to stay ended
	WaitOtherWork   = "other_work"               // a fix holds the disk (or waits for it inside its window)
)

// LaneName is how the worker appears as the shared lane's holder.
const LaneName = "analysis"

// Running is the file being read now.
type Running struct {
	SourceID string    `json:"source_id"`
	Title    string    `json:"title,omitempty"`
	Since    time.Time `json:"since"`
}

// Waiting says why nothing is being read although files are queued.
type Waiting struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

// Status is the worker as the API shows it.
type Status struct {
	On      bool        `json:"on"`
	Off     []OffReason `json:"off_reasons,omitempty"`
	Running *Running    `json:"running,omitempty"`
	Waiting *Waiting    `json:"waiting,omitempty"`
}

// Worker reads one queued file at a time, only while nothing is playing.
type Worker struct {
	cfg   Config
	off   []OffReason
	clock Clock
	wake  chan struct{}

	// mu guards the fields below and serialises the queue changes that must
	// not interleave: claiming the next job, Enqueue and Stop.
	mu      sync.Mutex
	cur     *current
	waiting *Waiting

	// Only the Run goroutine touches these.
	quiet   int  // consecutive quiet checks
	sawBusy bool // playback was seen since the last start
}

type current struct {
	rec     Record
	cancel  context.CancelFunc
	dropped bool // Stop was asked for: forget this job instead of saving it
}

// New builds a worker. When the configuration keeps it off, Status says why
// and Run returns at once. When it is on, the scratch directory is prepared
// now; a scratch directory that cannot be used is one more reason to be off.
func New(cfg Config) *Worker {
	if cfg.Clock == nil {
		cfg.Clock = realClock{}
	}
	if cfg.CheckEvery <= 0 {
		cfg.CheckEvery = DefaultCheckEvery
	}
	if cfg.QuietTurns <= 0 {
		cfg.QuietTurns = DefaultQuietTurns
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	w := &Worker{cfg: cfg, clock: cfg.Clock, wake: make(chan struct{}, 1)}
	w.off = offReasons(cfg)
	if !cfg.Disabled {
		if err := PrepareScratch(cfg.Scratch, cfg.Roots); err != nil {
			w.off = append(w.off, OffReason{OffScratch, err.Error()})
		}
	}
	return w
}

// On reports whether the worker runs at all.
func (w *Worker) On() bool { return len(w.off) == 0 }

// Status reports whether the worker is on, what it reads and why it waits.
func (w *Worker) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	st := Status{On: w.On(), Off: append([]OffReason(nil), w.off...)}
	if w.cur != nil && !w.cur.rec.StartedAt.IsZero() {
		st.Running = &Running{SourceID: w.cur.rec.SourceID, Title: w.cur.rec.Title, Since: w.cur.rec.StartedAt}
	}
	if w.waiting != nil {
		v := *w.waiting
		st.Waiting = &v
	}
	return st
}

// Locate maps a media-server path to a readable local file under the roots.
func (w *Worker) Locate(serverPath string) (string, error) {
	return libpath.Resolve(w.cfg.PathMap.Map(serverPath), w.cfg.Roots)
}

// Enqueue queues every target that has no valid result and is not already
// queued. A target the path rules refuse is recorded as refused and counted
// with its reason. A changed file (size or modification time) is queued again.
func (w *Worker) Enqueue(targets []Target) (EnqueueResult, error) {
	res := EnqueueResult{Refused: []Refused{}}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, t := range targets {
		switch t.Kind {
		case "", diagnose.AnalysisDVProfile7:
		case diagnose.AnalysisHDR10Plus:
			if w.cfg.AnalyseHDR10Plus == nil {
				res.Refused = append(res.Refused, Refused{SourceID: t.SourceID, Title: t.Title, Code: RefuseKind,
					Reason: "HDR10+ analysis is off on this server: the HDR10+ to HDR10 fix is switched off or hdr10plus_tool is missing"})
				continue
			}
		case diagnose.AnalysisRemux:
			if w.cfg.AnalyseRemux == nil {
				res.Refused = append(res.Refused, Refused{SourceID: t.SourceID, Title: t.Title, Code: RefuseKind,
					Reason: remuxOff})
				continue
			}
		case diagnose.AnalysisAudio:
			if w.cfg.AnalyseAudio == nil {
				res.Refused = append(res.Refused, Refused{SourceID: t.SourceID, Title: t.Title, Code: RefuseKind,
					Reason: audioOff})
				continue
			}
		case diagnose.AnalysisSubtitle:
			if w.cfg.AnalyseSubtitle == nil {
				res.Refused = append(res.Refused, Refused{SourceID: t.SourceID, Title: t.Title, Code: RefuseKind,
					Reason: subtitleOff})
				continue
			}
		default:
			res.Refused = append(res.Refused, Refused{SourceID: t.SourceID, Title: t.Title, Code: RefuseKind,
				Reason: fmt.Sprintf("analysis kind %q is not known to this version", t.Kind)})
			continue
		}
		old, ok, err := w.cfg.Store.Analysis(t.SourceID)
		if err != nil {
			return res, err
		}
		if ok && (old.State == StateQueued || old.State == StateRunning) {
			res.AlreadyQueued++
			continue
		}
		now := w.clock.Now()
		rec := Record{SourceID: t.SourceID, ItemID: t.ItemID, Title: t.Title, ServerPath: t.ServerPath, Kind: t.Kind,
			SubtitleTrack: t.SubtitleTrack, QueuedAt: now}
		local, err := w.Locate(t.ServerPath)
		if err != nil {
			rf := Refused{SourceID: t.SourceID, Title: t.Title, Code: libpath.CodeNotFound, Reason: err.Error()}
			if r, isRefusal := libpath.AsRefusal(err); isRefusal {
				rf.Code, rf.Reason = r.Code, r.Reason
			}
			rec.State, rec.Reason, rec.FinishedAt = StateRefused, rf.Reason, now
			if err := w.cfg.Store.SaveAnalysis(rec); err != nil {
				return res, err
			}
			res.Refused = append(res.Refused, rf)
			continue
		}
		// Only a subtitle analysis is about a track; an answer of another kind
		// stays valid whatever track is named.
		if ok && Fresh(old, local) && KindOf(old) == KindOf(rec) &&
			(KindOf(rec) != diagnose.AnalysisSubtitle || diagnose.SameTrack(old.SubtitleTrack, rec.SubtitleTrack)) {
			res.AlreadyAnalysed++
			continue
		}
		rec.State, rec.LocalPath = StateQueued, local
		if err := w.cfg.Store.SaveAnalysis(rec); err != nil {
			return res, err
		}
		res.Queued++
	}
	if res.Queued > 0 {
		w.nudge()
	}
	return res, nil
}

// Result returns a file's analysis only while it is valid: done, and the file
// is still the one that was read.
func (w *Worker) Result(sourceID string) (Record, bool, error) {
	r, ok, err := w.cfg.Store.Analysis(sourceID)
	if err != nil || !ok || r.State != StateDone {
		return Record{}, false, err
	}
	local, err := w.Locate(r.ServerPath)
	if err != nil || !Fresh(r, local) {
		return Record{}, false, nil
	}
	return r, true, nil
}

// Records lists the queue (running first, then queued, oldest first) followed
// by the results, newest first.
func (w *Worker) Records() ([]Record, error) {
	return w.cfg.Store.Analyses()
}

// Stop empties the queue and cancels the file being read; finished results
// are kept. It returns how many queued files were dropped.
func (w *Worker) Stop() (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.cfg.Store.ClearAnalysisQueue()
	if w.cur != nil {
		w.cur.dropped = true
		w.cur.cancel()
	}
	return n, err
}

func (w *Worker) nudge() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run works the queue until ctx ends. It returns at once when the worker is
// off. A job left running by a process that died goes back to the queue first.
func (w *Worker) Run(ctx context.Context) error {
	if !w.On() {
		return nil
	}
	if n, err := w.cfg.Store.RequeueRunningAnalyses(); err != nil {
		return fmt.Errorf("analysis: %w", err)
	} else if n > 0 {
		w.cfg.Logf("analysis: %d interrupted file(s) queued again", n)
	}
	for ctx.Err() == nil {
		_, ok, err := w.cfg.Store.NextQueuedAnalysis()
		if err != nil {
			w.cfg.Logf("analysis: reading the queue: %v", err)
			if !w.sleep(ctx, w.cfg.CheckEvery) {
				return nil
			}
			continue
		}
		if !ok {
			w.setWaiting("")
			select {
			case <-ctx.Done():
				return nil
			case <-w.wake:
			}
			continue
		}
		if !w.mayStart(ctx) {
			if !w.sleep(ctx, w.cfg.CheckEvery) {
				return nil
			}
			continue
		}
		if !w.cfg.Lane.TryAcquire(LaneName, false) {
			w.setWaiting(WaitOtherWork)
			if !w.sleep(ctx, w.cfg.CheckEvery) {
				return nil
			}
			continue
		}
		w.runNext(ctx)
		w.cfg.Lane.Release(LaneName)
	}
	return nil
}

// busy asks what is playing. Anything playing, or no answer, is busy.
func (w *Worker) busy(ctx context.Context) (bool, string) {
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	obs, err := w.cfg.Playing(c)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			w.cfg.Logf("analysis: cannot ask the media server what is playing: %v", err)
		}
		return true, WaitUnreachable
	case len(obs) > 0:
		return true, WaitPlayback
	}
	return false, ""
}

// mayStart makes one check. Before the first start one quiet check is
// enough; once playback (or silence from the media server) was seen, the
// next start needs QuietTurns consecutive quiet checks.
func (w *Worker) mayStart(ctx context.Context) bool {
	if b, why := w.busy(ctx); b {
		w.quiet, w.sawBusy = 0, true
		w.setWaiting(why)
		return false
	}
	w.quiet++
	need := 1
	if w.sawBusy {
		need = w.cfg.QuietTurns
	}
	if w.quiet < need {
		w.setWaiting(WaitQuiet)
		return false
	}
	w.quiet, w.sawBusy = 0, false
	w.setWaiting("")
	return true
}

func (w *Worker) setWaiting(reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case reason == "":
		w.waiting = nil
	case w.waiting == nil || w.waiting.Reason != reason:
		w.waiting = &Waiting{Reason: reason, Since: w.clock.Now()}
	}
}

func (w *Worker) sleep(ctx context.Context, d time.Duration) bool {
	c, stop := w.clock.After(d)
	defer stop()
	select {
	case <-ctx.Done():
		return false
	case <-c:
		return true
	}
}

// claim takes the oldest queued job and makes it current, so that Stop can
// cancel it from the moment it leaves the queue.
func (w *Worker) claim(ctx context.Context) (*current, context.Context, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.NextQueuedAnalysis()
	if err != nil {
		w.cfg.Logf("analysis: reading the queue: %v", err)
		return nil, nil, false
	}
	if !ok {
		return nil, nil, false
	}
	jctx, cancel := context.WithCancel(ctx)
	w.cur = &current{rec: rec, cancel: cancel}
	return w.cur, jctx, true
}

// finish stores the job's outcome (or forgets it after Stop) and clears it.
// A stored done or failed outcome is then handed to Config.OnFinish.
func (w *Worker) finish(cur *current, rec Record) {
	w.mu.Lock()
	cur.cancel()
	var err error
	dropped := cur.dropped
	if dropped {
		err = w.cfg.Store.DeleteAnalysis(rec.SourceID)
	} else {
		err = w.cfg.Store.SaveAnalysis(rec)
	}
	if err != nil {
		w.cfg.Logf("analysis: saving the result for %s: %v", rec.SourceID, err)
	}
	w.cur = nil
	w.mu.Unlock()
	if !dropped && err == nil && w.cfg.OnFinish != nil && (rec.State == StateDone || rec.State == StateFailed) {
		w.cfg.OnFinish(rec)
	}
}

type outcome struct {
	sum    dovi.Summary
	digest *hevc.Digest // an HDR10+ analysis
	remux  *string      // a remux analysis: the refusal, "" = it can be remuxed
	audio  *string      // an audio analysis: the refusal, "" = a track can be added
	sub    *string      // a subtitle analysis: the refusal, "" = the file has an eligible track
	err    error
}

// runNext reads the oldest queued file. While it runs, what is playing is
// checked every CheckEvery; playback cancels the read and puts the file back
// at the head of the queue.
func (w *Worker) runNext(ctx context.Context) {
	cur, jctx, ok := w.claim(ctx)
	if !ok {
		return
	}
	rec := cur.rec
	rec.Error, rec.Reason, rec.Loss, rec.Summary = "", "", "", nil
	rec.HDR10Plus, rec.SEIMessages, rec.RemuxRefusal, rec.AudioRefusal, rec.SubtitleRefusal = 0, 0, "", "", ""
	rec.StartedAt, rec.FinishedAt, rec.Seconds = time.Time{}, time.Time{}, 0

	local, err := w.Locate(rec.ServerPath)
	if err != nil {
		rec.State, rec.Reason, rec.FinishedAt = StateRefused, err.Error(), w.clock.Now()
		w.finish(cur, rec)
		return
	}
	fi, err := os.Stat(local)
	if err != nil {
		rec.State, rec.Error, rec.FinishedAt = StateFailed, err.Error(), w.clock.Now()
		w.finish(cur, rec)
		return
	}
	rec.LocalPath, rec.Size, rec.ModTime = local, fi.Size(), fi.ModTime()
	rec.State, rec.StartedAt = StateRunning, w.clock.Now()
	w.mu.Lock()
	cur.rec = rec
	dropped := cur.dropped
	err = nil
	if !dropped {
		err = w.cfg.Store.SaveAnalysis(rec)
	}
	w.mu.Unlock()
	if err != nil {
		w.cfg.Logf("analysis: marking %s running: %v", rec.SourceID, err)
	}

	done := make(chan outcome, 1)
	go func() {
		switch KindOf(rec) {
		case diagnose.AnalysisRemux:
			if w.cfg.AnalyseRemux == nil {
				done <- outcome{err: errors.New(remuxOff)}
				return
			}
			refusal, err := w.cfg.AnalyseRemux(jctx, local)
			done <- outcome{remux: &refusal, err: err}
			return
		case diagnose.AnalysisAudio:
			if w.cfg.AnalyseAudio == nil {
				done <- outcome{err: errors.New(audioOff)}
				return
			}
			refusal, err := w.cfg.AnalyseAudio(jctx, local)
			done <- outcome{audio: &refusal, err: err}
			return
		case diagnose.AnalysisSubtitle:
			if w.cfg.AnalyseSubtitle == nil {
				done <- outcome{err: errors.New(subtitleOff)}
				return
			}
			refusal, err := w.cfg.AnalyseSubtitle(jctx, local, rec.SubtitleTrack)
			done <- outcome{sub: &refusal, err: err}
			return
		case diagnose.AnalysisHDR10Plus:
			if w.cfg.AnalyseHDR10Plus == nil {
				done <- outcome{err: errors.New("HDR10+ analysis is off on this server: the HDR10+ to HDR10 fix is switched off or hdr10plus_tool is missing")}
				return
			}
			d, err := w.cfg.AnalyseHDR10Plus(jctx, local)
			done <- outcome{digest: &d, err: err}
			return
		}
		s, err := w.cfg.Analyse(jctx, local, w.cfg.Scratch)
		done <- outcome{sum: s, err: err}
	}()

	requeue := func() {
		rec.State, rec.StartedAt = StateQueued, time.Time{}
		w.finish(cur, rec)
	}
	for {
		tick, stop := w.clock.After(w.cfg.CheckEvery)
		select {
		case o := <-done:
			stop()
			switch {
			case ctx.Err() != nil: // shutting down: read it again next time
				requeue()
			default:
				w.record(&rec, o)
				w.finish(cur, rec)
			}
			return
		case <-tick:
			if b, why := w.busy(ctx); b {
				w.quiet, w.sawBusy = 0, true
				w.setWaiting(why)
				cur.cancel()
				<-done
				w.cfg.Logf("analysis: %s stopped (%s); it will be read again when nothing plays", rec.SourceID, why)
				requeue()
				return
			}
		case <-ctx.Done():
			stop()
			cur.cancel()
			<-done
			requeue()
			return
		}
	}
}

// record turns the analyser's answer into the record's result.
func (w *Worker) record(rec *Record, o outcome) {
	now := w.clock.Now()
	rec.FinishedAt = now
	rec.Seconds = now.Sub(rec.StartedAt).Seconds()
	if o.err != nil {
		rec.State, rec.Error = StateFailed, o.err.Error()
		if errors.Is(o.err, context.Canceled) {
			rec.Error = "stopped"
		}
		return
	}
	if r := o.remux; r != nil {
		rec.RemuxRefusal, rec.State = *r, StateDone
		if *r == "" {
			rec.Reason = "the container and every stream can be carried into Matroska by copy"
		} else {
			rec.Reason = "a remux to Matroska may not start from this file: " + *r
		}
		return
	}
	if a := o.audio; a != nil {
		rec.AudioRefusal, rec.State = *a, StateDone
		if *a == "" {
			rec.Reason = "a compatible audio track can be added beside every stream of this file and proved"
		} else {
			rec.Reason = "a compatible audio track may not be added to this file: " + *a
		}
		return
	}
	if s := o.sub; s != nil {
		rec.SubtitleRefusal, rec.State = *s, StateDone
		if *s == "" {
			rec.Reason = "the file has an ASS/SSA track an SRT subtitle file may be made from; the SRT is checked cue by cue against it when it is made"
		} else {
			rec.Reason = "an SRT subtitle file may not be made from this file: " + *s
		}
		return
	}
	if d := o.digest; d != nil {
		rec.HDR10Plus, rec.SEIMessages, rec.State = d.HDR10Plus, d.SEIMessages, StateDone
		if d.HDR10Plus > 0 {
			rec.Reason = "the video stream carries " + words.Count(d.HDR10Plus, "HDR10+ dynamic metadata message", "") + "; a copy without them is HDR10"
		} else {
			rec.Reason = "the video stream carries no HDR10+ dynamic metadata; there is nothing to remove"
		}
		return
	}
	s := o.sum
	rec.Summary = &s
	rec.Loss, rec.Reason = s.P7ToP81Loss()
	rec.State = StateDone
}
