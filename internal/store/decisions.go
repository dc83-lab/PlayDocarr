package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Decision states: open until the owner (or, for approve-lossy, an allowed
// agent) resolves it; resolved once, never again.
const (
	DecisionOpen     = "open"
	DecisionResolved = "resolved"
)

// DecisionRow is a stored decision (design product-surface-v1 §2): one thing
// that needs the owner. The store keeps the columns lists, filters and the
// one-open rule need; the resolution, who resolved it and what the owner reads
// are Body, which internal/plans owns.
type DecisionRow struct {
	ID         string
	Kind       string
	PlanID     string // "" when the decision is not about a plan
	FixID      string // "" when the decision is not about one fix
	State      string
	CreatedAt  time.Time
	ResolvedAt time.Time // zero while open
	Body       json.RawMessage
}

// ErrDecisionResolved: the decision was resolved already; it cannot be
// resolved again.
var ErrDecisionResolved = errors.New("store: the decision was resolved already")

// ErrDecisionKind: a decision needs a kind.
var ErrDecisionKind = errors.New("store: a decision needs a kind")

const decisionCols = `id, kind, plan_id, fix_id, state, created_at, resolved_at, body`

func scanDecision(sc scanner) (DecisionRow, error) {
	var d DecisionRow
	var created, resolved int64
	var body string
	if err := sc.Scan(&d.ID, &d.Kind, &d.PlanID, &d.FixID, &d.State, &created, &resolved, &body); err != nil {
		return DecisionRow{}, err
	}
	d.CreatedAt, d.ResolvedAt, d.Body = fromNS(created), fromNS(resolved), json.RawMessage(body)
	return d, nil
}

func decisionIn(q querier, id string) (DecisionRow, error) {
	d, err := scanDecision(q.QueryRow(`SELECT `+decisionCols+` FROM decisions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return DecisionRow{}, ErrNotFound
	}
	return d, err
}

// OpenDecision keeps a new open decision. At most one decision of a kind is
// open per plan and fix: when one is, it comes back with created false and d
// is not kept. An empty d.ID gets a fresh one.
func (s *Store) OpenDecision(d DecisionRow) (got DecisionRow, created bool, err error) {
	if d.Kind == "" {
		return DecisionRow{}, false, ErrDecisionKind
	}
	tx, err := s.db.Begin()
	if err != nil {
		return DecisionRow{}, false, err
	}
	defer tx.Rollback()
	old, err := scanDecision(tx.QueryRow(`SELECT `+decisionCols+` FROM decisions
		WHERE kind = ? AND plan_id = ? AND fix_id = ? AND state = ?`, d.Kind, d.PlanID, d.FixID, DecisionOpen))
	switch {
	case err == nil:
		return old, false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return DecisionRow{}, false, err
	}
	if d.ID == "" {
		d.ID = randomHex(8)
	}
	if len(d.Body) == 0 {
		d.Body = json.RawMessage(`{}`)
	}
	if _, err := tx.Exec(`INSERT INTO decisions(id, kind, plan_id, fix_id, state, created_at, resolved_at, body)
		VALUES(?,?,?,?,?,?,0,?)`, d.ID, d.Kind, d.PlanID, d.FixID, DecisionOpen, ns(d.CreatedAt), string(d.Body)); err != nil {
		return DecisionRow{}, false, err
	}
	got, err = decisionIn(tx, d.ID)
	if err != nil {
		return DecisionRow{}, false, err
	}
	return got, true, tx.Commit()
}

// Decision returns one decision, or ErrNotFound.
func (s *Store) Decision(id string) (DecisionRow, error) { return decisionIn(s.db, id) }

// The orders Decisions lists in: newest first (the default) or oldest first.
const (
	OrderNewest = "newest"
	OrderOldest = "oldest"
)

// DecisionFilter selects decisions; an empty field does not filter. Limit 0
// means no limit. Order is OrderNewest ("" too) or OrderOldest.
type DecisionFilter struct {
	State, Kind, PlanID, FixID string
	Order                      string
	Limit, Offset              int
}

// where is the filter's WHERE clause and its arguments.
func (f DecisionFilter) where() (string, []any) {
	q, args := ` WHERE 1=1`, []any{}
	for _, c := range []struct{ col, v string }{{"state", f.State}, {"kind", f.Kind}, {"plan_id", f.PlanID}, {"fix_id", f.FixID}} {
		if c.v != "" {
			q, args = q+` AND `+c.col+` = ?`, append(args, c.v)
		}
	}
	return q, args
}

// Decisions lists decisions newest first, or oldest first when f.Order is
// OrderOldest.
func (s *Store) Decisions(f DecisionFilter) ([]DecisionRow, error) {
	where, args := f.where()
	q := `SELECT ` + decisionCols + ` FROM decisions` + where
	limit := f.Limit
	if limit <= 0 {
		limit = -1 // SQLite: no limit
	}
	order := ` ORDER BY created_at DESC, rowid DESC`
	if f.Order == OrderOldest {
		order = ` ORDER BY created_at ASC, rowid ASC`
	}
	rows, err := s.db.Query(q+order+` LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DecisionRow{}
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DecisionCount counts the decisions f selects, whatever its Limit, Offset
// and Order.
func (s *Store) DecisionCount(f DecisionFilter) (int, error) {
	where, args := f.where()
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM decisions`+where, args...).Scan(&n)
	return n, err
}

// OpenDecisions lists the open decisions, newest first.
func (s *Store) OpenDecisions() ([]DecisionRow, error) {
	return s.Decisions(DecisionFilter{State: DecisionOpen})
}

// UpdateOpenDecision changes the body of one open decision in a transaction
// (evidence added while it waits): change gets the decision as stored and
// returns its new body, or nil to leave it as it is. A resolved decision is
// ErrDecisionResolved and is not changed; an unknown one is ErrNotFound.
func (s *Store) UpdateOpenDecision(id string, change func(DecisionRow) (json.RawMessage, error)) (DecisionRow, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return DecisionRow{}, err
	}
	defer tx.Rollback()
	cur, err := decisionIn(tx, id)
	if err != nil {
		return DecisionRow{}, err
	}
	if cur.State != DecisionOpen {
		return cur, ErrDecisionResolved
	}
	body, err := change(cur)
	if err != nil || len(body) == 0 {
		return cur, err
	}
	if _, err := tx.Exec(`UPDATE decisions SET body = ? WHERE id = ? AND state = ?`, string(body), id, DecisionOpen); err != nil {
		return DecisionRow{}, err
	}
	got, err := decisionIn(tx, id)
	if err != nil {
		return DecisionRow{}, err
	}
	return got, tx.Commit()
}

// ResolveDecision resolves one open decision in a transaction: resolve gets
// the decision as stored and returns its new body (the resolution, who
// resolved it), or an error that leaves it open. A decision resolved already
// is ErrDecisionResolved and comes back as stored; an unknown one is
// ErrNotFound.
func (s *Store) ResolveDecision(id string, at time.Time, resolve func(DecisionRow) (json.RawMessage, error)) (DecisionRow, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return DecisionRow{}, err
	}
	defer tx.Rollback()
	cur, err := decisionIn(tx, id)
	if err != nil {
		return DecisionRow{}, err
	}
	if cur.State != DecisionOpen {
		return cur, ErrDecisionResolved
	}
	body, err := resolve(cur)
	if err != nil {
		return cur, err
	}
	if len(body) == 0 {
		body = cur.Body
	}
	if _, err := tx.Exec(`UPDATE decisions SET state = ?, resolved_at = ?, body = ? WHERE id = ? AND state = ?`,
		DecisionResolved, ns(at), string(body), id, DecisionOpen); err != nil {
		return DecisionRow{}, err
	}
	got, err := decisionIn(tx, id)
	if err != nil {
		return DecisionRow{}, err
	}
	return got, tx.Commit()
}
