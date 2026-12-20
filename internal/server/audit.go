package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/store"
)

// AuditStore keeps the audit journal (*store.Store in production): one row
// per API write and per refused request (design product-surface-v1 §7).
type AuditStore interface {
	AppendAudit(store.AuditRow) (store.AuditRow, error)
	AuditRows(limit int, before int64) ([]store.AuditRow, error)
}

const (
	auditDefaultLimit = 50
	auditMaxLimit     = 200
	// auditBodyPeek is how much of a write's body is read to find its field
	// names and plan hash; a larger body is passed on whole and recorded
	// without them.
	auditBodyPeek = 64 << 10
	// auditCodePeek is how much of an error answer is kept to read its code.
	auditCodePeek = 2 << 10
	// auditFieldNameMax caps one recorded field name.
	auditFieldNameMax = 64
)

// routeLookup names the registered API route pattern that serves r; "" when
// none does.
type routeLookup func(r *http.Request) string

// auditWriter passes the answer through and remembers its status and, for an
// error answer, the start of its body (to read the error code).
type auditWriter struct {
	http.ResponseWriter
	status  int
	head    []byte
	refusal string // a refusal inside a 2xx answer, set by the handler through auditRefusal
	whole   bool   // the refusal covered the whole request: nothing was done
	// target and planHash, set by the handler through auditPlan, name the
	// plan a write was about when the path does not (a new plan, a decision).
	target, planHash string
	dryRun           bool // a dry run that changed nothing: no row unless it was refused
	// changed names settings a write changed beyond the body's own field
	// names (the purge consent a choice turned on or off), set by the handler
	// through auditChanged.
	changed []string
	// actor, set by the sign-in handler through auditActor, names who signed
	// in (or whose token was refused) where the request itself named no one.
	actor *identity
	// limited, set through auditLimited, marks a 429 from the sign-in limit:
	// audited whatever the method, once per address per limiter window.
	limited bool
	// logf and req ("PUT /api/v1/…") let writeJSON log the full text of an
	// error answer whose message it cleaned for the reader.
	logf func(format string, args ...any)
	req  string
}

// auditActor records who a request turned out to be from: a sign-in names
// its credential's holder, which no header identified.
func auditActor(w http.ResponseWriter, id identity) {
	for {
		if a, ok := w.(*auditWriter); ok {
			a.actor = &id
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// auditChanged adds a setting's name to the row's fields: a write that
// changed it records so even when the body named it otherwise (the originals
// choice turns the purge consent on or off).
func auditChanged(w http.ResponseWriter, field string) {
	for {
		if a, ok := w.(*auditWriter); ok {
			a.changed = append(a.changed, field)
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// auditDryRun marks a request that only showed what it would do.
func auditDryRun(w http.ResponseWriter) {
	for {
		if a, ok := w.(*auditWriter); ok {
			a.dryRun = true
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// auditPlan records the plan a write was about: the row's target becomes the
// plan id, and its plan hash is planHash when the request body sent none.
// Either may be "" to keep the row's own.
func auditPlan(w http.ResponseWriter, planID, planHash string) {
	for {
		if a, ok := w.(*auditWriter); ok {
			a.target, a.planHash = planID, planHash
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// auditRefusal records that a handler refused what the caller asked although
// it answers 2xx (an agent's lossy approval while the owner's switch is off):
// the row carries this code, and reads refused when whole (nothing was done),
// ok otherwise.
func auditRefusal(w http.ResponseWriter, code string, whole bool) {
	for {
		if a, ok := w.(*auditWriter); ok {
			a.refusal, a.whole = code, whole
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// auditLimited marks a request the sign-in limit refused (429): the address
// is locked out.
func auditLimited(w http.ResponseWriter) {
	for {
		if a, ok := w.(*auditWriter); ok {
			a.limited = true
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

func (w *auditWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *auditWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.status >= 400 && len(w.head) < auditCodePeek {
		w.head = append(w.head, b[:min(len(b), auditCodePeek-len(w.head))]...)
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection's own writer.
func (w *auditWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// statusCode is the status the handler wrote; 200 when it wrote nothing.
func (w *auditWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// errorCode is the top-level "error" field of an error answer (or "code", as
// the agent operations name it), if it has one.
// The kept head may end mid-body (a long list of items), so the field is read
// token by token rather than by parsing the whole answer.
func (w *auditWriter) errorCode() string {
	if w.statusCode() < 400 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(w.head))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return ""
		}
		if k == "error" || k == "code" {
			var code string
			if dec.Decode(&code) != nil {
				return ""
			}
			return code
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return ""
		}
	}
	return ""
}

// bodyNote is what the audit keeps of a request body: the names of its
// top-level fields (for a settings change) and its plan hash. Never a value
// other than the plan hash.
type bodyNote struct {
	fields   string
	planHash string
}

// readCloser is a body put back together after a peek: what was read, then
// the rest of the original, closed as the original.
type readCloser struct {
	io.Reader
	io.Closer
}

// peekBody reads the start of r's body for the audit and puts it back, so
// that the handler reads the same bytes it would have. withFields asks for the
// top-level field names (settings changes).
func peekBody(r *http.Request, withFields bool) bodyNote {
	if r.Body == nil || r.Body == http.NoBody {
		return bodyNote{}
	}
	head, err := io.ReadAll(io.LimitReader(r.Body, auditBodyPeek+1))
	r.Body = readCloser{io.MultiReader(bytes.NewReader(head), r.Body), r.Body}
	if err != nil || len(head) > auditBodyPeek {
		return bodyNote{}
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(head, &top) != nil {
		return bodyNote{}
	}
	var note bodyNote
	if raw, ok := top["plan_hash"]; ok {
		var h string
		if json.Unmarshal(raw, &h) == nil {
			note.planHash = h
		}
	}
	if withFields {
		names := make([]string, 0, len(top))
		for k := range top {
			if k = store.AuditText(k, auditFieldNameMax); k != "" {
				names = append(names, strings.ReplaceAll(k, ",", ""))
			}
		}
		sort.Strings(names)
		note.fields = strings.Join(names, ",")
	}
	return note
}

// auditTarget is the value of the pattern's {id} or {root} in path (the
// escaped request path), "" when the pattern names none.
func auditTarget(pattern, escapedPath string) string {
	_, p, _ := strings.Cut(pattern, " ")
	want, got := strings.Split(p, "/"), strings.Split(escapedPath, "/")
	if len(want) != len(got) {
		return ""
	}
	for i, seg := range want {
		if seg == "{id}" || seg == "{root}" {
			v, err := url.PathUnescape(got[i])
			if err != nil {
				return ""
			}
			return v
		}
	}
	return ""
}

// auditSafeTarget is the target as the journal keeps it, cleaned and cut. A
// token route keeps only a well-formed token id, and no target that holds a
// token secret or the owner token survives (someone revoking by the secret
// instead of the id): the journal never keeps a credential.
func (s *Server) auditSafeTarget(pattern, raw string) string {
	t := store.AuditText(raw, store.AuditTargetMax)
	if t == "" {
		return ""
	}
	if strings.Contains(pattern, "/tokens/") && !store.ValidTokenID(t) {
		return "(not a token id, not kept)"
	}
	if strings.Contains(raw, store.TokenSecretPrefix) || (s.cfg.Token != "" && strings.Contains(raw, s.cfg.Token)) {
		return "(a credential, not kept)"
	}
	return t
}

// isRead is a method that changes nothing; such a request is audited only
// when it is refused.
func isRead(method string) bool { return method == http.MethodGet || method == http.MethodHead }

// writeAudit records one finished API request when it is a write or was
// refused. A refusal by the sign-in limit (429) is recorded on any method, but
// only the first per address per limiter window: a locked-out client leaves a
// trace, and its hammering does not flood the journal (the address only paces
// these rows; it is not stored). A failure to record is
// logged and changes nothing in the answer.
func (s *Server) writeAudit(r *http.Request, lookup routeLookup, rec *auditWriter, id identity, note bodyNote) {
	if s.cfg.Audit == nil {
		return
	}
	status := rec.statusCode()
	refused := status == http.StatusUnauthorized || status == http.StatusForbidden
	if rec.limited {
		if !s.signIns.auditDue(clientAddr(r), s.now()) {
			return
		}
		refused = true
	}
	if (isRead(r.Method) || rec.dryRun) && !refused {
		return
	}
	outcome, code := store.AuditOK, rec.errorCode()
	switch {
	case refused:
		outcome = store.AuditRefused
	case status >= 400 && status < 500:
		// The service said no on purpose (invalid_settings, replace_gate_closed,
		// bad_token_name, busy, plan_changed, ...): nothing failed, nothing changed.
		outcome = store.AuditRefused
	case status >= 300: // a redirect did nothing either; a 5xx is a real failure
		outcome = store.AuditError
	case rec.refusal != "" && rec.whole:
		outcome, code = store.AuditRefused, rec.refusal
	case rec.refusal != "":
		code = rec.refusal
	}
	var pattern string
	if lookup != nil {
		pattern = lookup(r)
	}
	target := auditTarget(pattern, r.URL.EscapedPath())
	if rec.target != "" {
		target = rec.target
	}
	planHash := note.planHash
	if planHash == "" {
		planHash = rec.planHash
	}
	if rec.actor != nil && id.Role == "" && id.Name == "" {
		id.TokenID, id.Name, id.Role = rec.actor.TokenID, rec.actor.Name, rec.actor.Role
	}
	row := store.AuditRow{At: s.now(), TokenID: id.TokenID, TokenName: id.Name, Role: id.Role,
		Client: store.AuditText(r.Header.Get("X-DPD-Client"), store.AuditClientMax), Method: r.Method,
		Route: pattern, Target: s.auditSafeTarget(pattern, target),
		Outcome: outcome, Status: status, Code: code, Fields: mergeFields(note.fields, rec.changed), PlanHash: planHash}
	if _, err := s.cfg.Audit.AppendAudit(row); err != nil {
		s.logf("audit: a row could not be written (%s %s, status %d): %v", r.Method, pattern, status, err)
	}
}

// mergeFields is the body's field list with the changed names added, sorted,
// each once.
func mergeFields(fields string, changed []string) string {
	if len(changed) == 0 {
		return fields
	}
	set := map[string]bool{}
	if fields != "" {
		for _, f := range strings.Split(fields, ",") {
			set[f] = true
		}
	}
	for _, f := range changed {
		set[f] = true
	}
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

// listAudit pages through the audit journal, newest first.
func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Audit == nil {
		writeErr(w, 503, "audit_unavailable", "this server runs without an audit journal")
		return
	}
	q := r.URL.Query()
	limit := auditDefaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > auditMaxLimit {
			writeErr(w, 400, "bad_request", "limit must be a whole number from 1 to "+strconv.Itoa(auditMaxLimit))
			return
		}
		limit = n
	}
	var before int64
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeErr(w, 400, "bad_request", "before must be the id of an audit entry")
			return
		}
		before = n
	}
	rows, err := s.cfg.Audit.AuditRows(limit, before)
	if err != nil {
		writeErr(w, 500, "store_error", "the audit journal could not be read")
		return
	}
	if rows == nil {
		rows = []store.AuditRow{}
	}
	out := map[string]any{"entries": rows}
	if len(rows) == limit {
		out["next_before"] = rows[len(rows)-1].ID
	}
	writeJSON(w, 200, out)
}
