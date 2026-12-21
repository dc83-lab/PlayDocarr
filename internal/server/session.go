package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/store"
)

// Session login for the web page (design product-surface-v1 §4 step 0). A
// person signs in once with a credential — the owner account's name and
// password, the one-time setup code printed to the log, PLAYDOCARR_API_TOKEN or a
// named token — and the page then carries an
// HttpOnly, SameSite=Strict cookie instead of the token. Every request that
// changes something under a session must also send the session's CSRF token
// in X-DPD-CSRF. The token itself never reaches the page's storage or a URL.
// Sessions live in memory: a restart signs everyone out.

const (
	sessionCookie = "dpd_session"
	csrfHeader    = "X-DPD-CSRF"
	// sessionIdle signs a session out after this long without a request;
	// sessionMax after this long whatever happens.
	sessionIdle = 7 * 24 * time.Hour
	sessionMax  = 30 * 24 * time.Hour
	// sessionCap is the most sessions kept; the least recently used goes first.
	sessionCap = 256
	// setupCodeTTL is how long the setup code printed at start works.
	setupCodeTTL = time.Hour
	// tokenNameSetup names the person who signed in with the setup code.
	tokenNameSetup = "setup-code"
	// loginBodyMax caps a sign-in request body.
	loginBodyMax = 4 << 10
)

// session is one signed-in browser. The identity is re-read from its named
// token on every request, so a revoked or expired token ends the session.
type session struct {
	id        identity // TokenID, Name, Role; never the client label
	tokenHash string   // the named token it was opened with; "" for the account, the setup code and PLAYDOCARR_API_TOKEN
	// account is the owner account it was opened with, and accountAt that
	// account's PasswordAt then: a newer password ends the session.
	account   string
	accountAt time.Time
	csrf      string
	created   time.Time
	lastSeen  time.Time
}

// sessions is every open session by the hash of its cookie, and the setup
// code while one waits. The zero value is ready to use.
type sessions struct {
	mu     sync.Mutex
	byHash map[string]*session
	// setupHash is the hash of the waiting setup code, "" when none waits
	// (never issued, used, or the server needs none).
	setupHash    string
	setupExpires time.Time
}

func hashOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func randomString(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// normalSetupCode is a typed setup code as it is compared: upper case, without
// the dashes and spaces people copy along.
func normalSetupCode(s string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\t", "").Replace(strings.TrimSpace(s)))
}

// localOwner reports whether the loopback rule is in force: no owner token
// is set and the service listens on loopback.
func (s *Server) localOwner() bool { return s.cfg.Token == "" && !s.cfg.LoginRequired }

// localOwnerFor reports whether this request, sent with no credential, is the
// owner "local": the loopback rule is in force and the request is addressed
// to this machine by a loopback name (not a name rebound to 127.0.0.1).
func (s *Server) localOwnerFor(r *http.Request) bool { return s.localOwner() && loopbackHost(r.Host) }

// IssueSetupCode opens the first-visit set-up when the service needs one: it
// is reachable beyond loopback and has no owner credential yet (no owner
// account, no PLAYDOCARR_API_TOKEN, no live owner named token), or OpenSetup asks for
// it. For an hour the page then offers to make the owner account, and the
// code works once as a sign-in too. The caller prints the code once to the
// log; the server keeps only its hash. ok is false when no set-up is open.
func (s *Server) IssueSetupCode() (code string, expires time.Time, ok bool, err error) {
	if s.cfg.OpenSetup {
		return s.issueSetup()
	}
	if !s.cfg.LoginRequired {
		return "", time.Time{}, false, nil
	}
	if s.cfg.Token != "" {
		return "", time.Time{}, false, nil
	}
	if s.cfg.Accounts != nil {
		if _, exists, err := s.cfg.Accounts.Account(); err != nil {
			return "", time.Time{}, false, err
		} else if exists {
			return "", time.Time{}, false, nil
		}
	}
	if s.cfg.Tokens != nil {
		all, err := s.cfg.Tokens.Tokens()
		if err != nil {
			return "", time.Time{}, false, err
		}
		now := s.now()
		for _, t := range all {
			if t.Role == roleOwner && t.State(now) == store.TokenLive {
				return "", time.Time{}, false, nil
			}
		}
	}
	return s.issueSetup()
}

func (s *Server) issueSetup() (code string, expires time.Time, ok bool, err error) {
	b := make([]byte, 10) // 80 bits: 16 characters
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, false, err
	}
	raw := base32.StdEncoding.EncodeToString(b)
	code = raw[0:4] + "-" + raw[4:8] + "-" + raw[8:12] + "-" + raw[12:16]
	expires = s.now().Add(setupCodeTTL)
	s.sess.mu.Lock()
	s.sess.setupHash, s.sess.setupExpires = hashOf(raw), expires
	s.sess.mu.Unlock()
	return code, expires, true, nil
}

// setupWaiting reports whether a setup code waits to be used now.
func (s *Server) setupWaiting() bool {
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	return s.sess.setupHash != "" && s.now().Before(s.sess.setupExpires)
}

// accountSetupOpen reports whether the page may make the owner account now:
// the set-up is open and there is an account store.
func (s *Server) accountSetupOpen() bool { return s.cfg.Accounts != nil && s.setupWaiting() }

// takeSetup closes the set-up for the one caller that finds it open, so two
// first visitors cannot both make the account.
func (s *Server) takeSetup() bool {
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	if s.sess.setupHash == "" || !s.now().Before(s.sess.setupExpires) {
		return false
	}
	s.sess.setupHash = ""
	return true
}

// useSetupCode consumes the setup code when typed matches it. expired is true
// when it matches a code whose time is over (which is then forgotten).
func (s *Server) useSetupCode(typed string) (ok, expired bool) {
	h := hashOf(normalSetupCode(typed))
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	if s.sess.setupHash == "" || subtle.ConstantTimeCompare([]byte(h), []byte(s.sess.setupHash)) != 1 {
		return false, false
	}
	s.sess.setupHash = "" // single use, and an expired one is no use either
	if !s.now().Before(s.sess.setupExpires) {
		return false, true
	}
	return true, false
}

// sessionCookieOf is the session cookie's value, "" when none was sent.
func sessionCookieOf(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

// sessionIdentity resolves the request's session cookie. found is false when
// none was sent or it names no live session; fail is set when the session's
// named token can no longer be used, or its account's password changed
// (password_changed); the session is then closed.
func (s *Server) sessionIdentity(r *http.Request) (identity, bool, *authFailure) {
	v := sessionCookieOf(r)
	if v == "" {
		return identity{}, false, nil
	}
	key := hashOf(v)
	now := s.now()
	s.sess.mu.Lock()
	ss, ok := s.sess.byHash[key]
	if ok && (now.Sub(ss.lastSeen) > sessionIdle || now.Sub(ss.created) > sessionMax) {
		delete(s.sess.byHash, key)
		ok = false
	}
	var cur session
	if ok {
		cur = *ss
	}
	s.sess.mu.Unlock()
	if !ok {
		return identity{}, false, nil
	}
	id := cur.id
	if cur.tokenHash != "" {
		if s.cfg.Tokens == nil {
			s.dropSession(key)
			return identity{}, false, nil
		}
		t, found, err := s.cfg.Tokens.TokenByHash(cur.tokenHash)
		if err != nil {
			return identity{}, true, &authFailure{status: http.StatusInternalServerError, code: "store_error", message: "the token store could not be read"}
		}
		if !found || !store.ValidRole(t.Role) {
			s.dropSession(key)
			return identity{}, false, nil
		}
		id.TokenID, id.Name, id.Role = t.ID, t.Name, t.Role
		switch t.State(now) {
		case store.TokenRevoked:
			s.dropSession(key)
			return id, true, &authFailure{status: http.StatusUnauthorized, code: "token_revoked", message: "the token this page signed in with was revoked; sign in again"}
		case store.TokenExpired:
			s.dropSession(key)
			return id, true, &authFailure{status: http.StatusUnauthorized, code: "token_expired", message: "the token this page signed in with has expired; sign in again"}
		}
		_ = s.cfg.Tokens.TouchToken(t.ID, now)
	}
	if cur.account != "" {
		if s.cfg.Accounts == nil {
			s.dropSession(key)
			return identity{}, false, nil
		}
		a, exists, err := s.cfg.Accounts.Account()
		if err != nil {
			return identity{}, true, &authFailure{status: http.StatusInternalServerError, code: "store_error", message: "the account could not be read"}
		}
		if !exists || a.Name != cur.account || !a.PasswordAt.Equal(cur.accountAt) {
			s.dropSession(key)
			return id, true, &authFailure{status: http.StatusUnauthorized, code: "password_changed", message: "the account's password was changed; sign in again"}
		}
	}
	s.sess.mu.Lock()
	if ss, ok := s.sess.byHash[key]; ok {
		ss.lastSeen = now
	}
	s.sess.mu.Unlock()
	id.session, id.csrf, id.sessionKey = true, cur.csrf, key
	return id, true, nil
}

func (s *Server) dropSession(key string) {
	s.sess.mu.Lock()
	delete(s.sess.byHash, key)
	s.sess.mu.Unlock()
}

// openSession keeps a new session for id and returns its cookie value and
// CSRF token.
func (s *Server) openSession(id identity, tokenHash string) (cookie, csrf string) {
	return s.openSessionFor(id, tokenHash, store.Account{})
}

// openSessionFor is openSession for a sign-in with the owner account acct
// (zero for any other credential).
func (s *Server) openSessionFor(id identity, tokenHash string, acct store.Account) (cookie, csrf string) {
	cookie, csrf = randomString(32), randomString(32)
	now := s.now()
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	if s.sess.byHash == nil {
		s.sess.byHash = map[string]*session{}
	}
	for k, ss := range s.sess.byHash {
		if now.Sub(ss.lastSeen) > sessionIdle || now.Sub(ss.created) > sessionMax {
			delete(s.sess.byHash, k)
		}
	}
	for len(s.sess.byHash) >= sessionCap {
		var oldest string
		for k, ss := range s.sess.byHash {
			if oldest == "" || ss.lastSeen.Before(s.sess.byHash[oldest].lastSeen) {
				oldest = k
			}
		}
		delete(s.sess.byHash, oldest)
	}
	s.sess.byHash[hashOf(cookie)] = &session{
		id:        identity{TokenID: id.TokenID, Name: id.Name, Role: id.Role},
		tokenHash: tokenHash, account: acct.Name, accountAt: acct.PasswordAt, csrf: csrf, created: now, lastSeen: now,
	}
	return cookie, csrf
}

// csrfOK reports whether a session request carries its session's CSRF token.
func csrfOK(r *http.Request, id identity) bool {
	got := r.Header.Get(csrfHeader)
	return got != "" && id.csrf != "" && subtle.ConstantTimeCompare([]byte(got), []byte(id.csrf)) == 1
}

// secureRequest reports whether the browser reached the service over HTTPS,
// directly or through a proxy that says so; the cookie is then Secure.
func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secureRequest(r)})
}

// sessionView is the answer of GET and POST /session.
type sessionView struct {
	SignedIn bool   `json:"signed_in"`
	Name     string `json:"name,omitempty"`
	Role     string `json:"role,omitempty"`
	// Via is how this request was identified: session, bearer or local.
	Via       string    `json:"via,omitempty"`
	CSRFToken string    `json:"csrf_token,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// LoginRequired is true when a request without a credential is refused.
	LoginRequired bool `json:"login_required"`
	// SetupCodeWaiting is true while the setup code printed to the log can
	// still be used.
	SetupCodeWaiting bool `json:"setup_code_waiting"`
	// AccountSetupOpen is true while the page may make the owner account
	// (the first-visit set-up, an hour after the start).
	AccountSetupOpen bool `json:"account_setup_open"`
	// AccountExists is true once the owner account was made: the page then
	// asks for its name and password.
	AccountExists bool `json:"account_exists"`
}

// accountExists reports whether the owner account was made; a store error
// counts as no.
func (s *Server) accountExists() bool {
	if s.cfg.Accounts == nil {
		return false
	}
	_, ok, err := s.cfg.Accounts.Account()
	return err == nil && ok
}

// getSession says whether and how the caller is signed in; for a session it
// hands the page its CSRF token (the cookie itself is out of the page's reach).
func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	id := callerOf(r)
	v := sessionView{LoginRequired: !s.localOwnerFor(r), SetupCodeWaiting: s.setupWaiting(),
		AccountSetupOpen: s.accountSetupOpen(), AccountExists: s.accountExists()}
	if id.Role != "" {
		v.SignedIn, v.Name, v.Role = true, id.Name, id.Role
		switch {
		case id.session:
			v.Via, v.CSRFToken = "session", id.csrf
			s.sess.mu.Lock()
			if ss, ok := s.sess.byHash[id.sessionKey]; ok {
				v.ExpiresAt = earliest(ss.lastSeen.Add(sessionIdle), ss.created.Add(sessionMax))
			}
			s.sess.mu.Unlock()
		case id.Name == tokenNameLocal && id.TokenID == "":
			v.Via = "local"
		default:
			v.Via = "bearer"
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, v)
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// createSession signs a person in with the owner account's name and password,
// the setup code, PLAYDOCARR_API_TOKEN or a named token, and sets the session
// cookie; with create it makes the owner account during the set-up. The credential is read from the
// body only, never from a URL.
func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	addr := clientAddr(r)
	if over, wait := s.signIns.blocked(addr, s.now()); over {
		auditLimited(w)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
		writeErr(w, http.StatusTooManyRequests, "too_many_attempts",
			fmt.Sprintf("too many failed sign-ins from this address; try again in %s", waitWords(wait)))
		return
	}
	var req struct {
		Secret   string `json:"secret"`
		Name     string `json:"name"`
		Password string `json:"password"`
		Create   bool   `json:"create"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, loginBodyMax)).Decode(&req); err != nil ||
		(strings.TrimSpace(req.Secret) == "" && (strings.TrimSpace(req.Name) == "" || req.Password == "")) {
		writeErr(w, 400, "bad_request", "body must be JSON with name and password, or secret: the setup code from the log or an access token")
		return
	}
	if req.Create {
		s.createAccount(w, r, strings.TrimSpace(req.Name), req.Password)
		return
	}
	var id identity
	var tokenHash string
	var acct store.Account
	if strings.TrimSpace(req.Secret) == "" {
		// Counted before the slow check, so parallel guesses meet the limit too.
		if over, wait := s.signIns.reserve(addr, s.now()); over {
			tooMany(w, wait)
			return
		}
		if s.cfg.Accounts != nil {
			a, found, err := s.cfg.Accounts.CheckAccount(req.Name, req.Password)
			if err != nil {
				writeErr(w, 500, "store_error", "the account could not be read")
				return
			}
			if found {
				id, acct = identity{Name: a.Name, Role: roleOwner}, a
			}
		}
		if id.Role == "" {
			writeErr(w, 401, "login_failed", "wrong name or password")
			return
		}
		s.finishSignIn(w, r, addr, id, "", acct)
		return
	}
	secret := strings.TrimSpace(req.Secret)
	ok, expired := s.useSetupCode(secret)
	switch {
	case ok:
		id = identity{Name: tokenNameSetup, Role: roleOwner}
	case expired:
		writeErr(w, 401, "setup_code_expired", "this setup code has expired; restart the service to print a new one")
		return
	case s.cfg.Token != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(s.cfg.Token)) == 1:
		id = identity{Name: tokenNameEnv, Role: roleOwner}
	case s.cfg.Tokens != nil:
		h := store.HashSecret(secret)
		t, found, err := s.cfg.Tokens.TokenByHash(h)
		if err != nil {
			writeErr(w, 500, "store_error", "the token store could not be read")
			return
		}
		if found {
			auditActor(w, identity{TokenID: t.ID, Name: t.Name, Role: t.Role})
			switch t.State(s.now()) {
			case store.TokenRevoked:
				writeErr(w, 401, "token_revoked", "this token was revoked")
				return
			case store.TokenExpired:
				writeErr(w, 401, "token_expired", "this token has expired")
				return
			}
			if t.Role == roleAgent {
				// An agent token reaches only the agent namespace: a page
				// signed in with one could do nothing there but sign out.
				writeErr(w, 403, "agent_token_for_agents", "an agent token is for agents, not for this page: sign in with the setup code or an owner or read token")
				return
			}
			if store.ValidRole(t.Role) {
				id, tokenHash = identity{TokenID: t.ID, Name: t.Name, Role: t.Role}, h
				_ = s.cfg.Tokens.TouchToken(t.ID, s.now())
			}
		}
	}
	if id.Role == "" {
		s.signIns.failed(addr, s.now())
		writeErr(w, 401, "login_failed", "that is neither the setup code nor a valid access token")
		return
	}
	s.finishSignIn(w, r, addr, id, tokenHash, acct)
}

// finishSignIn opens the session for a caller whose credential was accepted
// and answers 201 with its CSRF token.
func (s *Server) finishSignIn(w http.ResponseWriter, r *http.Request, addr string, id identity, tokenHash string, acct store.Account) {
	// Only an owner's sign-in clears the address: a read-token holder must
	// not reset the count between guesses (an owner credential already
	// holds everything a guess could win).
	if id.Role == roleOwner {
		s.signIns.succeeded(addr)
	}
	auditActor(w, id)
	cookie, csrf := s.openSessionFor(id, tokenHash, acct)
	setSessionCookie(w, r, cookie, int(sessionMax/time.Second))
	w.Header().Set("Cache-Control", "no-store")
	now := s.now()
	writeJSON(w, 201, sessionView{SignedIn: true, Name: id.Name, Role: id.Role, Via: "session", CSRFToken: csrf,
		ExpiresAt: earliest(now.Add(sessionIdle), now.Add(sessionMax)), LoginRequired: !s.localOwnerFor(r),
		SetupCodeWaiting: s.setupWaiting(), AccountSetupOpen: s.accountSetupOpen(), AccountExists: s.accountExists()})
}

// createAccount makes the owner account in the first-visit set-up and signs
// its maker in. The set-up is open for an hour after a start with no owner
// credential (or with OpenSetup); the first valid request closes it.
func (s *Server) createAccount(w http.ResponseWriter, r *http.Request, name, password string) {
	if s.cfg.Accounts == nil {
		writeErr(w, 409, "setup_closed", "this service keeps no accounts")
		return
	}
	if !store.ValidAccountName(name) {
		writeFieldErr(w, store.ErrAccountName.Error(), "name")
		return
	}
	if !store.ValidAccountPassword(password) {
		writeFieldErr(w, store.ErrAccountPassword.Error(), "password")
		return
	}
	if !s.takeSetup() {
		writeErr(w, 409, "setup_closed", "the set-up is closed: an account was already made, or the hour after the start is over. "+
			"Sign in, or restart the service with PLAYDOCARR_ACCOUNT_SETUP=on to make the account again")
		return
	}
	a, err := s.cfg.Accounts.SetAccount(name, password, s.now())
	if err != nil {
		// The set-up stays closed: restarting reopens it while no account exists.
		writeErr(w, 500, "store_error", "the account could not be saved")
		return
	}
	s.logf("owner account %q made in the first-visit set-up", a.Name)
	s.finishSignIn(w, r, clientAddr(r), identity{Name: a.Name, Role: roleOwner}, "", a)
}

// changePassword sets the owner account's password, or makes the account
// when none exists yet (an owner signed in with a token). With an account the
// current password must be sent. Every other session of the account ends;
// the caller's own stays.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Accounts == nil {
		writeErr(w, 404, "not_found", "this service keeps no accounts")
		return
	}
	var req struct {
		Name            string `json:"name"`
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, loginBodyMax)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with new_password, and current_password once an account exists")
		return
	}
	cur, exists, err := s.cfg.Accounts.Account()
	if err != nil {
		writeErr(w, 500, "store_error", "the account could not be read")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = cur.Name
	}
	if !store.ValidAccountName(name) {
		writeFieldErr(w, store.ErrAccountName.Error(), "name")
		return
	}
	if !store.ValidAccountPassword(req.NewPassword) {
		writeFieldErr(w, store.ErrAccountPassword.Error(), "new_password")
		return
	}
	if exists {
		// A session reaches here without the bearer check, so the limit is
		// applied here, counted before the slow check like a sign-in.
		addr := clientAddr(r)
		if over, wait := s.signIns.reserve(addr, s.now()); over {
			tooMany(w, wait)
			return
		}
		if _, ok, err := s.cfg.Accounts.CheckAccount(cur.Name, req.CurrentPassword); err != nil {
			writeErr(w, 500, "store_error", "the account could not be read")
			return
		} else if !ok {
			writeFieldErr(w, "the current password is wrong", "current_password")
			return
		}
		s.signIns.succeeded(addr)
	}
	a, err := s.cfg.Accounts.SetAccount(name, req.NewPassword, s.now())
	if err != nil {
		writeErr(w, 500, "store_error", "the account could not be saved")
		return
	}
	// The caller's own session moves to the new password; the others end at
	// their next request.
	if id := callerOf(r); id.session {
		s.sess.mu.Lock()
		if ss, ok := s.sess.byHash[id.sessionKey]; ok && ss.account != "" {
			ss.account, ss.accountAt, ss.id.Name = a.Name, a.PasswordAt, a.Name
		}
		s.sess.mu.Unlock()
	}
	writeJSON(w, 200, map[string]any{"name": a.Name, "password_at": a.PasswordAt})
}

// deleteSession signs the page out: the session ends on the server and the
// cookie is cleared. Without a session it only clears the cookie.
func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	if id := callerOf(r); id.session {
		s.dropSession(id.sessionKey)
	}
	setSessionCookie(w, r, "", -1)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]bool{"signed_out": true})
}

// writeFieldErr answers 400 invalid_account naming the one field at fault.
func writeFieldErr(w http.ResponseWriter, msg, field string) {
	writeJSON(w, 400, map[string]any{"error": "invalid_account", "message": msg, "fields": []string{field}})
}

// tooMany answers 429 too_many_attempts with Retry-After, audited once per window.
func tooMany(w http.ResponseWriter, wait time.Duration) {
	auditLimited(w)
	w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
	writeErr(w, http.StatusTooManyRequests, "too_many_attempts",
		fmt.Sprintf("too many failed sign-ins from this address; try again in %s", waitWords(wait)))
}
