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
// person signs in once with a credential — the one-time setup code printed to
// the log, PLAYDOCARR_API_TOKEN or a named token — and the page then carries an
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
	tokenHash string   // the named token it was opened with; "" for the setup code and PLAYDOCARR_API_TOKEN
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

// IssueSetupCode makes the one-time setup code when the service needs one:
// it is reachable beyond loopback and has no owner credential yet (no
// PLAYDOCARR_API_TOKEN, no live owner named token). The caller prints it once to the
// log; the server keeps only its hash. ok is false when no code is needed.
func (s *Server) IssueSetupCode() (code string, expires time.Time, ok bool, err error) {
	if !s.cfg.LoginRequired || s.cfg.Token != "" {
		return "", time.Time{}, false, nil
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
// named token can no longer be used (the session is then closed).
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
		tokenHash: tokenHash, csrf: csrf, created: now, lastSeen: now,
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
}

// getSession says whether and how the caller is signed in; for a session it
// hands the page its CSRF token (the cookie itself is out of the page's reach).
func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	id := callerOf(r)
	v := sessionView{LoginRequired: !s.localOwnerFor(r), SetupCodeWaiting: s.setupWaiting()}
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

// createSession signs a person in with the setup code, PLAYDOCARR_API_TOKEN or a
// named token, and sets the session cookie. The credential is read from the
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
		Secret string `json:"secret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, loginBodyMax)).Decode(&req); err != nil || strings.TrimSpace(req.Secret) == "" {
		writeErr(w, 400, "bad_request", "body must be JSON with secret: the setup code from the log or an access token")
		return
	}
	secret := strings.TrimSpace(req.Secret)
	var id identity
	var tokenHash string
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
	// Only an owner's sign-in clears the address: a read-token holder must
	// not reset the count between guesses (an owner credential already
	// holds everything a guess could win).
	if id.Role == roleOwner {
		s.signIns.succeeded(addr)
	}
	auditActor(w, id)
	cookie, csrf := s.openSession(id, tokenHash)
	setSessionCookie(w, r, cookie, int(sessionMax/time.Second))
	w.Header().Set("Cache-Control", "no-store")
	now := s.now()
	writeJSON(w, 201, sessionView{SignedIn: true, Name: id.Name, Role: id.Role, Via: "session", CSRFToken: csrf,
		ExpiresAt: earliest(now.Add(sessionIdle), now.Add(sessionMax)), LoginRequired: !s.localOwnerFor(r),
		SetupCodeWaiting: s.setupWaiting()})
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
