package store

import (
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// SaveSubtitlePick keeps the subtitle track a person picked for a file, in the
// place of an earlier pick for it.
func (s *Store) SaveSubtitlePick(p diagnose.SubtitlePick) error {
	_, err := s.db.Exec(`INSERT INTO subtitle_picks(source_id, item_id, file_size, file_mtime, streams, track, language, picked_ns)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(source_id) DO UPDATE SET item_id=excluded.item_id, file_size=excluded.file_size, file_mtime=excluded.file_mtime,
			streams=excluded.streams, track=excluded.track, language=excluded.language, picked_ns=excluded.picked_ns`,
		p.SourceID, p.ItemID, p.Size, p.MTime, p.Streams, p.Track.Index, p.Track.Language, p.PickedAt.UnixNano())
	return err
}

// SubtitlePicks are every kept pick, by source id.
func (s *Store) SubtitlePicks() ([]diagnose.SubtitlePick, error) {
	rows, err := s.db.Query(`SELECT source_id, item_id, file_size, file_mtime, streams, track, language, picked_ns
		FROM subtitle_picks ORDER BY source_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []diagnose.SubtitlePick
	for rows.Next() {
		var p diagnose.SubtitlePick
		var at int64
		if err := rows.Scan(&p.SourceID, &p.ItemID, &p.Size, &p.MTime, &p.Streams, &p.Track.Index, &p.Track.Language, &at); err != nil {
			return nil, err
		}
		p.PickedAt = time.Unix(0, at).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

// ClearSubtitlePick forgets the pick for a file; it reports whether there was
// one.
func (s *Store) ClearSubtitlePick(sourceID string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM subtitle_picks WHERE source_id=?`, sourceID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DropSubtitlePick forgets this very pick, its file having changed; one made
// since for the file as it is now stays.
func (s *Store) DropSubtitlePick(p diagnose.SubtitlePick) error {
	_, err := s.db.Exec(`DELETE FROM subtitle_picks WHERE source_id=? AND item_id=? AND file_size=? AND file_mtime=? AND streams=?`,
		p.SourceID, p.ItemID, p.Size, p.MTime, p.Streams)
	return err
}
