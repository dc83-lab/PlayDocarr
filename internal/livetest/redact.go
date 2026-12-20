package livetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	hex32     = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	uuidForm  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	digits    = regexp.MustCompile(`^[0-9]+$`)
	timeStart = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}`)
	extension = regexp.MustCompile(`\.[A-Za-z0-9]{1,5}$`)
)

// fakes hands out invented values, the same fake for the same original, so
// that references between answers (a session's item id, a source id equal to
// its item's) still hold in a recording.
type fakes struct {
	ids, names, paths, files map[string]string
	n                        int
}

func newFakes() *fakes {
	return &fakes{ids: map[string]string{}, names: map[string]string{}, paths: map[string]string{}, files: map[string]string{}}
}

func (f *fakes) next(m map[string]string, orig string, make func(n int) string) string {
	if v, ok := m[orig]; ok {
		return v
	}
	f.n++
	m[orig] = make(f.n)
	return m[orig]
}

// id keeps the form of the original: a number stays a number, digits stay
// digits, 32 hex digits and a UUID keep their layout.
func (f *fakes) id(orig string) string {
	return f.next(f.ids, orig, func(n int) string {
		switch {
		case digits.MatchString(orig):
			return strconv.Itoa(100000 + n)
		case hex32.MatchString(orig):
			return fmt.Sprintf("%032x", 0xdc000000+n)
		case uuidForm.MatchString(orig):
			return fmt.Sprintf("00000000-0000-4000-8000-%012x", n)
		}
		return fmt.Sprintf("id-%d", n)
	})
}

func (f *fakes) name(orig string) string {
	return f.next(f.names, orig, func(n int) string { return fmt.Sprintf("Name %d", n) })
}

func (f *fakes) path(orig string) string {
	return f.next(f.paths, orig, func(n int) string {
		return fmt.Sprintf("/media/library/file-%d%s", n, extension.FindString(lastSegment(orig)))
	})
}

func (f *fakes) file(orig string) string {
	return f.next(f.files, orig, func(n int) string {
		return fmt.Sprintf("file-%d%s", n, extension.FindString(lastSegment(orig)))
	})
}

func lastSegment(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// fakeTime keeps a timestamp's layout and invents its value:
// "2024-05-06T07:08:09.1234567Z" → "2026-01-01T00:00:00.0000000Z".
func fakeTime(orig string) string {
	if !timeStart.MatchString(orig) {
		return "2026-01-01T00:00:00Z"
	}
	rest := []byte(orig[19:])
	for i, c := range rest {
		if c >= '0' && c <= '9' {
			rest[i] = '0'
		}
	}
	return "2026-01-01T00:00:00" + string(rest)
}

// originals are the replaced values long enough to look for in a recording
// as a last check: a short one ("1", "TV") could match by chance.
func (f *fakes) originals() []string {
	var out []string
	for o := range f.paths {
		if len(o) >= 4 {
			out = append(out, o)
		}
	}
	for _, m := range []map[string]string{f.names, f.ids} {
		for o := range m {
			if len(o) >= 8 {
				out = append(out, o)
			}
		}
	}
	return out
}

// redactAnswer keeps only the fields the adapter decodes, replaces each
// value by its rule, cuts top-level lists to maxList entries and sets their
// counts to match.
func redactAnswer(ep *endpoint, b []byte, fk *fakes) ([]byte, error) {
	v, err := decode(b)
	if err != nil {
		return nil, err
	}
	root := v
	if ep.Wrap != "" {
		obj, _ := v.(map[string]any)
		inner, _, _ := lookup(obj, ep.Wrap)
		root = inner
	}
	root = prune(ep, root, "", fk)
	switch r := root.(type) {
	case []any:
		if len(r) > maxList {
			root = r[:maxList]
		}
	case map[string]any:
		for k, val := range r {
			if l, ok := val.([]any); ok && len(l) > maxList {
				r[k] = l[:maxList]
			}
		}
		for count, list := range ep.Counts {
			if _, ck, ok := lookup(r, count); ok {
				l, _, _ := lookup(r, list)
				items, _ := l.([]any)
				r[ck] = json.Number(strconv.Itoa(len(items)))
			}
		}
	}
	if ep.Wrap != "" {
		root = map[string]any{ep.Wrap: root}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// prune walks v, which sits at prefix ("" the root, "[]" a root list's
// entry, "Items[]" an entry of Items), and returns it with every field the
// adapter does not decode removed and every value redacted. A value of the
// wrong type is dropped (null): what is in it is unknown, so it is not kept.
func prune(ep *endpoint, v any, prefix string, fk *fakes) any {
	if prefix == "" && len(ep.fields) > 0 && strings.HasPrefix(ep.fields[0].path, "[]") {
		items, ok := v.([]any)
		if !ok {
			return nil
		}
		for i := range items {
			items[i] = prune(ep, items[i], "[]", fk)
		}
		return items
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	for k, val := range obj {
		f := ep.byLower[strings.ToLower(join(prefix, k))]
		if f == nil {
			delete(obj, k)
			continue
		}
		switch {
		case f.children && f.typ == tObject:
			obj[k] = prune(ep, val, f.path, fk)
		case f.children:
			items, ok := val.([]any)
			if !ok {
				obj[k] = nil
				continue
			}
			for i := range items {
				items[i] = prune(ep, items[i], f.path+"[]", fk)
			}
		case f.typ == tArray:
			items, ok := val.([]any)
			if !ok {
				obj[k] = nil
				continue
			}
			for i := range items {
				items[i] = apply(ep.Rules[f.path], items[i], fk)
			}
		default:
			obj[k] = apply(ep.Rules[f.path], val, fk)
		}
	}
	return obj
}

// profileKeys are the parts of a device profile a recording keeps: what the
// player plays, never what names it.
var profileKeys = []string{"DirectPlayProfiles", "TranscodingProfiles", "ContainerProfiles", "CodecProfiles",
	"SubtitleProfiles", "ResponseProfiles", "MaxStreamingBitrate", "MaxStaticBitrate",
	"MusicStreamingTranscodingBitrate", "MaxStaticMusicBitrate"}

// apply redacts one value by its rule.
func apply(k Kind, v any, fk *fakes) any {
	if v == nil {
		return nil
	}
	if k == Keep {
		return v
	}
	if k == Profile {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		out := map[string]any{}
		for _, key := range profileKeys {
			if x, ok := obj[key]; ok {
				out[key] = x
			}
		}
		return out
	}
	if n, ok := v.(json.Number); ok {
		switch k {
		case ID:
			return json.Number(fk.id(n.String()))
		case Size:
			fk.n++
			return json.Number(strconv.Itoa(1000000000 + 1000*fk.n))
		}
		return nil
	}
	s, ok := v.(string)
	if !ok {
		return nil
	}
	if s == "" {
		return s
	}
	switch k {
	case ID:
		return fk.id(s)
	case Name:
		return fk.name(s)
	case Path:
		return fk.path(s)
	case File:
		return fk.file(s)
	case Time:
		return fakeTime(s)
	}
	return nil
}
