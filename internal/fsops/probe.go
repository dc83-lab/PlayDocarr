package fsops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Capabilities is the result of probing one directory.
type Capabilities struct {
	Dir           string `json:"dir"`
	Exchange      bool   `json:"exchange"`
	MoveNoReplace bool   `json:"move_no_replace"`
	LinkNoReplace bool   `json:"link_no_replace"`
	// ExchangeDpd: an exchange between a file in a folder and one in that
	// folder's `.dpd/` subfolder worked. Informational since decision
	// 2026-12-18 (O8): every replace preset exchanges within the film's own
	// folder, so it decides nothing; it stays in the probe output for issue
	// reports.
	ExchangeDpd      bool   `json:"exchange_dpd"`
	ExchangeError    string `json:"exchange_error,omitempty"`
	MoveError        string `json:"move_error,omitempty"`
	LinkError        string `json:"link_error,omitempty"`
	ExchangeDpdError string `json:"exchange_dpd_error,omitempty"`
	// FSType names the filesystem behind Dir where the platform says (statfs
	// on Linux). Informational only: nothing is ever decided by filesystem
	// name, only by the trials above (roadmap 2026-11-21, item 2).
	FSType          string `json:"fs_type,omitempty"`
	LeftoverWarning string `json:"leftover_warning,omitempty"`
	// Member: whether files here could be replaced on the disk that holds
	// them. Only on a mergerfs pool that refused the exchange; nil elsewhere.
	Member *MemberProbe `json:"member,omitempty"`
}

// ReplaceAllowed says whether the filesystem allows in-place replacement as
// internal/swap performs it: an atomic exchange in the same folder, then
// parking the displaced original under its retention name. swap.park parks
// with MoveNoReplace and falls back to LinkNoReplace where the flagged rename
// is refused, so either no-overwrite publish is enough for that second step;
// the exchange itself has no fallback. (This used to demand MoveNoReplace,
// which disagreed with swap.park on filesystems that link but refuse the
// flag.) Whether replace may be offered at all also depends on the replace
// gate, which this package does not know.
func (c Capabilities) ReplaceAllowed() bool { return c.Exchange && c.KeepBothAllowed() }

// ReplaceViaMember says whether a replace is possible only on the member disks
// of the mergerfs pool behind Dir (decision 2026-12-18). Where the pool itself
// allows a replace, that ordinary one is used and this is false.
func (c Capabilities) ReplaceViaMember() bool {
	return !c.ReplaceAllowed() && c.Member != nil && c.Member.Qualified
}

// ReplaceKeepSeedingAllowed is ReplaceAllowed: the replace-keep-seeding preset
// exchanges in the film's own folder like every replace and holds the
// original under its hidden name there (decision 2026-12-18, O8; no `.dpd/`
// folder).
func (c Capabilities) ReplaceKeepSeedingAllowed() bool { return c.ReplaceAllowed() }

// KeepBothAllowed says whether a converted sibling can be published next to
// the original without any risk of overwriting a name.
func (c Capabilities) KeepBothAllowed() bool { return c.MoveNoReplace || c.LinkNoReplace }

// ProbePrefix starts the name of every scratch directory Probe creates.
const ProbePrefix = ".dpd-probe-"

// The names Probe creates inside its scratch directory, and nothing else. A
// scratch directory is removed only while it holds just these.
var (
	probeFiles    = map[string]bool{"a": true, "b": true, "c": true, "d": true, "e": true}
	probeSubdir   = ".dpd"
	probeSubFiles = map[string]bool{"f": true}
)

// Probe finds out, on scratch files inside dir, which atomic operations the
// filesystem behind dir really performs. It never touches an existing name:
// it works inside a fresh directory it creates and removes.
//
// A probe is needed per library root because the answer depends on the mount,
// not on the kernel: union and network filesystems routinely refuse the
// renameat2 flags that the disk underneath them supports.
func Probe(dir string) (c Capabilities, err error) {
	c = Capabilities{Dir: dir, FSType: fsType(dir)}
	scratch, err := os.MkdirTemp(dir, ProbePrefix)
	if err != nil {
		return c, fmt.Errorf("probe: cannot create scratch directory: %w", err)
	}
	defer func() {
		// Only names this function created are removed; anything else in the
		// scratch directory keeps it in place, and the result says so.
		if rerr := removeProbeDir(scratch); rerr != nil {
			c.LeftoverWarning = "scratch directory not removed: " + scratch + ": " + rerr.Error()
		}
	}()
	a, b := filepath.Join(scratch, "a"), filepath.Join(scratch, "b")
	if err := os.WriteFile(a, []byte("AAAA"), 0o600); err != nil {
		return c, err
	}
	if err := os.WriteFile(b, []byte("BBBB"), 0o600); err != nil {
		return c, err
	}

	exchangeErr := Exchange(a, b)
	if exchangeErr != nil {
		c.ExchangeError = exchangeErr.Error()
	} else if readString(a) == "BBBB" && readString(b) == "AAAA" {
		c.Exchange = true
		_ = Exchange(a, b) // put the contents back for the checks below
	} else {
		c.ExchangeError = "exchange returned success but the contents did not swap"
	}

	// MoveNoReplace must refuse an existing target and leave both files alone...
	err = MoveNoReplace(a, b)
	refused := errors.Is(err, ErrExists) && readString(a) == "AAAA" && readString(b) == "BBBB"
	// ...and must succeed onto a free name.
	free := filepath.Join(scratch, "c")
	err2 := MoveNoReplace(a, free)
	switch {
	case refused && err2 == nil && readString(free) == "AAAA":
		c.MoveNoReplace = true
		a = free
	case !refused:
		c.MoveError = fmt.Sprintf("existing target not refused cleanly: %v", err)
	default:
		c.MoveError = fmt.Sprintf("move to a free name failed: %v", err2)
	}

	err = LinkNoReplace(a, b)
	refused = errors.Is(err, ErrExists) && readString(b) == "BBBB"
	free = filepath.Join(scratch, "d")
	err2 = LinkNoReplace(a, free)
	switch {
	case refused && err2 == nil && readString(free) == "AAAA":
		c.LinkNoReplace = true
	case !refused:
		c.LinkError = fmt.Sprintf("existing target not refused cleanly: %v", err)
	default:
		c.LinkError = fmt.Sprintf("link to a free name failed: %v", err2)
	}

	c.ExchangeDpd, c.ExchangeDpdError = probeDpdExchange(scratch)
	if exchangeErr != nil {
		c.Member = probeMembers(dir, exchangeErr)
	}
	return c, nil
}

// probeDpdExchange tries an exchange between scratch/e and scratch/.dpd/f.
func probeDpdExchange(scratch string) (bool, string) {
	sub := filepath.Join(scratch, probeSubdir)
	if err := os.Mkdir(sub, 0o700); err != nil {
		return false, "cannot create the .dpd folder: " + err.Error()
	}
	e, f := filepath.Join(scratch, "e"), filepath.Join(sub, "f")
	if err := os.WriteFile(e, []byte("EEEE"), 0o600); err != nil {
		return false, err.Error()
	}
	if err := os.WriteFile(f, []byte("FFFF"), 0o600); err != nil {
		return false, err.Error()
	}
	if err := Exchange(e, f); err != nil {
		return false, err.Error()
	}
	if readString(e) != "FFFF" || readString(f) != "EEEE" {
		return false, "exchange returned success but the contents did not swap"
	}
	return true, ""
}

// removeProbeDir removes a probe scratch directory, but only when every name
// in it is one Probe creates and each is a plain file (or the .dpd folder
// holding only its plain file). Anything else leaves the whole directory in
// place and is reported. These are the doctor's own scratch names, never a
// library file and never something another program put there.
func removeProbeDir(dir string) error {
	top, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var files []string
	hasSub := false
	for _, e := range top {
		p := filepath.Join(dir, e.Name())
		switch {
		case e.Name() == probeSubdir && e.Type().IsDir():
			inner, err := os.ReadDir(p)
			if err != nil {
				return err
			}
			for _, ie := range inner {
				if !probeSubFiles[ie.Name()] || !ie.Type().IsRegular() {
					return fmt.Errorf("unexpected entry %s", filepath.Join(probeSubdir, ie.Name()))
				}
				files = append(files, filepath.Join(p, ie.Name()))
			}
			hasSub = true
		case probeFiles[e.Name()] && e.Type().IsRegular():
			files = append(files, p)
		default:
			return fmt.Errorf("unexpected entry %s", e.Name())
		}
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	if hasSub {
		if err := os.Remove(filepath.Join(dir, probeSubdir)); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}

// Leftover is one probe scratch directory found in a library root.
type Leftover struct {
	Path    string `json:"path"`
	Removed bool   `json:"removed"`
	Reason  string `json:"reason,omitempty"` // why it was left in place
}

// CleanProbeLeftovers removes the probe scratch directories an interrupted
// probe left directly in root. A directory is removed only while it holds
// nothing but the names Probe creates; one changed within minAge is left
// alone, as a probe may be running in it. Every directory found is returned,
// removed or not, for the caller to log.
func CleanProbeLeftovers(root string, minAge time.Duration, now time.Time) ([]Leftover, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []Leftover
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ProbePrefix) || !e.Type().IsDir() {
			continue
		}
		l := Leftover{Path: filepath.Join(root, e.Name())}
		fi, err := e.Info()
		switch {
		case err != nil:
			l.Reason = err.Error()
		case now.Sub(fi.ModTime()) < minAge:
			l.Reason = "changed moments ago; a probe may be running in it"
		default:
			if err := removeProbeDir(l.Path); err != nil {
				l.Reason = "left in place, it holds more than probe files: " + err.Error()
			} else {
				l.Removed = true
			}
		}
		out = append(out, l)
	}
	return out, nil
}
