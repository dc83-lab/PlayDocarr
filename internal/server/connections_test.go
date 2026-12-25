package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// fakeArr answers GET /api/v3/system/status as appName with key; it counts
// the status reads.
func fakeArr(t *testing.T, appName, key string, calls *atomic.Int32) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("X-Api-Key") == key && (r.URL.Path == "/api/v3/movie" || r.URL.Path == "/api/v3/series") {
			w.Write([]byte(`[]`)) // an empty library, read after a save
			return
		}
		if r.URL.Path != "/api/v3/system/status" || r.Method != http.MethodGet {
			w.WriteHeader(404)
			return
		}
		if calls != nil {
			calls.Add(1)
		}
		if r.Header.Get("X-Api-Key") != key {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"appName":"` + appName + `","version":"5.14.0.9383"}`))
	}))
	t.Cleanup(s.Close)
	return s.URL
}

// fakeQBit is a qBittorrent with one user and, when key is set, an API key.
func fakeQBit(t *testing.T, user, pass, key string, calls *atomic.Int32) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			r.ParseForm()
			if r.PostForm.Get("username") == user && r.PostForm.Get("password") == pass {
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "session-1", Path: "/"})
				io.WriteString(w, "Ok.")
				return
			}
			io.WriteString(w, "Fails.")
		case "/api/v2/app/version":
			if calls != nil {
				calls.Add(1)
			}
			c, _ := r.Cookie("SID")
			if (c == nil || c.Value != "session-1") && (key == "" || r.Header.Get("Authorization") != "Bearer "+key) {
				w.WriteHeader(403)
				return
			}
			io.WriteString(w, "v5.1.2")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func connAPI(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	srv := New(Config{Profiles: []diagnose.Profile{prof}, Version: "test"})
	api := httptest.NewServer(srv.Handler())
	t.Cleanup(api.Close)
	return api, srv
}

func connGet(t *testing.T, u string) string {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestConnectionsRoundTripKeepsSecretsOutOfTheAnswer(t *testing.T) {
	api, srv := connAPI(t)
	radarr := fakeArr(t, "Radarr", "radarr-key-0123", nil)
	qb := fakeQBit(t, "admin", "qbit-pass-0123", "", nil)

	resp, body := do(t, "GET", api.URL+"/api/v1/settings/connections", "", "")
	if resp.StatusCode != 200 || len(body["arr"].([]any)) != 0 || body["qbittorrent"] != nil {
		t.Fatalf("empty: %d %v", resp.StatusCode, body)
	}
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "",
		`{"arr":[{"kind":"radarr","url":"`+radarr+`/","api_key":"radarr-key-0123","path_map":"/movies=/library/films"}],
		  "qbittorrent":{"url":"`+qb+`","username":"admin","password":"qbit-pass-0123"}}`)
	if resp.StatusCode != 200 {
		t.Fatalf("put: %d %v", resp.StatusCode, body)
	}
	a := body["arr"].([]any)[0].(map[string]any)
	if a["name"] != "Radarr" || a["url"] != radarr || a["api_key_set"] != true || a["rescan_after_fix"] != true ||
		a["import_hint"] != false || a["webhook_secret_set"] != false || a["path_map"] != "/movies=/library/films" {
		t.Fatalf("defaults: %v", a)
	}
	if lc, _ := a["last_check"].(map[string]any); lc["ok"] != true || lc["version"] != "5.14.0.9383" {
		t.Fatalf("last check: %v", a["last_check"])
	}
	q := body["qbittorrent"].(map[string]any)
	if q["auth"] != "password" || q["username"] != "admin" || q["password_set"] != true || q["hold_while_seeding"] != true {
		t.Fatalf("qbittorrent: %v", q)
	}
	got := connGet(t, api.URL+"/api/v1/settings/connections")
	for _, secret := range []string{"radarr-key-0123", "qbit-pass-0123"} {
		if strings.Contains(got, secret) {
			t.Fatalf("GET carries a secret: %s", got)
		}
	}
	c, err := srv.Connections()
	if err != nil || len(c.Arr) != 1 || c.Arr[0].APIKey != "radarr-key-0123" || c.QBittorrent.Password != "qbit-pass-0123" {
		t.Fatalf("stored: %+v %v", c, err)
	}
	pm, err := c.Arr[0].ArrPathMap()
	if err != nil || pm.Map("/movies/A (2001)/a.mkv") != "/library/films/A (2001)/a.mkv" {
		t.Fatalf("path map: %v", err)
	}

	// An empty key keeps the saved one; changing only the name and a switch
	// tests nothing again.
	id := a["id"].(string)
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "",
		`{"arr":[{"id":"`+id+`","name":"Films","rescan_after_fix":false}]}`)
	a = body["arr"].([]any)[0].(map[string]any)
	if resp.StatusCode != 200 || a["name"] != "Films" || a["rescan_after_fix"] != false || a["api_key_set"] != true || body["qbittorrent"] == nil {
		t.Fatalf("rename: %d %v", resp.StatusCode, body)
	}
	if c, _ := srv.Connections(); c.Arr[0].APIKey != "radarr-key-0123" || c.Arr[0].PathMap != "/movies=/library/films" {
		t.Fatalf("kept: %+v", c.Arr[0])
	}
	// Another kind never receives the saved key.
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[{"id":"`+id+`","kind":"sonarr"}]}`)
	if resp.StatusCode != 400 || body["error"] != "no_api_key" || body["connection"] != id {
		t.Fatalf("kind change: %d %v", resp.StatusCode, body)
	}
	// One instance cannot be listed twice.
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[{"id":"`+id+`"},{"id":"`+id+`","name":"Again"}]}`)
	if resp.StatusCode != 400 || body["error"] != "unknown_connection" {
		t.Fatalf("listed twice: %d %v", resp.StatusCode, body)
	}
	// Removing: arr is the whole list; qbittorrent null.
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[],"qbittorrent":null}`)
	if resp.StatusCode != 200 || len(body["arr"].([]any)) != 0 || body["qbittorrent"] != nil {
		t.Fatalf("remove: %d %v", resp.StatusCode, body)
	}
}

func TestConnectionsAreTestedBeforeSavingAndOnlyWhenChanged(t *testing.T) {
	api, srv := connAPI(t)
	var calls atomic.Int32
	radarr := fakeArr(t, "Radarr", "k1", &calls)
	sonarr := fakeArr(t, "Sonarr", "k2", nil)
	closed := httptest.NewServer(http.NotFoundHandler())
	gone := closed.URL
	closed.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<!doctype html><title>Router</title>")
	}))
	defer page.Close()

	cases := []struct {
		name, kind, url, key, code, words string
	}{
		{"wrong key", "radarr", radarr, "nope", "key_refused", "refused this API key"},
		{"the other arr", "radarr", sonarr, "k2", "not_this_kind", "answers as Sonarr, not Radarr"},
		{"nothing listens", "sonarr", gone, "k", "unreachable", "could not reach Sonarr at this address (the server refused the connection)"},
		{"a web page", "radarr", page.URL, "k", "not_this_kind", "this does not look like Radarr"},
	}
	for _, c := range cases {
		resp, body := do(t, "PUT", api.URL+"/api/v1/settings/connections", "",
			`{"arr":[{"kind":"`+c.kind+`","url":"`+c.url+`","api_key":"`+c.key+`"}]}`)
		msg, _ := body["message"].(string)
		if resp.StatusCode != 422 || body["error"] != c.code || !strings.Contains(msg, c.words) || body["connection"] != "#1" {
			t.Errorf("%s: %d %v", c.name, resp.StatusCode, body)
		}
		for _, raw := range []string{"dial tcp", "127.0.0.1", "invalid character", "HTTP 401"} {
			if strings.Contains(msg, raw) {
				t.Errorf("%s: the message carries %q: %q", c.name, raw, msg)
			}
		}
		if strings.HasPrefix(msg, "arr") {
			t.Errorf("%s: the message starts with the package name: %q", c.name, msg)
		}
	}
	if c, _ := srv.Connections(); len(c.Arr) != 0 {
		t.Fatalf("a failed test saved something: %+v", c)
	}

	resp, body := do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[{"kind":"radarr","url":"`+radarr+`","api_key":"k1"}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("good: %d %v", resp.StatusCode, body)
	}
	id := body["arr"].([]any)[0].(map[string]any)["id"].(string)
	before := calls.Load()
	// One good and one failing: nothing of either is saved.
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "",
		`{"arr":[{"id":"`+id+`","name":"Renamed"},{"kind":"sonarr","url":"`+sonarr+`","api_key":"bad"}]}`)
	if resp.StatusCode != 422 || body["error"] != "key_refused" || body["connection"] != "#2" {
		t.Fatalf("second fails: %d %v", resp.StatusCode, body)
	}
	if c, _ := srv.Connections(); len(c.Arr) != 1 || c.Arr[0].Name != "Radarr" {
		t.Fatalf("partly saved: %+v", c)
	}
	if calls.Load() != before {
		t.Fatalf("an unchanged connection was tested again: %d → %d", before, calls.Load())
	}
	// retest asks every one.
	resp, _ = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"retest":true}`)
	if resp.StatusCode != 200 || calls.Load() != before+1 {
		t.Fatalf("retest: %d, calls %d → %d", resp.StatusCode, before, calls.Load())
	}
	// A failed retest of a saved one is its last check, and saves nothing.
	srvArr := srv
	c, _ := srvArr.Connections()
	c.Arr[0].APIKey = "now-wrong"
	srv.saveDoc(SettingConnections, c)
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"retest":true}`)
	if resp.StatusCode != 422 || body["connection"] != id {
		t.Fatalf("failed retest: %d %v", resp.StatusCode, body)
	}
	_, body = do(t, "GET", api.URL+"/api/v1/settings/connections", "", "")
	lc := body["arr"].([]any)[0].(map[string]any)["last_check"].(map[string]any)
	if lc["ok"] != false || lc["code"] != "key_refused" {
		t.Fatalf("last check after a failed retest: %v", lc)
	}
}

func TestQBittorrentConnectionTest(t *testing.T) {
	api, srv := connAPI(t)
	qb := fakeQBit(t, "admin", "pw", "qbt_key_0123", nil)
	banned := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer banned.Close()

	cases := []struct {
		name, body, code, words string
	}{
		{"wrong password", `{"url":"` + qb + `","username":"admin","password":"x"}`, "key_refused", "refused this username or password"},
		{"banned", `{"url":"` + banned.URL + `","username":"admin","password":"pw"}`, "ip_banned", "banned this service's address"},
		{"wrong key", `{"url":"` + qb + `","auth":"api_key","api_key":"other"}`, "key_refused", "refused this API key"},
		{"needs a login", `{"url":"` + qb + `","auth":"none"}`, "key_refused", "asks this service to log in"},
		{"not qbittorrent", `{"url":"` + fakeArr(t, "Radarr", "k", nil) + `","auth":"none"}`, "not_this_kind", "does not look like qBittorrent"},
	}
	for _, c := range cases {
		resp, body := do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"qbittorrent":`+c.body+`}`)
		msg, _ := body["message"].(string)
		if resp.StatusCode != 422 || body["error"] != c.code || !strings.Contains(msg, c.words) || body["connection"] != "qbittorrent" {
			t.Errorf("%s: %d %v", c.name, resp.StatusCode, body)
		}
	}
	if c, _ := srv.Connections(); c.QBittorrent != nil {
		t.Fatalf("a failed test saved: %+v", c.QBittorrent)
	}
	// The key works; switching to it drops the saved password.
	resp, body := do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"qbittorrent":{"url":"`+qb+`","username":"admin","password":"pw"}}`)
	if resp.StatusCode != 200 {
		t.Fatalf("password: %d %v", resp.StatusCode, body)
	}
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"qbittorrent":{"auth":"api_key","api_key":"qbt_key_0123","hold_while_seeding":false}}`)
	q, _ := body["qbittorrent"].(map[string]any)
	if resp.StatusCode != 200 || q["auth"] != "api_key" || q["password_set"] != false || q["api_key_set"] != true || q["username"] != "" || q["hold_while_seeding"] != false {
		t.Fatalf("key: %d %v", resp.StatusCode, body)
	}
	if lc, _ := q["last_check"].(map[string]any); lc["version"] != "v5.1.2" {
		t.Fatalf("last check: %v", q["last_check"])
	}
	if c, _ := srv.Connections(); c.QBittorrent.Password != "" || c.QBittorrent.APIKey != "qbt_key_0123" {
		t.Fatalf("stored: %+v", c.QBittorrent)
	}
	if got := connGet(t, api.URL+"/api/v1/settings/connections"); strings.Contains(got, "qbt_key_0123") {
		t.Fatalf("GET carries the key: %s", got)
	}
}

func TestConnectionsRefuseBadInput(t *testing.T) {
	api, _ := connAPI(t)
	radarr := fakeArr(t, "Radarr", "k", nil)
	cases := []struct{ body, code string }{
		{`{"arr":[{"kind":"lidarr","url":"` + radarr + `","api_key":"k"}]}`, "bad_kind"},
		{`{"arr":[{"kind":"radarr","url":"radarr:7878","api_key":"k"}]}`, "bad_url"},
		{`{"arr":[{"kind":"radarr","url":"` + radarr + `"}]}`, "no_api_key"},
		{`{"arr":[{"kind":"radarr","url":"` + radarr + `","api_key":"k","path_map":"/movies=library/films"}]}`, "bad_path_map"},
		{`{"arr":[{"kind":"radarr","url":"` + radarr + `","api_key":"k","path_map":"no equals sign"}]}`, "bad_path_map"},
		{`{"arr":[{"kind":"radarr","name":"A","url":"` + radarr + `","api_key":"k"},{"kind":"radarr","name":"a","url":"` + radarr + `","api_key":"k"}]}`, "duplicate_name"},
		{`{"arr":[{"id":"nosuch","kind":"radarr","url":"` + radarr + `","api_key":"k"}]}`, "unknown_connection"},
		{`{"arr":[{"kind":"radarr","url":"` + radarr + `","api_key":"k","name":"` + strings.Repeat("n", 61) + `"}]}`, "bad_name"},
		{`{"qbittorrent":{"url":"` + radarr + `"}}`, "no_username"},
		{`{"qbittorrent":{"url":"` + radarr + `","auth":"api_key"}}`, "no_api_key"},
		{`{"qbittorrent":{"url":"` + radarr + `","auth":"cookie"}}`, "bad_auth"},
		{`{"qbittorrent":{"url":"ftp://x","auth":"none"}}`, "bad_url"},
		{`{"arr":[],"unknown":1}`, "bad_request"},
		{`{"qbittorrent":{"url":"` + radarr + `","auth":"none","extra":1}}`, "bad_request"},
	}
	for _, c := range cases {
		resp, body := do(t, "PUT", api.URL+"/api/v1/settings/connections", "", c.body)
		if resp.StatusCode != 400 || body["error"] != c.code {
			t.Errorf("%s: %d %v", c.body, resp.StatusCode, body)
		}
	}
	list := make([]string, 11)
	for i := range list {
		list[i] = `{"kind":"radarr","url":"` + radarr + `","api_key":"k"}`
	}
	resp, body := do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[`+strings.Join(list, ",")+`]}`)
	if resp.StatusCode != 400 || body["error"] != "too_many" {
		t.Fatalf("eleven: %d %v", resp.StatusCode, body)
	}
	// Two unnamed instances of one kind get their own names.
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[`+list[0]+`,`+list[1]+`]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("two: %d %v", resp.StatusCode, body)
	}
	if a := body["arr"].([]any); a[0].(map[string]any)["name"] != "Radarr" || a[1].(map[string]any)["name"] != "Radarr 2" {
		t.Fatalf("names: %v", a)
	}
}

func TestWebhookSecretIsShownOnceWhenMade(t *testing.T) {
	api, srv := connAPI(t)
	radarr := fakeArr(t, "Radarr", "k", nil)
	_, body := do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[{"kind":"radarr","url":"`+radarr+`","api_key":"k"}]}`)
	a := body["arr"].([]any)[0].(map[string]any)
	id := a["id"].(string)
	if _, ok := a["webhook_secret"]; ok || a["webhook_path"] != "/api/v1/hooks/arr/"+id || a["webhook_username"] != "dpd" {
		t.Fatalf("hint off: %v", a)
	}
	_, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[{"id":"`+id+`","import_hint":true}]}`)
	a = body["arr"].([]any)[0].(map[string]any)
	secret, _ := a["webhook_secret"].(string)
	if len(secret) < 32 || a["webhook_secret_set"] != true || a["import_hint"] != true {
		t.Fatalf("enabled: %v", a)
	}
	if got := connGet(t, api.URL+"/api/v1/settings/connections"); strings.Contains(got, secret) || !strings.Contains(got, `"webhook_secret_set":true`) {
		t.Fatalf("GET: %s", got)
	}
	// Off and on again keeps it; new_webhook_secret makes another.
	do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[{"id":"`+id+`","import_hint":false}]}`)
	_, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[{"id":"`+id+`","import_hint":true}]}`)
	if _, shown := body["arr"].([]any)[0].(map[string]any)["webhook_secret"]; shown {
		t.Fatalf("the kept secret was shown again: %v", body)
	}
	if c, _ := srv.Connections(); c.Arr[0].WebhookSecret != secret {
		t.Fatal("the secret changed without being asked")
	}
	_, body = do(t, "PUT", api.URL+"/api/v1/settings/connections", "", `{"arr":[{"id":"`+id+`","new_webhook_secret":true}]}`)
	if s2, _ := body["arr"].([]any)[0].(map[string]any)["webhook_secret"].(string); s2 == "" || s2 == secret {
		t.Fatalf("new secret: %v", body)
	}
}

func TestConnectionsReadRoleSeesNoSecretsAndCannotWrite(t *testing.T) {
	rig := newAccessRig(t, strings.Repeat("o", 24))
	if resp, _ := do(t, "GET", rig.url+"/api/v1/settings/connections", rig.secrets["viewer"], ""); resp.StatusCode != 200 {
		t.Fatalf("read GET: %d", resp.StatusCode)
	}
	for _, name := range []string{"viewer", "bot"} {
		if resp, _ := do(t, "PUT", rig.url+"/api/v1/settings/connections", rig.secrets[name], `{"arr":[]}`); resp.StatusCode != 403 {
			t.Fatalf("PUT with %s's token: %d", name, resp.StatusCode)
		}
	}
	if resp, _ := do(t, "PUT", rig.url+"/api/v1/settings/connections", rig.secrets["admin"], `{"arr":[]}`); resp.StatusCode != 200 {
		t.Fatalf("owner PUT: %d", resp.StatusCode)
	}
}
