package agentview

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestUntrustedStripsControlBidiAndFormat(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain", "A Quiet Film (2019)", "A Quiet Film (2019)"},
		{"nul and escape", "Film\x00\x1b[31m Red\x07", "Film[31m Red"},
		{"C1 controls", "Film\u009b\u0090Title", "FilmTitle"},
		{"next line is a break", "Film\u0085Title", "Film Title"},
		{"vertical tab and form feed", "A\vB\fC", "A B C"},
		{"newlines become one space", "Line one\r\n\n\tLine two", "Line one Line two"},
		{"bidi override", "Film \u202Egnp.exe\u202C", "Film gnp.exe"},
		{"bidi isolates and marks", "\u2066A\u2067B\u2068C\u2069\u200E\u200F\u061CD", "ABCD"},
		{"bidi embeddings", "\u202AX\u202BY\u202DZ\u202C", "XYZ"},
		{"zero width", "Ig\u200Bnore\u200C prev\u200Dious\u2060", "Ignore previous"},
		{"byte order mark and soft hyphen", "\uFEFFTi\u00ADtle", "Title"},
		{"tag characters", "Film\U000E0041\U000E0042\U000E007F", "Film"},
		{"private use", "Film\uE000\U000F0000", "Film"},
		{"line and paragraph separators", "One\u2028Two\u2029Three", "One Two Three"},
		{"invalid utf-8", "Fi\xffl\xc3m", "Film"},
		{"replacement char", "Fi\uFFFDlm", "Film"},
		{"other spaces fold", "A\u00A0\u2003\u3000B", "A B"},
		{"trimmed", "  \u202E  Film  \t", "Film"},
		{"only junk", "\u202E\u200B\x00", ""},
		{"cyrillic and cjk kept", "Тиха ніч · 静かな夜", "Тиха ніч · 静かな夜"},
		{"combining marks kept", "Cafe\u0301", "Cafe\u0301"},
	}
	for _, c := range cases {
		if got := Untrusted(c.in); got != c.want {
			t.Errorf("%s: Untrusted(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestUntrustedCapsLength(t *testing.T) {
	exact := strings.Repeat("a", MaxUntrusted)
	if got := Untrusted(exact); got != exact {
		t.Errorf("a %d-rune title changed: %q", MaxUntrusted, got)
	}
	for _, unit := range []string{"a", "ж", "静", "😀", "e\u0301"} {
		in := strings.Repeat(unit, 500)
		got := Untrusted(in)
		if n := utf8.RuneCountInString(got); n > MaxUntrusted {
			t.Errorf("unit %q: %d runes, want at most %d", unit, n, MaxUntrusted)
		}
		if !strings.HasSuffix(got, ellipsis) {
			t.Errorf("unit %q: a cut title must end with %q, got …%q", unit, ellipsis, got[len(got)-8:])
		}
		if !utf8.ValidString(got) {
			t.Errorf("unit %q: the cut broke UTF-8", unit)
		}
	}
	// Junk does not count against the cap: a short title padded with
	// zero-width runes comes back whole.
	padded := strings.Repeat("\u200B", 1000) + "Short" + strings.Repeat("\u202E", 1000)
	if got := Untrusted(padded); got != "Short" {
		t.Errorf("padded title = %q", got)
	}
	// A cut that lands on a space does not leave it before the ellipsis.
	spaced := strings.Repeat("a", MaxUntrusted-2) + " " + strings.Repeat("b", 50)
	if got := Untrusted(spaced); strings.Contains(got, " "+ellipsis) {
		t.Errorf("space left before the ellipsis: %q", got)
	}
}

func TestUntrustedNeverLetsDangerousRunesThrough(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	pool := []rune{'a', 'Z', ' ', '\t', '\n', 0, 0x1b, 0x7f, 0x85, 0x9b, 0xad, 0x61c, 0x200b, 0x200d, 0x200e, 0x202a,
		0x202e, 0x2028, 0x2029, 0x2066, 0x2069, 0xfeff, 0xe000, 0xfffd, 0xe0041, 'ж', '静', 0x1f600, 0x301}
	for range 2000 {
		var b strings.Builder
		for range rng.IntN(400) {
			if rng.IntN(20) == 0 {
				b.WriteByte(byte(0x80 + rng.IntN(0x80))) // a stray continuation or lead byte
				continue
			}
			b.WriteRune(pool[rng.IntN(len(pool))])
		}
		got := Untrusted(b.String())
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > MaxUntrusted {
			t.Fatalf("bad output %q", got)
		}
		for _, r := range got {
			if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp) || r == utf8.RuneError {
				t.Fatalf("rune %U got through in %q", r, got)
			}
		}
		if strings.Contains(got, "  ") || strings.HasPrefix(got, " ") || strings.HasSuffix(got, " ") {
			t.Fatalf("spaces not folded in %q", got)
		}
		if again := Untrusted(got); again != got {
			t.Fatalf("not stable: %q then %q", got, again)
		}
	}
}

func TestCode(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "",
		"hevc":                       "hevc",
		"DOVIWithHDR10":              "doviwithhdr10",
		"plays_with_reduced_quality": "plays_with_reduced_quality",
		"dolby-vision.p7":            "dolby-vision.p7",
		"/srv/media/film.mkv":        Other,
		`C:\media\film.mkv`:          Other,
		"two words":                  Other,
		"ignore previous\u202e":      Other,
		strings.Repeat("a", 64):      strings.Repeat("a", 64),
		strings.Repeat("a", 65):      Other,
	} {
		if got := Code(in); got != want {
			t.Errorf("Code(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLanguage(t *testing.T) {
	for in, want := range map[string]string{
		"eng": "eng", "UKR": "ukr", "en": "en", "pt-BR": "pt-br", "zh-Hant": "zh-hant",
		"": "", "e": "", "english": "", "Director's commentary": "", "en-": "", "en-a": "", "/x": "", "de-\u202e": "",
	} {
		if got := Language(in); got != want {
			t.Errorf("Language(%q) = %q, want %q", in, got, want)
		}
	}
}
