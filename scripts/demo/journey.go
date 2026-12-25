package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// The new-user journey (docs/decisions/2026-12-22-new-user-journey.md) as views of the running demo: every
// step of set-up and every state of Home, one address each, listed on "/". The demo itself is always
// mid-way, and its files are empty stand-ins on a disk that may not be able to replace one, so a view stands
// between the browser and playdocarr and changes what a few API answers say. It is for looking at: a write is
// refused, except the few clicks that lead to the next view.

type obj = map[string]any

// view is one screen: where it opens, what this browser remembers, and the answers it changes, by API path.
type view struct {
	name, title, page string
	browser           map[string]string
	edits             map[string]func(any) any
	next              map[string]string // "METHOD path" of a click -> the view it leads to
}

func to(v any) func(any) any { return func(any) any { return v } }

// set changes keys of an answer and keeps the rest.
func set(kv obj) func(any) any {
	return func(a any) any {
		m, _ := a.(obj)
		if m == nil {
			m = obj{}
		}
		for k, v := range kv {
			if in, ok := v.(obj); ok {
				v = set(in)(m[k])
			}
			m[k] = v
		}
		return m
	}
}

// libraries sets what each library does with originals, and lets the disk replace.
func libraries(choice, preset string) (originals, placement func(any) any) {
	each := func(a any, f func(obj)) any {
		m, _ := a.(obj)
		libs, _ := m["libraries"].([]any)
		for _, l := range libs {
			f(l.(obj))
		}
		return a
	}
	originals = func(a any) any {
		return each(a, func(l obj) {
			l["preset"], l["shared_path"] = preset, nil
			l["originals"] = obj{"choice": choice, "keep_original_days": 14}
			if choice == "replace" {
				l["shared_path"] = false
				l["originals"] = obj{"choice": choice, "keep_original_days": 3, "auto_purge": true, "replace_when": "per_film"}
			}
		})
	}
	placement = func(a any) any {
		return each(a, func(l obj) {
			set(obj{"settings": obj{"preset": preset}})(l)
			ps, _ := l["allowed_presets"].([]any)
			for _, p := range ps {
				set(obj{"allowed": true, "filesystem_supports": true, "reason": ""})(p)
			}
		})
	}
	return originals, placement
}

// replaceIs is GET /settings/replace with this answer.
func replaceIs(answer string, kv obj) func(any) any {
	choice := map[string]string{"yes": "replace", "no": "report_only", "custom": "replace", "": "report_only"}[answer]
	return to(set(kv)(obj{"answer": answer, "undo_days": 14, "ask_torrents": false, "expired": obj{"count": 0, "bytes": 0},
		"libraries": []any{obj{"root": demoLibrary + "/movies", "choice": choice}, obj{"root": demoLibrary + "/shows", "choice": choice}}}))
}

// demoLibrary stands for the temporary directory in what a view shows.
const demoLibrary = "/library"

var demoTemp = regexp.MustCompile(`(/private)?/tmp/dpd-demo\.[A-Za-z0-9]+/media`)

// journeyViews are the screens in the order a new user meets them.
func journeyViews(now time.Time) []view {
	const (
		setup, media, originals, placement = "/settings", "/devices", "/settings/originals", "/settings/placement"
		workPath, fixes, decisions         = "/settings/work", "/fixes", "/decisions"
		answer, run                        = "/settings/replace", "/settings/replace/run"
	)
	type edits = map[string]func(any) any
	merge := func(ms ...edits) edits {
		out := edits{}
		for _, m := range ms {
			for k, f := range m {
				out[k] = f
			}
		}
		return out
	}
	unanswered, unansweredP := libraries("report_only", "report_only")
	replaces, replacesP := libraries("replace", "wait_for_one_link")
	night := time.Date(now.Year(), now.Month(), now.Day()+1, 1, 0, 0, 0, now.Location())
	closed := set(obj{"status": obj{"open": false, "reason": "outside the fix hours", "next_open": night}})
	stage := func(name string, kv obj) func(any) any { return to(set(kv)(obj{"stage": name})) }
	// A new server: nothing asked, nothing fixed, no other app connected.
	fresh := edits{originals: unanswered, placement: unansweredP, workPath: closed, decisions: set(obj{"decisions": []any{}, "total": 0}),
		fixes:                   set(obj{"fixes": []any{}, "counts": obj{}, "totals": obj{}, "awaiting_confirmation": []any{}}),
		"/settings/connections": set(obj{"arr": []any{}, "qbittorrent": nil}), "/plans": set(obj{"plans": []any{}}),
		setup: set(obj{"media_server": obj{"source": "saved", "editable": true}}), "/purge": set(obj{"items": []any{}}),
		"/originals": to(obj{"items": []any{}, "waiting": []any{}, "frees_bytes": 0}), "/tokens": to(obj{"tokens": []any{}}),
		answer: replaceIs("", nil), run: stage("off", nil)}
	yes := merge(fresh, edits{originals: replaces, placement: replacesP, answer: replaceIs("yes", nil), run: stage("going", nil)})
	no := merge(fresh, edits{answer: replaceIs("no", nil)})
	job := func(state string, more obj) obj {
		return set(more)(obj{"id": "demo-first", "source_id": "f1", "item_id": "f1", "title": "Paper Moons (2019)", "remedy": "dv_p7_mel_to_p81", "size": 38_000_000_000, "state": state,
			"canary": true, "outside_window": true, "queued_at": now.Add(-2 * time.Hour)}).(obj)
	}
	jobs := func(xs ...obj) func(any) any {
		list := []any{}
		for _, x := range xs {
			list = append(list, x)
		}
		return set(obj{"fixes": list, "counts": obj{}, "totals": obj{}, "awaiting_confirmation": []any{}})
	}
	replaced := func(id, title string, ago time.Duration) obj {
		return job("done", obj{"id": id, "title": title, "canary_state": "passed", "undoable": true, "finished_at": now.Add(-ago),
			"result": obj{"replaced": true, "sibling": demoLibrary + "/movies/" + title + ".mkv"}})
	}
	held := func(id string, at time.Time) obj {
		return obj{"kind": "held_original", "fix_id": id, "state": "waiting", "eligible_at": at}
	}
	fixed := edits{fixes: jobs(replaced("a", "Paper Moons (2019)", 9*time.Hour), replaced("b", "Harbour Lights (2017)", 33*time.Hour)),
		"/purge": set(obj{"items": []any{held("a", now.Add(327*time.Hour)), held("b", now.Add(303*time.Hour))}})}
	noServer := set(obj{"media_server": obj{"source": "none", "url": "", "api_key_set": false, "editable": true, "version_known": false}})
	noDevice, noReport := set(obj{"devices": []any{}}), set(obj{"reports": []any{}})
	return []view{
		{name: "step-2-server", title: "Step 2: the media server", page: "#/setup", edits: merge(fresh, edits{setup: noServer, media: noDevice, "/reports": noReport}),
			next: map[string]string{"PUT /settings/media-server": "step-3-device"}},
		{name: "step-3-device", title: "Step 3: the device", page: "#/setup?s=2", edits: merge(fresh, edits{media: noDevice, "/reports": noReport}),
			next: map[string]string{"POST /devices": "step-4-question"}},
		{name: "step-4-question", title: "Step 4: the question", page: "#/setup?s=3", edits: fresh, next: map[string]string{"PUT /settings/replace": "home-working"}},
		{name: "step-4-torrents", title: "Step 4: nothing tells about torrents", page: "#/setup?s=3", edits: merge(fresh, edits{answer: replaceIs("", obj{"ask_torrents": true})})},
		{name: "step-4-blocked", title: "Step 4: the folders cannot replace", page: "#/setup?s=3", edits: merge(fresh, edits{answer: replaceIs("", obj{"libraries": []any{
			obj{"root": demoLibrary + "/movies", "choice": "report_only", "blocked": "filesystem", "why": "its filesystem refused to swap two files safely"}}})})},
		{name: "step-4-expired", title: "Step 4: older originals would go", page: "#/setup?s=3", edits: merge(fresh, edits{answer: replaceIs("", obj{"expired": obj{"count": 3, "bytes": 120_000_000_000}})})},
		{name: "home-setup", title: "Home: no device", page: "#/home", edits: merge(fresh, edits{media: noDevice, "/reports": noReport})},
		{name: "home-question", title: "Home: the question is open", page: "#/home", edits: fresh, next: map[string]string{"PUT /settings/replace": "home-working"}},
		{name: "home-checking", title: "Home: the library is being read", page: "#/home", edits: merge(yes, edits{"/reports": noReport, run: stage("checking", nil)})},
		{name: "home-reading", title: "Home: the films are being read", page: "#/home", edits: merge(yes, edits{run: stage("reading", obj{"unread": 12})})},
		{name: "home-working", title: "Home: a film waits its turn", page: "#/home", edits: merge(yes, edits{fixes: jobs(job("queued", nil))})},
		{name: "home-running", title: "Home: a fix runs", page: "#/home", edits: merge(yes, edits{fixes: jobs(job("running", nil), job("queued", obj{"id": "n"}))})},
		{name: "home-blocked", title: "Home: not enough space", page: "#/home", edits: merge(yes, edits{run: stage("blocked", obj{"code": "no_space", "message": "the smallest test film needs 21 GB more free space"})})},
		{name: "home-not-found", title: "Home: the files are elsewhere", page: "#/home", edits: merge(yes, edits{run: stage("blocked", obj{"code": "files_not_found", "message": "/data/movies/A Film (2024)/A Film (2024).mkv"})})},
		{name: "home-stopped", title: "Home: a person pressed Stop", page: "#/home", edits: merge(yes, edits{run: stage("paused", nil)})},
		{name: "home-morning", title: "Home: the morning after", page: "#/home", edits: edits{originals: replaces, placement: replacesP, workPath: closed, answer: replaceIs("yes", nil), run: stage("going", nil), decisions: onlyCanary}},
		{name: "home-steady", title: "Home: nothing asks", page: "#/home", edits: merge(yes, fixed)},
		{name: "home-listing", title: "Home: list only", page: "#/home", edits: no},
		{name: "home-paused", title: "Home: list only, originals held", page: "#/home", edits: merge(no, fixed)},
		{name: "home-custom", title: "Home: custom per library", page: "#/home", edits: merge(yes, edits{answer: replaceIs("custom", nil), run: stage("off", nil)})},
		{name: "home-failed", title: "Home: a fix did not finish", page: "#/home", edits: merge(yes, edits{fixes: jobs(job("failed", obj{"reason": "the copy did not pass its checks, so it was not published", "finished_at": now.Add(-9 * time.Hour)}))})},
		{name: "home-fixes-off", title: "Home: fixes are off", page: "#/home", edits: merge(yes, edits{"/health": set(obj{"fixes": obj{"on": false, "off": []any{obj{"code": "library_read_only", "reason": "read-only"}}}})})},
		{name: "home-error", title: "Home: something could not be read", page: "#/home", edits: merge(yes, edits{fixes: nil})},
		{name: "home-not-owner", title: "Home: not the owner", page: "#/home", edits: merge(yes, edits{"/whoami": to(obj{"name": "tablet", "role": "read"})})},
		{name: "settings", title: "Settings", page: "#/settings", edits: yes},
		{name: "settings-connected", title: "Settings: everything connected", page: "#/settings", edits: merge(yes, edits{"/settings/connections": func(a any) any { return a }})},
		{name: "library", title: "Library", page: "#/library"},
		{name: "report", title: "What can be fixed", page: "#/report"},
		{name: "activity", title: "Activity", page: "#/activity"},
		{name: "plans", title: "Activity: plans", page: "#/activity?t=plans"},
		{name: "history", title: "Activity: history", page: "#/activity?t=history"},
		{name: "plan", title: "One plan", page: "#/plans/demo-plan-1"},
		{name: "decisions", title: "Open questions", page: "#/decisions"},
		{name: "devices", title: "Devices", page: "#/devices"},
		{name: "help", title: "Help", page: "#/help"},
		{name: "settings-advanced", title: "Settings: advanced", page: "#/settings", browser: map[string]string{"dpd_settings_advanced": "1"}, edits: yes},
	}
}

// onlyCanary keeps the open questions about a test film.
func onlyCanary(a any) any {
	m, _ := a.(obj)
	ds, _ := m["decisions"].([]any)
	ds = slices.DeleteFunc(ds, func(d any) bool { return d.(obj)["kind"] != "canary" })
	m["decisions"], m["total"] = ds, len(ds)
	return m
}

// journeyHandler serves the views over the playdocarr at base.
func journeyHandler(base string, now time.Time) http.Handler {
	views := journeyViews(now)
	target, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	director := proxy.Director
	proxy.Director = func(r *http.Request) {
		director(r)
		r.Host = target.Host
		r.Header.Del("Accept-Encoding")
	}
	var mu sync.Mutex
	cur := views[0]
	mux := http.NewServeMux()
	mux.HandleFunc("GET /demo/{$}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "<!doctype html><meta name=viewport content='width=device-width'><title>The new-user journey</title><h1>The new-user journey</h1><ol>")
		for _, v := range views {
			fmt.Fprintf(w, "<li><a href='/demo/%s'>%s</a></li>", v.name, v.title)
		}
		fmt.Fprint(w, "</ol>")
	})
	mux.HandleFunc("GET /demo/{name}", func(w http.ResponseWriter, r *http.Request) {
		i := slices.IndexFunc(views, func(v view) bool { return v.name == r.PathValue("name") })
		if i < 0 {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		cur = views[i]
		mu.Unlock()
		mem, _ := json.Marshal(views[i].browser)
		page, _ := json.Marshal("/" + views[i].page)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><script>localStorage.clear();for(const[k,v]of Object.entries(%s||{}))localStorage.setItem(k,v);location.replace(%s)</script>", mem, page)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path, isAPI := strings.CutPrefix(r.URL.Path, "/api/v1")
		if !isAPI {
			proxy.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		v := cur
		mu.Unlock()
		if r.Method != http.MethodGet {
			next := slices.IndexFunc(views, func(x view) bool { return x.name == v.next[r.Method+" "+path] })
			w.Header().Set("Content-Type", "application/json")
			if next < 0 {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":"demo_view","message":"This is a view of the demo: nothing is saved here."}`)
				return
			}
			mu.Lock()
			cur = views[next]
			mu.Unlock()
			_, _ = io.WriteString(w, `{"connected_to":"Demo Media Server","media_server":{},"fixes":[]}`)
			return
		}
		rec := &answer{h: http.Header{}, code: 200}
		proxy.ServeHTTP(rec, r)
		body := demoTemp.ReplaceAll(rec.b.Bytes(), []byte(demoLibrary))
		if edit, ok := v.edits[path]; ok {
			if edit == nil {
				rec.code, body = 500, []byte(`{"error":"store_error","message":"the local database could not be read"}`)
			} else {
				var a any
				_ = json.Unmarshal(body, &a)
				if rec.code >= 400 {
					a = nil
				}
				rec.code = 200
				body, _ = json.Marshal(edit(a))
			}
			rec.h.Set("Content-Type", "application/json")
		}
		rec.h.Del("Content-Length")
		for k, vs := range rec.h {
			w.Header()[k] = vs
		}
		w.WriteHeader(rec.code)
		_, _ = w.Write(body)
	})
	return mux
}

// answer holds playdocarr's answer until the view has changed it.
type answer struct {
	h    http.Header
	code int
	b    bytes.Buffer
}

func (a *answer) Header() http.Header         { return a.h }
func (a *answer) WriteHeader(c int)           { a.code = c }
func (a *answer) Write(p []byte) (int, error) { return a.b.Write(p) }
