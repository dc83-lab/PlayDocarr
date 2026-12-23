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

// firstFix is GET /first-fix on demo films: one test film with two others to choose from.
func firstFix(now time.Time, kv obj) func(any) any {
	const g = 1_000_000_000
	film := func(id, title string, size int, fits bool) obj {
		return obj{"item_id": id, "title": title, "root": demoLibrary + "/movies", "size_bytes": size * g, "need_bytes": size * g * 7 / 4, "fits": fits}
	}
	first := film("f1", "Paper Moons (2019)", 38, true)
	for k, v := range (obj{"kind": "dv_p7_to_p81", "kind_label": "The TV needs Dolby Vision profile 8.1", "loss": "", "needs_approval": false,
		"alternatives": []any{film("f2", "The Quiet Orchard (2020)", 45, true), film("f3", "Glass Harbour (2021)", 71, false)}}) {
		first[k] = v
	}
	return to(set(kv)(obj{"allowed": false, "accepted": "", "can_allow": true, "why_not": []any{}, "report_id": "demo", "films": []any{first}, "need_bytes": 66 * g,
		"space": []any{obj{"root": demoLibrary + "/movies", "roots": []any{demoLibrary + "/movies", demoLibrary + "/shows"}, "scratch": true,
			"free_bytes": 412 * g, "floor_bytes": 50 * g, "need_bytes": 66 * g, "short_bytes": 0}},
		"starts_at": now, "starts_why": "as soon as nothing is playing; test films do not wait for the fix hours",
		"originals":     []any{obj{"root": demoLibrary + "/movies", "choice": "replace", "answered": true, "keep_original_days": 3, "replace_when": "per_film", "delete_waits": true}},
		"waiting_films": 5, "needs_approval_films": 1, "waves": false}))
}

// demoLibrary stands for the temporary directory in what a view shows.
const demoLibrary = "/library"

var demoTemp = regexp.MustCompile(`(/private)?/tmp/dpd-demo\.[A-Za-z0-9]+/media`)

// journeyViews are the screens in the order a new user meets them.
func journeyViews(now time.Time) []view {
	const (
		setup, media, originals, placement = "/settings", "/devices", "/settings/originals", "/settings/placement"
		workPath, fixes, decisions, ff     = "/settings/work", "/fixes", "/decisions", "/first-fix"
	)
	unanswered, unansweredP := libraries("report_only", "report_only")
	replaces, replacesP := libraries("replace", "wait_for_one_link")
	notYet := set(obj{"settings": obj{"lossless_consent": obj{"granted": false, "at": nil}}, "status": obj{"open": false, "reason": "outside the fix hours",
		"next_open": time.Date(now.Year(), now.Month(), now.Day()+1, 1, 0, 0, 0, now.Location())}})
	given := func(a any) any { return set(obj{"settings": obj{"lossless_consent": obj{"granted": true}}})(notYet(a)) }
	none := set(obj{"decisions": []any{}, "total": 0})
	// A new server: nothing asked, nothing fixed, no other app connected.
	fresh := func(more map[string]func(any) any) map[string]func(any) any {
		m := map[string]func(any) any{originals: unanswered, placement: unansweredP, workPath: notYet, decisions: none,
			fixes:                   set(obj{"fixes": []any{}, "counts": obj{}, "totals": obj{}, "awaiting_confirmation": []any{}}),
			"/settings/connections": set(obj{"arr": []any{}, "qbittorrent": nil}), "/plans": set(obj{"plans": []any{}}),
			setup: set(obj{"media_server": obj{"source": "saved", "editable": true}}), "/share/status": set(obj{"remind": false}),
			"/originals": to(obj{"items": []any{}, "waiting": []any{}, "frees_bytes": 0}), "/tokens": to(obj{"tokens": []any{}}), ff: firstFix(now, nil)}
		for k, f := range more {
			m[k] = f
		}
		return m
	}
	type edits = map[string]func(any) any
	answered := func(more edits) edits {
		m := edits{originals: replaces, placement: replacesP}
		for k, f := range more {
			m[k] = f
		}
		return fresh(m)
	}
	allowed := func(more edits) edits {
		m := edits{ff: firstFix(now, obj{"allowed": true, "accepted": "card"}), workPath: given}
		for k, f := range more {
			m[k] = f
		}
		return answered(m)
	}
	job := func(state string, more obj) func(any) any {
		x := obj{"id": "demo-first", "source_id": "f1", "item_id": "f1", "title": "Paper Moons (2019)", "remedy": "dv_p7_mel_to_p81", "size": 38_000_000_000, "state": state,
			"canary": true, "outside_window": true, "queued_at": now.Add(-2 * time.Hour)}
		return set(obj{"fixes": []any{set(more)(x)}, "counts": obj{}, "totals": obj{}, "awaiting_confirmation": []any{}})
	}
	noServer := set(obj{"media_server": obj{"source": "none", "url": "", "api_key_set": false, "editable": true, "version_known": false}})
	noDevice, noReport := set(obj{"devices": []any{}}), set(obj{"reports": []any{}})
	left := map[string]string{"dpd_setup": "allowed", "dpd_share_ask": "asked"}
	return []view{
		{name: "step-1-account", title: "Step 1: your account", page: "#/setup?s=0", edits: fresh(nil)},
		{name: "step-2-server", title: "Step 2: the media server", page: "#/setup", edits: fresh(edits{setup: noServer, media: noDevice, "/reports": noReport}),
			next: map[string]string{"PUT /settings/media-server": "step-2-connected"}},
		{name: "step-2-connected", title: "Step 2: connected", page: "#/setup?s=1", edits: fresh(edits{media: noDevice, "/reports": noReport})},
		{name: "step-3-device", title: "Step 3: the device", page: "#/setup?s=2", edits: fresh(edits{media: noDevice, "/reports": noReport})},
		{name: "step-4-forecast", title: "Step 4: the forecast question", page: "#/setup?s=3", edits: fresh(edits{"/settings/forecast": set(obj{"answered": false, "enabled": false, "set_by": "settings"})})},
		{name: "step-5-report", title: "Step 5: what was found", page: "#/setup?s=4", edits: fresh(edits{"/settings/forecast": set(obj{"answered": true})})},
		{name: "step-6-originals", title: "Step 6: the originals", page: "#/setup?s=5", edits: fresh(edits{"/settings/forecast": set(obj{"answered": true})})},
		{name: "step-7-consent", title: "Step 7: the test fixes", page: "#/setup?s=6", edits: answered(edits{"/settings/forecast": set(obj{"answered": true})}),
			next: map[string]string{"POST /first-fix": "step-8-alert"}},
		{name: "step-7-no-space", title: "Step 7: not enough space", page: "#/setup?s=6", edits: answered(edits{"/settings/forecast": set(obj{"answered": true}),
			ff: firstFix(now, obj{"can_allow": false, "why_not": []any{obj{"code": "no_space", "message": "the smallest test film needs 21 GB more free space on " + demoLibrary + "/movies"}},
				"space": []any{obj{"root": demoLibrary + "/movies", "roots": []any{demoLibrary + "/movies"}, "scratch": true, "free_bytes": 95_000_000_000, "floor_bytes": 50_000_000_000,
					"need_bytes": 66_000_000_000, "short_bytes": 21_000_000_000}}})})},
		{name: "step-8-alert", title: "After \"allow\": a message when ready", page: "#/setup?s=7", edits: allowed(edits{"/settings/forecast": set(obj{"answered": true})})},
		{name: "home-setup", title: "Home: set-up put off", page: "#/home", browser: map[string]string{"dpd_setup": "later"}, edits: fresh(edits{setup: noServer, media: noDevice, "/reports": noReport})},
		{name: "home-scanning", title: "Home: no check yet", page: "#/home", edits: fresh(edits{"/reports": noReport})},
		{name: "home-reading", title: "Home: the films are being read", page: "#/home", edits: fresh(edits{ff: firstFix(now, obj{"films": []any{}, "can_allow": false}),
			"/analyses": set(obj{"analyses": []any{obj{"id": "a", "source_id": "f1", "state": "running"}, obj{"id": "b", "source_id": "f2", "state": "queued"}}})})},
		{name: "home-originals", title: "Home: the originals question is open", page: "#/home", edits: fresh(edits{ff: firstFix(now, obj{"can_allow": false,
			"why_not": []any{obj{"code": "originals_unanswered", "message": "say first what happens to the originals"}}})})},
		{name: "home-consent", title: "Home: before the consent", page: "#/home", edits: answered(nil), next: map[string]string{"POST /first-fix": "home-tonight"}},
		{name: "home-stayed", title: "Home: stayed with the report", page: "#/home", browser: map[string]string{"dpd_setup": "report_only", "dpd_share_ask": "due"}, edits: answered(nil)},
		{name: "home-tonight", title: "Home: tonight", page: "#/home", browser: left, edits: allowed(edits{fixes: job("queued", nil)})},
		{name: "home-running", title: "Home: a fix runs", page: "#/home", browser: left, edits: allowed(edits{fixes: job("running", nil)})},
		{name: "home-morning", title: "Home: the morning after", page: "#/home", browser: left, edits: func() edits {
			m := edits{originals: replaces, placement: replacesP, ff: firstFix(now, obj{"allowed": true, "accepted": "card"}), decisions: onlyCanary}
			return m
		}()},
		{name: "home-steady", title: "Home: nothing asks", page: "#/home", browser: left, edits: allowed(edits{
			fixes: job("done", obj{"canary_state": "passed", "finished_at": now.Add(-9 * time.Hour)})})},
		{name: "home-failed", title: "Home: a fix did not finish", page: "#/home", browser: left, edits: allowed(edits{
			fixes: job("failed", obj{"reason": "the copy did not pass its checks, so it was not published", "finished_at": now.Add(-9 * time.Hour)})})},
		{name: "home-fixes-off", title: "Home: fixes are off", page: "#/home", edits: fresh(edits{"/health": set(obj{"fixes": obj{"on": false, "off": []any{obj{"code": "library_read_only", "reason": "read-only"}}}})})},
		{name: "home-error", title: "Home: something could not be read", page: "#/home", edits: allowed(edits{fixes: nil})},
		{name: "home-not-owner", title: "Home: not the owner", page: "#/home", edits: answered(edits{"/whoami": to(obj{"name": "tablet", "role": "read"})})},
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
