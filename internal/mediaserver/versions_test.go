package mediaserver

import "testing"

func TestMajorMinor(t *testing.T) {
	for in, want := range map[string]string{
		"10.11.2": "10.11", "4.10.0.2": "4.10", "1.43.0.10162-abc123": "1.43", "12.4": "12.4",
		"12.4-beta": "12.4", " 10.011.0 ": "10.11",
	} {
		if got, ok := MajorMinor(in); !ok || got != want {
			t.Errorf("MajorMinor(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "10", "v10.11", "ten.eleven", "10..1", ".11.2"} {
		if got, ok := MajorMinor(in); ok {
			t.Errorf("MajorMinor(%q) = %q, want unparsable", in, got)
		}
	}
}

func TestVersionTested(t *testing.T) {
	cases := []struct {
		kind, version string
		want          bool
	}{
		{"jellyfin", "10.11.5", true}, // any patch of a tested minor
		{"jellyfin", "12.4.0", true},
		{"jellyfin", "10.10.7", false}, // an untested minor
		{"jellyfin", "12.5.0", false},
		{"emby", "4.10.0.2", true},
		{"emby", "4.9.1.80", false},
		{"plex", "1.43.0.10162-abc", true},
		{"plex", "1.42.2.10156-f737b", false},
		{"jellyfin", "", false},        // empty = untested
		{"jellyfin", "nightly", false}, // unparsable = untested
		{"other", "10.11.0", false},    // a kind with no tested version
		{"emby", "10.11.0", false},     // another kind's tested version
	}
	for _, c := range cases {
		if got := VersionTested(c.kind, c.version); got != c.want {
			t.Errorf("VersionTested(%q, %q) = %v, want %v", c.kind, c.version, got, c.want)
		}
	}
}
