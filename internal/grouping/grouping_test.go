package grouping

import (
	"strconv"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// The rows of the movie table in
// docs/measurements/2026-12-06-jellyfin-12-version-grouping.md. Where the
// measured result is decided by Jellyfin's name cleaning (rows B, D, G), the
// forecast says uncertain; the scan settles it.
func TestMovieRowsOfTheMeasurement(t *testing.T) {
	rows := []struct {
		row, folder, original, copy string
		tile, def                   string
	}{
		{"A", "Film A (2023)", "Film A (2023)", "Film A (2023) - direct play", Together, Original},
		{"C", "Film C (2023)", "Film C (2023) - 2160p Remux", "Film C (2023) - direct play", Together, Original},
		{"D", "Film D (2023)", "Film D (2023) [2160p]", "Film D (2023) - direct play", Uncertain, Original},
		{"H", "Film H (2023)", "Film H (2023) - Remux 2160p", "Film H (2023) - 2160p direct play", Together, Copy},
		{"I", "Film I (2023)", "Film I (2023) - Remux", "Film I (2023) - direct play", Together, Copy},
		{"L", "Film L (2023)", "Film L (2023) - remux", "Film L (2023) - direct play", Together, Copy},
		{"K", "Film K (2023)", "Film K (2023) - BluRay", "Film K (2023) - direct play", Together, Original},
		{"B", "Film B (2023)", "Film B (2023) [Remux-2160p][DV HDR10][TrueHD 7.1]-GRP", "Film B (2023) - direct play", Uncertain, Original},
		{"G", "Film G (2023)", "Film G (2023) [Remux-2160p]", "Film G (2023) [direct play]", Uncertain, Original},
		{"E", "Film E (2023)", "Film.E.2023.2160p.UHD.BluRay.Remux", "Film E (2023) - direct play", Separate, Original},
	}
	for _, r := range rows {
		got := Predict(Input{Kind: diagnose.KindMovie, ServerKind: "jellyfin", ServerVersion: "12.4.0", Folder: r.folder,
			Others: []string{r.original + ".mkv"}, Original: r.original + ".mkv", Copy: r.copy + ".mkv"})
		if got.Tile != r.tile || got.DefaultVersion != r.def {
			t.Errorf("row %s: got %s/%s, want %s/%s (%s; %s)", r.row, got.Tile, got.DefaultVersion, r.tile, r.def, got.TileReason, got.DefaultReason)
		}
		if got.TileReason == "" || got.DefaultReason == "" {
			t.Errorf("row %s: a reason is missing: %+v", r.row, got)
		}
		if r.tile == Uncertain && r.def != Uncertain && !strings.HasPrefix(got.DefaultReason, "if Jellyfin groups them") {
			t.Errorf("row %s: an uncertain tile's default reads as settled: %q", r.row, got.DefaultReason)
		}
		switch {
		case r.tile == Together && got.TileAdvice != "":
			t.Errorf("row %s: advice for a copy that groups: %q", r.row, got.TileAdvice)
		case r.tile != Together && !(strings.Contains(got.TileAdvice, strconv.Quote(r.original+".mkv")) &&
			strings.Contains(got.TileAdvice, `"`+r.folder+` - `) &&
			strings.Contains(got.TileAdvice, "never renames")):
			t.Errorf("row %s: the advice does not name the file, the folder's prefix or that nothing is renamed: %q", r.row, got.TileAdvice)
		}
	}
}

// The advice: built from the real folder or episode name, naming the files
// that keep the copy apart, and the library manager's settings page only
// when one of the matching kind is configured.
func TestTileAdvice(t *testing.T) {
	movie := func(managers []string, version, folder, original string, others ...string) Forecast {
		return Predict(Input{Kind: diagnose.KindMovie, ServerKind: "jellyfin", ServerVersion: version, Folder: folder,
			Others: others, Original: original, Copy: folder + " - direct play.mkv", Managers: managers})
	}
	cases := []struct {
		name    string
		got     Forecast
		want    []string // substrings of the advice; none: the advice is empty
		notWant []string
	}{
		{"a folder several films share", movie([]string{arr.KindRadarr}, "12.4.0", "Movies", "A Film (2001).mkv", "B Film (2002).mkv"),
			nil, nil},
		{"bracketed tags, no manager", movie(nil, "12.4.0", "Sample Film (2021)", "Sample Film (2021) [Remux-2160p][DV HDR10].mkv"),
			[]string{`"Sample Film (2021) [Remux-2160p][DV HDR10].mkv" is what keeps the copy apart`, `the folder's name, "Sample Film (2021)"`,
				`"Sample Film (2021) - Remux-2160p.mkv"`, "A library manager such as Radarr", "This service never renames files."},
			[]string{"Settings → Media Management", "direct play"}},
		{"bracketed tags, Radarr configured", movie([]string{arr.KindRadarr}, "12.4.0", "Sample Film (2021)", "Sample Film (2021) [Bluray-1080p].mp4"),
			[]string{`"Sample Film (2021) - Bluray-1080p.mp4"`, "Radarr's Settings → Media Management", "Radarr's rename action on this film"}, nil},
		{"only Sonarr configured names no page for a film", movie([]string{arr.KindSonarr}, "12.4.0", "Sample Film (2021)", "Sample Film (2021) [Remux-2160p].mkv"),
			[]string{"A library manager such as Radarr"}, []string{"Settings → Media Management", "Sonarr"}},
		{"a name not starting with the folder", movie(nil, "12.4.0", "Sample Film (2021)", "Sample.Film.2021.2160p.mkv"),
			[]string{`"Sample.Film.2021.2160p.mkv" is`, `"Sample Film (2021) - Remux-2160p.mkv"`}, nil},
		{"every file that keeps it apart is named", movie(nil, "12.4.0", "Sample Film (2021)", "Sample Film (2021) [Remux-2160p].mkv", "trailer.mkv", "Sample Film (2021) - Extended.mkv"),
			[]string{`"trailer.mkv", "Sample Film (2021) [Remux-2160p].mkv" are`}, []string{"Extended"}},
		{"more than three are counted", movie(nil, "12.4.0", "F (2021)", "F (2021) [a].mkv", "F (2021) [b].mkv", "F (2021) [c].mkv", "F (2021) [d].mkv", "F (2021) [e].mkv"),
			[]string{"and 2 more are"}, nil},
		{"a dot on an unknown version", movie(nil, "", "Sample Film (2021)", "Sample Film (2021).remux.mkv"),
			[]string{`"Sample Film (2021).remux.mkv" is`, `"Sample Film (2021) - Remux-2160p.mkv"`}, nil},
		{"a parenthesised tag gives the label", movie(nil, "12.4.0", "Sample Film (2021)", "Sample Film (2021) (Director's Cut).mkv"),
			[]string{`"Sample Film (2021) - Director's Cut.mkv"`}, nil},
		{"a name that groups gets none", movie([]string{arr.KindRadarr}, "12.4.0", "Sample Film (2021)", "Sample Film (2021) - Remux-2160p.mkv"), nil, nil},
		{"a dot on 12 groups, none", movie(nil, "12.4.0", "Sample Film (2021)", "Sample Film (2021).remux.mkv"), nil, nil},
		{"Emby is not measured, none", Predict(Input{Kind: diagnose.KindMovie, ServerKind: "emby", Folder: "F", Original: "x.mkv", Copy: "F - direct play.mkv"}), nil, nil},
		{"Plex is not measured, none", Predict(Input{Kind: diagnose.KindMovie, ServerKind: "plex", Folder: "F", Original: "x.mkv", Copy: "F - direct play.mkv"}), nil, nil},
		{"an unknown kind, none", Predict(Input{ServerKind: "jellyfin", ServerVersion: "12.4.0", Folder: "F", Original: "x.mkv", Copy: "F - direct play.mkv"}), nil, nil},
	}
	episode := func(managers []string, version, original, copy string) Forecast {
		return Predict(Input{Kind: diagnose.KindEpisode, ServerKind: "jellyfin", ServerVersion: version, Folder: "Season 01",
			Original: original, Copy: copy, Managers: managers})
	}
	cases = append(cases, []struct {
		name    string
		got     Forecast
		want    []string
		notWant []string
	}{
		{"an episode copy without the episode's name", episode(nil, "12.4.0", "Sample Show - S01E01 [Remux-2160p].mkv", "Season 01 - direct play.mkv"),
			[]string{`"Season 01 - direct play.mkv" is`, `the episode's own name, "Sample Show - S01E01 [Remux-2160p]"`,
				`"Sample Show - S01E01 [Remux-2160p] - Remux-2160p.mkv"`, "A library manager such as Sonarr", "never renames"}, nil},
		{"Sonarr configured", episode([]string{arr.KindRadarr, arr.KindSonarr}, "12.4.0", "Sample Show - S01E01.mkv", "Season 01 - direct play.mkv"),
			[]string{"Sonarr's Settings → Media Management", "Sonarr's rename action on this episode"}, []string{"Radarr"}},
		{"an episode that groups, none", episode([]string{arr.KindSonarr}, "12.4.0", "Sample Show - S01E01.mkv", "Sample Show - S01E01 - direct play.mkv"), nil, nil},
		{"Jellyfin 10 never groups episodes: no name helps, none", episode(nil, "10.11.0", "Sample Show - S01E01.mkv", "Season 01 - direct play.mkv"), nil, nil},
		{"an unknown version, none", episode(nil, "", "Sample Show - S01E01.mkv", "Season 01 - direct play.mkv"), nil, nil},
	}...)
	for _, c := range cases {
		if len(c.want) == 0 && c.got.TileAdvice != "" {
			t.Errorf("%s: want no advice, got %q", c.name, c.got.TileAdvice)
		}
		for _, w := range c.want {
			if !strings.Contains(c.got.TileAdvice, w) {
				t.Errorf("%s: the advice lacks %q: %q", c.name, w, c.got.TileAdvice)
			}
		}
		for _, w := range c.notWant {
			if strings.Contains(c.got.TileAdvice, w) {
				t.Errorf("%s: the advice holds %q: %q", c.name, w, c.got.TileAdvice)
			}
		}
	}
}

// The rows of the episode table, under 12.x, 10.x and an unknown version.
func TestEpisodeRowsOfTheMeasurement(t *testing.T) {
	rows := []struct {
		original, copy string
		tile12         string
	}{
		{"Show X (2020) - S01E01 - Pilot [Remux-2160p]", "Show X (2020) - S01E01 - Pilot [Remux-2160p] - direct play", Together},
		{"Show.Y.S01E01.2160p.WEB-DL", "Show.Y.S01E01.2160p.WEB-DL - direct play", Together},
		{"Show X (2020) - S01E01 - Pilot [Remux-2160p]", "Season 01 - direct play", Separate},
	}
	for _, r := range rows {
		in := Input{Kind: diagnose.KindEpisode, ServerKind: "jellyfin", Folder: "Season 01",
			Original: r.original + ".mkv", Copy: r.copy + ".mkv"}
		in.ServerVersion = "12.4.0"
		got := Predict(in)
		if got.Tile != r.tile12 || got.DefaultVersion != Original {
			t.Errorf("12.4 %q: %+v", r.copy, got)
		}
		if r.tile12 == Together && !strings.Contains(got.TileReason, "second library scan") {
			t.Errorf("12.4 %q: the reason does not warn about the second scan: %q", r.copy, got.TileReason)
		}
		in.ServerVersion = "10.11.0"
		if got := Predict(in); got.Tile != Separate || !strings.Contains(got.TileReason, "its own episode") {
			t.Errorf("10.11 %q: %+v", r.copy, got)
		}
		in.ServerVersion = ""
		if got := Predict(in); got.Tile != Uncertain || got.DefaultVersion != Uncertain {
			t.Errorf("unknown version %q: %+v", r.copy, got)
		}
	}
}

func TestMovieRulesBeyondTheTable(t *testing.T) {
	movie := func(version, folder, original, copy string, others ...string) Forecast {
		return Predict(Input{Kind: diagnose.KindMovie, ServerKind: "jellyfin", ServerVersion: version, Folder: folder,
			Others: others, Original: original, Copy: copy})
	}
	cases := []struct {
		name     string
		got      Forecast
		tile     string
		def      string
		inReason string
	}{
		{"underscore groups on 12", movie("12.4.0", "Film (2023)", "Film (2023)_remux.mkv", "Film (2023) - direct play.mkv"), Together, Copy, ""},
		{"underscore is left to cleaning on 10", movie("10.11.0", "Film (2023)", "Film (2023)_remux.mkv", "Film (2023) - direct play.mkv"), Uncertain, Copy, ""},
		{"dot is left to cleaning without a version", movie("", "Film (2023)", "Film (2023).remux.mkv", "Film (2023) - direct play.mkv"), Uncertain, "", ""},
		{"case-insensitive folder prefix", movie("12.4.0", "Film (2023)", "FILM (2023) - Remux.mkv", "Film (2023) - direct play.mkv"), Together, Copy, ""},
		{"another file that does not start with the folder splits it", movie("12.4.0", "Film (2023)", "Film (2023) - Remux.mkv", "Film (2023) - direct play.mkv", "trailer.mkv"), Separate, Original, "trailer"},
		{"a higher resolution wins over name order", movie("12.4.0", "Film (2023)", "Film (2023) - remux 1080p.mkv", "Film (2023) - 2160p direct play.mkv"), Together, Copy, "higher resolution"},
		{"digits compare as numbers", movie("12.4.0", "Film (2023)", "Film (2023) - cut 10.mkv", "Film (2023) - cut 9 direct play.mkv"), Together, Copy, ""},
		{"a third file named like the folder plays first", movie("12.4.0", "Film (2023)", "Film (2023) - Remux.mkv", "Film (2023) - direct play.mkv", "Film (2023).mkv"), Together, Uncertain, "named exactly like the folder"},
		{"an order decided outside ASCII is uncertain", movie("12.4.0", "Film (2023)", "Film (2023) - Édition.mkv", "Film (2023) - direct play.mkv"), Together, Uncertain, "language rules"},
		{"two files named like the folder tie", movie("12.4.0", "Film (2023)", "Film (2023).mkv", "Film (2023) - direct play.mkv", "Film (2023).mp4"), Together, Uncertain, "more than one file"},
		{"an unordered pair of other files leaves the default uncertain", movie("12.4.0", "Film (2023)", "Film (2023) - Remux.mkv", "Film (2023) - direct play.mkv", "Film (2023) - Extended.mkv", "Film (2023) - À propos.mkv"), Together, Uncertain, "language rules"},
		{"an unordered pair below a certain winner does not matter", movie("12.4.0", "Film (2023)", "Film (2023) - Remux.mkv", "Film (2023) - 2160p direct play.mkv", "Film (2023) - Édition.mkv"), Together, Copy, "higher resolution"},
		{"an order decided by a comma is uncertain", movie("12.4.0", "Film (2023)", "Film (2023) - a,b.mkv", "Film (2023) - a b.mkv"), Together, Uncertain, ""},
		{"a non-ASCII folder name matches", movie("12.4.0", "Ölfilm (2023)", "ölfilm (2023) - Remux.mkv", "Ölfilm (2023) - direct play.mkv"), Together, Copy, ""},
	}
	for _, c := range cases {
		if c.got.Tile != c.tile || (c.def != "" && c.got.DefaultVersion != c.def) || !strings.Contains(c.got.TileReason+c.got.DefaultReason, c.inReason) {
			t.Errorf("%s: %+v", c.name, c.got)
		}
	}
}

func TestOtherServersAndUnknownKindAreUncertain(t *testing.T) {
	for _, in := range []Input{
		{Kind: diagnose.KindMovie, ServerKind: "emby", ServerVersion: "4.8", Folder: "F", Original: "F.mkv", Copy: "F - direct play.mkv"},
		{Kind: diagnose.KindMovie, ServerKind: "plex", Folder: "F", Original: "F.mkv", Copy: "F - direct play.mkv"},
		{Kind: "", ServerKind: "jellyfin", ServerVersion: "12.4.0", Folder: "F", Original: "F.mkv", Copy: "F - direct play.mkv"},
	} {
		if got := Predict(in); got.Tile != Uncertain || got.DefaultVersion != Uncertain || got.TileReason == "" {
			t.Errorf("%+v: %+v", in, got)
		}
	}
}

func TestMajor(t *testing.T) {
	for v, want := range map[string]int{"12.4.0": 12, "10.11.0": 10, "v12": 12, "": 0, "abc": 0, " 12.0 ": 12} {
		if got := major(v); got != want {
			t.Errorf("major(%q) = %d, want %d", v, got, want)
		}
	}
}
