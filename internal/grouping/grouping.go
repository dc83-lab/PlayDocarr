// Package grouping forecasts, before a side-by-side copy is written, whether
// the media server will show the copy and its original as one title (one
// tile with two versions) or as two, and which of the two it plays by
// default. It only reads names; the library scan after the copy is published
// settles it.
//
// The rules are Jellyfin's, as measured on Jellyfin 12.4 and cross-checked
// against 10.11 (docs/measurements/2026-12-06-jellyfin-12-version-grouping.md).
// Where those rules leave the answer to Jellyfin's own name cleaning, the
// forecast says "uncertain" instead of guessing.
package grouping

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// Tile forecasts.
const (
	Together  = "together"  // one title, two versions
	Separate  = "separate"  // two titles
	Uncertain = "uncertain" // the names alone do not decide it
)

// Default-version forecasts (also Uncertain).
const (
	Original = "original"
	Copy     = "copy"
)

// Input is what the forecast reads. File names carry their extension and no
// folder; Others are the folder's other video files as the latest report
// lists them (the original and the copy may be among them, they count once).
type Input struct {
	Kind          string // diagnose.KindMovie, KindEpisode, or "" when the server did not say
	ServerKind    string // "jellyfin", "emby", "plex"
	ServerVersion string // as the server states it, "" when unknown
	Folder        string // the name of the folder the original is in
	Others        []string
	Original      string
	Copy          string
	// Managers are the kinds of library manager connected to this service
	// (arr.KindRadarr, arr.KindSonarr); the advice names the matching one's
	// settings page. Only whether one is configured matters.
	Managers []string
}

// Forecast is the answer, each part with one plain-English reason.
type Forecast struct {
	Tile           string `json:"tile"`
	TileReason     string `json:"tile_reason"`
	DefaultVersion string `json:"default_version"`
	DefaultReason  string `json:"default_reason"`
	// TileAdvice says how the files would have to be named for the copy to
	// join the original's title, when a file name is what keeps it apart;
	// empty otherwise. It is advice only: this service never renames files.
	TileAdvice string `json:"tile_advice"`
}

// Predict forecasts the tile and the default version of a copy.
func Predict(in Input) Forecast {
	if !strings.EqualFold(in.ServerKind, "jellyfin") {
		return Forecast{Uncertain, "how " + serverName(in.ServerKind) + " groups versions has not been measured; the library scan will tell",
			Uncertain, "how " + serverName(in.ServerKind) + " picks the version it plays first has not been measured; the library scan will tell", ""}
	}
	switch in.Kind {
	case diagnose.KindEpisode:
		return episode(in, major(in.ServerVersion))
	case diagnose.KindMovie:
		return movie(in, major(in.ServerVersion))
	}
	return Forecast{Uncertain, "the media server did not say whether this is a movie or an episode; the library scan will tell",
		Uncertain, "the media server did not say whether this is a movie or an episode; the library scan will tell", ""}
}

func serverName(kind string) string {
	if kind == "" {
		return "this media server"
	}
	return strings.ToUpper(kind[:1]) + kind[1:]
}

// major is the first number of a version string, 0 when there is none.
func major(v string) int {
	head, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	n, err := strconv.Atoi(head)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func stem(name string) string { return strings.TrimSuffix(name, path.Ext(name)) }

func episode(in Input, v int) Forecast {
	orig, cp := stem(in.Original), stem(in.Copy)
	switch {
	case v == 0:
		return Forecast{Uncertain, "the Jellyfin version is not known, and only Jellyfin 12 and later group an episode's versions; the library scan will tell",
			Uncertain, "the Jellyfin version is not known; the library scan will tell", ""}
	case v < 12:
		return Forecast{Separate, "this Jellyfin version shows every file as its own episode, so the copy appears as a second episode",
			Original, "the copy is a separate episode; the original episode keeps playing the original", ""}
	case !strings.HasPrefix(cp, orig+" - "):
		return Forecast{Separate, "the copy's name does not carry the episode's own name, so Jellyfin takes it for a separate episode",
			Original, "the copy is a separate episode; the original episode keeps playing the original",
			advice([]string{in.Copy}, orig, "the episode's own name", "this episode", arr.KindSonarr, in.Managers)}
	}
	return Forecast{Tile: Together, TileReason: "the copy's name is the episode's own name followed by \" - \", which Jellyfin " + strconv.Itoa(v) +
		" groups as a second version of that episode; it may join only after a second library scan",
		DefaultVersion: Original, DefaultReason: "Jellyfin lists the original first for an episode named this way"}
}

// advice is the TileAdvice for the files that keep a copy apart: which
// files, that a file groups when its name is prefix alone or followed by
// " - " and a label (an example built from the real prefix, never from a
// naming template), and how a library manager of kind manager renames
// existing files. "" when no file is named.
func advice(files []string, prefix, prefixIs, item, manager string, managers []string) string {
	if len(files) == 0 || prefix == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(quoteList(files))
	if len(files) == 1 {
		b.WriteString(" is")
	} else {
		b.WriteString(" are")
	}
	fmt.Fprintf(&b, " what keeps the copy apart. A video groups with the others when its name is %s, %q, alone or followed by \" - \" and a label, for example %q. ",
		prefixIs, prefix, prefix+" - "+exampleLabel(files[0], prefix)+exampleExt(files[0]))
	name := arr.Name(manager)
	if slices.Contains(managers, manager) {
		fmt.Fprintf(&b, "%s can rename existing files: set its file naming format in %s's Settings → Media Management so the names follow that pattern, then use %s's rename action on %s.",
			name, name, name, item)
	} else {
		fmt.Fprintf(&b, "A library manager such as %s can rename existing files with its own naming format and its rename action.", name)
	}
	b.WriteString(" This service never renames files.")
	return b.String()
}

// quoteList quotes up to three names and counts the rest.
func quoteList(names []string) string {
	const shown = 3
	var q []string
	for i, n := range names {
		if i == shown {
			break
		}
		q = append(q, strconv.Quote(n))
	}
	s := strings.Join(q, ", ")
	if len(names) > shown {
		s += fmt.Sprintf(" and %d more", len(names)-shown)
	}
	return s
}

// exampleLabel is the label of the advice's example: the first bracketed tag
// that follows prefix in name ("Remux-2160p" in "<prefix> [Remux-2160p][DV]"),
// else "Remux-2160p".
func exampleLabel(name, prefix string) string {
	rest, ok := cutPrefixFold(stem(name), prefix)
	rest = strings.TrimSpace(rest)
	if ok && rest != "" {
		if end := map[byte]string{'[': "]", '(': ")"}[rest[0]]; end != "" {
			if inner, _, closed := strings.Cut(rest[1:], end); closed {
				if inner = strings.TrimSpace(inner); inner != "" && !strings.ContainsAny(inner, `/\`) {
					return inner
				}
			}
		}
	}
	return "Remux-2160p"
}

// exampleExt is name's extension, ".mkv" when it has none.
func exampleExt(name string) string {
	if e := path.Ext(name); e != "" {
		return e
	}
	return ".mkv"
}

func movie(in Input, v int) Forecast {
	names := folderNames(in)
	f := Forecast{Tile: Together, TileReason: "every video in the folder is named like the folder, alone or followed by " +
		separators(v) + ", which Jellyfin groups as versions of one film"}
	for _, n := range names {
		rest, ok := cutPrefixFold(n, in.Folder)
		if !ok {
			f.Tile, f.TileReason = Separate, fmt.Sprintf("%q does not start with the folder's name %q, so Jellyfin shows each file in this folder as its own film", n, in.Folder)
			break
		}
		if f.Tile == Together && !eligible(strings.TrimSpace(rest), v) {
			f.Tile, f.TileReason = Uncertain, fmt.Sprintf("after the folder's name, %q goes on with %q: Jellyfin's name cleaning decides whether that groups; the scan will tell", n, strings.TrimSpace(rest))
		}
	}
	if f.Tile != Together {
		var apart []string
		foreign := 0 // files not named like the folder at all
		for _, n := range folderFiles(in) {
			rest, ok := cutPrefixFold(stem(n), in.Folder)
			if !ok && n != in.Copy {
				foreign++
			}
			if !ok || !eligible(strings.TrimSpace(rest), v) {
				apart = append(apart, n)
			}
		}
		// Two or more files not named like the folder: a folder several
		// films share (a flat library), not one film's folder. Naming them
		// all after it would be wrong; no advice.
		if foreign < 2 {
			f.TileAdvice = advice(apart, in.Folder, "the folder's name", "this film", arr.KindRadarr, in.Managers)
		}
	}
	if f.Tile == Separate {
		f.DefaultVersion, f.DefaultReason = Original, "the copy gets a title of its own; the original's title keeps playing the original"
		return f
	}
	f.DefaultVersion, f.DefaultReason = defaultVersion(in, names)
	if f.Tile == Uncertain && f.DefaultVersion != Uncertain {
		f.DefaultReason = "if Jellyfin groups them: " + f.DefaultReason
	}
	return f
}

// separators is how a version's name may go on after the folder's name.
func separators(v int) string {
	if v >= 12 {
		return "\"-\", \"_\" or \".\""
	}
	return "\"-\""
}

// eligible: what follows the folder's name, spaces trimmed, certainly groups.
// "_" and "." do from Jellyfin 12; on an older or unknown version they are
// left to its name cleaning.
func eligible(rest string, v int) bool {
	if rest == "" || strings.HasPrefix(rest, "-") {
		return true
	}
	return v >= 12 && (strings.HasPrefix(rest, "_") || strings.HasPrefix(rest, "."))
}

// folderNames is every video stem in the folder, the original and the copy
// included, one per file: two files that differ only in their extension stay
// two entries, so a tie between them is not mistaken for one file.
func folderNames(in Input) []string {
	var out []string
	for _, n := range folderFiles(in) {
		out = append(out, stem(n))
	}
	return out
}

// folderFiles is every video file name in the folder, the original and the
// copy included, once each, in the order folderNames gives their stems.
func folderFiles(in Input) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range append(append([]string{}, in.Others...), in.Original, in.Copy) {
		if stem(n) != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// cutPrefixFold cuts prefix off s, comparing case-insensitively rune by rune.
func cutPrefixFold(s, prefix string) (string, bool) {
	for prefix != "" {
		if s == "" {
			return "", false
		}
		a, na := utf8.DecodeRuneInString(s)
		b, nb := utf8.DecodeRuneInString(prefix)
		if a != b && !strings.EqualFold(string(a), string(b)) {
			return "", false
		}
		s, prefix = s[na:], prefix[nb:]
	}
	return s, true
}

var resolution = regexp.MustCompile(`(?i)([0-9]{2}[0-9]+)[ip]`)

// res is the number of a name's first resolution token, 0 when it has none.
func res(name string) int {
	m := resolution.FindStringSubmatch(name)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

// defaultVersion says which version Jellyfin lists first: the one named
// exactly like the folder; else those with a resolution token, highest first;
// ties and the rest by case-insensitive name order, digits as numbers.
func defaultVersion(in Input, names []string) (string, string) {
	orig, cp := stem(in.Original), stem(in.Copy)
	var exact []string
	for _, n := range names {
		if strings.EqualFold(n, in.Folder) {
			exact = append(exact, n)
		}
	}
	switch {
	case len(exact) > 1:
		return Uncertain, fmt.Sprintf("more than one file is named exactly like the folder (%q); Jellyfin's choice between them is not decided by the names", in.Folder)
	case len(exact) == 1 && exact[0] == orig && orig != cp:
		return Original, "the original is named exactly like the folder, and Jellyfin plays that version first"
	case len(exact) == 1 && exact[0] == cp && orig != cp:
		return Copy, "the copy is named exactly like the folder, and Jellyfin plays that version first"
	case len(exact) == 1:
		return Uncertain, fmt.Sprintf("%q, another file in the folder, is named exactly like the folder and plays first", exact[0])
	}
	// The default is the one name that certainly comes before every other.
	first, unsure := "", ""
	for i, w := range names {
		wins := true
		for k, n := range names {
			if k == i {
				continue
			}
			c, why := before(w, n)
			if why != "" {
				if unsure == "" {
					unsure = why
				}
				wins = false
				break
			}
			if !c {
				wins = false
				break
			}
		}
		if wins {
			first = w
			break
		}
	}
	switch {
	case first == "":
		if unsure == "" {
			unsure = "the names alone do not decide which version Jellyfin lists first"
		}
		return Uncertain, unsure
	case first == orig:
		if res(orig) > 0 && res(orig) > res(cp) {
			return Original, "the original's name holds a higher resolution, and Jellyfin lists such versions first"
		}
		return Original, "the original's name sorts before the copy's, and Jellyfin lists versions in name order"
	case first == cp:
		if res(cp) > 0 && res(cp) > res(orig) {
			return Copy, "the copy's name holds a higher resolution, and Jellyfin lists such versions first: the copy becomes the default"
		}
		return Copy, "the copy's name sorts before the original's, and Jellyfin lists versions in name order: the copy becomes the default"
	}
	return Uncertain, fmt.Sprintf("%q, another file in the folder, comes before both and plays first", first)
}

// before says whether a goes before b, and why that is not certain ("" when
// it is): an order decided by a character outside ASCII letters, digits,
// spaces and -_.()[] depends on Jellyfin's culture-aware comparison.
func before(a, b string) (bool, string) {
	ra, rb := res(a), res(b)
	switch {
	case ra > rb:
		return true, ""
	case ra < rb:
		return false, ""
	}
	c, ok := compareNames(a, b)
	if !ok {
		return false, fmt.Sprintf("the order of %q and %q depends on characters whose order Jellyfin decides by language rules", a, b)
	}
	if c == 0 {
		return false, fmt.Sprintf("%q and %q differ only in letter case or extension, which leaves the order to Jellyfin", a, b)
	}
	return c < 0, ""
}

// rank orders the characters a forecast may judge, as a culture-aware
// comparison does: spaces, then punctuation, then digits, then letters.
// 0 means outside the set.
func rank(r rune) int {
	switch {
	case r == ' ':
		return 1
	case strings.ContainsRune("_-.()[]", r):
		return 2 + strings.IndexRune("_-.()[]", r)
	case r >= '0' && r <= '9':
		return 20 + int(r-'0')
	case r >= 'a' && r <= 'z':
		return 40 + int(r-'a')
	}
	return 0
}

// compareNames compares case-insensitively with digit runs as numbers. ok is
// false when the first difference involves a character outside the set rank
// knows.
func compareNames(a, b string) (c int, ok bool) {
	a, b = strings.ToLower(a), strings.ToLower(b)
	for a != "" && b != "" {
		if isDigit(a[0]) && isDigit(b[0]) {
			da, db := digitRun(a), digitRun(b)
			na, nb := strings.TrimLeft(da, "0"), strings.TrimLeft(db, "0")
			switch {
			case len(na) != len(nb):
				return sign(len(na) - len(nb)), true
			case na != nb:
				return strings.Compare(na, nb), true
			}
			a, b = a[len(da):], b[len(db):]
			continue
		}
		x, nx := utf8.DecodeRuneInString(a)
		y, ny := utf8.DecodeRuneInString(b)
		if x != y {
			x, y = unicode.ToLower(x), unicode.ToLower(y)
			if x == y {
				return 0, false
			}
			kx, ky := rank(x), rank(y)
			if kx == 0 || ky == 0 {
				return 0, false
			}
			return sign(kx - ky), true
		}
		a, b = a[nx:], b[ny:]
	}
	return sign(len(a) - len(b)), true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func digitRun(s string) string {
	i := 0
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return s[:i]
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
