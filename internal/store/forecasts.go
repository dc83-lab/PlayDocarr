package store

import (
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
)

// SaveCapture writes a capture window's latest state.
func (s *Store) SaveCapture(c players.Capture) error {
	baseline := string(c.Baseline)
	if baseline == "" {
		baseline = "null"
	}
	_, err := s.db.Exec(`INSERT INTO profile_captures(id, player_id, opened_ns, closes_ns, state, candidate_file, model,
			client_version, note, baseline)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET player_id=excluded.player_id, opened_ns=excluded.opened_ns,
			closes_ns=excluded.closes_ns, state=excluded.state, candidate_file=excluded.candidate_file,
			model=excluded.model, client_version=excluded.client_version, note=excluded.note, baseline=excluded.baseline`,
		c.ID, c.PlayerID, ns(c.Opened), ns(c.Closes), c.State, c.CandidateFile, c.Model, c.ClientVersion, c.Note, baseline)
	return err
}

const captureColumns = `id, player_id, opened_ns, closes_ns, state, candidate_file, model, client_version, note, baseline`

func scanCapture(row interface{ Scan(...any) error }) (players.Capture, error) {
	var c players.Capture
	var opened, closes int64
	var baseline string
	if err := row.Scan(&c.ID, &c.PlayerID, &opened, &closes, &c.State, &c.CandidateFile, &c.Model,
		&c.ClientVersion, &c.Note, &baseline); err != nil {
		return c, err
	}
	c.Opened, c.Closes = fromNS(opened), fromNS(closes)
	if baseline != "null" {
		c.Baseline = json.RawMessage(baseline)
	}
	return c, nil
}

// CaptureByID returns one capture window, or ErrNotFound.
func (s *Store) CaptureByID(id string) (players.Capture, error) {
	c, err := scanCapture(s.db.QueryRow(`SELECT `+captureColumns+` FROM profile_captures WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// LatestCapture returns the newest capture window of a player, or ErrNotFound.
func (s *Store) LatestCapture(playerID string) (players.Capture, error) {
	c, err := scanCapture(s.db.QueryRow(`SELECT `+captureColumns+` FROM profile_captures
		WHERE player_id=? ORDER BY opened_ns DESC, id DESC LIMIT 1`, playerID))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// Captures returns capture windows newest first, only those in state unless
// state is empty.
func (s *Store) Captures(state string) ([]players.Capture, error) {
	q, args := `SELECT `+captureColumns+` FROM profile_captures`, []any{}
	if state != "" {
		q, args = q+` WHERE state=?`, append(args, state)
	}
	rows, err := s.db.Query(q+` ORDER BY opened_ns DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []players.Capture
	for rows.Next() {
		c, err := scanCapture(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SaveForecast keeps the media server's answer for one key; asking again
// under the same key replaces the answer.
func (s *Store) SaveForecast(f diagnose.Forecast) error {
	reasons := f.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	rb, err := json.Marshal(reasons)
	if err != nil {
		return err
	}
	k := f.ForecastKey
	_, err = s.db.Exec(`INSERT INTO forecasts(item_id, source_id, file_size, file_mtime, player_id, profile_fingerprint,
			client_version, server_version, scenario, direct_play, direct_stream, transcode, reasons, video_codec, hdr_outcome,
			checked_ns)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(item_id, source_id, file_size, file_mtime, player_id, profile_fingerprint, client_version, server_version,
			scenario)
		DO UPDATE SET direct_play=excluded.direct_play, direct_stream=excluded.direct_stream,
			transcode=excluded.transcode, reasons=excluded.reasons, video_codec=excluded.video_codec,
			hdr_outcome=excluded.hdr_outcome, checked_ns=excluded.checked_ns`,
		k.ItemID, k.SourceID, k.FileSize, k.FileMTime, k.PlayerID, k.ProfileFingerprint, k.ClientVersion, k.ServerVersion,
		k.Scenario,
		f.DirectPlay, f.DirectStream, f.Transcode, string(rb), f.VideoCodec, f.HDROutcome, ns(f.Checked))
	return err
}

const forecastColumns = `item_id, source_id, file_size, file_mtime, player_id, profile_fingerprint, client_version,
	server_version, scenario, direct_play, direct_stream, transcode, reasons, video_codec, hdr_outcome, checked_ns`

func scanForecast(row interface{ Scan(...any) error }) (diagnose.Forecast, error) {
	var f diagnose.Forecast
	var reasons string
	var checked int64
	k := &f.ForecastKey
	if err := row.Scan(&k.ItemID, &k.SourceID, &k.FileSize, &k.FileMTime, &k.PlayerID, &k.ProfileFingerprint, &k.ClientVersion,
		&k.ServerVersion, &k.Scenario, &f.DirectPlay, &f.DirectStream, &f.Transcode, &reasons,
		&f.VideoCodec, &f.HDROutcome, &checked); err != nil {
		return f, err
	}
	if err := json.Unmarshal([]byte(reasons), &f.Reasons); err != nil {
		return f, err
	}
	f.Checked = fromNS(checked)
	return f, nil
}

// Forecasts returns every stored answer, newest first. Answers under an old
// key (a replaced profile, a new app or server version) are kept; callers pick
// the ones whose key is current.
func (s *Store) Forecasts() ([]diagnose.Forecast, error) {
	rows, err := s.db.Query(`SELECT ` + forecastColumns + ` FROM forecasts ORDER BY checked_ns DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []diagnose.Forecast
	for rows.Next() {
		f, err := scanForecast(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ForecastFor returns the answer stored under exactly this key, or ErrNotFound.
func (s *Store) ForecastFor(k diagnose.ForecastKey) (diagnose.Forecast, error) {
	f, err := scanForecast(s.db.QueryRow(`SELECT `+forecastColumns+` FROM forecasts
		WHERE item_id=? AND source_id=? AND file_size=? AND file_mtime=? AND player_id=? AND profile_fingerprint=?
			AND client_version=? AND server_version=? AND scenario=?`,
		k.ItemID, k.SourceID, k.FileSize, k.FileMTime, k.PlayerID, k.ProfileFingerprint, k.ClientVersion, k.ServerVersion, k.Scenario))
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// DeleteForecastsForPlayer forgets every answer for one player (the player
// was removed or its profile unbound).
func (s *Store) DeleteForecastsForPlayer(playerID string) error {
	_, err := s.db.Exec(`DELETE FROM forecasts WHERE player_id=?`, playerID)
	return err
}
