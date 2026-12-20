package fix

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// StageTime is how long one stage of an attempt took.
type StageTime struct {
	Name    string  `json:"name"`
	Seconds float64 `json:"seconds"`
}

// The stages Run reports, in the order an attempt passes them. A conversion
// passes convert, read, mux, verify, hash, publish (an attempt that finds what
// an earlier one kept passes reuse first, then convert or read only for what
// it could not reuse); a remux read, remux, verify, hash, publish; an added
// track read, add_audio, verify, hash, publish; an SRT sidecar read, srt,
// verify, hash, publish. An attempt that ends early reports the stages it
// reached.
const (
	StageReuse    = "reuse"     // the conversion an earlier attempt kept is checked (its SHA-256 read) before it is used
	StageConvert  = "convert"   // the recipe's primitive rewrites the video stream into scratch
	StageRead     = "read"      // the original's timeline, digests and sample pictures
	StageMux      = "mux"       // mkvmerge writes the copy from the converted stream and the original
	StageRemux    = "remux"     // ffmpeg carries every stream into the new container
	StageAddAudio = "add_audio" // ffmpeg copies every stream and encodes the added track
	StageSRT      = "srt"       // ffmpeg converts the ASS/SSA track into the SRT sidecar
	StageVerify   = "verify"    // every check on the written copy
	StageHash     = "hash"      // one sequential read of the verified copy for its full SHA-256
	StagePublish  = "publish"   // the journaled placement of the verified copy
)

// sampleEvery is how often the meter reads the space an attempt uses while a
// tool runs; it also reads it at every stage boundary.
var sampleEvery = 10 * time.Second

// meter times an attempt's stages and keeps the most space it used: the job's
// scratch folder (every file under it, and the fix's kept folder when the
// attempt found one) and the partial beside the original.
// A background ticker samples both while a stage runs, so a tool that grows a
// file and shrinks it again is still seen at its largest within sampleEvery.
type meter struct {
	mu          sync.Mutex
	now         func() time.Time
	scratch     string // "" until the job has a scratch folder
	kept        string // "" unless the job found a kept conversion (KeptDir)
	partial     string // "" until the partial's name is known
	stages      []StageTime
	name        string
	since       time.Time
	peakScratch int64
	peakLibrary int64
	partialSize int64 // the partial's size at the run's latest own sample (never the ticker's)
	stop        chan struct{}
	done        chan struct{}
}

func startMeter() *meter {
	m := &meter{now: time.Now, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(m.done)
		t := time.NewTicker(sampleEvery)
		defer t.Stop()
		for {
			select {
			case <-m.stop:
				return
			case <-t.C:
				m.measure(false)
			}
		}
	}()
	return m
}

// watchKept names the fix's kept folder, which counts as scratch.
func (m *meter) watchKept(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kept = dir
}

// watch names the scratch folder and the partial the meter samples; an empty
// value leaves the current one.
func (m *meter) watch(scratch, partial string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if scratch != "" {
		m.scratch = scratch
	}
	if partial != "" {
		m.partial = partial
	}
}

// begin ends the running stage (if any) and starts the named one.
func (m *meter) begin(name string) {
	m.sample()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.endLocked()
	m.name, m.since = name, m.now()
}

func (m *meter) endLocked() {
	if m.name == "" {
		return
	}
	m.stages = append(m.stages, StageTime{Name: m.name, Seconds: max(0, m.now().Sub(m.since).Seconds())})
	m.name = ""
}

// finish ends the running stage, stops the ticker and puts what was measured
// into res. Call it once.
func (m *meter) finish(res *Result) {
	close(m.stop)
	<-m.done
	m.sample()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.endLocked()
	res.Stages = append([]StageTime(nil), m.stages...)
	res.PeakScratchBytes, res.PeakLibraryBytes = m.peakScratch, m.peakLibrary
}

// sample reads the sizes now and keeps the largest, and the partial's size as
// the copy's. Files that are not there (yet, or any more) count as nothing.
func (m *meter) sample() { m.measure(true) }

// measure is sample; the ticker passes keepSize false. Its reading may race a
// stage boundary (a tool truncating the partial, the run's own sample after
// the tool ended), so it only raises the peaks: a stale ticker reading never
// replaces the partial's size the run measured itself.
func (m *meter) measure(keepSize bool) {
	m.mu.Lock()
	scratch, kept, partial := m.scratch, m.kept, m.partial
	m.mu.Unlock()
	var s, p int64
	if scratch != "" {
		s = treeBytes(scratch)
	}
	if kept != "" {
		s += treeBytes(kept)
	}
	if partial != "" {
		if fi, err := os.Lstat(partial); err == nil && fi.Mode().IsRegular() {
			p = fi.Size()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.peakScratch, m.peakLibrary = max(m.peakScratch, s), max(m.peakLibrary, p)
	if keepSize && partial != "" {
		m.partialSize = p
	}
}

// copyBytes is the partial's size at the latest sample.
func (m *meter) copyBytes() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.partialSize
}

// treeBytes is the size of every regular file under dir; what cannot be read
// is skipped (a tool may remove its own file between the listing and the read).
func treeBytes(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}
