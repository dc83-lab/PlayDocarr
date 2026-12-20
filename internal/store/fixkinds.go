package store

import (
	"database/sql"
	"errors"
	"time"
)

// FixKind is what one player app on a named device showed about one kind of
// fix (a recipe at one revision): the state (internal/plans names them), how
// it was known, the film that tested it, a note and when it was written. The
// store keeps the record; internal/plans owns what the states mean.
type FixKind struct {
	ID        string    `json:"id"`
	DeviceID  string    `json:"device_id"`
	Client    string    `json:"client"`
	Recipe    string    `json:"recipe"`
	Revision  int       `json:"revision"`
	State     string    `json:"state"`
	How       string    `json:"how,omitempty"`
	TestFixID string    `json:"test_fix_id,omitempty"`
	TestTitle string    `json:"test_title,omitempty"`
	Note      string    `json:"note,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ErrFixKind: a record needs a device, an app, a recipe, a revision and a state.
var ErrFixKind = errors.New("store: a fix kind needs a device, a client, a recipe, a revision and a state")

const fixKindCols = `id, device_id, client, recipe, revision, state, how, test_fix_id, test_title, note, updated_at`

func scanFixKind(sc scanner) (FixKind, error) {
	var k FixKind
	var at int64
	if err := sc.Scan(&k.ID, &k.DeviceID, &k.Client, &k.Recipe, &k.Revision, &k.State, &k.How,
		&k.TestFixID, &k.TestTitle, &k.Note, &at); err != nil {
		return FixKind{}, err
	}
	k.UpdatedAt = fromNS(at)
	return k, nil
}

func fixKindIn(q querier, where string, args ...any) (FixKind, error) {
	k, err := scanFixKind(q.QueryRow(`SELECT `+fixKindCols+` FROM device_fix_kinds WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return FixKind{}, ErrNotFound
	}
	return k, err
}

// FixKind returns one record by id, or ErrNotFound.
func (s *Store) FixKind(id string) (FixKind, error) { return fixKindIn(s.db, `id = ?`, id) }

// FixKinds lists a device's records ("" = every device's), by device, recipe,
// revision (newest first) and app.
func (s *Store) FixKinds(deviceID string) ([]FixKind, error) {
	q, args := `SELECT `+fixKindCols+` FROM device_fix_kinds`, []any{}
	if deviceID != "" {
		q, args = q+` WHERE device_id = ?`, append(args, deviceID)
	}
	rows, err := s.db.Query(q+` ORDER BY device_id, recipe, revision DESC, client`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FixKind{}
	for rows.Next() {
		k, err := scanFixKind(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// UpsertFixKind writes the record of one device, app, recipe and revision:
// a new one gets an id, an existing one keeps its id and takes every other
// field from k. It returns the record as stored.
func (s *Store) UpsertFixKind(k FixKind) (FixKind, error) {
	if k.DeviceID == "" || k.Client == "" || k.Recipe == "" || k.Revision < 1 || k.State == "" {
		return FixKind{}, ErrFixKind
	}
	tx, err := s.db.Begin()
	if err != nil {
		return FixKind{}, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO device_fix_kinds(`+fixKindCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(device_id, client, recipe, revision) DO UPDATE SET state=excluded.state, how=excluded.how,
			test_fix_id=excluded.test_fix_id, test_title=excluded.test_title, note=excluded.note,
			updated_at=excluded.updated_at`,
		randomHex(8), k.DeviceID, k.Client, k.Recipe, k.Revision, k.State, k.How, k.TestFixID, k.TestTitle,
		k.Note, ns(k.UpdatedAt)); err != nil {
		return FixKind{}, err
	}
	got, err := fixKindIn(tx, `device_id = ? AND client = ? AND recipe = ? AND revision = ?`,
		k.DeviceID, k.Client, k.Recipe, k.Revision)
	if err != nil {
		return FixKind{}, err
	}
	return got, tx.Commit()
}

// ClearFixKind removes one record and returns it as it was; an unknown id is
// ErrNotFound. The device forgets what that app showed about the kind; its
// other apps' records of it stay.
func (s *Store) ClearFixKind(id string) (FixKind, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return FixKind{}, err
	}
	defer tx.Rollback()
	k, err := fixKindIn(tx, `id = ?`, id)
	if err != nil {
		return FixKind{}, err
	}
	if _, err := tx.Exec(`DELETE FROM device_fix_kinds WHERE id = ?`, id); err != nil {
		return FixKind{}, err
	}
	return k, tx.Commit()
}
