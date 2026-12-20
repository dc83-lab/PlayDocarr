package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/dc83-lab/playdocarr/internal/store"
)

// tokenMaxDays is the longest expiry a token can be created with, in days.
const tokenMaxDays = 3650

// tokenView is a named token as the API lists it: its state at the time of
// the answer, never its secret or hash.
type tokenView struct {
	store.Token
	State string `json:"state"`
}

// createdToken is the answer to a token's creation — the only answer that
// carries its secret.
type createdToken struct {
	tokenView
	Secret string `json:"secret"`
}

func (s *Server) tokensOff(w http.ResponseWriter) bool {
	if s.cfg.Tokens == nil {
		writeErr(w, 503, "tokens_unavailable", "this server runs without named tokens")
		return true
	}
	return false
}

// listTokens lists every named token, revoked and expired ones too, newest first.
func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	if s.tokensOff(w) {
		return
	}
	all, err := s.cfg.Tokens.Tokens()
	if err != nil {
		writeErr(w, 500, "store_error", "the token store could not be read")
		return
	}
	now := s.now()
	out := make([]tokenView, 0, len(all))
	for _, t := range all {
		out = append(out, tokenView{t, t.State(now)})
	}
	writeJSON(w, 200, map[string]any{"tokens": out})
}

// createToken makes a named token and answers with its secret, once.
func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	if s.tokensOff(w) {
		return
	}
	var req struct {
		Name          string `json:"name"`
		Role          string `json:"role"`
		ExpiresInDays *int   `json:"expires_in_days"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with name, role and optionally expires_in_days")
		return
	}
	if !store.ValidTokenName(req.Name) {
		writeErr(w, 400, "bad_token_name", store.ErrTokenName.Error())
		return
	}
	if !store.ValidRole(req.Role) {
		writeErr(w, 400, "bad_token_role", store.ErrTokenRole.Error())
		return
	}
	var expires time.Time
	if req.ExpiresInDays != nil && *req.ExpiresInDays != 0 {
		days := *req.ExpiresInDays
		if days < 1 || days > tokenMaxDays {
			writeErr(w, 400, "bad_token_expiry", "expires_in_days is 0 (no expiry) or a whole number from 1 to 3650")
			return
		}
		expires = s.now().Add(time.Duration(days) * 24 * time.Hour)
	}
	t, secret, err := s.cfg.Tokens.CreateToken(req.Name, req.Role, expires)
	switch {
	case errors.Is(err, store.ErrTokenDuplicate):
		writeErr(w, 409, "token_name_taken", err.Error())
		return
	case errors.Is(err, store.ErrTokenName):
		writeErr(w, 400, "bad_token_name", err.Error())
		return
	case errors.Is(err, store.ErrTokenRole):
		writeErr(w, 400, "bad_token_role", err.Error())
		return
	case err != nil:
		writeErr(w, 500, "store_error", "the token could not be stored")
		return
	}
	w.Header().Set("Cache-Control", "no-store") // the secret is in this answer
	writeJSON(w, 201, createdToken{tokenView{t, t.State(s.now())}, secret})
}

// revokeToken revokes a named token for good; revoking it again changes nothing.
func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	if s.tokensOff(w) {
		return
	}
	id := r.PathValue("id")
	err := s.cfg.Tokens.RevokeToken(id, s.now())
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, 404, "not_found", "no token with this id")
		return
	}
	if err != nil {
		writeErr(w, 500, "store_error", "the token could not be revoked")
		return
	}
	all, err := s.cfg.Tokens.Tokens()
	if err != nil {
		writeErr(w, 500, "store_error", "the token store could not be read")
		return
	}
	for _, t := range all {
		if t.ID == id {
			writeJSON(w, 200, tokenView{t, t.State(s.now())})
			return
		}
	}
	writeErr(w, 404, "not_found", "no token with this id")
}
