package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/dovi"
)

var _ analysis.Store = (*Store)(nil)

const analysisCols = `source_id, item_id, title, server_path, local_path, size, mtime_ns, state,
	summary, loss, reason, error, queued_ns, started_ns, finished_ns, seconds, kind, hdr10plus, sei_messages, remux_refusal,
	audio_refusal, subtitle_refusal, subtitle_track`

func ns(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNS(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

type scanner interface{ Scan(...any) error }

func scanAnalysis(sc scanner) (analysis.Record, error) {
	var r analysis.Record
	var state, sum, track string
	var mt, q, st, fin int64
	err := sc.Scan(&r.SourceID, &r.ItemID, &r.Title, &r.ServerPath, &r.LocalPath, &r.Size, &mt, &state,
		&sum, &r.Loss, &r.Reason, &r.Error, &q, &st, &fin, &r.Seconds, &r.Kind, &r.HDR10Plus, &r.SEIMessages, &r.RemuxRefusal,
		&r.AudioRefusal, &r.SubtitleRefusal, &track)
	if err != nil {
		return r, err
	}
	r.State = analysis.State(state)
	r.ModTime, r.QueuedAt, r.StartedAt, r.FinishedAt = fromNS(mt), fromNS(q), fromNS(st), fromNS(fin)
	if sum != "" {
		var s dovi.Summary
		if err := json.Unmarshal([]byte(sum), &s); err != nil {
			return r, err
		}
		r.Summary = &s
	}
	if track != "" {
		if err := json.Unmarshal([]byte(track), &r.SubtitleTrack); err != nil {
			return r, err
		}
	}
	return r, nil
}

// SaveAnalysis writes the whole record, replacing any earlier one for the file.
func (s *Store) SaveAnalysis(r analysis.Record) error {
	sum := ""
	if r.Summary != nil {
		b, err := json.Marshal(r.Summary)
		if err != nil {
			return err
		}
		sum = string(b)
	}
	track := ""
	if r.SubtitleTrack != nil {
		b, err := json.Marshal(r.SubtitleTrack)
		if err != nil {
			return err
		}
		track = string(b)
	}
	_, err := s.db.Exec(`INSERT INTO analyses(`+analysisCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(source_id) DO UPDATE SET item_id=excluded.item_id, title=excluded.title,
			server_path=excluded.server_path, local_path=excluded.local_path, size=excluded.size,
			mtime_ns=excluded.mtime_ns, state=excluded.state, summary=excluded.summary, loss=excluded.loss,
			reason=excluded.reason, error=excluded.error, queued_ns=excluded.queued_ns,
			started_ns=excluded.started_ns, finished_ns=excluded.finished_ns, seconds=excluded.seconds,
			kind=excluded.kind, hdr10plus=excluded.hdr10plus, sei_messages=excluded.sei_messages,
			remux_refusal=excluded.remux_refusal, audio_refusal=excluded.audio_refusal,
			subtitle_refusal=excluded.subtitle_refusal, subtitle_track=excluded.subtitle_track`,
		r.SourceID, r.ItemID, r.Title, r.ServerPath, r.LocalPath, r.Size, ns(r.ModTime), string(r.State),
		sum, r.Loss, r.Reason, r.Error, ns(r.QueuedAt), ns(r.StartedAt), ns(r.FinishedAt), r.Seconds,
		r.Kind, r.HDR10Plus, r.SEIMessages, r.RemuxRefusal, r.AudioRefusal, r.SubtitleRefusal, track)
	return err
}

// Analysis returns one file's record.
func (s *Store) Analysis(sourceID string) (analysis.Record, bool, error) {
	r, err := scanAnalysis(s.db.QueryRow(`SELECT `+analysisCols+` FROM analyses WHERE source_id=?`, sourceID))
	if errors.Is(err, sql.ErrNoRows) {
		return analysis.Record{}, false, nil
	}
	return r, err == nil, err
}

// NextQueuedAnalysis returns the oldest queued record.
func (s *Store) NextQueuedAnalysis() (analysis.Record, bool, error) {
	r, err := scanAnalysis(s.db.QueryRow(`SELECT `+analysisCols+` FROM analyses WHERE state=?
		ORDER BY queued_ns, rowid LIMIT 1`, string(analysis.StateQueued)))
	if errors.Is(err, sql.ErrNoRows) {
		return analysis.Record{}, false, nil
	}
	return r, err == nil, err
}

// RequeueRunningAnalyses puts records a dead process left running back in the queue.
func (s *Store) RequeueRunningAnalyses() (int, error) {
	res, err := s.db.Exec(`UPDATE analyses SET state=?, started_ns=0 WHERE state=?`,
		string(analysis.StateQueued), string(analysis.StateRunning))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ClearAnalysisQueue deletes the queued records; results are kept.
func (s *Store) ClearAnalysisQueue() (int, error) {
	res, err := s.db.Exec(`DELETE FROM analyses WHERE state=?`, string(analysis.StateQueued))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (s *Store) DeleteAnalysis(sourceID string) error {
	_, err := s.db.Exec(`DELETE FROM analyses WHERE source_id=?`, sourceID)
	return err
}

// Analyses lists every record, queue order first, then the newest results.
func (s *Store) Analyses() ([]analysis.Record, error) {
	rows, err := s.db.Query(`SELECT ` + analysisCols + ` FROM analyses
		ORDER BY CASE state WHEN 'running' THEN 0 WHEN 'queued' THEN 1 ELSE 2 END,
			CASE WHEN state IN ('running','queued') THEN queued_ns ELSE -finished_ns END, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []analysis.Record
	for rows.Next() {
		r, err := scanAnalysis(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
