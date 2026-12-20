package mediaserver

import (
	"strconv"
	"strings"
)

// TestedVersions is every media-server version this release was tested
// against, by kind, as major.minor: any patch of a listed major.minor counts
// as tested. A fix (a new file written beside a library file) runs only
// against a tested version unless the operator allows an untested one;
// reports, file analysis and forecasts run against any version.
//
// Each row names its evidence, and a row is added only after a live test
// against that version, never on a changelog's word. The Jellyfin rows rest
// on fixes the server scanned and played; the Emby and Plex rows on a live
// test of reports and playback only: a fix scanned and played on them is not
// measured yet (docs/product-spec.md §2.1). A new row also needs the live
// API-shape test passed against that version.
var TestedVersions = map[string][]string{
	// 10.11: the first reports, fixes and scans on a real library
	// (docs/measurements/2026-11-20-*; its resolver rules cross-checked in
	// docs/measurements/2026-12-06-jellyfin-12-version-grouping.md). 12.4: that
	// measurement's live server, and the player test rig.
	"jellyfin": {"10.11", "12.4"},
	// 4.10: the Emby adapter's live test, 2026-12-09 (docs/product-spec.md,
	// "Tested against"; it reports HDR10+ as plain HDR10, see
	// Capabilities.ReportsHDR10Plus).
	"emby": {"4.10"},
	// 1.43: Plex Media Server's first live test, 2026-12-09 (docs/product-spec.md,
	// "Tested against").
	"plex": {"1.43"},
}

// MajorMinor is the "major.minor" of a version string as a media server
// writes it ("10.11.2", "4.10.0.2", "1.43.0.10162-abc123"); false when the
// version does not start with two numbers.
func MajorMinor(version string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(version), ".", 3)
	if len(parts) < 2 {
		return "", false
	}
	// "12.4-beta": the minor ends where its digits end.
	major, minor := parts[0], leadingDigits(parts[1])
	if !allDigits(major) || !allDigits(minor) {
		return "", false
	}
	a, _ := strconv.Atoi(major)
	b, _ := strconv.Atoi(minor)
	return strconv.Itoa(a) + "." + strconv.Itoa(b), true
}

func leadingDigits(s string) string {
	for i, r := range s {
		if r < '0' || r > '9' {
			return s[:i]
		}
	}
	return s
}

func allDigits(s string) bool {
	if s == "" || len(s) > 9 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// VersionTested says whether a server of this kind and version was tested
// with this release: its major.minor is listed in TestedVersions. An empty
// or unparsable version is untested.
func VersionTested(kind, version string) bool {
	mm, ok := MajorMinor(version)
	if !ok {
		return false
	}
	for _, v := range TestedVersions[kind] {
		if v == mm {
			return true
		}
	}
	return false
}

// Tested lists the tested major.minor versions of a kind, nil for a kind
// this release has none for. The caller may not change it.
func Tested(kind string) []string { return TestedVersions[kind] }
