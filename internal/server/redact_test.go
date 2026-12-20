package server

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	secrets := []string{"s3cr3t-Token-Value", "abc", ""}
	hosts := []string{"mediabox.example:8096"}
	cases := []struct {
		name, in, want string
	}{
		{
			name: "path with a film-like title and year inside a reason",
			in:   "open /library/films/Harbor Lights (1987)/Harbor Lights (1987).mkv: permission denied",
			want: "open <path>: permission denied",
		},
		{
			name: "path with spaces and brackets, words after the file name stay",
			in:   "file /srv/media/Night [Remastered] (2004)/Night [Remastered] (2004) - 1080p.mkv changed since analysis",
			want: "file <path> changed since analysis",
		},
		{
			name: "title with a colon and a comma",
			in:   "rename /m/Film: The Sequel, Part 2 (2003).mkv: file exists",
			want: "rename <path>: file exists",
		},
		{
			name: "quoted path",
			in:   `media file: "/data/Show Name/Season 01/E01 Pilot" is not an absolute path`,
			want: `media file: "<path>" is not an absolute path`,
		},
		{
			name: "directory without an extension takes the rest of the stretch",
			in:   "scratch directory /data/Some Dir is not a directory",
			want: "scratch directory <path>",
		},
		{
			name: "an apostrophe inside a title does not end the path",
			in:   "rename /data/films/Harbor's Light (2001)/Harbor's Light (2001).mkv: file exists",
			want: "rename <path>: file exists",
		},
		{
			name: "a single-quoted path still ends at its closing quote",
			in:   "cannot open '/data/films/Harbor Lights (1987).mkv' now",
			want: "cannot open '<path>' now",
		},
		{
			name: "ffmpeg's file: prefix",
			in:   "ffprobe: file:/srv/films/Harbor Lights (1987)/Harbor Lights (1987).mkv: Invalid data found when processing input",
			want: "ffprobe: file:<path>: Invalid data found when processing input",
		},
		{
			name: "apostrophes next to spaces and non-ASCII letters",
			in:   "rename /data/films/Rock 'n' Roll Days (1979)/L'Été d'or (1979).mkv: file exists",
			want: "rename <path>: file exists",
		},
		{
			name: "a single-quoted path with an apostrophe inside",
			in:   "cannot open '/data/films/The Painters' Club (2000).mkv' now",
			want: "cannot open '<path>' now",
		},
		{
			name: "a probe error under a root with an apostrophe",
			in:   "mkdir /srv/L'équipe/films/.dpd-probe-123: read-only file system",
			want: "mkdir <path>: read-only file system",
		},
		{
			name: "two paths",
			in:   "scratch directory /scratch/x.tmp is inside library root /data/films, nothing may be written there",
			want: "scratch directory <path> is inside library root <path>, nothing may be written there",
		},
		{
			name: "windows path",
			in:   `cannot read C:\Media\Films\Harbor Lights (1987).mkv: access denied`,
			want: "cannot read <path>: access denied",
		},
		{
			name: "unc path",
			in:   `share \\nas\films\Harbor Lights (1987).mkv is offline`,
			want: "share <path> is offline",
		},
		{
			name: "ipv4 with port",
			in:   "dial tcp 192.0.2.17:8096: connect: connection refused",
			want: "dial tcp <ip>:8096: connect: connection refused",
		},
		{
			name: "ipv6",
			in:   "no route to 2001:db8::17 or [fe80::1%eth0]:8096.",
			want: "no route to <ip> or [<ip>]:8096.",
		},
		{
			name: "url with port and query",
			in:   `Get "http://192.0.2.17:8096/Items?api_key=deadbeef&x=1": EOF`,
			want: `Get "http://<host>": EOF`,
		},
		{
			name: "url ending a sentence",
			in:   "see https://mediabox.example:8920/web/index.html.",
			want: "see https://<host>.",
		},
		{
			name: "secret inside a sentence",
			in:   "the server refused token s3cr3t-Token-Value for this call",
			want: "the server refused token <secret> for this call",
		},
		{
			name: "host name, any case, as a word of its own",
			in:   "lookup MediaBox.example failed; mediabox.example.lan is not it; notmediabox.example neither",
			want: "lookup <host> failed; <host>.lan is not it; notmediabox.example neither",
		},
		{
			name: "short secret is not used",
			in:   "abc is a word",
			want: "abc is a word",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := redact(c.in, secrets, hosts); got != c.want {
				t.Errorf("redact(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
		})
	}
}

// TestRedactLeavesCleanTextAlone: text with nothing to redact comes back
// byte-identical, including the shapes that look a little like a path, an
// address or a URL.
func TestRedactLeavesCleanTextAlone(t *testing.T) {
	clean := []string{
		"",
		"remux: the copy failed verification (frames 1200 of 1201)",
		"audio/video out of sync and/or missing; N/A; ratio 16/9; 16 / 9",
		"version 10.9.11 took 2.5 hours at 12:30:45, MAC aa:bb:cc:dd:ee:ff",
		"Profile 8.1 with HDR10+ — Vol.1 of 3, done.",
		"unicode stays: Ünïcode — «quotes» İ",
		"tabs\tand\nnew lines",
	}
	for _, in := range clean {
		got := redact(in, []string{"s3cr3t-Token-Value"}, []string{"mediabox.example"})
		if got != in {
			t.Errorf("clean text changed:\n got %q\nwant %q", got, in)
		}
	}
}

// TestRedactNoLeak: whatever the shape, the private parts of a reason are
// gone after redaction.
func TestRedactNoLeak(t *testing.T) {
	in := `fix failed: Post "https://user:pw@mediabox.example:8920/Library/Refresh?token=s3cr3t-Token-Value": ` +
		`dial tcp 198.51.100.4:8920: i/o timeout; source /library/films/Harbor Lights (1987)/Harbor Lights (1987).mkv ` +
		`kept; mediabox.example said s3cr3t-Token-Value`
	got := redact(in, []string{"s3cr3t-Token-Value"}, []string{"mediabox.example"})
	for _, leak := range []string{"Harbor", "1987", "/library", "198.51.100.4", "mediabox", "s3cr3t", "user:pw"} {
		if strings.Contains(got, leak) {
			t.Errorf("redacted text still holds %q: %q", leak, got)
		}
	}
	for _, kept := range []string{"fix failed", "i/o timeout", "kept;", "said <secret>"} {
		if !strings.Contains(got, kept) {
			t.Errorf("redacted text lost %q: %q", kept, got)
		}
	}
}

func TestPathNames(t *testing.T) {
	got := pathNames(false, "/media/movies/Harbor Lights (1987)/.Harbor Lights (1987) - direct play.mkv.ab12-1.dpd-partial",
		"/media/tv/Quiet Bay/Season 02/Quiet Bay - S02E03 - Low Tide.mkv", "")
	want := []string{"Harbor Lights (1987)", "Harbor Lights (1987) - direct play.mkv.ab12-1", "Harbor Lights (1987) - direct play.mkv",
		"Harbor Lights (1987) - direct play", "Quiet Bay", "Season 02", "Quiet Bay - S02E03 - Low Tide"}
	have := map[string]bool{}
	for _, n := range got {
		have[n] = true
	}
	for _, w := range want {
		if !have[w] {
			t.Errorf("pathNames lacks %q: %q", w, got)
		}
	}
	for _, n := range got {
		if n == "movies" || n == "tv" || n == "media" {
			t.Errorf("a library root folder was taken as a name: %q", n)
		}
	}
	if flat := pathNames(atRoot("/data/Harbor Lights (1987).mkv", []string{"/data"}), "/data/Harbor Lights (1987).mkv"); len(flat) != 2 ||
		flat[0] != "Harbor Lights (1987).mkv" || flat[1] != "Harbor Lights (1987)" {
		t.Errorf("a file directly in a root: %q (the root's folder must not be a name)", flat)
	}
	if atRoot("/data/films/Harbor Lights (1987)/Harbor Lights (1987).mkv", []string{"/data/films"}) {
		t.Error("a film folder inside the root was taken for the root")
	}
	red := diagRedactor{titles: got}
	for in, want := range map[string]string{
		"fix: the copy's name is already taken: Harbor Lights (1987) - direct play.mkv":                                              "fix: the copy's name is already taken: <title>",
		"unlink .Harbor Lights (1987) - direct play.mkv.ab12-1.dpd-partial in /media/movies/Harbor Lights (1987): permission denied": "",
		"identify Quiet Bay - S02E03 - Low Tide.mkv in /media/tv/Quiet Bay/Season 02":                                                "",
	} {
		out := red.text(in)
		if want != "" && out != want {
			t.Errorf("red.text(%q) = %q, want %q", in, out, want)
		}
		for _, leak := range []string{"Harbor", "Quiet Bay", "Low Tide"} {
			if strings.Contains(out, leak) {
				t.Errorf("red.text(%q) = %q leaks %q", in, out, leak)
			}
		}
	}
}
