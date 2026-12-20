package agentview

import (
	"encoding/json"
	"net/http"
)

// Error is what an agent gets when an operation does not happen: a code and
// that code's one static message. A Go error's own text never reaches an
// agent — it can carry a path or a title.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error codes an agent can be given. They are part of the frozen v1 agent
// surface: a code may be added, never renamed.
const (
	ErrUnauthorized         = "unauthorized"
	ErrOwnerTokenRefused    = "owner_token_refused"
	ErrRoleForbidden        = "role_forbidden"
	ErrAgentNamespaceOnly   = "agent_namespace_only"
	ErrBadRequest           = "bad_request"
	ErrNotFound             = "not_found"
	ErrUnknownDevice        = "unknown_device"
	ErrNoReport             = "no_report"
	ErrPlanChanged          = "plan_changed"
	ErrPlanNotOpen          = "plan_not_open"
	ErrAgentSwitchOff       = "agent_switch_off"
	ErrAgentUndoLimit       = "agent_undo_limit"
	ErrNotUndoable          = "not_undoable"
	ErrBusy                 = "busy"
	ErrUnavailable          = "unavailable"
	ErrMediaServer          = "media_server_error"
	ErrInternal             = "internal_error"
	ErrMethodNotAllowed     = "method_not_allowed"
	ErrOriginRefused        = "origin_refused"
	ErrHostRefused          = "host_refused"
	ErrRequestTooLarge      = "request_too_large"
	ErrProposeAfterAnalysis = "propose_again_after_analysis"
	// ErrServerVersionUntested: the connected media server's version was not
	// tested with this release, so no fix is approved or started.
	ErrServerVersionUntested = "server_version_untested"
)

// messages holds the one message of each code: static, plain English, no
// data in it. Each says what the agent or its person can do about it.
var messages = map[string]string{
	ErrUnauthorized: "a valid bearer token is required",
	ErrOwnerTokenRefused: "agents may not use the owner token; create an agent token in Settings → Agents & access " +
		"and use that one",
	ErrRoleForbidden:        "this token's role may not do this",
	ErrAgentNamespaceOnly:   "an agent token reaches only the agent operations under /api/v1/agent/",
	ErrBadRequest:           "the request is not valid for this operation; check its fields against the agent OpenAPI",
	ErrNotFound:             "no such object",
	ErrUnknownDevice:        "no device has this id or name; list_devices names them",
	ErrNoReport:             "this device has no report yet; call diagnose with refresh set to true",
	ErrPlanChanged:          "the plan changed since it was read; read it again with get_plan and use its new plan_hash",
	ErrPlanNotOpen:          "the plan is finished or cancelled and cannot change",
	ErrAgentSwitchOff:       "the owner has not allowed agents to do this (Settings → Agents & access); a person decides it",
	ErrAgentUndoLimit:       "an agent may undo at most one fix per plan and one per 24 hours; a person can undo more",
	ErrNotUndoable:          "this fix cannot be undone now",
	ErrBusy:                 "the service is busy with this already; try again later",
	ErrUnavailable:          "this part of the service is not running on this server",
	ErrMediaServer:          "the media server did not answer as expected; try again later",
	ErrInternal:             "the service could not complete this; the owner can see the details in its log",
	ErrMethodNotAllowed:     "this method is not allowed here",
	ErrOriginRefused:        "requests from this Origin are not allowed; the owner can allow it in Settings → Agents & access",
	ErrHostRefused:          "this server answers only to its own loopback host name",
	ErrRequestTooLarge:      "the request body is too large",
	ErrProposeAfterAnalysis: "some files need file analysis first; it is queued, propose them again once it is done",
	ErrServerVersionUntested: "the media server's version has not been tested with this release, so fixes are refused " +
		"and reports still run; the owner can see which versions are tested in Settings",
}

// NewError gives the static error of a code; an unknown code becomes
// internal_error, so no caller can put its own text in front of an agent.
func NewError(code string) Error {
	if m, ok := messages[code]; ok {
		return Error{Code: code, Message: m}
	}
	return Error{Code: ErrInternal, Message: messages[ErrInternal]}
}

// ErrorCodes lists every code, for schemas and tests.
func ErrorCodes() []string {
	out := make([]string, 0, len(messages))
	for c := range messages {
		out = append(out, c)
	}
	return out
}

// WriteError sends the static error of a code with an HTTP status.
func WriteError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(NewError(code))
}
