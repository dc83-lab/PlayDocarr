package store

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

var _ fixqueue.Store = (*Store)(nil)

// SaveFix writes the whole record, replacing any earlier one with its id.
func (s *Store) SaveFix(r fixqueue.Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO fixes(id, batch, source_id, state, queued_ns, record) VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET batch=excluded.batch, source_id=excluded.source_id, state=excluded.state,
			queued_ns=excluded.queued_ns, record=excluded.record`,
		r.ID, r.Batch, r.SourceID, string(r.State), ns(r.QueuedAt), string(b))
	return err
}

// Fix returns one record.
func (s *Store) Fix(id string) (fixqueue.Record, bool, error) {
	var raw string
	err := s.db.QueryRow(`SELECT record FROM fixes WHERE id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return fixqueue.Record{}, false, nil
	}
	if err != nil {
		return fixqueue.Record{}, false, err
	}
	var r fixqueue.Record
	return r, true, json.Unmarshal([]byte(raw), &r)
}

// Fixes lists every record in the order they were queued.
func (s *Store) Fixes() ([]fixqueue.Record, error) {
	rows, err := s.db.Query(`SELECT record FROM fixes ORDER BY queued_ns, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fixqueue.Record
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var r fixqueue.Record
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
