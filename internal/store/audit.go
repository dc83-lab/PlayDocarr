package store

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Audit outcomes: the request did what it asked (ok; a 2xx answer may still
// carry the code of a part it refused); was refused (401, 403, or a 2xx answer
// in which the server refused all of it, e.g. an agent's lossy approval while
// the owner's switch is off); or failed (any other status from 300).
const (
	AuditOK      = "ok"
	AuditRefused = "refused"
	AuditError   = "error"
)

// auditKeep is how many audit rows are kept; older ones are pruned by the
// write that pushes them out. A variable so that tests can make it small.
var auditKeep = 20000

// auditRefusedKeep is how many refused rows, and apart from them how many
// error rows, are kept: anyone who reaches the port can cause a refusal or an
// error, so each prunes only its own kind and can never push a recorded write
// (outcome ok) out of the journal.
var auditRefusedKeep = 5000

// Longest kept text per audit column, in characters. The client label and
// the target come from the caller and are cut; the rest are bounded by the
// server but cut as well, so that no column can grow without bound.
const (
	AuditClientMax   = 32
	AuditTargetMax   = 128
	auditNameMax     = TokenNameMax
	auditShortMax    = 64
	auditRouteMax    = 200
	auditFieldsMax   = 512
	auditPlanHashMax = 128
)

// AuditRow is one entry of the audit journal: who called (token, role, the
// caller's own client label), what (method, the registered route pattern —
// never the raw URL — and the path id it named), and how it ended. Fields are
// the top-level field names of a settings change, never their values.
type AuditRow struct {
	ID        int64     `json:"id"`
	At        time.Time `json:"at"`
	TokenID   string    `json:"token_id,omitempty"`
	TokenName string    `json:"token_name,omitempty"`
	Role      string    `json:"role,omitempty"`
	Client    string    `json:"client,omitempty"`
	Method    string    `json:"method"`
	Route     string    `json:"route,omitempty"`
	Target    string    `json:"target,omitempty"`
	Outcome   string    `json:"outcome"`
	Status    int       `json:"status"`
	Code      string    `json:"code,omitempty"`
	Fields    string    `json:"fields,omitempty"`
	PlanHash  string    `json:"plan_hash,omitempty"`
}

// AuditText is s made safe to keep and show: control characters and invalid
// UTF-8 removed, at most max characters.
func AuditText(s string, max int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= max {
			break
		}
		if r == utf8.RuneError || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// AppendAudit adds a row and, in the same transaction, prunes its kind: ok
// rows beyond the newest auditKeep, refused rows and error rows each beyond
// the newest auditRefusedKeep. Every text column is cleaned and cut here as
// well, whatever the caller did.
func (s *Store) AppendAudit(r AuditRow) (AuditRow, error) {
	if r.At.IsZero() {
		return AuditRow{}, errors.New("audit: no time")
	}
	switch r.Outcome {
	case AuditOK, AuditRefused, AuditError:
	default:
		return AuditRow{}, errors.New("audit: unknown outcome")
	}
	r.TokenID = AuditText(r.TokenID, auditShortMax)
	r.TokenName = AuditText(r.TokenName, auditNameMax)
	r.Role = AuditText(r.Role, auditShortMax)
	r.Client = AuditText(r.Client, AuditClientMax)
	r.Method = AuditText(r.Method, auditShortMax)
	r.Route = AuditText(r.Route, auditRouteMax)
	r.Target = AuditText(r.Target, AuditTargetMax)
	r.Code = AuditText(r.Code, auditShortMax)
	r.Fields = AuditText(r.Fields, auditFieldsMax)
	r.PlanHash = AuditText(r.PlanHash, auditPlanHashMax)

	tx, err := s.db.Begin()
	if err != nil {
		return AuditRow{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO audit(at_ns, token_id, token_name, role, client, method, route, target,
		outcome, status, code, fields, plan_hash) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		ns(r.At), r.TokenID, r.TokenName, r.Role, r.Client, r.Method, r.Route, r.Target,
		r.Outcome, r.Status, r.Code, r.Fields, r.PlanHash)
	if err != nil {
		return AuditRow{}, err
	}
	if r.ID, err = res.LastInsertId(); err != nil {
		return AuditRow{}, err
	}
	// The cut is the newest row that falls outside the kept ones; with no such
	// row the subquery is NULL and nothing is deleted.
	keep, class := auditKeep, `outcome = 'ok'`
	switch r.Outcome {
	case AuditRefused:
		keep, class = auditRefusedKeep, `outcome = 'refused'`
	case AuditError:
		keep, class = auditRefusedKeep, `outcome = 'error'`
	}
	if _, err := tx.Exec(`DELETE FROM audit WHERE `+class+` AND id <= (SELECT id FROM audit WHERE `+class+
		` ORDER BY id DESC LIMIT 1 OFFSET ?)`, keep); err != nil {
		return AuditRow{}, err
	}
	if err := tx.Commit(); err != nil {
		return AuditRow{}, err
	}
	r.At = fromNS(ns(r.At))
	return r, nil
}

// AuditRows lists up to limit rows, newest first; before > 0 lists only rows
// older than the row with that id (the next page).
func (s *Store) AuditRows(limit int, before int64) ([]AuditRow, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT id, at_ns, token_id, token_name, role, client, method, route, target,
		outcome, status, code, fields, plan_hash FROM audit`
	args := []any{}
	if before > 0 {
		q += ` WHERE id < ?`
		args = append(args, before)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditRow{}
	for rows.Next() {
		var r AuditRow
		var at int64
		if err := rows.Scan(&r.ID, &at, &r.TokenID, &r.TokenName, &r.Role, &r.Client, &r.Method, &r.Route,
			&r.Target, &r.Outcome, &r.Status, &r.Code, &r.Fields, &r.PlanHash); err != nil {
			return nil, err
		}
		r.At = fromNS(at)
		out = append(out, r)
	}
	return out, rows.Err()
}
