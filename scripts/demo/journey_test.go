package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Every view of the journey opens its page, changes the answers it names, and
// writes nothing: a click that is not part of the journey never reaches playdocarr.
func TestJourneyViews(t *testing.T) {
	writes := 0
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes++
		}
		_, _ = io.WriteString(w, `{"libraries":[{"root":"/tmp/dpd-demo.Ab12/media/movies"}],"decisions":[{"kind":"canary"},{"kind":"lossy"}]}`)
	}))
	defer service.Close()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	s := httptest.NewServer(journeyHandler(service.URL, now))
	defer s.Close()
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(s.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	names := map[string]bool{}
	for _, v := range journeyViews(now) {
		if names[v.name] {
			t.Errorf("two views named %s", v.name)
		}
		names[v.name] = true
		if code, body := get("/demo/" + v.name); code != 200 || !strings.Contains(body, strings.TrimPrefix(v.page, "#")) {
			t.Errorf("%s: %d %s", v.name, code, body)
		}
		for path, edit := range v.edits {
			code, body := get("/api/v1" + path)
			if want := 200; edit == nil {
				want = 500
				if code != want {
					t.Errorf("%s %s: %d, want %d", v.name, path, code, want)
				}
			} else if code != want || !json.Valid([]byte(body)) || strings.Contains(body, "dpd-demo") {
				t.Errorf("%s %s: %d %s", v.name, path, code, body)
			}
		}
	}
	for _, v := range journeyViews(now) {
		for click, next := range v.next {
			if !names[next] {
				t.Errorf("%s: %s leads to no view %s", v.name, click, next)
			}
		}
	}
	// A yes leads on; any other write is refused.
	get("/demo/home-question")
	put, _ := http.NewRequest("PUT", s.URL+"/api/v1/settings/replace", strings.NewReader("{}"))
	resp, err := http.DefaultClient.Do(put)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("allow: %v %v", resp, err)
	}
	if _, body := get("/api/v1/fixes"); !strings.Contains(body, `"state":"queued"`) {
		t.Errorf("after the yes nothing is queued: %s", body)
	}
	if resp, err = http.Post(s.URL+"/api/v1/plans", "application/json", strings.NewReader("{}")); err != nil || resp.StatusCode != 409 {
		t.Errorf("another write: %v %v", resp, err)
	}
	if writes != 0 {
		t.Errorf("%d writes reached playdocarr", writes)
	}
}
