package server

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// EnvAllowUntestedServer, set to "on", lets fixes run against a media-server
// version this release was not tested with (mediaserver.TestedVersions).
// Off by default: an untested version may list, group or scan a copy
// differently from what the fix and its checks expect.
const EnvAllowUntestedServer = "PLAYDOCARR_ALLOW_UNTESTED_SERVER"

// RefuseServerVersionUntested is the code of every fix refused because the
// connected media server's version is untested.
const RefuseServerVersionUntested = "server_version_untested"

// AllowUntestedServerEnv reads EnvAllowUntestedServer: "on" allows, "" or
// "off" does not; anything else is a start-up error.
func AllowUntestedServerEnv(getenv func(string) string) (bool, error) {
	switch v := getenv(EnvAllowUntestedServer); v {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%s: must be on or off", EnvAllowUntestedServer, v)
	}
}

// versionAsk bounds one question about the media server's version.
const versionAsk = 5 * time.Second

// noteVersion records the version connection gen said.
func (m *Media) noteVersion(gen uint64, v string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen == gen {
		m.version, m.versionKnown = v, true
	}
}

// lastVersion is the version the connection last said; false when it said
// none since it was set.
func (m *Media) lastVersion() (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.version, m.versionKnown
}

// mediaVersion asks the connected media server its version now and keeps
// the answer; when it cannot answer, the version it said last. sayable is
// false when nothing is connected or the connection cannot say a version at
// all (a library built by a test): then no version rule applies to it.
func (s *Server) mediaVersion(ctx context.Context) (version string, known, sayable bool) {
	s.cfg.Media.mu.RLock()
	lib, gen := s.cfg.Media.lib, s.cfg.Media.gen
	s.cfg.Media.mu.RUnlock()
	v, ok := lib.(versioned)
	if lib == nil || !ok {
		return "", false, false
	}
	c, cancel := context.WithTimeout(ctx, versionAsk)
	info, err := v.Info(c)
	cancel()
	if err == nil {
		s.cfg.Media.noteVersion(gen, info.Version)
		return info.Version, true, true
	}
	s.logf("media server version: %v", err)
	version, known = s.cfg.Media.lastVersion()
	return version, known, true
}

// UntestedServerError refuses a fix: the connected media server's version
// is not one this release was tested with, or could not be read.
type UntestedServerError struct {
	Name    string   // the server's name ("Jellyfin")
	Version string   // "" when it could not be read
	Tested  []string // the tested major.minor versions of its kind
}

func (e *UntestedServerError) Error() string {
	tested := "none"
	if len(e.Tested) > 0 {
		tested = strings.Join(e.Tested, ", ")
	}
	what := e.Name + " " + e.Version + " has not been tested with this release"
	if e.Version == "" {
		what = "the version of " + e.Name + " could not be read, so it is treated as untested"
	}
	return what + " (tested: " + tested + "), so fixes are refused and reports still run. " +
		"Use a tested version, or set " + EnvAllowUntestedServer + "=on to fix anyway at your own risk."
}

// serverName is the connected kind's name as its adapter gives it.
func (s *Server) serverName(kind string) string {
	if a, ok := s.cfg.Adapters.Lookup(kind); ok && a.Name != "" {
		return a.Name
	}
	return kind
}

// FixGate says whether a fix may be queued, approved or started against the
// connected media server now: nil when its version is tested, when the
// operator allows untested ones (EnvAllowUntestedServer), or when no
// version rule applies (nothing connected — the fix fails on that by
// itself). It asks the server its version each time, so a server upgraded
// while fixes wait is caught before the next one starts.
func (s *Server) FixGate(ctx context.Context) error {
	if s.cfg.AllowUntestedServer {
		return nil
	}
	version, known, sayable := s.mediaVersion(ctx)
	if !sayable {
		return nil
	}
	kind := s.cfg.Media.Kind()
	if known && mediaserver.VersionTested(kind, version) {
		return nil
	}
	if !known {
		version = ""
	}
	return &UntestedServerError{Name: s.serverName(kind), Version: version, Tested: mediaserver.Tested(kind)}
}

// versionView is the media server's version as Settings shows it: the one
// last said (no question is put to the server here), whether it is tested,
// the tested ones and whether untested ones are allowed.
func (s *Server) versionView(ms map[string]any) {
	kind := s.cfg.Media.Kind()
	version, known := s.cfg.Media.lastVersion()
	tested := mediaserver.Tested(kind)
	if tested == nil {
		tested = []string{}
	}
	ms["version"], ms["version_known"] = version, known
	ms["version_tested"] = known && mediaserver.VersionTested(kind, version)
	ms["tested_versions"], ms["untested_allowed"] = tested, s.cfg.AllowUntestedServer
}
