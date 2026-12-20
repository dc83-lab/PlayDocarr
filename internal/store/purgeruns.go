package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// PurgeWhoAutomatic is the Who of a run no person started: the automatic
// purge on a library whose person gave the consent in advance, or of an
// original a person asked to delete that could not be removed at once.
const PurgeWhoAutomatic = "automatic"

// PurgeRunRow is the summary of one retention purge run, a person's or an
// automatic one (Who). It holds no paths: the jobs journal records each name
// the run acted on.
type PurgeRunRow struct {
	ID         int64     `json:"id"`
	At         time.Time `json:"at"`
	Who        string    `json:"who"`
	Removed    int       `json:"removed"`
	FreedBytes int64     `json:"freed_bytes"`
	Conflict   bool      `json:"conflict"`
	Stopped    string    `json:"stopped,omitempty"`
}

// stopText says why a run stopped without naming a file (the action's answer
// and the journal name it).
var stopText = map[string]string{
	fixqueue.PurgeStopRequestEnded: "the request ended before the run did",
	fixqueue.PurgeStopPlaying:      "something started playing; the rest waits for the next run",
	fixqueue.PurgeStopUnreachable:  "the media server stopped answering; the rest waits for the next run",
	fixqueue.PurgeStopConflict:     "a name no longer held the recorded copy; nothing was removed there (see the journal)",
	fixqueue.PurgeStopRefused:      "a purge was refused (see the journal)",
	fixqueue.PurgeStopFailed:       "a purge failed (see the journal)",
	fixqueue.PurgeStopCap:          fmt.Sprintf("a run acts on at most %d names; run it again for the rest", fixqueue.PurgeMaxNames),
	fixqueue.PurgeStopSettingsChanged: "the library's purge consent was withdrawn or its retention raised during the run; " +
		"the rest waits for the next run",
	fixqueue.PurgeStopProblemReported: `a problem was reported with a copy ("something was wrong") during the run; ` +
		"its original stays (Settings → Cleanup, or GET /purge, says what releases it)",
}

// PurgeRunSummary is the row a finished run is kept as; who is the person or
// client that started it.
func PurgeRunSummary(run fixqueue.PurgeRun, who string) PurgeRunRow {
	return PurgeRunRow{At: run.At, Who: who, Removed: run.Removed, FreedBytes: run.FreedBytes,
		Conflict: run.Conflict, Stopped: stopText[run.StopCode]}
}

// SavePurgeRun appends a run and returns it with its id. Rows are never
// changed or removed.
func (s *Store) SavePurgeRun(r PurgeRunRow) (PurgeRunRow, error) {
	if r.At.IsZero() {
		return PurgeRunRow{}, errors.New("purge run: no time")
	}
	if r.Removed < 0 || r.FreedBytes < 0 {
		return PurgeRunRow{}, fmt.Errorf("purge run: negative counts (%d, %d)", r.Removed, r.FreedBytes)
	}
	res, err := s.db.Exec(`INSERT INTO purge_runs(at_ns, who, removed, freed_bytes, conflict, stopped) VALUES(?,?,?,?,?,?)`,
		ns(r.At), r.Who, r.Removed, r.FreedBytes, boolInt(r.Conflict), r.Stopped)
	if err != nil {
		return PurgeRunRow{}, err
	}
	if r.ID, err = res.LastInsertId(); err != nil {
		return PurgeRunRow{}, err
	}
	r.At = fromNS(ns(r.At))
	return r, nil
}

// LastPurgeRun returns the newest run; false when none was ever run.
func (s *Store) LastPurgeRun() (PurgeRunRow, bool, error) {
	runs, err := s.PurgeRuns(1)
	if err != nil || len(runs) == 0 {
		return PurgeRunRow{}, false, err
	}
	return runs[0], true, nil
}

// PurgeRuns lists up to limit runs, newest first; limit <= 0 lists all.
func (s *Store) PurgeRuns(limit int) ([]PurgeRunRow, error) {
	q := `SELECT id, at_ns, who, removed, freed_bytes, conflict, stopped FROM purge_runs ORDER BY at_ns DESC, id DESC`
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = s.db.Query(q+` LIMIT ?`, limit)
	} else {
		rows, err = s.db.Query(q)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PurgeRunRow
	for rows.Next() {
		var r PurgeRunRow
		var at int64
		var conflict int
		if err := rows.Scan(&r.ID, &at, &r.Who, &r.Removed, &r.FreedBytes, &conflict, &r.Stopped); err != nil {
			return nil, err
		}
		r.At, r.Conflict = fromNS(at), conflict != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
