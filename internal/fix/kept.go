package fix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"syscall"

	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// A conversion whose attempt stops after its convert finished (playback
// starts, the work window closes, the service stops) keeps what it made for
// the next attempt of the same fix: the converted stream and, when that read
// finished too, the original's timeline and digest. They live only in the
// fix's own folder on the scratch disk (KeptDir), never beside the original,
// with a manifest written last. The next attempt reuses them only while every
// field of the manifest still matches (the original's path, device, inode,
// size, mtime and ctime, the recipe and its revision, every tool's version) and the stream's
// SHA-256 is still the one recorded; anything else discards them and starts
// over. The copy made from them is verified in full, like any copy.
//
// Run removes the folder whenever an attempt ends other than stopped: the
// copy was published, it failed, or it was refused. The fix queue removes it
// when the fix ends for good (failed, cancelled, refused or done) and sweeps
// the folders of fixes that are no longer queued at every start.

// KeptDirPrefix starts the name of every fix's kept folder in the scratch
// root; the rest is the fix's id (Job.Keep).
const KeptDirPrefix = "dpd-kept-"

// KeptDir is the folder a fix keeps its finished conversion in between
// attempts: key names the fix (not the attempt), so every attempt of it finds
// the same folder.
func KeptDir(scratchRoot, key string) (string, error) {
	if !ValidJobID(key) {
		return "", fmt.Errorf("fix id %q: %w", key, ErrBadName)
	}
	return filepath.Join(scratchRoot, KeptDirPrefix+key), nil
}

// KeptBytes is what the kept folder of the fix key holds now, 0 with none. The
// fix's next attempt reuses or removes it, so it is not in that attempt's way.
func KeptBytes(scratchRoot, key string) int64 {
	dir, err := KeptDir(scratchRoot, key)
	if err != nil || scratchRoot == "" {
		return 0
	}
	if _, err := os.Lstat(dir); err != nil {
		return 0
	}
	return treeBytes(dir)
}

const (
	keptStreamName   = "video.hevc"
	keptManifestName = "manifest.json"
	keptFormat       = 1
	// keptManifestMax bounds the manifest read back: its timeline is about
	// 20 bytes a picture, so this covers a day of 60 frames a second.
	keptManifestMax = 256 << 20
)

// originalStamp is the original as one stat read it.
type originalStamp struct {
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
	Size       int64  `json:"size"`
	MTimeNanos int64  `json:"mtime_ns"`
	CTimeNanos int64  `json:"ctime_ns"`
}

// errNoStamp: this platform gives no change time, so nothing is kept.
var errNoStamp = errors.New("fix: no file change time on this platform")

func stampOf(path string) (originalStamp, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return originalStamp{}, err
	}
	return stampOfInfo(fi)
}

func stampOfInfo(fi os.FileInfo) (originalStamp, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return originalStamp{}, errNoStamp
	}
	ct, ok := changeTime(st)
	if !ok {
		return originalStamp{}, errNoStamp
	}
	return originalStamp{Device: uint64(st.Dev), Inode: uint64(st.Ino), Size: fi.Size(), //nolint:unconvert // field types differ per OS
		MTimeNanos: fi.ModTime().UnixNano(), CTimeNanos: ct}, nil
}

// keptManifest is what the kept folder says about its stream.
type keptManifest struct {
	Format   int           `json:"format"`
	Original string        `json:"original"`
	Stamp    originalStamp `json:"stamp"`
	Recipe   Recipe        `json:"recipe"`
	// RecipeRevision is raised whenever what the recipe writes changes
	// (its primitives' arguments live in this binary, not in a tool's
	// version), so a stream an older recipe wrote is never reused.
	RecipeRevision int               `json:"recipe_revision"`
	Tools          map[string]string `json:"tools"`
	StreamSHA256   string            `json:"stream_sha256"`
	StreamSize     int64             `json:"stream_size"`
	// Timeline and Digest are the original's, from a read that finished;
	// both nil when the attempt stopped before it did.
	Timeline *verify.Timeline `json:"timeline,omitempty"`
	Digest   *hevc.Digest     `json:"digest,omitempty"`
}

// keeper is one attempt's side of the kept folder.
type keeper struct {
	dir   string
	start keptManifest  // this attempt's original, recipe and tools; no stream yet
	reuse *keptManifest // an earlier attempt's outputs, checked: this attempt uses them

	// Set by the attempt as it goes.
	converted string // the stream this attempt converted (in its scratch folder)
	hashed    chan hashResult
	cancel    context.CancelFunc
	tl        *verify.Timeline
	digest    *hevc.Digest
}

type hashResult struct {
	sum  string
	size int64
	err  error
}

// openKeeper reads what an earlier attempt of this fix kept and decides
// whether this attempt reuses it (k.reuse) or discards it. It returns a nil
// keeper, and discards any kept folder, when nothing can be kept on this
// platform or the tools' versions cannot be read. An error is returned only
// when ctx ended (the kept folder stays for the next attempt) or the folder
// cannot be removed.
func openKeeper(ctx context.Context, tb Toolbox, m *meter, j Job) (*keeper, error) {
	dir, err := KeptDir(j.ScratchRoot, j.Keep)
	if err != nil {
		return nil, err
	}
	discard := func() error {
		if err := os.RemoveAll(dir); err != nil { // the fix's own folder, never a library path
			return fmt.Errorf("fix: removing the kept conversion: %w", err)
		}
		return nil
	}
	stamp, err := stampOf(j.Original)
	if err != nil {
		return nil, discard()
	}
	versions, err := tb.ToolVersions(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, discard()
	}
	k := &keeper{dir: dir, start: keptManifest{Format: keptFormat, Original: j.Original, Stamp: stamp, Recipe: j.Recipe,
		RecipeRevision: RecipeRevision(j.Recipe), Tools: versions}}
	prev, ok := readKeptManifest(dir)
	if !ok || !k.matches(prev) {
		return k, discard()
	}
	m.begin(StageReuse)
	m.watchKept(dir)
	sum, size, err := hashFile(ctx, filepath.Join(dir, keptStreamName))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return k, discard()
	}
	if sum != prev.StreamSHA256 || size != prev.StreamSize {
		return k, discard()
	}
	k.reuse = prev
	return k, nil
}

// matches: prev was kept from the same original, by the same recipe, with
// the same tools as this attempt starts with, and is complete.
func (k *keeper) matches(prev *keptManifest) bool {
	s := k.start
	return prev.Format == keptFormat && prev.Original == s.Original && prev.Stamp == s.Stamp && prev.Recipe == s.Recipe &&
		prev.RecipeRevision > 0 && prev.RecipeRevision == s.RecipeRevision &&
		maps.Equal(prev.Tools, s.Tools) && len(prev.StreamSHA256) == sha256.Size*2 && prev.StreamSize > 0 &&
		(prev.Timeline == nil) == (prev.Digest == nil)
}

func readKeptManifest(dir string) (*keptManifest, bool) {
	f, err := os.Open(filepath.Join(dir, keptManifestName))
	if err != nil {
		return nil, false
	}
	defer f.Close()
	var m keptManifest
	dec := json.NewDecoder(io.LimitReader(f, keptManifestMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, false
	}
	return &m, true
}

// keptBytes is what the reused outputs take on the scratch disk now: the
// space check counts them as the job's own.
func (k *keeper) keptBytes() int64 {
	if k == nil || k.reuse == nil {
		return 0
	}
	return treeBytes(k.dir)
}

// stream is the kept stream this attempt reuses, "" when it converts.
func (k *keeper) stream() string {
	if k == nil || k.reuse == nil {
		return ""
	}
	return filepath.Join(k.dir, keptStreamName)
}

// read is the kept timeline and digest of the original, when the attempt
// that kept them finished that read.
func (k *keeper) read() (verify.Timeline, hevc.Digest, bool) {
	if k == nil || k.reuse == nil || k.reuse.Timeline == nil {
		return verify.Timeline{}, hevc.Digest{}, false
	}
	return *k.reuse.Timeline, *k.reuse.Digest, true
}

// convertedTo starts hashing the stream this attempt just converted, while
// the attempt goes on (the original's read takes longer): only a stop needs
// the sum, and a stop before it is ready keeps nothing.
func (k *keeper) convertedTo(ctx context.Context, path string) {
	if k == nil {
		return
	}
	hctx, cancel := context.WithCancel(ctx)
	k.converted, k.cancel, k.hashed = path, cancel, make(chan hashResult, 1)
	go func() {
		sum, size, err := hashConverted(hctx, path)
		k.hashed <- hashResult{sum, size, err}
	}()
}

// hashConverted sums a stream an attempt just converted; tests wrap it to
// stop an attempt at a known point of it.
var hashConverted = hashFile

// readDone records the original's timeline and digest, from a read that
// finished.
func (k *keeper) readDone(tl verify.Timeline, d hevc.Digest) {
	if k == nil {
		return
	}
	k.tl, k.digest = &tl, &d
}

// end runs once the attempt is over, before its scratch folder is removed.
// An attempt that stopped (ctx ended, err set, nothing journaled) keeps its
// outputs; any other end discards them. Keeping is best effort: whatever
// fails leaves nothing kept, and the next attempt starts over.
func (k *keeper) end(ctx context.Context, err error) {
	if k == nil {
		return
	}
	var hash hashResult
	if k.hashed != nil {
		// A stopped attempt's sum is ready, or was stopped with the attempt;
		// any other end does not need it.
		k.cancel()
		hash = <-k.hashed
	}
	var kept *KeptError
	stopped := err != nil && ctx.Err() != nil && !errors.As(err, &kept)
	if !stopped || !k.keep(hash) {
		os.RemoveAll(k.dir) // the fix's own folder, never a library path
	}
}

// keep writes the kept folder of a stopped attempt and reports whether it
// holds a complete manifest.
func (k *keeper) keep(hash hashResult) bool {
	if now, err := stampOf(k.start.Original); err != nil || now != k.start.Stamp {
		return false // the original changed under the attempt
	}
	m := k.start
	switch {
	case k.reuse != nil:
		m.StreamSHA256, m.StreamSize = k.reuse.StreamSHA256, k.reuse.StreamSize
		m.Timeline, m.Digest = k.reuse.Timeline, k.reuse.Digest
	case k.converted != "" && hash.err == nil:
		os.RemoveAll(k.dir) // a folder no manifest vouches for
		if err := os.Mkdir(k.dir, 0o700); err != nil {
			return false
		}
		if err := os.Rename(k.converted, filepath.Join(k.dir, keptStreamName)); err != nil {
			return false
		}
		m.StreamSHA256, m.StreamSize = hash.sum, hash.size
	default:
		return false // stopped before the convert finished, or before its sum was ready
	}
	if m.Timeline == nil && k.tl != nil {
		m.Timeline, m.Digest = k.tl, k.digest
	}
	return writeKeptManifest(k.dir, m) == nil
}

// writeKeptManifest writes the manifest under a temporary name and renames
// it into place, so a stop half way leaves no manifest rather than half of
// one.
func writeKeptManifest(dir string, m keptManifest) error {
	tmp := filepath.Join(dir, keptManifestName+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(f).Encode(m); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, keptManifestName))
}

// hashFile is the SHA-256 and size of the regular file at path, read to its
// end; ctx ending stops it with ctx's error.
func hashFile(ctx context.Context, path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !fi.Mode().IsRegular() {
		return "", 0, fmt.Errorf("fix: %s is not a regular file", path)
	}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		r, err := f.Read(buf)
		h.Write(buf[:r])
		n += int64(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", 0, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
