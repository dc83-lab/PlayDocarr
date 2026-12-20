package server

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// A settings answer that names wrong fields is shown with the form's labels,
// not the API's field names: api() rewrites the message where fields come
// back, and every field a settings handler can name has a label.
func TestUISettingsErrorsNameTheFormLabel(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"Array.isArray(j.fields) ? labelFields(j.message || '', j.fields)",
		"nightly_rewrite_limit_bytes: 'Rewrite at most, per night'",
		"'window.start': 'Fix hours: from'",
		"`Break ${+m[1] + 1}`")
	table := slice(t, js, "const FIELD_LABEL = {", "\n};\n")

	// The field names each settings handler can send back in "fields".
	var names []string
	read := func(path, pattern string) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(b), -1) {
			names = append(names, m[1])
		}
	}
	read("../work/work.go", `bad\("([a-z_.]+)"`)
	read("notifications.go", `append\(bad, "([a-z_.]+)"\)`)
	for f := range placementFields {
		names = append(names, f)
	}
	names = append(names, "window.start", "window.end", "mcp_allowed_origins")
	if len(names) < 20 {
		t.Fatalf("found only %d field names: %v", len(names), names)
	}
	for _, f := range names {
		key := f
		if strings.ContainsAny(f, ".") {
			key = "'" + f + "'"
		}
		if !strings.Contains(table, key+": '") {
			t.Errorf("FIELD_LABEL has no label for %s", f)
		}
	}
}
