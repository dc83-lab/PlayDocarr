// Package profilereport reads the capability report a player app sends about
// itself. On Jellyfin 12 no session carries the app's device profile any more;
// the official Jellyfin for Android TV app (0.19 and later) can instead upload
// a "media capabilities report" (Settings › Playback › Advanced playback preferences › Troubleshooting ›
// "Report playback capabilities to server"), which Jellyfin keeps as a file in its log folder. This package turns
// one such document into the profile the doctor can send to Jellyfin's dry run.
//
// A document is accepted by its body only. The file name Jellyfin gives the
// upload is built from what the uploader claims about itself and is never
// trusted.
//
// Decision: docs/decisions/2026-11-30-device-profile-source-on-jellyfin-12.md.
package profilereport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// MaxSize is the largest document accepted: the media server's own cap on a
// client log upload. Anything larger did not come from that route.
const MaxSize = 1_000_000

// The reasons a document is refused. Callers tell them apart with errors.Is;
// the wrapped message adds the detail in plain words.
var (
	ErrNotAReport = errors.New("this file is not an app's device report")
	ErrNoProfile  = errors.New("the report holds no device profile (the app could not build one)")
	ErrBadProfile = errors.New("the report's device profile is not a usable profile")
)

// Report is what one capability report says about the app and its device.
type Report struct {
	Client        string          `json:"client"`
	ClientVersion string          `json:"client_version"`
	ServerCompat  string          `json:"server_compat"`
	Brand         string          `json:"brand"`
	Model         string          `json:"model"`
	Manufacturer  string          `json:"manufacturer"`
	Profile       json.RawMessage `json:"profile"`     // compacted DeviceProfile JSON
	Fingerprint   string          `json:"fingerprint"` // hex SHA-256 of Profile
}

const (
	reportType     = "media_capabilities_report"
	profileSummary = "Generated device profile"
	utf8BOM        = "\xef\xbb\xbf"
)

var deviceItem = regexp.MustCompile("^\\*\\*\\*Device (brand|model|manufacturer)\\*\\*\\*:\\s*`([^`]*)`")

// Parse reads one capability report.
func Parse(doc []byte) (Report, error) {
	if len(doc) > MaxSize {
		return Report{}, fmt.Errorf("%w: larger than %d bytes", ErrNotAReport, MaxSize)
	}
	text := strings.TrimPrefix(string(doc), utf8BOM)
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")

	front, rest, err := frontMatter(lines)
	if err != nil {
		return Report{}, err
	}
	if front["type"] != reportType {
		return Report{}, fmt.Errorf("%w: its type is %q, not %q", ErrNotAReport, front["type"], reportType)
	}
	if front["client"] == "" {
		return Report{}, fmt.Errorf("%w: it does not name the app that sent it", ErrNotAReport)
	}
	r := Report{Client: front["client"], ClientVersion: front["client_version"]}

	for _, l := range rest {
		if m := deviceItem.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			v := strings.TrimSpace(m[2])
			switch m[1] {
			case "brand":
				r.Brand = v
			case "model":
				r.Model = v
			case "manufacturer":
				r.Manufacturer = v
			}
		}
	}

	block, ok := detailsBlock(rest, profileSummary)
	if !ok {
		return Report{}, fmt.Errorf("%w: no %q section", ErrNoProfile, profileSummary)
	}
	for _, l := range block {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "- Server compatibility:"); ok {
			r.ServerCompat = strings.TrimSpace(v)
			break
		}
	}
	body, fenced := jsonFence(block)
	if !fenced {
		return Report{}, fmt.Errorf("%w: the section has no JSON block", ErrNoProfile)
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "<null>" || trimmed == "null" {
		return Report{}, fmt.Errorf("%w: the profile is empty (%s)", ErrNoProfile, trimmed)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(trimmed)); err != nil {
		return Report{}, fmt.Errorf("%w: not valid JSON (%v)", ErrBadProfile, err)
	}
	if b := buf.Bytes(); len(b) == 0 || b[0] != '{' {
		return Report{}, fmt.Errorf("%w: not a JSON object", ErrBadProfile)
	}
	if buf.String() == "{}" {
		return Report{}, fmt.Errorf("%w: the profile is an empty object", ErrBadProfile)
	}
	r.Profile = json.RawMessage(buf.Bytes())
	r.Fingerprint = Fingerprint(r.Profile)
	return r, nil
}

// Fingerprint is the hex SHA-256 of a compacted profile — the same scheme as
// players.NewClientProfile, so equal profiles hash equal whichever route
// brought them.
func Fingerprint(compacted json.RawMessage) string {
	h := sha256.Sum256(compacted)
	return hex.EncodeToString(h[:])
}

// frontMatter reads the block between the first two "---" lines (blank lines
// before it are allowed) into a key/value map and returns the lines after it.
func frontMatter(lines []string) (map[string]string, []string, error) {
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i >= len(lines) || strings.TrimSpace(lines[i]) != "---" {
		return nil, nil, fmt.Errorf("%w: it does not start with a front-matter block", ErrNotAReport)
	}
	kv := map[string]string{}
	for j := i + 1; j < len(lines); j++ {
		l := strings.TrimSpace(lines[j])
		if l == "---" {
			return kv, lines[j+1:], nil
		}
		if k, v, ok := strings.Cut(l, ":"); ok {
			kv[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return nil, nil, fmt.Errorf("%w: its front-matter block never ends", ErrNotAReport)
}

// detailsBlock returns the lines inside the <details> block whose summary is
// the given text, up to its closing </details> (or the end of the document
// when the document was cut short).
func detailsBlock(lines []string, summary string) ([]string, bool) {
	want := "<summary>" + summary + "</summary>"
	for i, l := range lines {
		if strings.TrimSpace(l) != want {
			continue
		}
		block := lines[i+1:]
		for j, b := range block {
			if strings.TrimSpace(b) == "</details>" {
				return block[:j], true
			}
		}
		return block, true
	}
	return nil, false
}

// jsonFence returns the body of the first fenced code block tagged json. A
// fence left open (a cut-short document) yields everything after it, which
// then fails as JSON. A bare "<null>" line where the block would be counts as
// a fenced "<null>": the generator writes that when it has no profile.
func jsonFence(block []string) (string, bool) {
	for i, l := range block {
		t := strings.TrimSpace(l)
		if t == "<null>" {
			return t, true
		}
		fence := ""
		for _, f := range []string{"```", "~~~"} {
			if strings.HasPrefix(t, f) {
				fence = f
			}
		}
		if fence == "" {
			continue
		}
		open := len(t) - len(strings.TrimLeft(t, fence[:1]))
		if !strings.EqualFold(strings.TrimSpace(t[open:]), "json") {
			continue
		}
		var body []string
		for _, b := range block[i+1:] {
			bt := strings.TrimSpace(b)
			if strings.Trim(bt, fence[:1]) == "" && len(bt) >= open {
				return strings.Join(body, "\n"), true
			}
			body = append(body, b)
		}
		return strings.Join(body, "\n"), true
	}
	return "", false
}

// Permissive says whether a profile accepts every file for direct play: a
// video DirectPlayProfiles entry with no container and no video codec. Such a
// profile forecasts nothing — the media server would answer "direct play" for
// any file whatever the device can decode (decision, point 3). Audio and photo
// entries do not count: they say nothing about films.
func Permissive(profile json.RawMessage) bool {
	var p struct {
		DirectPlayProfiles []struct {
			Container  string
			VideoCodec string
			Type       string
		}
	}
	if json.Unmarshal(profile, &p) != nil {
		return false
	}
	for _, d := range p.DirectPlayProfiles {
		if t := strings.ToLower(d.Type); t != "" && t != "video" {
			continue
		}
		if strings.TrimSpace(d.Container) == "" && strings.TrimSpace(d.VideoCodec) == "" {
			return true
		}
	}
	return false
}
