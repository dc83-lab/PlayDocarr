package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/store"
)

func accountBody(name, password string, create bool) string {
	b, _ := json.Marshal(map[string]any{"name": name, "password": password, "create": create})
	return string(b)
}

func cookieOf(resp *http.Response) string {
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			return c.Value
		}
	}
	return ""
}

// The first visit makes the owner account on the page while the set-up is
// open, and is signed in by it; the set-up then closes, and the account signs
// in with its name and password from then on.
func TestFirstVisitMakesTheOwnerAccount(t *testing.T) {
	rig := newSessionRig(t, "", true, nil)
	if _, _, ok, err := rig.api.IssueSetupCode(); err != nil || !ok {
		t.Fatalf("set-up not open: %v %v", ok, err)
	}
	if resp, m := sreq(t, "GET", rig.url+"/api/v1/session", "", "", ""); resp.StatusCode != 200 ||
		m["account_setup_open"] != true || m["account_exists"] != false {
		t.Fatalf("session before the set-up: %d %v", resp.StatusCode, m)
	}
	// A short password or a bad name is refused and leaves the set-up open.
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "short", true)); resp.StatusCode != 400 || m["error"] != "invalid_account" {
		t.Fatalf("short password: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann!", "long enough pw", true)); resp.StatusCode != 400 {
		t.Fatalf("bad name: %d %v", resp.StatusCode, m)
	}
	resp, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "correct horse", true))
	if resp.StatusCode != 201 || m["name"] != "Ann" || m["role"] != "owner" || m["account_setup_open"] != false || m["account_exists"] != true {
		t.Fatalf("make the account: %d %v", resp.StatusCode, m)
	}
	cookie, csrf := cookieOf(resp), m["csrf_token"].(string)
	if r, _ := sreq(t, "GET", rig.url+"/api/v1/reports", cookie, "", ""); r.StatusCode != 200 {
		t.Fatalf("the new session reads: %d", r.StatusCode)
	}
	if r, _ := sreq(t, "POST", rig.url+"/api/v1/devices", cookie, csrf, `{"name":"TV","profile_id":"`+prof.ID+`"}`); r.StatusCode == 401 || r.StatusCode == 403 {
		t.Fatalf("the new session writes: %d", r.StatusCode)
	}
	// The set-up is closed: a second visitor cannot make or replace it, and the setup code is gone too.
	if r, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Eve", "another password", true)); r.StatusCode != 409 || m["error"] != "setup_closed" {
		t.Fatalf("second account: %d %v", r.StatusCode, m)
	}
	if _, _, ok, _ := rig.api.IssueSetupCode(); ok {
		t.Fatal("a restart with the account made opened the set-up again")
	}
	// Name and password sign in (the name without regard to case); a wrong one does not.
	if r, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("ann", "correct horse", false)); r.StatusCode != 201 || m["name"] != "Ann" {
		t.Fatalf("sign in: %d %v", r.StatusCode, m)
	}
	for _, bad := range [][2]string{{"Ann", "wrong horse"}, {"Eve", "correct horse"}} {
		if r, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody(bad[0], bad[1], false)); r.StatusCode != 401 || m["error"] != "login_failed" {
			t.Fatalf("sign in as %v: %d %v", bad, r.StatusCode, m)
		}
	}
	// The audit names the account, never the password.
	rows, err := rig.db.AuditRows(100, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), "correct horse") || !strings.Contains(string(b), `"Ann"`) {
		t.Fatalf("audit: %s", b)
	}
}

// Two first visitors at once: exactly one makes the account.
func TestFirstVisitRaceMakesOneAccount(t *testing.T) {
	rig := newSessionRig(t, "", true, nil)
	if _, _, ok, _ := rig.api.IssueSetupCode(); !ok {
		t.Fatal("set-up not open")
	}
	var wg sync.WaitGroup
	codes := make(chan int, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("user"+string(rune('a'+i)), "password-"+string(rune('a'+i)), true))
			codes <- r.StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	made := 0
	for c := range codes {
		if c == 201 {
			made++
		} else if c != 409 {
			t.Errorf("status %d", c)
		}
	}
	if made != 1 {
		t.Fatalf("%d accounts made", made)
	}
}

// The set-up is open only for an hour after the start, and never while an
// owner token exists, unless OpenSetup asks for it.
func TestAccountSetupWindow(t *testing.T) {
	rig := newSessionRig(t, "", true, nil)
	rig.api.IssueSetupCode()
	rig.clock.add(setupCodeTTL + time.Second)
	if r, m := sreq(t, "GET", rig.url+"/api/v1/session", "", "", ""); m["account_setup_open"] != false {
		t.Fatalf("after the hour: %d %v", r.StatusCode, m)
	}
	if r, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "correct horse", true)); r.StatusCode != 409 || m["error"] != "setup_closed" {
		t.Fatalf("after the hour: %d %v", r.StatusCode, m)
	}

	env := newSessionRig(t, "env-owner-secret", true, nil)
	if _, _, ok, _ := env.api.IssueSetupCode(); ok {
		t.Fatal("set-up opened beside PLAYDOCARR_API_TOKEN")
	}
	if r, _ := sreq(t, "POST", env.url+"/api/v1/session", "", "", accountBody("Ann", "correct horse", true)); r.StatusCode != 409 {
		t.Fatalf("account made beside PLAYDOCARR_API_TOKEN: %d", r.StatusCode)
	}

	// OpenSetup reopens it over an existing account, which the new one replaces;
	// sessions of the old one end.
	re := newSessionRig(t, "", true, nil)
	if _, err := re.db.SetAccount("Old", "old password", re.clock.now()); err != nil {
		t.Fatal(err)
	}
	r, m := sreq(t, "POST", re.url+"/api/v1/session", "", "", accountBody("Old", "old password", false))
	if r.StatusCode != 201 {
		t.Fatalf("old sign-in: %d %v", r.StatusCode, m)
	}
	oldCookie := cookieOf(r)
	if _, _, ok, _ := re.api.IssueSetupCode(); ok {
		t.Fatal("set-up opened over an account without OpenSetup")
	}
	re.api.cfg.OpenSetup = true
	if _, _, ok, _ := re.api.IssueSetupCode(); !ok {
		t.Fatal("OpenSetup did not open the set-up")
	}
	re.clock.add(time.Second)
	if r, m := sreq(t, "POST", re.url+"/api/v1/session", "", "", accountBody("New", "new password", true)); r.StatusCode != 201 {
		t.Fatalf("new account: %d %v", r.StatusCode, m)
	}
	if r, m := sreq(t, "GET", re.url+"/api/v1/reports", oldCookie, "", ""); r.StatusCode != 401 || m["error"] != "password_changed" {
		t.Fatalf("old session after the new account: %d %v", r.StatusCode, m)
	}
	if r, _ := sreq(t, "POST", re.url+"/api/v1/session", "", "", accountBody("Old", "old password", false)); r.StatusCode != 401 {
		t.Fatalf("old account still signs in: %d", r.StatusCode)
	}
}

// Changing the password needs the current one; it keeps the caller's session
// and ends the others. An owner signed in with a token makes the account.
func TestChangePassword(t *testing.T) {
	rig := newSessionRig(t, "env-owner-secret", true, nil)
	tc, tcsrf := signIn(t, rig.url, "env-owner-secret")
	if r, m := sreq(t, "PUT", rig.url+"/api/v1/account/password", tc, tcsrf, `{"name":"Ann","new_password":"first password"}`); r.StatusCode != 200 || m["name"] != "Ann" {
		t.Fatalf("make with a token: %d %v", r.StatusCode, m)
	}
	r1, m1 := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "first password", false))
	r2, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "first password", false))
	if r1.StatusCode != 201 || r2.StatusCode != 201 {
		t.Fatalf("sign in: %d %d", r1.StatusCode, r2.StatusCode)
	}
	c1, csrf1, c2 := cookieOf(r1), m1["csrf_token"].(string), cookieOf(r2)
	rig.clock.add(time.Second)
	if r, m := sreq(t, "PUT", rig.url+"/api/v1/account/password", c1, csrf1, `{"current_password":"wrong","new_password":"second password"}`); r.StatusCode != 400 || m["error"] != "invalid_account" {
		t.Fatalf("wrong current: %d %v", r.StatusCode, m)
	}
	if r, m := sreq(t, "PUT", rig.url+"/api/v1/account/password", c1, csrf1, `{"current_password":"first password","new_password":"second password"}`); r.StatusCode != 200 {
		t.Fatalf("change: %d %v", r.StatusCode, m)
	}
	if r, _ := sreq(t, "GET", rig.url+"/api/v1/reports", c1, "", ""); r.StatusCode != 200 {
		t.Fatalf("own session after the change: %d", r.StatusCode)
	}
	if r, m := sreq(t, "GET", rig.url+"/api/v1/reports", c2, "", ""); r.StatusCode != 401 || m["error"] != "password_changed" {
		t.Fatalf("other session after the change: %d %v", r.StatusCode, m)
	}
	if r, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "second password", false)); r.StatusCode != 201 {
		t.Fatalf("new password: %d", r.StatusCode)
	}
	// A read token cannot set it.
	rd := newSessionRig(t, "", true, map[string]string{"viewer": store.RoleRead})
	rc, rcsrf := signIn(t, rd.url, rd.secrets["viewer"])
	if r, _ := sreq(t, "PUT", rd.url+"/api/v1/account/password", rc, rcsrf, `{"name":"Eve","new_password":"evil password"}`); r.StatusCode != 403 {
		t.Fatalf("read token sets the password: %d", r.StatusCode)
	}
}

// Wrong passwords count toward the sign-in limit like wrong tokens.
func TestWrongPasswordsAreLimited(t *testing.T) {
	rig := newSessionRig(t, "", true, nil)
	if _, err := rig.db.SetAccount("Ann", "correct horse", rig.clock.now()); err != nil {
		t.Fatal(err)
	}
	var last int
	for range 11 {
		r, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "guess guess", false))
		last = r.StatusCode
	}
	if last != 429 {
		t.Fatalf("eleventh wrong password: %d", last)
	}
	if r, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "correct horse", false)); r.StatusCode != 429 {
		t.Fatalf("right password while limited: %d", r.StatusCode)
	}
}

// Parallel wrong passwords meet the limit: each is counted before the slow
// check, so no more than signInMaxFails are ever checked.
func TestParallelGuessesMeetTheLimit(t *testing.T) {
	rig := newSessionRig(t, "", true, nil)
	if _, err := rig.db.SetAccount("Ann", "correct horse", rig.clock.now()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	codes := make(chan int, 30)
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "guess guess", false))
			codes <- r.StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	checked := 0
	for c := range codes {
		if c == 401 {
			checked++
		} else if c != 429 {
			t.Errorf("status %d", c)
		}
	}
	if checked > signInMaxFails {
		t.Fatalf("%d guesses were checked, limit %d", checked, signInMaxFails)
	}
}

// A signed-in session guessing the current password meets the same limit.
func TestCurrentPasswordGuessesAreLimited(t *testing.T) {
	rig := newSessionRig(t, "", true, nil)
	if _, err := rig.db.SetAccount("Ann", "correct horse", rig.clock.now()); err != nil {
		t.Fatal(err)
	}
	r, m := sreq(t, "POST", rig.url+"/api/v1/session", "", "", accountBody("Ann", "correct horse", false))
	if r.StatusCode != 201 {
		t.Fatalf("sign in: %d", r.StatusCode)
	}
	c, csrf := cookieOf(r), m["csrf_token"].(string)
	var last int
	for range signInMaxFails + 1 {
		r, _ := sreq(t, "PUT", rig.url+"/api/v1/account/password", c, csrf, `{"current_password":"guess guess","new_password":"new password"}`)
		last = r.StatusCode
	}
	if last != 429 {
		t.Fatalf("guess after the limit: %d", last)
	}
}

// PLAYDOCARR_ACCOUNT_SETUP=on opens the set-up on a loopback listener too.
func TestOpenSetupOnLoopback(t *testing.T) {
	rig := newSessionRig(t, "", false, nil)
	if _, _, ok, _ := rig.api.IssueSetupCode(); ok {
		t.Fatal("set-up opened on loopback without OpenSetup")
	}
	rig.api.cfg.OpenSetup = true
	if _, _, ok, _ := rig.api.IssueSetupCode(); !ok {
		t.Fatal("OpenSetup did not open the set-up on loopback")
	}
}
