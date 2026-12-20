package profilereport

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseReadsTheFullReport(t *testing.T) {
	doc := fixture(t, "report.md")
	crlf := bytes.ReplaceAll(doc, []byte("\n"), []byte("\r\n"))
	bom := append([]byte(utf8BOM), doc...)
	for name, in := range map[string][]byte{"lf": doc, "crlf": crlf, "bom": bom} {
		t.Run(name, func(t *testing.T) {
			r, err := Parse(in)
			if err != nil {
				t.Fatal(err)
			}
			if r.Client != "Jellyfin for Android TV" || r.ClientVersion != "0.20.1" || r.ServerCompat != "10.11.0" {
				t.Fatalf("header: %+v", r)
			}
			if r.Brand != "Example" || r.Model != "Example TV Box" || r.Manufacturer != "Example Devices" {
				t.Fatalf("device: %+v", r)
			}
			var p struct {
				Name               string
				DirectPlayProfiles []json.RawMessage
				CodecProfiles      []struct{ Conditions []struct{ Property string } }
			}
			if err := json.Unmarshal(r.Profile, &p); err != nil {
				t.Fatal(err)
			}
			if p.Name != "AndroidTV-Default" || len(p.DirectPlayProfiles) != 2 || p.CodecProfiles[0].Conditions[0].Property != "VideoRangeType" {
				t.Fatalf("profile: %s", r.Profile)
			}
			var compact bytes.Buffer
			if json.Compact(&compact, r.Profile) != nil || compact.String() != string(r.Profile) {
				t.Fatal("profile is not compacted")
			}
			if Permissive(r.Profile) {
				t.Fatal("a real profile read as permissive")
			}
		})
	}
}

func TestParseRefusals(t *testing.T) {
	report := string(fixture(t, "report.md"))
	replaceProfile := func(body string) []byte {
		start := strings.Index(report, "```json\n")
		end := strings.Index(report[start+8:], "\n```") + start + 8
		return []byte(report[:start+8] + body + report[end:])
	}
	cases := []struct {
		name string
		doc  []byte
		want error
	}{
		{"empty", nil, ErrNotAReport},
		{"plain text", []byte("2026-01-01 12:00:00 INFO something happened\n"), ErrNotAReport},
		{"other type", fixture(t, "other-type.md"), ErrNotAReport},
		{"no client", []byte(strings.Replace(report, "client: Jellyfin for Android TV\n", "", 1)), ErrNotAReport},
		{"front matter never ends", []byte("---\nclient: x\ntype: media_capabilities_report\n"), ErrNotAReport},
		{"too large", append(fixture(t, "report.md"), bytes.Repeat([]byte(" "), MaxSize)...), ErrNotAReport},
		{"null profile", fixture(t, "null-profile.md"), ErrNoProfile},
		{"null profile crlf", bytes.ReplaceAll(fixture(t, "null-profile.md"), []byte("\n"), []byte("\r\n")), ErrNoProfile},
		{"json null", replaceProfile("null"), ErrNoProfile},
		{"no profile section", []byte(strings.Replace(report, "<summary>Generated device profile</summary>", "<summary>Something else</summary>", 1)), ErrNoProfile},
		{"no json fence", []byte(strings.Replace(report, "```json", "```text", 1)), ErrNoProfile},
		{"truncated", fixture(t, "truncated.md"), ErrBadProfile},
		{"array", replaceProfile(`[{"Name":"x"}]`), ErrBadProfile},
		{"string", replaceProfile(`"x"`), ErrBadProfile},
		{"empty object", replaceProfile("{ }"), ErrBadProfile},
		{"not json", replaceProfile("{Name: x}"), ErrBadProfile},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse(c.doc)
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			if err.Error() == c.want.Error() {
				t.Fatalf("error carries no detail: %v", err)
			}
		})
	}
}

func TestBareNullLineCountsAsNoProfile(t *testing.T) {
	doc := strings.Replace(string(fixture(t, "null-profile.md")), "```json\n<null>\n```", "<null>", 1)
	if _, err := Parse([]byte(doc)); !errors.Is(err, ErrNoProfile) {
		t.Fatal(err)
	}
}

func TestSizeCapIsInclusive(t *testing.T) {
	doc := fixture(t, "report.md")
	pad := bytes.Repeat([]byte(" "), MaxSize-len(doc))
	if _, err := Parse(append(doc, pad...)); err != nil {
		t.Fatalf("a document of exactly MaxSize bytes was refused: %v", err)
	}
}

func TestPermissive(t *testing.T) {
	r, err := Parse(fixture(t, "permissive.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !Permissive(r.Profile) {
		t.Fatalf("direct-play-everything profile not flagged: %s", r.Profile)
	}
	for raw, want := range map[string]bool{
		`{"DirectPlayProfiles":[{"Container":"","VideoCodec":""}]}`:                           true,
		`{"DirectPlayProfiles":[{"Container":"mkv","VideoCodec":""}]}`:                        false,
		`{"DirectPlayProfiles":[{"Container":"","VideoCodec":"h264"}]}`:                       false,
		`{"DirectPlayProfiles":[{"Type":"Audio"}]}`:                                           false,
		`{"DirectPlayProfiles":[{"Type":"Video","Container":"mkv"},{"Type":"Video"}]}`:        true,
		`{"directPlayProfiles":[{"type":"video","container":null}]}`:                          true,
		`{"Name":"no direct play profiles"}`:                                                  false,
		`not json`:                                                                            false,
		`{"DirectPlayProfiles":[{"Container":"mkv,mp4","VideoCodec":"h264","Type":"Video"}]}`: false,
	} {
		if got := Permissive(json.RawMessage(raw)); got != want {
			t.Errorf("%s: got %v", raw, got)
		}
	}
}

// The layout the Android TV app 0.20 actually sends (measured 2026-11-30,
// docs/measurements/2026-11-30-client-report-forecast-matches-observed-playback.md;
// values invented): a two-part server compatibility, an Audio direct-play
// entry with empty container and video codec, and the device items under a
// "### Device information" heading after the display block, not in a
// <details> section of their own.
func TestParseReadsThe020Layout(t *testing.T) {
	r, err := Parse(fixture(t, "report-0.20-layout.md"))
	if err != nil {
		t.Fatal(err)
	}
	if r.ServerCompat != "12.4" {
		t.Fatalf("server compatibility %q", r.ServerCompat)
	}
	if r.Brand != "EXAMPLEBRAND" || r.Model != "Example 4K Box" || r.Manufacturer != "Example Devices Ltd" {
		t.Fatalf("device: %+v", r)
	}
	if Permissive(r.Profile) {
		t.Fatal("an Audio entry with no container or video codec made a real profile permissive")
	}
	var p struct{ DirectPlayProfiles []struct{ Type string } }
	if json.Unmarshal(r.Profile, &p) != nil || len(p.DirectPlayProfiles) != 2 || p.DirectPlayProfiles[1].Type != "Audio" {
		t.Fatalf("profile: %s", r.Profile)
	}
}
