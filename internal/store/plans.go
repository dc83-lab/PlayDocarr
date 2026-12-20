package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// PlanRow is a stored plan (design product-surface-v1 §1). The store keeps
// the columns lists and lookups need; everything else of the plan (who
// proposed it, its items, when it runs) is Body, which internal/plans owns.
type PlanRow struct {
	ID       string
	DeviceID string
	State    string
	// IdempotencyKey is "" when the proposer sent none; a key names one plan.
	IdempotencyKey string
	PlanHash       string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Body           json.RawMessage
}

// ErrPlanID: a plan needs an id.
var ErrPlanID = errors.New("store: a plan needs an id")

const planCols = `id, device_id, state, COALESCE(idempotency_key, ''), plan_hash, created_at, updated_at, body`

func scanPlan(sc scanner) (PlanRow, error) {
	var p PlanRow
	var created, updated int64
	var body string
	if err := sc.Scan(&p.ID, &p.DeviceID, &p.State, &p.IdempotencyKey, &p.PlanHash, &created, &updated, &body); err != nil {
		return PlanRow{}, err
	}
	p.CreatedAt, p.UpdatedAt, p.Body = fromNS(created), fromNS(updated), json.RawMessage(body)
	return p, nil
}

func planIn(q querier, where string, arg any) (PlanRow, error) {
	p, err := scanPlan(q.QueryRow(`SELECT `+planCols+` FROM plans WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return PlanRow{}, ErrNotFound
	}
	return p, err
}

// nullable keeps "" as NULL, so that a UNIQUE column holds any number of
// rows without a value.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// CreatePlan keeps a new plan. A plan whose idempotency key is already taken
// is not created: the plan that holds the key comes back with created false,
// whatever else p says.
func (s *Store) CreatePlan(p PlanRow) (got PlanRow, created bool, err error) {
	if p.ID == "" {
		return PlanRow{}, false, ErrPlanID
	}
	tx, err := s.db.Begin()
	if err != nil {
		return PlanRow{}, false, err
	}
	defer tx.Rollback()
	if p.IdempotencyKey != "" {
		old, err := planIn(tx, `idempotency_key = ?`, p.IdempotencyKey)
		if err == nil {
			return old, false, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return PlanRow{}, false, err
		}
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = p.CreatedAt
	}
	if len(p.Body) == 0 {
		p.Body = json.RawMessage(`{}`)
	}
	if _, err := tx.Exec(`INSERT INTO plans(id, device_id, state, idempotency_key, plan_hash, created_at, updated_at, body)
		VALUES(?,?,?,?,?,?,?,?)`, p.ID, p.DeviceID, p.State, nullable(p.IdempotencyKey), p.PlanHash,
		ns(p.CreatedAt), ns(p.UpdatedAt), string(p.Body)); err != nil {
		return PlanRow{}, false, err
	}
	got, err = planIn(tx, `id = ?`, p.ID)
	if err != nil {
		return PlanRow{}, false, err
	}
	return got, true, tx.Commit()
}

// Plan returns one plan, or ErrNotFound.
func (s *Store) Plan(id string) (PlanRow, error) { return planIn(s.db, `id = ?`, id) }

// PlanByKey returns the plan that holds an idempotency key, or ErrNotFound.
func (s *Store) PlanByKey(key string) (PlanRow, error) {
	if key == "" {
		return PlanRow{}, ErrNotFound
	}
	return planIn(s.db, `idempotency_key = ?`, key)
}

// Plans lists plans newest first: at most limit of them after skipping
// offset (limit 0 = all), only those in state unless state is "".
func (s *Store) Plans(state string, limit, offset int) ([]PlanRow, error) {
	q, args := `SELECT `+planCols+` FROM plans`, []any{}
	if state != "" {
		q, args = q+` WHERE state = ?`, append(args, state)
	}
	if limit <= 0 {
		limit = -1 // SQLite: no limit
	}
	rows, err := s.db.Query(q+` ORDER BY created_at DESC, rowid DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlanRow{}
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdatePlan changes one plan in a transaction: change gets the plan as
// stored and returns it as it should be, or an error that leaves it as it
// was (and comes back unchanged). The id, device, key and creation time stay;
// state, hash, body and the update time are written.
func (s *Store) UpdatePlan(id string, change func(PlanRow) (PlanRow, error)) (PlanRow, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return PlanRow{}, err
	}
	defer tx.Rollback()
	cur, err := planIn(tx, `id = ?`, id)
	if err != nil {
		return PlanRow{}, err
	}
	next, err := change(cur)
	if err != nil {
		return cur, err
	}
	if len(next.Body) == 0 {
		next.Body = cur.Body
	}
	if _, err := tx.Exec(`UPDATE plans SET state = ?, plan_hash = ?, updated_at = ?, body = ? WHERE id = ?`,
		next.State, next.PlanHash, ns(next.UpdatedAt), string(next.Body), id); err != nil {
		return PlanRow{}, err
	}
	got, err := planIn(tx, `id = ?`, id)
	if err != nil {
		return PlanRow{}, err
	}
	return got, tx.Commit()
}
