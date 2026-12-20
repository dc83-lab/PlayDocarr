package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// The agents settings (Settings → Agents & access): the Origins a browser
// may call POST /mcp from. The owner's alone, like every setting; the audit
// keeps the field's name, never the list.

// SettingAgents is the key of the stored agents settings document.
const SettingAgents = "agents.settings"

// Limits of the allowed-Origins list.
const (
	mcpOriginsMax   = 20
	mcpOriginMaxLen = 200
)

// AgentSettings is the stored document.
type AgentSettings struct {
	// MCPAllowedOrigins are the Origins (scheme://host[:port]) whose browser
	// requests POST /mcp accepts. Empty = only requests that send no Origin.
	MCPAllowedOrigins []string `json:"mcp_allowed_origins"`
}

// AgentSettings returns the agents settings in force; saved is false while
// they are the defaults.
func (s *Server) AgentSettings() (AgentSettings, bool, error) {
	var as AgentSettings
	saved, err := s.loadDoc(SettingAgents, &as)
	if as.MCPAllowedOrigins == nil {
		as.MCPAllowedOrigins = []string{}
	}
	return as, saved, err
}

// errBadOrigin is an allowed Origin that is not scheme://host[:port].
var errBadOrigin = errors.New("bad origin")

// normalOrigin is an Origin as it is compared: lower-case scheme and host,
// the port only when one was given, nothing else. An error for anything that
// is not an http or https origin.
func normalOrigin(o string) (string, error) {
	o = strings.TrimSpace(o)
	if o == "" || len(o) > mcpOriginMaxLen {
		return "", errBadOrigin
	}
	u, err := url.Parse(o)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errBadOrigin
	}
	host := u.Host
	if p := u.Port(); (u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443") {
		host = strings.TrimSuffix(host, ":"+p) // a browser sends the default port as none
	}
	return strings.ToLower(u.Scheme + "://" + host), nil
}

func (s *Server) getAgentSettings(w http.ResponseWriter, r *http.Request) {
	as, saved, err := s.AgentSettings()
	if err != nil {
		writeErr(w, 500, "store_error", "the agents settings could not be read")
		return
	}
	writeJSON(w, 200, map[string]any{"settings": as, "saved": saved})
}

func (s *Server) putAgentSettings(w http.ResponseWriter, r *http.Request) {
	var u struct {
		MCPAllowedOrigins *[]string `json:"mcp_allowed_origins"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		writeErr(w, 400, "bad_request", "body must be a JSON object of agents settings")
		return
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	as, _, err := s.AgentSettings()
	if err != nil {
		writeErr(w, 500, "store_error", "the agents settings could not be read")
		return
	}
	if u.MCPAllowedOrigins != nil {
		list := []string{}
		seen := map[string]bool{}
		for _, o := range *u.MCPAllowedOrigins {
			n, err := normalOrigin(o)
			if err != nil {
				writeJSON(w, 400, map[string]any{"error": "invalid_settings", "fields": []string{"mcp_allowed_origins"},
					"message": "each allowed Origin is scheme://host or scheme://host:port, with http or https and nothing after the host"})
				return
			}
			if !seen[n] {
				seen[n] = true
				list = append(list, n)
			}
		}
		if len(list) > mcpOriginsMax {
			writeJSON(w, 400, map[string]any{"error": "invalid_settings", "fields": []string{"mcp_allowed_origins"},
				"message": "at most 20 allowed Origins"})
			return
		}
		as.MCPAllowedOrigins = list
	}
	if err := s.saveDoc(SettingAgents, as); err != nil {
		writeErr(w, 500, "store_error", "the agents settings could not be saved")
		return
	}
	writeJSON(w, 200, map[string]any{"settings": as, "saved": true})
}

// originAllowed says whether a request's Origin header may call POST /mcp:
// no Origin (not a browser), or one the owner listed.
func (s *Server) originAllowed(origin string) (bool, error) {
	if origin == "" {
		return true, nil
	}
	n, err := normalOrigin(origin)
	if err != nil {
		return false, nil // "null" and other opaque origins are never listed
	}
	as, _, err := s.AgentSettings()
	if err != nil {
		return false, err
	}
	for _, o := range as.MCPAllowedOrigins {
		if o == n {
			return true, nil
		}
	}
	return false, nil
}
