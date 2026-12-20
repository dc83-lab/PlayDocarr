package server

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/store"
)

// Ten failed sign-ins from one address within ten minutes lock that address
// out with 429 and Retry-After, even for the right secret, until the oldest
// failure is ten minutes old; an owner's success before that clears the count.
func TestSignInRateLimit(t *testing.T) {
	rig := newSessionRig(t, "env-secret", true, map[string]string{"viewer": store.RoleRead})
	fail := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("guess-"+strconv.Itoa(i))); resp.StatusCode != 401 || m["error"] != "login_failed" {
				t.Fatalf("guess %d: %d %v", i, resp.StatusCode, m)
			}
		}
	}
	// Nine failures, then a read-token sign-in: the count stays, so a read
	// holder cannot reset it between guesses; the tenth locks.
	fail(9)
	signIn(t, rig.url, rig.secrets["viewer"])
	if resp, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("one-more")); resp.StatusCode != 401 {
		t.Fatalf("tenth failure: %d", resp.StatusCode)
	}
	if resp, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("env-secret")); resp.StatusCode != 429 {
		t.Fatalf("after a read sign-in and a tenth failure: %d", resp.StatusCode)
	}
	rig.clock.add(10 * time.Minute)
	// Nine failures, then an owner sign-in: the count starts again.
	fail(9)
	signIn(t, rig.url, "env-secret")
	fail(9)
	rig.clock.add(time.Minute)
	fail(1) // the tenth since the success
	resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("env-secret"))
	if resp.StatusCode != 429 || m["error"] != "too_many_attempts" {
		t.Fatalf("eleventh attempt, right secret: %d %v", resp.StatusCode, m)
	}
	// The oldest of the ten failures is one minute older than the rest: it ages
	// out in nine minutes.
	if ra := resp.Header.Get("Retry-After"); ra != "540" {
		t.Fatalf("Retry-After %q, want 540", ra)
	}
	if msg, _ := m["message"].(string); msg != "too many failed sign-ins from this address; try again in 9 minutes" {
		t.Fatalf("message %q", msg)
	}
	// A bearer from the locked address is refused too, before it is compared:
	// otherwise guessing would go on through any route.
	if resp, _ := sreq(t, "GET", rig.url+"/api/v1/whoami", "", "", "", "Authorization", "Bearer env-secret"); resp.StatusCode != 429 {
		t.Fatalf("bearer while the sign-in is locked: %d", resp.StatusCode)
	}
	rig.clock.add(9*time.Minute - time.Second)
	if resp, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody("env-secret")); resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("one second before the oldest failure ages out: %d %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	rig.clock.add(time.Second)
	// Nine failures left in the window: one more locks it again, a success clears it.
	signIn(t, rig.url, "env-secret")
	fail(10)
	if resp, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", secretBody(rig.secrets["viewer"])); resp.StatusCode != 429 {
		t.Fatalf("named token while locked: %d", resp.StatusCode)
	}
}

// A short PLAYDOCARR_API_TOKEN still works; Settings → System tells the owner, and
// only the owner, to make it longer. The page shows the line.
func TestShortOwnerTokenWarning(t *testing.T) {
	rig := newSessionRig(t, "short-secret", true, map[string]string{"viewer": store.RoleRead})
	_, m := sreq(t, "GET", rig.url+"/api/v1/settings", "", "", "", "Authorization", "Bearer short-secret")
	if w, _ := m["warnings"].([]any); len(w) != 1 || w[0] != ShortOwnerTokenWarning {
		t.Fatalf("owner sees %v", m["warnings"])
	}
	_, m = sreq(t, "GET", rig.url+"/api/v1/settings", "", "", "", "Authorization", "Bearer "+rig.secrets["viewer"])
	if w, ok := m["warnings"].([]any); !ok || len(w) != 0 {
		t.Fatalf("a read token sees %v", m["warnings"])
	}
	long := newSessionRig(t, strings.Repeat("k", MinOwnerTokenLen), true, nil)
	_, m = sreq(t, "GET", long.url+"/api/v1/settings", "", "", "", "Authorization", "Bearer "+strings.Repeat("k", MinOwnerTokenLen))
	if w, ok := m["warnings"].([]any); !ok || len(w) != 0 {
		t.Fatalf("a 24-character token warned: %v", m["warnings"])
	}
	js := get(t, long.url, "/app.js")
	mustContain(t, "app.js", js, "((S.settings || {}).warnings || [])", "data-syswarn",
		"server time now ' + esc(st.server_clock)", "st.time_zone_name")
}

// The limit is per client address, and its memory stays bounded.
func TestSignInLimitPerAddress(t *testing.T) {
	var l signInLimit
	now := time.Now()
	for i := 0; i < signInMaxFails+5; i++ {
		l.failed("192.0.2.1", now)
	}
	if over, _ := l.blocked("192.0.2.1", now); !over {
		t.Fatal("the guessing address is not blocked")
	}
	if over, _ := l.blocked("192.0.2.2", now); over {
		t.Fatal("another address is blocked")
	}
	if n := len(l.fails["192.0.2.1"]); n != signInMaxFails {
		t.Fatalf("kept %d failures, want %d", n, signInMaxFails)
	}
	for i := 0; i < signInAddrCap+10; i++ {
		l.failed("198.51.100."+strconv.Itoa(i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(l.fails) > signInAddrCap {
		t.Fatalf("%d addresses kept, cap %d", len(l.fails), signInAddrCap)
	}
	if _, ok := l.fails["198.51.100."+strconv.Itoa(signInAddrCap+9)]; !ok {
		t.Fatal("the newest address was dropped")
	}
	r := httptest.NewRequest("POST", "/api/v1/session", nil)
	r.RemoteAddr = "[2001:db8::1]:5555"
	if a := clientAddr(r); a != "2001:db8::1" {
		t.Fatalf("clientAddr %q", a)
	}
}

// A bearer guess on any route counts against the same limit as a sign-in,
// and a blocked address is refused before its token is even compared.
func TestBearerGuessesShareTheSignInLimit(t *testing.T) {
	s := New(Config{Token: "the-real-owner-token-0123456789"})
	h := s.Handler()
	guess := func(tok string) int {
		r := localRequest("GET", "/api/v1/settings", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < signInMaxFails; i++ {
		if c := guess("wrong"); c != 401 {
			t.Fatalf("guess %d: %d", i, c)
		}
	}
	if c := guess("wrong"); c != 429 {
		t.Fatalf("after the limit: %d", c)
	}
	if c := guess("the-real-owner-token-0123456789"); c != 429 {
		t.Fatalf("the real token from a blocked address: %d", c)
	}
	// The refusal says when to come back, on the API and on /mcp alike, and
	// /mcp names it as a refusal an agent can read, not a server fault.
	r := localRequest("GET", "/api/v1/settings", nil)
	r.Header.Set("Authorization", "Bearer wrong")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("API: %d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	r = localRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Authorization", "Bearer wrong")
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), `"code":"too_many_attempts"`) ||
		!strings.Contains(w.Body.String(), `"retry_after":`+w.Header().Get("Retry-After")) {
		t.Fatalf("/mcp: %d Retry-After %q %s", w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
}
