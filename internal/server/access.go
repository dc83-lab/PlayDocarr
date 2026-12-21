package server

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/agentview"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// TokenStore is where named API tokens are kept and looked up (design
// product-surface-v1 §7; *store.Store in production). nil = only
// PLAYDOCARR_API_TOKEN, or no token at all; the token routes then answer 503.
type TokenStore interface {
	TokenByHash(hash string) (store.Token, bool, error)
	TouchToken(id string, at time.Time) error
	Tokens() ([]store.Token, error)
	CreateToken(name, role string, expires time.Time) (store.Token, string, error)
	RevokeToken(id string, at time.Time) error
}

// AccountStore keeps the owner account the first-visit set-up makes.
type AccountStore interface {
	Account() (store.Account, bool, error)
	SetAccount(name, password string, at time.Time) (store.Account, error)
	CheckAccount(name, password string) (store.Account, bool, error)
}

// Roles, ordered read < agent < owner. roleOpen is a route no caller has to
// identify for (health and the /session sign-in routes). An agent token is
// not a read token with more: it reaches only the agent namespace
// (agentReachable), and an owner reaches that namespace too.
const (
	roleOpen  = ""
	roleRead  = store.RoleRead
	roleAgent = store.RoleAgent
	roleOwner = store.RoleOwner
)

// Token names of the two callers that hold no named token.
const (
	tokenNameEnv   = "env"   // the PLAYDOCARR_API_TOKEN holder
	tokenNameLocal = "local" // no token configured and none sent (loopback only)
	// tokenNameWebhook names a Radarr or Sonarr webhook call in the audit; it
	// has no role and reaches nothing but its own route.
	tokenNameWebhook = "arr-webhook"
)

// roleRank orders the roles; an unknown role ranks below read and may do nothing.
func roleRank(role string) int {
	switch role {
	case roleRead:
		return 1
	case roleAgent:
		return 2
	case roleOwner:
		return 3
	}
	return 0
}

// identity is who is calling, resolved once per /api/ request. Client is the
// caller's own X-DPD-Client label: recorded, never trusted for a decision.
type identity struct {
	TokenID string
	Name    string
	Role    string
	Client  string
	// session is true when the caller was identified by the session cookie;
	// csrf is then the token every write must carry, sessionKey the
	// session's key (session.go).
	session    bool
	csrf       string
	sessionKey string
}

type identityKey struct{}

// callerOf is the identity resolved for r; the zero identity (no role) when
// none was, which every role check refuses.
func callerOf(r *http.Request) identity {
	id, _ := r.Context().Value(identityKey{}).(identity)
	return id
}

func (id identity) is(role string) bool { return id.Role == role }

// route is one API route and the least role it needs.
type route struct {
	Pattern string
	Role    string
}

// router registers API routes with their policy: there is no way to put an
// API route on the mux without naming the role it needs.
type router struct {
	mux    *http.ServeMux
	routes []route
}

// handle registers h under pattern for callers of at least role.
func (rt *router) handle(pattern, role string, h http.HandlerFunc) {
	rt.routes = append(rt.routes, route{pattern, role})
	rt.mux.Handle(pattern, requireRole(pattern, role, h))
}

// agentPrefix is the agent namespace: the agent operations, one per tool.
const agentPrefix = "/api/v1/agent/"

// agentReachable says whether an agent token may call the route pattern: the
// agent namespace, the routes about the service itself, and /session, so
// that a page still signed in with an agent token can at least sign out.
func agentReachable(pattern string) bool {
	_, path, _ := strings.Cut(pattern, " ")
	switch path {
	case "/api/v1/health", "/api/v1/whoami", "/api/v1/session", agentOpenAPIPath:
		return true
	}
	return strings.HasPrefix(path, agentPrefix)
}

// requireRole refuses a caller below role with 403 role_forbidden, and an
// agent token outside the agent namespace with 403 agent_namespace_only.
func requireRole(pattern, role string, h http.Handler) http.Handler {
	confined := !agentReachable(pattern)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := callerOf(r)
		switch {
		case confined && id.is(roleAgent):
			writeErr(w, http.StatusForbidden, agentview.ErrAgentNamespaceOnly, agentview.NewError(agentview.ErrAgentNamespaceOnly).Message)
			return
		case role != roleOpen && roleRank(id.Role) < roleRank(role):
			if strings.HasPrefix(r.URL.Path, agentPrefix) {
				agentview.WriteError(w, http.StatusForbidden, agentview.ErrRoleForbidden)
				return
			}
			writeErr(w, http.StatusForbidden, "role_forbidden",
				"this needs a token with role "+role+"; this one has role "+nonEmpty(id.Role, "none"))
			return
		}
		h.ServeHTTP(w, r)
	})
}

// whoami answers who the caller is: its token name and role, never a token id
// or secret. Clients use it to hide what the role cannot do.
func (s *Server) whoami(w http.ResponseWriter, r *http.Request) {
	id := callerOf(r)
	writeJSON(w, 200, map[string]string{"name": id.Name, "role": id.Role})
}

// authFailure is a refused identification: the status, error code and message.
type authFailure struct {
	status        int
	code, message string
	retryAfter    int // seconds, for a 429: the Retry-After header
}

// setRetryAfter writes a 429's Retry-After header.
func (f *authFailure) setRetryAfter(w http.ResponseWriter) {
	if f.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(f.retryAfter))
	}
}

// identify resolves the caller of an /api/ request. A request that sends a
// bearer token is always checked; one that sends none is the session its
// cookie names, or else the owner "local" only while no owner token is set,
// the service listens on loopback and the request's Host is a loopback name
// (the loopback rule).
func (s *Server) identify(r *http.Request) (identity, *authFailure) {
	id := identity{Client: r.Header.Get("X-DPD-Client")}
	// Only a bearer credential identifies a caller. Another scheme (a reverse
	// proxy's Basic login) is not ours to judge: it counts as no token.
	got, isBearer := bearer(r.Header.Get("Authorization"))
	if !isBearer {
		sid, found, fail := s.sessionIdentity(r)
		if fail != nil || found {
			sid.Client = id.Client
			return sid, fail
		}
		// The loopback rule holds only for a request addressed to this
		// machine by a loopback name: a page that rebinds its own name to
		// 127.0.0.1 (DNS rebinding) sends its own name as Host and gets no
		// owner for free.
		if s.localOwnerFor(r) {
			id.Name, id.Role = tokenNameLocal, roleOwner
			return id, nil
		}
		return id, &authFailure{status: http.StatusUnauthorized, code: "unauthorized", message: "sign in, or send a valid bearer token"}
	}
	// A bearer is a credential guess like a sign-in: the same limit per
	// client address holds here, or a guesser would skip POST /session.
	addr := clientAddr(r)
	if over, wait := s.signIns.blocked(addr, s.now()); over {
		f := &authFailure{status: http.StatusTooManyRequests, code: "too_many_attempts",
			message: "too many failed sign-ins from this address; try again in " + waitWords(wait)}
		f.retryAfter = retryAfterSeconds(wait)
		return id, f
	}
	if s.cfg.Token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.Token)) == 1 {
		id.Name, id.Role = tokenNameEnv, roleOwner
		return id, nil
	}
	if s.cfg.Tokens != nil && got != "" {
		t, found, err := s.cfg.Tokens.TokenByHash(store.HashSecret(got))
		if err != nil {
			// The error names no secret: the lookup is by hash.
			return id, &authFailure{status: http.StatusInternalServerError, code: "store_error", message: "the token store could not be read"}
		}
		if found {
			// A refused known token is still named in the audit, so the owner
			// can tell which integration holds a stale one.
			id.TokenID, id.Name, id.Role = t.ID, t.Name, t.Role
			switch t.State(s.now()) {
			case store.TokenRevoked:
				return id, &authFailure{status: http.StatusUnauthorized, code: "token_revoked", message: "this token was revoked"}
			case store.TokenExpired:
				return id, &authFailure{status: http.StatusUnauthorized, code: "token_expired", message: "this token has expired"}
			}
			if !store.ValidRole(t.Role) {
				id.Role = ""
				return id, &authFailure{status: http.StatusUnauthorized, code: "unauthorized", message: "a valid bearer token is required"}
			}
			_ = s.cfg.Tokens.TouchToken(t.ID, s.now()) // last use is a hint; a failed write refuses nothing
			return id, nil
		}
	}
	s.signIns.failed(addr, s.now())
	return id, &authFailure{status: http.StatusUnauthorized, code: "unauthorized", message: "a valid bearer token is required"}
}

// sessionPath reports the sign-in route, which an anonymous caller may reach.
func sessionPath(p string) bool { return p == "/api/v1/session" }

// openPath is a route any caller may read with whatever credential it sends,
// none, wrong or expired: liveness, and the agent OpenAPI, which holds nothing
// private and which tool clients fetch before they are given a token.
func openPath(p string) bool { return p == "/api/v1/health" || p == agentOpenAPIPath }

// bearer is the credential of an Authorization header that uses the Bearer
// scheme (any letter case); ok is false for no header or another scheme.
func bearer(header string) (string, bool) {
	scheme, cred, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return cred, true
}

func (s *Server) auth(next http.Handler) http.Handler { return s.guard(next, nil) }

// guard identifies the caller of every /api/ request, refuses what must be
// refused, and records each write and each refusal in the audit journal
// once the answer is written. lookup names the registered route pattern of a
// request (nil = recorded without one).
func (s *Server) guard(next http.Handler, lookup routeLookup) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		rec := &auditWriter{ResponseWriter: w, logf: s.logf, req: r.Method + " " + r.URL.Path}
		id, note := s.serveAPI(rec, r, next, lookup)
		s.writeAudit(r, lookup, rec, id, note)
	})
}

// serveAPI answers one /api/ request and returns who it was from (zero when
// not identified) and what the audit keeps of its body.
func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request, next http.Handler, lookup routeLookup) (identity, bodyNote) {
	// A browser request without a bearer token (the loopback owner, a session
	// cookie, a sign-in) is refused when another site sent it; a bearer
	// request is the token's to judge.
	if _, isBearer := bearer(r.Header.Get("Authorization")); !isBearer && crossSiteWrite(r) {
		writeErr(w, http.StatusForbidden, "cross_site",
			"a request that changes something must come from this service's own page or from a client that is not a browser")
		return identity{}, bodyNote{}
	}
	if openPath(r.URL.Path) && isRead(r.Method) {
		next.ServeHTTP(w, r)
		return identity{}, bodyNote{}
	}
	if hookPath(r.URL.Path) && r.Method == http.MethodPost {
		// Radarr or Sonarr: it holds no token, only the instance's webhook
		// password, which the handler checks itself. Nothing else is reached.
		next.ServeHTTP(w, r)
		return identity{Name: tokenNameWebhook, Client: r.Header.Get("X-DPD-Client")}, bodyNote{}
	}
	id, fail := s.identify(r)
	if fail != nil && sessionPath(r.URL.Path) && fail.status == http.StatusUnauthorized {
		// Signing in, out, or asking whether one is signed in needs no
		// identity: the handler answers for the anonymous caller.
		id, fail = identity{Client: id.Client}, nil
	}
	if fail != nil {
		if fail.status == http.StatusTooManyRequests {
			auditLimited(w)
		}
		fail.setRetryAfter(w)
		writeErr(w, fail.status, fail.code, fail.message)
		// The audit names a matched but refused token (revoked, expired) and
		// the caller's label; the request reached no handler.
		return identity{TokenID: id.TokenID, Name: id.Name, Role: id.Role, Client: id.Client}, bodyNote{}
	}
	if id.session && !isRead(r.Method) && !csrfOK(r, id) {
		writeErr(w, http.StatusForbidden, "csrf_failed",
			"a change under a signed-in session must carry its "+csrfHeader+" header; reload the page")
		return identity{TokenID: id.TokenID, Name: id.Name, Role: id.Role, Client: id.Client}, bodyNote{}
	}
	r2 := r.WithContext(context.WithValue(r.Context(), identityKey{}, id))
	var note bodyNote
	if !isRead(r.Method) && s.cfg.Audit != nil {
		var pattern string
		if lookup != nil {
			pattern = lookup(r)
		}
		note = peekBody(r2, strings.HasPrefix(pattern, "PUT /api/v1/settings"))
	}
	next.ServeHTTP(w, r2)
	return id, note
}
