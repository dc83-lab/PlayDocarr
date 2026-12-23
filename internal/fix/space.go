package fix

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Measured on a 46 GB profile 7 film (docs/measurements/2026-11-20-p7-to-p81-
// on-a-spinning-disk.md): the intermediate stream is about 0.8 × the file,
// the finished copy about 0.9 ×, the peak 79 GB (1.72 ×) when both share a
// disk. The margins below round those up.
const (
	intermediateShare = 0.85 // of the original's size, on the scratch disk
	finalShare        = 1.0  // of the original's size, in the target folder
)

// ScratchShare and CopyShare are the two shares Check needs when scratch and
// the target are on two filesystems, for callers that estimate the same rule.
const (
	ScratchShare = intermediateShare
	CopyShare    = finalShare
)

// Space is what a job needs and what there is.
type Space struct {
	FileSize    int64   // the original
	SameFS      bool    // scratch and target folder are one filesystem
	ScratchFree int64   // bytes available to this process on scratch
	TargetFree  int64   // bytes available on the target filesystem
	Reserve     float64 // the user's setting, 1–10
	Floor       int64   // bytes that must stay free on the target filesystem

	// Learned is the largest peak space (scratch and beside the original
	// together, as a multiple of the original) of this server's recent
	// finished fixes of the same recipe, LearnedFixes how many it read; 0
	// when there are too few. It may only raise the reserve (see Factor).
	Learned      float64
	LearnedFixes int

	// Original is the original's size alone when FileSize is more (an added
	// track counted in); 0 means FileSize. Learned is a multiple of the
	// original, so the learned requirement is taken of this size.
	Original int64
}

// LearnedMargin is the headroom over the learned peak: a fix of the same
// recipe needs LearnedMargin × the largest peak its predecessors used.
const LearnedMargin = 1.1

// Factor is the reserve Check uses on one filesystem: the setting, or
// LearnedMargin × Learned where that is larger (at most the settings' upper
// bound), and a sentence saying which and why. A learned factor never lowers
// the reserve below the setting.
func (s Space) Factor() (float64, string) {
	if s.Learned > 0 && s.Learned*LearnedMargin > s.Reserve {
		f := min(s.Learned*LearnedMargin, maxReserve)
		return f, fmt.Sprintf("reserve %s × the file: %g × the largest peak (%s ×) of the last %d fixes of this kind on this server, above the %s × setting",
			factorText(f), LearnedMargin, factorText(s.Learned), s.LearnedFixes, factorText(s.Reserve))
	}
	why := fmt.Sprintf("reserve %s × the file, from the scratch reserve setting", factorText(s.Reserve))
	if s.Learned > 0 {
		why += fmt.Sprintf("; past fixes of this kind on this server peaked at %s ×", factorText(s.Learned))
	}
	return s.Reserve, why
}

// factorText rounds a factor up to two decimals for a sentence; the tiny
// allowance keeps float noise (1.1 × 2 = 2.2000000000000002) from showing
// as 2.21.
func factorText(f float64) string { return strconv.FormatFloat(math.Ceil(f*100-1e-6)/100, 'f', -1, 64) }

// ErrNoRoom means the job would not fit; its message says where and by how
// much, and on one filesystem which reserve factor it used and why.
type ErrNoRoom struct{ Where, Need, Free, Factor string }

func (e *ErrNoRoom) Error() string {
	msg := fmt.Sprintf("not enough free space on %s: needs %s, %s free", e.Where, e.Need, e.Free)
	if e.Factor != "" {
		msg += " (" + e.Factor + ")"
	}
	return msg
}

// Check says whether the job fits. On one filesystem it needs Factor × the
// file plus the floor; on two, the intermediate's share on scratch and the
// copy's share plus the floor on the target.
func (s Space) Check() error {
	size := float64(s.FileSize)
	// Reserve is a small factor (the settings allow 1–10); anything else,
	// NaN included, is refused before it reaches the arithmetic.
	// A learned peak is not NaN, infinite or negative either.
	if s.FileSize <= 0 || !(s.Reserve >= 1 && s.Reserve <= maxReserve) || s.Floor < 0 ||
		!(s.Learned >= 0 && s.Learned <= math.MaxFloat64) || s.LearnedFixes < 0 {
		return fmt.Errorf("fix: space check with size %d, reserve %g, learned %g, floor %d", s.FileSize, s.Reserve, s.Learned, s.Floor)
	}
	// Compared in float64 so a huge floor cannot wrap around int64.
	fits := func(free int64, need float64, floor int64) bool { return float64(free) >= need+float64(floor) }
	if s.SameFS {
		need, why := s.sharedNeed()
		if !fits(s.TargetFree, need, s.Floor) {
			return &ErrNoRoom{"the library disk (scratch is on it too)", gbf(need + float64(s.Floor)), gb(s.TargetFree), why}
		}
		return nil
	}
	if need := size * intermediateShare; !fits(s.ScratchFree, need, 0) {
		return &ErrNoRoom{"the scratch disk", gbf(need), gb(s.ScratchFree), ""}
	}
	if need := size * finalShare; !fits(s.TargetFree, need, s.Floor) {
		return &ErrNoRoom{"the library disk", gbf(need + float64(s.Floor)), gb(s.TargetFree), ""}
	}
	return nil
}

// sharedNeed is what the job needs above the floor when scratch and the
// target are one filesystem, and the sentence that explains it.
func (s Space) sharedNeed() (float64, string) {
	size := float64(s.FileSize)
	factor, why := s.Factor()
	need := size * factor
	if factor != s.Reserve {
		// The learned peak is a multiple of the original alone; the
		// setting still covers the whole job when that asks for more.
		orig := float64(s.Original)
		if orig <= 0 {
			orig = size
		}
		need = orig * factor
		if set := size * s.Reserve; set >= need {
			need = set
			why = fmt.Sprintf("reserve %s × the file, from the scratch reserve setting; past fixes of this kind on this server peaked at %s × the original",
				factorText(s.Reserve), factorText(s.Learned))
		} else if s.Original > 0 && s.Original < s.FileSize {
			why = strings.Replace(why, "× the file", "× the original", 1)
		}
	}
	return need, why
}

// Need is what Check asks for above the floor: on the target's filesystem and
// on a separate scratch filesystem (0 when they are one).
func (s Space) Need() (target, scratch int64) {
	if s.SameFS {
		need, _ := s.sharedNeed()
		return int64(math.Ceil(need)), 0
	}
	size := float64(s.FileSize)
	return int64(math.Ceil(size * finalShare)), int64(math.Ceil(size * intermediateShare))
}

// Disk is the filesystem that holds a path: its device number and the bytes
// an unprivileged process may still write there.
type Disk struct {
	Dev  uint64
	Free int64
}

// DiskOf reads the filesystem that holds path.
func DiskOf(path string) (Disk, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Disk{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return Disk{}, fmt.Errorf("fix: no device numbers on this platform")
	}
	free, err := FreeBytes(path)
	return Disk{Dev: uint64(st.Dev), Free: free}, err //nolint:unconvert
}

// maxReserve bounds Reserve; work.Settings validates the same range.
const maxReserve = 10

func gb(n int64) string    { return gb64(float64(n)) }
func gbf(n float64) string { return gb64(n) }
func gb64(n float64) string {
	return fmt.Sprintf("%.1f GB", n/1e9)
}

// FreeBytes is the space an unprivileged process may still write on the
// filesystem holding path.
func FreeBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, fmt.Errorf("free space of %s: %w", path, err)
	}
	return int64(st.Bavail) * int64(st.Bsize), nil //nolint:unconvert // field types differ per OS
}

// SameFilesystem reports whether two existing paths are on one device.
func SameFilesystem(a, b string) (bool, error) {
	sa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	sb, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	da, aok := sa.Sys().(*syscall.Stat_t)
	db, bok := sb.Sys().(*syscall.Stat_t)
	if !aok || !bok {
		return false, fmt.Errorf("fix: no device numbers on this platform")
	}
	return uint64(da.Dev) == uint64(db.Dev), nil //nolint:unconvert
}
