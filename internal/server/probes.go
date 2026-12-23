package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
)

// Root probes (roadmap 2026-11-21, item 2). Every library root is probed at
// start and whenever the probe endpoint is called; the latest result per
// root is kept as one JSON document in the settings table, like the
// placement settings, so no migration is needed. What a library may do is
// derived from the trials alone, never from the filesystem's name.

// replaceGateOpen: the replace acceptance test (A/A′/B on a real Linux
// filesystem in CI) has passed. Open since 1.1; were it shut, no replace preset
// could act, whatever the probe says (CONTRIBUTING.md). The fix queue reads the
// same value (placement.ReplaceGateOpen).
const replaceGateOpen = placement.ReplaceGateOpen

// gateShutForTests shuts the replace gate for this package's tests only, so
// that the shut gate stays proven as a way back: an unexported hook no env var,
// flag or setting reaches. Shipped code never sets it, so a release answers as
// replaceGateOpen says.
var gateShutForTests bool

// replaceEnabled is the gate every replace path reads.
func replaceEnabled() bool { return replaceGateOpen && !gateShutForTests }

// reasonGateClosed is shown for every replace preset while the gate is shut.
const reasonGateClosed = "replace gate not passed"

const settingProbePrefix = "probe.library:" // + the cleaned library root

// leftoverMinAge: a probe scratch directory changed more recently than this
// may belong to a probe running now and is left alone.
const leftoverMinAge = time.Minute

// RootProbe is the latest probe of one library root.
type RootProbe struct {
	ProbedAt     time.Time          `json:"probed_at"`
	Capabilities fsops.Capabilities `json:"capabilities"`
	// Error: the probe could not run at all (for example the root is
	// read-only). Every capability is then false: the library is report only.
	Error string `json:"error,omitempty"`
}

// strongestPolicy is what the filesystem alone allows; the replace gate is
// applied separately (allowed_presets).
func (p RootProbe) strongestPolicy() string {
	switch c := p.Capabilities; {
	case c.ReplaceAllowed():
		return "replace-possible"
	case c.ReplaceViaMember():
		return "replace-via-member-disk"
	case c.KeepBothAllowed():
		return "keep-both"
	}
	return "report-only"
}

// ProbeFunc probes one directory; fsops.Probe in production.
type ProbeFunc func(dir string) (fsops.Capabilities, error)

func (s *Server) probeFS(dir string) (fsops.Capabilities, error) {
	if s.cfg.ProbeFS != nil {
		return s.cfg.ProbeFS(dir)
	}
	return fsops.Probe(dir)
}

// configuredRoot returns the cleaned configured root equal to dir.
func (s *Server) configuredRoot(dir string) (string, bool) {
	d := filepath.Clean(dir)
	for _, r := range s.libraryRoots() {
		if r == d {
			return r, true
		}
	}
	return "", false
}

// probeLocked runs a fresh probe of root and keeps the result; s.probeMu is
// held. A result that cannot be saved is still kept for this run.
func (s *Server) probeLocked(root string) (RootProbe, error) {
	c, err := s.probeFS(root)
	c.Dir = root
	rec := RootProbe{ProbedAt: s.now().UTC().Truncate(time.Millisecond), Capabilities: c}
	if err != nil {
		rec.Error = err.Error()
	}
	if s.probes == nil {
		s.probes = map[string]RootProbe{}
	}
	s.probes[root] = rec
	return rec, s.saveDoc(settingProbePrefix+root, rec)
}

// ProbeRoot probes a configured library root now and stores the result.
func (s *Server) ProbeRoot(dir string) (RootProbe, error) {
	root, ok := s.configuredRoot(dir)
	if !ok {
		return RootProbe{}, fmt.Errorf("%s is not a configured library root", dir)
	}
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	return s.probeLocked(root)
}

// StoredProbe is the latest probe of a root: this run's, else the one saved
// by an earlier run; false when the root was never probed.
func (s *Server) StoredProbe(root string) (RootProbe, bool, error) {
	root = filepath.Clean(root)
	s.probeMu.Lock()
	rec, ok := s.probes[root]
	s.probeMu.Unlock()
	if ok {
		return rec, true, nil
	}
	ok, err := s.loadDoc(settingProbePrefix+root, &rec)
	return rec, ok, err
}

// RootCapabilities is what the fix engine asks before it places a file: the
// probe of this run, or — when this run has not probed the root yet — a probe
// run now (awaiting the start-up probe if it holds the lock). A result saved
// by an earlier run is never used for a decision: the mount may have changed.
func (s *Server) RootCapabilities(dir string) (fsops.Capabilities, error) {
	root, ok := s.configuredRoot(dir)
	if !ok {
		return fsops.Capabilities{}, fmt.Errorf("%s is not a configured library root", dir)
	}
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	if rec, ok := s.probes[root]; ok {
		return rec.Capabilities, nil
	}
	rec, _ := s.probeLocked(root) // a failed save does not change the answer
	return rec.Capabilities, nil
}

// ProbeRoots runs at start, in the background: it removes leftovers of
// interrupted probes (only directories holding nothing but probe files) and
// then probes every library root.
func (s *Server) ProbeRoots(logf func(string, ...any)) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	for _, root := range s.libraryRoots() {
		s.probeMu.Lock()
		left, err := fsops.CleanProbeLeftovers(root, leftoverMinAge, s.now())
		if err != nil {
			logf("probe %s: looking for leftovers: %v", root, err)
		}
		for _, l := range left {
			if l.Removed {
				logf("probe: removed a leftover probe directory %s", l.Path)
			} else {
				logf("probe: left %s in place: %s", l.Path, l.Reason)
			}
		}
		rec, err := s.probeLocked(root)
		s.probeMu.Unlock()
		if err != nil {
			logf("probe %s: result not saved: %v", root, err)
		}
		c := rec.Capabilities
		if rec.Error != "" {
			logf("probe %s: %s (report only)", root, rec.Error)
			continue
		}
		logf("probe %s: exchange %v, exchange into .dpd %v, move without replace %v, link without replace %v, filesystem %q: %s",
			root, c.Exchange, c.ExchangeDpd, c.MoveNoReplace, c.LinkNoReplace, c.FSType, rec.strongestPolicy())
		if c.LeftoverWarning != "" {
			logf("probe %s: %s", root, c.LeftoverWarning)
		}
		if m := c.Member; m != nil {
			if !m.Qualified {
				logf("probe %s: replace via member disk not possible: %s", root, m.Reason)
			}
			for _, b := range m.Branches {
				if b.Reason != "" {
					logf("probe %s: pool disk %s: %s", root, b.Path, b.Reason)
				}
				if b.LeftoverWarning != "" {
					logf("probe %s: pool disk %s: %s", root, b.Path, b.LeftoverWarning)
				}
			}
		}
	}
}

// PresetAllowance says whether one placement preset can act in a library.
type PresetAllowance struct {
	Preset  placement.Preset `json:"preset"`
	Allowed bool             `json:"allowed"`
	Reason  string           `json:"reason,omitempty"`
	// FilesystemSupports: the probe's answer alone, before the replace gate;
	// null while the root has not been probed.
	FilesystemSupports *bool `json:"filesystem_supports"`
}

// allowedPresets derives what each preset may do from a root's probe (nil =
// not probed yet). report_only is always allowed; side_by_side needs
// NOREPLACE or link(2); the replace presets need the exchange in the film's
// folder plus a way to park the original (fsops ReplaceAllowed; no `.dpd/`
// folder since decision 2026-12-18, O8), or a pool whose member disks qualify
// and the library's opt-in to use them (in ps), and the open replace gate.
func allowedPresets(p *RootProbe, ps placement.Settings) []PresetAllowance {
	yes := true
	out := []PresetAllowance{{Preset: placement.ReportOnly, Allowed: true, FilesystemSupports: &yes}}
	var keepBoth, seed *bool
	if p != nil {
		kb, sd := p.Capabilities.KeepBothAllowed(), p.Capabilities.ReplaceKeepSeedingAllowed() || p.Capabilities.ReplaceViaMember()
		keepBoth, seed = &kb, &sd
	}
	sbs := PresetAllowance{Preset: placement.SideBySide, FilesystemSupports: keepBoth}
	switch {
	case p == nil:
		sbs.Reason = "the filesystem probe has not run yet"
	case p.Error != "":
		sbs.Reason = "the filesystem probe could not run: " + p.Error
	case !*keepBoth:
		sbs.Reason = "this filesystem refused both ways to publish a file without overwriting (rename without replace and link)"
	default:
		sbs.Allowed = true
	}
	out = append(out, sbs)
	for _, pr := range []placement.Preset{placement.ReplaceKeep, placement.WaitOneLink} {
		a := PresetAllowance{Preset: pr, FilesystemSupports: seed}
		if replaceEnabled() {
			a.Reason = replaceRefusal(p, ps)
			a.Allowed = a.Reason == ""
		} else {
			a.Reason = reasonGateClosed
		}
		out = append(out, a)
	}
	return out
}

// replaceRefusal is why a root's probe (nil = not probed yet) does not allow a
// replace preset under the library's settings ps, apart from the replace gate;
// "" when it does.
func replaceRefusal(p *RootProbe, ps placement.Settings) string {
	switch {
	case p == nil:
		return "the filesystem probe has not run yet"
	case p.Error != "":
		return "the filesystem probe could not run: " + p.Error
	case p.Capabilities.ReplaceKeepSeedingAllowed():
		return ""
	case p.Capabilities.ReplaceViaMember() && ps.MemberDiskReplace:
		return ""
	case p.Capabilities.ReplaceViaMember():
		return "this pool can replace a file only through the disk that holds it, and the owner has not turned that on for this library (member_disk_replace)"
	}
	return "this filesystem refused the trial exchange, or both ways to park the original without overwriting"
}

// replaceLayouts are the library layouts under which the exchange is
// expected to work (roadmap item 2), shown at onboarding next to the probe.
var replaceLayouts = []string{
	"a library root on a single filesystem (one disk, one array or one dataset — not a pool of disks joined by a union filesystem)",
	"an Unraid 6.12+ exclusive share",
}

// probe runs a fresh probe of one configured library root and stores it. It
// creates and removes scratch files, so it is limited to the library roots
// the operator configured — an API caller cannot aim it elsewhere.
func (s *Server) probe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dir string `json:"dir"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with dir")
		return
	}
	root, ok := s.configuredRoot(req.Dir)
	if !ok {
		writeErr(w, 403, "not_a_library_root", "the probe runs only in a configured library root")
		return
	}
	rec, err := s.ProbeRoot(root)
	if err != nil && rec.ProbedAt.IsZero() {
		writeErr(w, 500, "probe_failed", err.Error())
		return
	}
	// A result that could not be saved is still this run's answer.
	writeJSON(w, 200, s.probeView(root, &rec))
}

func (s *Server) probeView(root string, rec *RootProbe) map[string]any {
	ps, _, err := s.PlacementSettings(root)
	if err != nil {
		s.logf("probe %s: the placement settings could not be read, so the defaults are judged: %v", root, err)
		ps = placement.Defaults()
	}
	v := map[string]any{"id": LibraryID(root), "root": root, "probe": rec, "allowed_presets": allowedPresets(rec, ps)}
	// What the report's choice weighs the copies against (design user-flow-v1,
	// condition 1). Read now, not stored; absent when the root cannot be read.
	if free, err := fix.FreeBytes(root); err == nil {
		v["free_bytes"] = free
	}
	// Where a fix's working space goes, by fix.Space's own rule: on one
	// filesystem with scratch, scratch_reserve_factor × the film on this
	// disk; on two, copy_share × the film here and scratch_share × the film
	// on scratch. Absent when the scratch folder cannot be read.
	if sd := s.cfg.ScratchDir; sd != "" {
		if same, err := fix.SameFilesystem(sd, root); err == nil {
			v["scratch_same_filesystem"] = same
			if sf, err := fix.FreeBytes(sd); err == nil && !same {
				v["scratch_free_bytes"], v["scratch_share"], v["copy_share"] = sf, fix.ScratchShare, fix.CopyShare
			}
		}
	}
	if rec != nil {
		// The two fields this endpoint has always answered with.
		v["capabilities"], v["strongest_policy"] = rec.Capabilities, rec.strongestPolicy()
	}
	return v
}

// listProbes returns the latest stored probe of every library root.
func (s *Server) listProbes(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, root := range s.libraryRoots() {
		rec, ok, err := s.StoredProbe(root)
		if err != nil {
			writeErr(w, 500, "store_error", "the stored probes could not be read")
			return
		}
		var p *RootProbe
		if ok {
			p = &rec
		}
		out = append(out, s.probeView(root, p))
	}
	writeJSON(w, 200, map[string]any{"probes": out, "replace_enabled": replaceEnabled(), "replace_layouts": replaceLayouts})
}
