package store

import (
	"encoding/json"
	"time"

	"github.com/dc83-lab/playdocarr/internal/players"
)

// SaveClientProfile keeps a profile an app reported. The same profile again
// only moves last_seen; a changed profile (new app version, changed settings)
// is a new row, so the history of what the app claimed is kept.
//
// A client report binds the profile to a player: saving one over a row with
// the same profile records the binding (origin, model, server compat, capture
// time, player, stale reason). The session route never undoes a binding.
func (s *Store) SaveClientProfile(p players.ClientProfile) error {
	if p.Origin == "" {
		p.Origin = players.OriginSession
	}
	_, err := s.db.Exec(`INSERT INTO client_profiles(device_id, client, client_version, hash, device, profile, first_ns, last_ns,
			origin, model, server_compat, captured_ns, player_id, stale_reason)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(device_id, client, client_version, hash)
		DO UPDATE SET last_ns=excluded.last_ns, device=excluded.device,
			origin=CASE WHEN excluded.origin=? THEN excluded.origin ELSE origin END,
			model=CASE WHEN excluded.origin=? THEN excluded.model ELSE model END,
			server_compat=CASE WHEN excluded.origin=? THEN excluded.server_compat ELSE server_compat END,
			captured_ns=CASE WHEN excluded.origin=? THEN excluded.captured_ns ELSE captured_ns END,
			player_id=CASE WHEN excluded.origin=? THEN excluded.player_id ELSE player_id END,
			stale_reason=CASE WHEN excluded.origin=? THEN excluded.stale_reason ELSE stale_reason END`,
		p.DeviceID, p.Client, p.ClientVersion, p.Hash, p.Device, string(p.Profile), ns(p.FirstSeen), ns(p.LastSeen),
		p.Origin, p.Model, p.ServerCompat, ns(p.Captured), p.PlayerID, p.StaleReason,
		players.OriginClientReport, players.OriginClientReport, players.OriginClientReport,
		players.OriginClientReport, players.OriginClientReport, players.OriginClientReport)
	return err
}

// MarkProfilesStale marks the device reports bound to the player stale that
// came from another app version and were bound before version was seen. A new
// report bound later clears the mark (SaveClientProfile).
func (s *Store) MarkProfilesStale(playerID, version string, seen time.Time) error {
	_, err := s.db.Exec(`UPDATE client_profiles SET stale_reason=?
		WHERE origin=? AND player_id=? AND client_version<>? AND stale_reason='' AND captured_ns<?`,
		players.StaleVersion(version), players.OriginClientReport, playerID, version, ns(seen))
	return err
}

// ClientProfiles returns every stored profile, without the profile bodies
// unless withBody is set (the list screen needs only that one exists).
func (s *Store) ClientProfiles(withBody bool) ([]players.ClientProfile, error) {
	rows, err := s.db.Query(`SELECT device_id, client, client_version, hash, device, profile, first_ns, last_ns,
			origin, model, server_compat, captured_ns, player_id, stale_reason
		FROM client_profiles ORDER BY last_ns DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []players.ClientProfile
	for rows.Next() {
		var p players.ClientProfile
		var body string
		var first, last, captured int64
		if err := rows.Scan(&p.DeviceID, &p.Client, &p.ClientVersion, &p.Hash, &p.Device, &body, &first, &last,
			&p.Origin, &p.Model, &p.ServerCompat, &captured, &p.PlayerID, &p.StaleReason); err != nil {
			return nil, err
		}
		if withBody {
			p.Profile = json.RawMessage(body)
		}
		p.FirstSeen, p.LastSeen, p.Captured = fromNS(first), fromNS(last), fromNS(captured)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) SaveConfirmation(c players.Confirmation) error {
	_, err := s.db.Exec(`INSERT INTO players(id, device_id, client, state, opens_in, profile_id, updated_ns) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET state=excluded.state, opens_in=excluded.opens_in,
		profile_id=excluded.profile_id, updated_ns=excluded.updated_ns`,
		c.ID, c.DeviceID, c.Client, c.State, c.OpensIn, c.ProfileID, ns(c.UpdatedAt))
	return err
}

func (s *Store) Confirmations() ([]players.Confirmation, error) {
	rows, err := s.db.Query(`SELECT id, device_id, client, state, opens_in, profile_id, updated_ns FROM players`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []players.Confirmation
	for rows.Next() {
		var c players.Confirmation
		var t int64
		if err := rows.Scan(&c.ID, &c.DeviceID, &c.Client, &c.State, &c.OpensIn, &c.ProfileID, &t); err != nil {
			return nil, err
		}
		c.UpdatedAt = fromNS(t)
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) SaveSymptom(x players.Symptom) error {
	_, err := s.db.Exec(`INSERT INTO symptoms(id, player_id, item_id, source_id, title, kind, note, created_ns) VALUES(?,?,?,?,?,?,?,?)`,
		x.ID, x.PlayerID, x.ItemID, x.SourceID, x.Title, x.Kind, x.Note, ns(x.CreatedAt))
	return err
}

// Symptoms returns reported problems, newest first.
func (s *Store) Symptoms() ([]players.Symptom, error) {
	rows, err := s.db.Query(`SELECT id, player_id, item_id, source_id, title, kind, note, created_ns FROM symptoms ORDER BY created_ns DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []players.Symptom
	for rows.Next() {
		var x players.Symptom
		var t int64
		if err := rows.Scan(&x.ID, &x.PlayerID, &x.ItemID, &x.SourceID, &x.Title, &x.Kind, &x.Note, &t); err != nil {
			return nil, err
		}
		x.CreatedAt = fromNS(t)
		out = append(out, x)
	}
	return out, rows.Err()
}
