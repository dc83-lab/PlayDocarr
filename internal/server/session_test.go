package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// clock is a settable time for the session tests.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// sessionRig serves the API beyond loopback (LoginRequired) with a token
// store that holds the given named tokens (name → role), on a settable clock.
type sessionRig struct {
	url     string
	api     *Server
	db      *store.Store
	clock   *clock
	secrets map[string]string
	ids     map[string]string
}

func newSessionRig(t *testing.T, envToken string, loginRequired bool, tokens map[string]string) *sessionRig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	rig := &sessionRig{db: db, clock: &clock{t: time.Now()}, secrets: map[string]string{}, ids: map[string]string{}}
	for name, role := range tokens {
		tok, secret, err := db.CreateToken(name, role, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		rig.secrets[name], rig.ids[name] = secret, tok.ID
	}
	lib := fakeLib{[]diagnose.File{{Title: "ok", Container: "mkv", Video: &diagnose.Video{Codec: "hevc"},
		Audio: []diagnose.Audio{{Codec: "ac3"}}}}}
	rig.api = New(Config{Library: lib, Profiles: []diagnose.Profile{prof}, LibraryRoots: []string{"/library"},
		Token: envToken, LoginRequired: loginRequired, Tokens: db, Accounts: db, Audit: db, Version: "test", Now: rig.clock.now})
	s := httptest.NewServer(rig.api.Handler())
	t.Cleanup(s.Close)
	rig.url = s.URL
	return rig
}

// sreq sends one request with an optional session cookie, CSRF token and
// extra headers, and answers the response and its JSON body.
func sreq(t *testing.T, method, url, cookie, csrf, body string, hdr ...string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	if csrf != "" {
		req.Header.Set(csrfHeader, csrf)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	m := map[string]any{}
	json.NewDecoder(resp.Body).Decode(&m)
	return resp, m
}

// signIn signs in with secret and answers the cookie value and CSRF token.
func signIn(t *testing.T, url, secret string) (cookie, csrf string) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"secret": secret})
	resp, m := sreq(t, "POST", url+"/api/v1/session", "", "", string(b))
	if resp.StatusCode != 201 {
		t.Fatalf("sign in: %d %v", resp.StatusCode, m)
	}
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			cookie = c.Value
		}
	}
	csrf, _ = m["csrf_token"].(string)
	if cookie == "" || csrf == "" {
		t.Fatalf("sign in set no cookie or CSRF token: %v", m)
	}
	return cookie, csrf
}

func secretBody(s string) string {
	b, _ := json.Marshal(map[string]string{"secret": s})
	return string(b)
}

// Beyond loopback with no owner credential, the setup code printed at start
// signs a person in as the owner once; the session then reads, and writes
// only with its CSRF token. Nothing works without a credential.
func TestSetupCodeSignsInOnce(t *testing.T) {
	rig := newSessionRig(t, "", true, map[string]string{"bot": store.RoleAgent})
	code, until, ok, err := rig.api.IssueSetupCode()
	if err != nil || !ok {
		t.Fatalf("no setup code: %v %v", ok, err)
	}
	if !regexp.MustCompile(`^[A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}$`).MatchString(code) {
		t.Fatalf("setup code %q", code)
	}
	if d := until.Sub(rig.clock.now()); d != setupCodeTTL {
		t.Fatalf("setup code works for %v", d)
	}
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/reports", "", "", ""); resp.StatusCode != 401 || m["error"] != "unauthorized" {
		t.Fatalf("no credential beyond loopback: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/session", "", "", ""); resp.StatusCode != 200 ||
		m["signed_in"] != false || m["login_required"] != true || m["setup_code_waiting"] != true {
		t.Fatalf("session before sign-in: %d %v", resp.StatusCode, m)
	}
	// Dashes and letter case do not matter.
	typed := strings.ToLower(strings.ReplaceAll(code, "-", ""))
	resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody(typed))
	if resp.StatusCode != 201 || m["role"] != "owner" || m["name"] != tokenNameSetup || m["via"] != "session" {
		t.Fatalf("sign in with the setup code: %d %v", resp.StatusCode, m)
	}
	var ck *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			ck = c
		}
	}
	if ck == nil || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || ck.Secure {
		t.Fatalf("session cookie %+v", ck)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("the sign-in answer may be cached")
	}
	csrf := m["csrf_token"].(string)
	// Single use.
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody(code)); resp.StatusCode != 401 || m["error"] != "login_failed" {
		t.Fatalf("setup code used twice: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/session", ck.Value, "", ""); m["signed_in"] != true || m["csrf_token"] != csrf ||
		m["setup_code_waiting"] != false || m["via"] != "session" {
		t.Fatalf("session after sign-in: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/whoami", ck.Value, "", ""); resp.StatusCode != 200 || m["role"] != "owner" {
		t.Fatalf("whoami under the session: %d %v", resp.StatusCode, m)
	}
	write := `{"window_start":"01:00","window_end":"05:00"}`
	if resp, m := sreq(t, "PUT", rig.url+"/api/v1/settings/work", ck.Value, "", write); resp.StatusCode != 403 || m["error"] != "csrf_failed" {
		t.Fatalf("a write without the CSRF token: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "PUT", rig.url+"/api/v1/settings/work", ck.Value, "wrong", write); resp.StatusCode != 403 || m["error"] != "csrf_failed" {
		t.Fatalf("a write with a wrong CSRF token: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "PUT", rig.url+"/api/v1/settings/work", ck.Value, csrf, write); resp.StatusCode != 200 {
		t.Fatalf("a write with the CSRF token: %d %v", resp.StatusCode, m)
	}
	// The audit names who signed in and who wrote, never the code.
	rows, err := rig.db.AuditRows(50, 0)
	if err != nil {
		t.Fatal(err)
	}
	var signIns, refused, puts int
	for _, r := range rows {
		if strings.Contains(r.Target+r.Fields+r.Code, strings.ReplaceAll(code, "-", "")) {
			t.Fatalf("the audit keeps the setup code: %+v", r)
		}
		switch {
		case r.Route == "POST /api/v1/session" && r.Outcome == store.AuditOK:
			signIns++
			if r.TokenName != tokenNameSetup || r.Role != "owner" {
				t.Errorf("sign-in row %+v", r)
			}
		case r.Route == "POST /api/v1/session":
			refused++
		case r.Route == "PUT /api/v1/settings/work" && r.Outcome == store.AuditOK:
			puts++
			if r.TokenName != tokenNameSetup {
				t.Errorf("write row %+v", r)
			}
		}
	}
	if signIns != 1 || refused != 1 || puts != 1 {
		t.Errorf("audit: %d sign-ins, %d refused, %d writes", signIns, refused, puts)
	}
}

// The setup code expires an hour after it is printed.
func TestSetupCodeExpires(t *testing.T) {
	rig := newSessionRig(t, "", true, nil)
	code, _, ok, err := rig.api.IssueSetupCode()
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	rig.clock.add(setupCodeTTL + time.Second)
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/session", "", "", ""); m["setup_code_waiting"] != false {
		t.Fatalf("an expired code still waits: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody(code)); resp.StatusCode != 401 || m["error"] != "setup_code_expired" {
		t.Fatalf("expired setup code: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody(code)); resp.StatusCode != 401 || m["error"] != "login_failed" {
		t.Fatalf("expired setup code, again: %d %v", resp.StatusCode, m)
	}
}

// A setup code is made only where it is needed: beyond loopback, with no
// PLAYDOCARR_API_TOKEN and no live owner named token.
func TestSetupCodeOnlyWithoutAnOwnerCredential(t *testing.T) {
	for _, c := range []struct {
		name     string
		env      string
		login    bool
		tokens   map[string]string
		retire   string // revoke this token first
		wantCode bool
	}{
		{"loopback", "", false, nil, "", false},
		{"env token", "env-secret", true, nil, "", false},
		{"live owner token", "", true, map[string]string{"me": store.RoleOwner}, "", false},
		{"revoked owner token", "", true, map[string]string{"me": store.RoleOwner}, "me", true},
		{"only an agent token", "", true, map[string]string{"bot": store.RoleAgent}, "", true},
		{"nothing", "", true, nil, "", true},
	} {
		rig := newSessionRig(t, c.env, c.login, c.tokens)
		if c.retire != "" {
			if err := rig.db.RevokeToken(rig.ids[c.retire], time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		_, _, ok, err := rig.api.IssueSetupCode()
		if err != nil || ok != c.wantCode {
			t.Errorf("%s: code %v, err %v", c.name, ok, err)
		}
	}
}

// The loopback rule: no credential is the owner "local" only while no owner
// token is set and the service listens on loopback.
func TestLoopbackRule(t *testing.T) {
	local := newSessionRig(t, "", false, nil)
	if resp, m := sreq(t, "GET", local.url+"/api/v1/session", "", "", ""); m["signed_in"] != true || m["via"] != "local" ||
		m["login_required"] != false {
		t.Fatalf("loopback: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "POST", local.url+"/api/v1/reports", "", "", `{"profile_id":"p"}`); resp.StatusCode != 201 {
		t.Fatalf("loopback owner write: %d %v", resp.StatusCode, m)
	}
	// DNS rebinding: a page whose own name now points at 127.0.0.1 sends
	// that name as Host and is not the owner.
	req, _ := http.NewRequest("POST", local.url+"/api/v1/reports", strings.NewReader(`{"profile_id":"p"}`))
	req.Host = "rebound.example:8787"
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 401 {
		t.Fatalf("rebound Host on loopback: %v %v", resp, err)
	}
	sreqHost, _ := http.NewRequest("GET", local.url+"/api/v1/session", nil)
	sreqHost.Host = "rebound.example:8787"
	if resp, err := http.DefaultClient.Do(sreqHost); err != nil {
		t.Fatal(err)
	} else {
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		resp.Body.Close()
		if m["login_required"] != true || m["signed_in"] != false {
			t.Fatalf("session for a rebound Host: %v", m)
		}
	}
	beyond := newSessionRig(t, "", true, nil)
	if resp, m := sreq(t, "POST", beyond.url+"/api/v1/reports", "", "", `{"profile_id":"p"}`); resp.StatusCode != 401 {
		t.Fatalf("beyond loopback without a credential: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "GET", beyond.url+"/api/v1/session", "", "", ""); m["signed_in"] != false || m["login_required"] != true {
		t.Fatalf("beyond loopback, session: %d %v", resp.StatusCode, m)
	}
	withEnv := newSessionRig(t, "env-secret", false, nil)
	if resp, _ := sreq(t, "GET", withEnv.url+"/api/v1/reports", "", "", ""); resp.StatusCode != 401 {
		t.Fatalf("loopback with an owner token, no credential: %d", resp.StatusCode)
	}
	// The health check stays open everywhere.
	if resp, _ := sreq(t, "GET", beyond.url+"/api/v1/health", "", "", ""); resp.StatusCode != 200 {
		t.Fatalf("health beyond loopback: %d", resp.StatusCode)
	}
}

// A session opened with a named token acts with that token's role and ends
// when it is revoked; PLAYDOCARR_API_TOKEN signs in as the owner "env".
func TestSessionFromATokenFollowsIt(t *testing.T) {
	rig := newSessionRig(t, "env-secret", true, map[string]string{"viewer": store.RoleRead, "wall": store.RoleRead, "bot": store.RoleAgent})
	ck, csrf := signIn(t, rig.url, "env-secret")
	if _, m := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); m["name"] != "env" || m["role"] != "owner" {
		t.Fatalf("env session: %v", m)
	}
	_ = csrf
	ck, csrf = signIn(t, rig.url, rig.secrets["viewer"])
	if resp, m := sreq(t, "PUT", rig.url+"/api/v1/settings/work", ck, csrf, `{}`); resp.StatusCode != 403 || m["error"] != "role_forbidden" {
		t.Fatalf("read session writes: %d %v", resp.StatusCode, m)
	}
	// An agent token is for agents: the page refuses it.
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody(rig.secrets["bot"])); resp.StatusCode != 403 || m["error"] != "agent_token_for_agents" {
		t.Fatalf("sign in with an agent token: %d %v", resp.StatusCode, m)
	}
	ck, _ = signIn(t, rig.url, rig.secrets["wall"])
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); resp.StatusCode != 200 || m["name"] != "wall" || m["role"] != "read" {
		t.Fatalf("read session: %d %v", resp.StatusCode, m)
	}
	if err := rig.db.RevokeToken(rig.ids["wall"], time.Now()); err != nil {
		t.Fatal(err)
	}
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); resp.StatusCode != 401 || m["error"] != "token_revoked" {
		t.Fatalf("session of a revoked token: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); resp.StatusCode != 401 || m["error"] != "unauthorized" {
		t.Fatalf("the closed session again: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody(rig.secrets["wall"])); resp.StatusCode != 401 || m["error"] != "token_revoked" {
		t.Fatalf("sign in with a revoked token: %d %v", resp.StatusCode, m)
	}
	for _, bad := range []string{"nope", "dpd_not-a-token"} {
		if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody(bad)); resp.StatusCode != 401 || m["error"] != "login_failed" {
			t.Fatalf("sign in with %q: %d %v", bad, resp.StatusCode, m)
		}
	}
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", `{}`); resp.StatusCode != 400 {
		t.Fatalf("sign in with no secret: %d %v", resp.StatusCode, m)
	}
	// A bearer header wins over the cookie.
	owner, _ := signIn(t, rig.url, "env-secret")
	if _, m := sreq(t, "GET", rig.url+"/api/v1/whoami", owner, "", "", "Authorization", "Bearer "+rig.secrets["viewer"]); m["role"] != "read" {
		t.Fatalf("bearer and cookie: %v", m)
	}
	// A bearer write needs no CSRF token.
	if resp, m := sreq(t, "PUT", rig.url+"/api/v1/settings/work", owner, "", `{"window_start":"01:00","window_end":"05:00"}`,
		"Authorization", "Bearer env-secret"); resp.StatusCode != 200 {
		t.Fatalf("bearer write with a cookie: %d %v", resp.StatusCode, m)
	}
}

// Log out ends the session on the server and clears the cookie; it needs the
// CSRF token like every write.
func TestLogOut(t *testing.T) {
	rig := newSessionRig(t, "env-secret", true, nil)
	ck, csrf := signIn(t, rig.url, "env-secret")
	if resp, m := sreq(t, "DELETE", rig.url+"/api/v1/session", ck, "", ""); resp.StatusCode != 403 || m["error"] != "csrf_failed" {
		t.Fatalf("log out without the CSRF token: %d %v", resp.StatusCode, m)
	}
	resp, m := sreq(t, "DELETE", rig.url+"/api/v1/session", ck, csrf, "")
	if resp.StatusCode != 200 || m["signed_out"] != true {
		t.Fatalf("log out: %d %v", resp.StatusCode, m)
	}
	cleared := false
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie && c.MaxAge < 0 && c.Value == "" {
			cleared = true
		}
	}
	if !cleared {
		t.Error("log out did not clear the cookie")
	}
	if resp, _ := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); resp.StatusCode != 401 {
		t.Fatalf("the cookie after log out: %d", resp.StatusCode)
	}
	if resp, m := sreq(t, "DELETE", rig.url+"/api/v1/session", "", "", ""); resp.StatusCode != 200 {
		t.Fatalf("log out without a session: %d %v", resp.StatusCode, m)
	}
}

// A session ends after a week unused and after 30 days in all.
func TestSessionExpires(t *testing.T) {
	rig := newSessionRig(t, "env-secret", true, nil)
	ck, _ := signIn(t, rig.url, "env-secret")
	rig.clock.add(sessionIdle - time.Hour)
	if resp, _ := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); resp.StatusCode != 200 {
		t.Fatalf("used within the week: %d", resp.StatusCode)
	}
	rig.clock.add(sessionIdle + time.Second)
	if resp, _ := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); resp.StatusCode != 401 {
		t.Fatalf("unused for a week: %d", resp.StatusCode)
	}
	ck, _ = signIn(t, rig.url, "env-secret")
	for i := 0; i < 5; i++ {
		rig.clock.add(6 * 24 * time.Hour)
		if resp, _ := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); resp.StatusCode != 200 {
			t.Fatalf("day %d: %d", 6*(i+1), resp.StatusCode)
		}
	}
	rig.clock.add(24 * time.Hour) // day 31: past sessionMax
	if resp, _ := sreq(t, "GET", rig.url+"/api/v1/whoami", ck, "", ""); resp.StatusCode != 401 {
		t.Fatalf("after 31 days: %d", resp.StatusCode)
	}
}

// Another site's page cannot sign the browser in or out, and a session
// cookie behind an HTTPS proxy is Secure.
func TestSignInFromAnotherSiteAndSecureCookie(t *testing.T) {
	rig := newSessionRig(t, "env-secret", true, nil)
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("env-secret"),
		"Sec-Fetch-Site", "cross-site"); resp.StatusCode != 403 || m["error"] != "cross_site" {
		t.Fatalf("cross-site sign-in: %d %v", resp.StatusCode, m)
	}
	ck, csrf := signIn(t, rig.url, "env-secret")
	if resp, m := sreq(t, "PUT", rig.url+"/api/v1/settings/work", ck, csrf, `{}`, "Origin", "https://evil.example"); resp.StatusCode != 403 ||
		m["error"] != "cross_site" {
		t.Fatalf("cross-site write with the session: %d %v", resp.StatusCode, m)
	}
	resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("env-secret"), "X-Forwarded-Proto", "https")
	if resp.StatusCode != 201 {
		t.Fatalf("sign-in behind an HTTPS proxy: %d %v", resp.StatusCode, m)
	}
	var sc *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			sc = c
		}
	}
	if sc == nil || !sc.Secure {
		t.Errorf("the cookie behind an HTTPS proxy is missing or not Secure: %+v", sc)
	}
}

// The session store keeps at most sessionCap sessions; the least recently
// used goes first.
func TestSessionCap(t *testing.T) {
	s := New(Config{Token: "t"})
	first, _ := s.openSession(identity{Name: "env", Role: roleOwner}, "")
	for i := 0; i < sessionCap; i++ {
		s.openSession(identity{Name: "env", Role: roleOwner}, "")
	}
	if n := len(s.sess.byHash); n != sessionCap {
		t.Fatalf("%d sessions kept", n)
	}
	if _, ok := s.sess.byHash[hashOf(first)]; ok {
		t.Error("the oldest session was kept")
	}
}

// The page signs in with a form, keeps no token, sends the CSRF token on
// writes, trades a token an older page kept for a session, and logs out.
func TestUISessionSignIn(t *testing.T) {
	s := srv("")
	defer s.Close()
	js, html := get(t, s.URL, "/app.js"), get(t, s.URL, "/index.html")
	for _, want := range []string{
		"postSignIn({secret}", "postSignIn({name, password: pw, create: true}", "postSignIn({name, password}",
		"session.account_setup_open", "session.account_exists", "h['X-DPD-CSRF'] = csrf", "credentials: 'same-origin'",
		"if (r.status === 401) { await askSignIn(j.message); return api(path, opt); }",
		"j.error === 'csrf_failed' && !opt.csrfRetried", "store.del('dpd_token')", "sessionCall('DELETE')",
		"session.setup_code_waiting", "bootSession().then(loadBase)",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	for _, bad := range []string{"h.Authorization", "'Bearer '", "store.set('dpd_token'", "document.cookie"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
	for _, want := range []string{`<form id="tokcard"`, `<form id="acctcard"`, `autocomplete="new-password"`,
		`autocomplete="current-password"`, `PLAYDOCARR_ACCOUNT_SETUP=on`, `<button id="toksave" type="submit" class="wide">Sign in</button>`,
		`<button id="logout" class="ghost small hide" type="button">Log out</button>`, `id="signincode"`, `id="signinmsg"`,
		`type="password"`} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html does not contain %q", want)
		}
	}
}
