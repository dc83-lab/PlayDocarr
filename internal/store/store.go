// Package store is the doctor's durable memory: reports, and the journal of
// file-replacement jobs. One SQLite file, opened by one process.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver: keeps the binary static and cross-compilable

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
	// from and to are the schema before and after Open; equal when no
	// migration ran.
	from, to int
	// beforeUpgrade is the copy made before a migration ran, "" for none.
	beforeUpgrade string
	// touched remembers when each token's last use was written, so that a
	// busy caller costs one write a minute, not one per request.
	touched tokenTouches
}

// Schema reports the schema the database had when opened and has now.
func (s *Store) Schema() (from, to int) { return s.from, s.to }

// SchemaVersion is the schema this build migrates every database to.
func SchemaVersion() int { return len(migrations) }

// migrations run in order, once each; the position is kept in user_version.
// Never edit an entry that has shipped — append a new one.
var migrations = []string{
	`CREATE TABLE reports (
		id TEXT PRIMARY KEY, created_at TEXT NOT NULL, profile_id TEXT NOT NULL,
		summary TEXT NOT NULL, body TEXT NOT NULL);
	 CREATE INDEX reports_created ON reports(created_at);
	 CREATE TABLE jobs (
		job_id TEXT PRIMARY KEY, state TEXT NOT NULL, updated_at TEXT NOT NULL, record TEXT NOT NULL);
	 CREATE INDEX jobs_state ON jobs(state);`,
	`CREATE TABLE observations (
		device_id TEXT NOT NULL, item_id TEXT NOT NULL, source_id TEXT NOT NULL,
		client TEXT NOT NULL, client_version TEXT NOT NULL, method TEXT NOT NULL,
		last_seen TEXT NOT NULL, seen INTEGER NOT NULL, record TEXT NOT NULL,
		PRIMARY KEY (device_id, item_id, source_id, client_version, method));
	 CREATE INDEX observations_client ON observations(client);`,
	`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);`,
	// Times are Unix nanoseconds (0 = not set) so that ordering is numeric.
	`CREATE TABLE analyses (
		source_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, title TEXT NOT NULL,
		server_path TEXT NOT NULL, local_path TEXT NOT NULL,
		size INTEGER NOT NULL, mtime_ns INTEGER NOT NULL,
		state TEXT NOT NULL, summary TEXT NOT NULL, loss TEXT NOT NULL,
		reason TEXT NOT NULL, error TEXT NOT NULL,
		queued_ns INTEGER NOT NULL, started_ns INTEGER NOT NULL, finished_ns INTEGER NOT NULL,
		seconds REAL NOT NULL);
	 CREATE INDEX analyses_queue ON analyses(state, queued_ns);`,
	// Onboarding (decision 2026-11-21): profiles apps reported, what the user
	// said about each player, and the problems viewers reported.
	`CREATE TABLE client_profiles (
		device_id TEXT NOT NULL, client TEXT NOT NULL, client_version TEXT NOT NULL, hash TEXT NOT NULL,
		device TEXT NOT NULL, profile TEXT NOT NULL, first_ns INTEGER NOT NULL, last_ns INTEGER NOT NULL,
		PRIMARY KEY (device_id, client, client_version, hash));
	 CREATE TABLE players (
		id TEXT PRIMARY KEY, device_id TEXT NOT NULL, client TEXT NOT NULL,
		state TEXT NOT NULL, opens_in TEXT NOT NULL, profile_id TEXT NOT NULL, updated_ns INTEGER NOT NULL);
	 CREATE TABLE symptoms (
		id TEXT PRIMARY KEY, player_id TEXT NOT NULL, item_id TEXT NOT NULL, source_id TEXT NOT NULL,
		title TEXT NOT NULL, kind TEXT NOT NULL, note TEXT NOT NULL, created_ns INTEGER NOT NULL);
	 CREATE INDEX symptoms_created ON symptoms(created_ns);`,
	// Notifications (decision 2026-11-21-connectors): the Telegram chats that
	// paired with a one-time code, and the last delivery status per channel.
	// Channel settings live in the settings table.
	`CREATE TABLE telegram_chats (
		chat_id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL, paired_ns INTEGER NOT NULL);
	 CREATE TABLE notification_status (channel TEXT PRIMARY KEY, record TEXT NOT NULL);`,
	// Fixes (spec §2.9–2.11): one row per file fix; the record is JSON.
	`CREATE TABLE fixes (
		id TEXT PRIMARY KEY, batch TEXT NOT NULL, source_id TEXT NOT NULL, state TEXT NOT NULL,
		queued_ns INTEGER NOT NULL, record TEXT NOT NULL);
	 CREATE INDEX fixes_source ON fixes(source_id);`,
	// Forecast wiring (decision 2026-11-30-device-profile-source-on-jellyfin-12):
	// where a profile came from and which player it is bound to, the guided
	// capture windows that read an app's own device report, and the media
	// server's dry-run answers.
	`ALTER TABLE client_profiles ADD COLUMN origin TEXT NOT NULL DEFAULT 'session';
	 ALTER TABLE client_profiles ADD COLUMN model TEXT NOT NULL DEFAULT '';
	 ALTER TABLE client_profiles ADD COLUMN server_compat TEXT NOT NULL DEFAULT '';
	 ALTER TABLE client_profiles ADD COLUMN captured_ns INTEGER NOT NULL DEFAULT 0;
	 ALTER TABLE client_profiles ADD COLUMN player_id TEXT NOT NULL DEFAULT '';
	 ALTER TABLE client_profiles ADD COLUMN stale_reason TEXT NOT NULL DEFAULT '';
	 CREATE TABLE profile_captures (
		id TEXT PRIMARY KEY, player_id TEXT NOT NULL,
		opened_ns INTEGER NOT NULL, closes_ns INTEGER NOT NULL, state TEXT NOT NULL,
		candidate_file TEXT NOT NULL, model TEXT NOT NULL, client_version TEXT NOT NULL,
		note TEXT NOT NULL, baseline TEXT NOT NULL);
	 CREATE INDEX profile_captures_player ON profile_captures(player_id, opened_ns);
	 CREATE TABLE forecasts (
		item_id TEXT NOT NULL, source_id TEXT NOT NULL, file_size INTEGER NOT NULL, player_id TEXT NOT NULL,
		profile_fingerprint TEXT NOT NULL, client_version TEXT NOT NULL, server_version TEXT NOT NULL,
		scenario TEXT NOT NULL, direct_play INTEGER NOT NULL, direct_stream INTEGER NOT NULL,
		transcode INTEGER NOT NULL, reasons TEXT NOT NULL, video_codec TEXT NOT NULL,
		hdr_outcome TEXT NOT NULL, checked_ns INTEGER NOT NULL,
		PRIMARY KEY (item_id, source_id, file_size, player_id, profile_fingerprint, client_version, server_version, scenario));
	 CREATE INDEX forecasts_player ON forecasts(player_id);`,
	// File analysis says which question it answered; an HDR10+ analysis keeps
	// its message counts. Earlier rows are profile 7 analyses (kind '').
	`ALTER TABLE analyses ADD COLUMN kind TEXT NOT NULL DEFAULT '';
	 ALTER TABLE analyses ADD COLUMN hdr10plus INTEGER NOT NULL DEFAULT 0;
	 ALTER TABLE analyses ADD COLUMN sei_messages INTEGER NOT NULL DEFAULT 0;`,
	// Retention purge (decision 2026-12-06-retention-purge-open-questions): one
	// row per run a person started — a summary only; what each name went
	// through is in the jobs journal.
	`CREATE TABLE purge_runs (
		id INTEGER PRIMARY KEY AUTOINCREMENT, at_ns INTEGER NOT NULL, who TEXT NOT NULL,
		removed INTEGER NOT NULL, freed_bytes INTEGER NOT NULL, conflict INTEGER NOT NULL,
		stopped TEXT NOT NULL);
	 CREATE INDEX purge_runs_at ON purge_runs(at_ns);`,
	// Named API tokens (design product-surface-v1 §7): a role each, the secret
	// kept only as its sha256. Times are Unix nanoseconds, NULL when not set.
	// A name is unique among tokens that are not revoked.
	`CREATE TABLE api_tokens (
		id TEXT PRIMARY KEY, name TEXT NOT NULL, role TEXT NOT NULL,
		secret_hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL,
		expires_at INTEGER, last_used_at INTEGER, revoked_at INTEGER);
	 CREATE UNIQUE INDEX api_tokens_live_name ON api_tokens(name) WHERE revoked_at IS NULL;
	 CREATE INDEX api_tokens_created ON api_tokens(created_at);`,
	// Audit journal (design product-surface-v1 §7): one row per API write and
	// per refused request — who (token name, role, client label), what (route
	// pattern, target id) and how it ended. Never a secret, a URL query or a
	// value from a body; only the newest rows are kept.
	`CREATE TABLE audit (
		id INTEGER PRIMARY KEY AUTOINCREMENT, at_ns INTEGER NOT NULL,
		token_id TEXT NOT NULL, token_name TEXT NOT NULL, role TEXT NOT NULL, client TEXT NOT NULL,
		method TEXT NOT NULL, route TEXT NOT NULL, target TEXT NOT NULL,
		outcome TEXT NOT NULL, status INTEGER NOT NULL, code TEXT NOT NULL,
		fields TEXT NOT NULL, plan_hash TEXT NOT NULL);`,
	// Named devices held by the server (design product-surface-v1 §2, §3): a
	// name the user chose, the catalogue profile it plays as, and the players
	// bound to it. name_key is the lower-cased name, so names are unique
	// whatever their case; at most one row is the default; a player is bound to
	// at most one device. Times are Unix nanoseconds.
	`CREATE TABLE devices (
		id TEXT PRIMARY KEY, name TEXT NOT NULL, name_key TEXT NOT NULL UNIQUE, profile_id TEXT NOT NULL,
		is_default INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
	 CREATE UNIQUE INDEX devices_one_default ON devices(is_default) WHERE is_default = 1;
	 CREATE TABLE device_players (device_id TEXT NOT NULL, player_id TEXT NOT NULL UNIQUE);
	 CREATE INDEX device_players_device ON device_players(device_id);`,
	// A report made for a named device records which one, as it was named
	// then; earlier reports and reports asked by profile have ''.
	`ALTER TABLE reports ADD COLUMN device_id TEXT NOT NULL DEFAULT '';
	 ALTER TABLE reports ADD COLUMN device_name TEXT NOT NULL DEFAULT '';`,
	// Plans and decisions (design product-surface-v1 §1, §2): a plan is a
	// saved batch of proposed fixes for one named device; a decision is one
	// thing that needs the owner. Bodies are JSON; the columns are what lists
	// and filters need. An idempotency key is unique when given (NULL when
	// not); at most one decision of a kind is open per plan and fix ('' when
	// the decision is not about one). Times are Unix nanoseconds, 0 = not set.
	`CREATE TABLE plans (
		id TEXT PRIMARY KEY, device_id TEXT NOT NULL, state TEXT NOT NULL,
		idempotency_key TEXT UNIQUE, plan_hash TEXT NOT NULL,
		created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, body TEXT NOT NULL);
	 CREATE INDEX plans_created ON plans(created_at);
	 CREATE TABLE decisions (
		id TEXT PRIMARY KEY, kind TEXT NOT NULL, plan_id TEXT NOT NULL DEFAULT '', fix_id TEXT NOT NULL DEFAULT '',
		state TEXT NOT NULL, created_at INTEGER NOT NULL, resolved_at INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL);
	 CREATE UNIQUE INDEX decisions_one_open ON decisions(kind, plan_id, fix_id) WHERE state = 'open';
	 CREATE INDEX decisions_created ON decisions(created_at);`,
	// What a device's player app showed about a kind of fix (design
	// user-flow-v1): one row per device, app, recipe and recipe revision —
	// confirmed, not tested or does not work — with how it was known, the test
	// film and a note. Times are Unix nanoseconds.
	`CREATE TABLE device_fix_kinds (
		id TEXT PRIMARY KEY, device_id TEXT NOT NULL, client TEXT NOT NULL, recipe TEXT NOT NULL,
		revision INTEGER NOT NULL, state TEXT NOT NULL, how TEXT NOT NULL, test_fix_id TEXT NOT NULL,
		test_title TEXT NOT NULL, note TEXT NOT NULL, updated_at INTEGER NOT NULL,
		UNIQUE (device_id, client, recipe, revision));`,
	// Telegram decision buttons (decision 2026-12-08-telegram-decision-buttons):
	// one row per button sent, an opaque single-use id bound to one decision,
	// answer, chat and message. keyboard names the step it belongs to ("main",
	// or a second step); row and label rebuild that keyboard. Times are Unix
	// nanoseconds, 0 = not set; used_by is the id whose press used the row.
	`CREATE TABLE telegram_buttons (
		id TEXT PRIMARY KEY, decision_id TEXT NOT NULL, verb TEXT NOT NULL, keyboard TEXT NOT NULL,
		row INTEGER NOT NULL, label TEXT NOT NULL, resolution TEXT NOT NULL, arg TEXT NOT NULL,
		plan_hash TEXT NOT NULL, chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL,
		created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
		used_at INTEGER NOT NULL DEFAULT 0, used_by TEXT NOT NULL DEFAULT '', revoked_at INTEGER NOT NULL DEFAULT 0);
	 CREATE INDEX telegram_buttons_decision ON telegram_buttons(decision_id);
	 CREATE INDEX telegram_buttons_message ON telegram_buttons(chat_id, message_id);
	 CREATE INDEX telegram_buttons_expires ON telegram_buttons(expires_at);`,
	// A remux analysis keeps why a remux to Matroska may not start from the
	// file ('' = it may). Earlier rows are of other kinds and have ''.
	`ALTER TABLE analyses ADD COLUMN remux_refusal TEXT NOT NULL DEFAULT '';`,
	// An audio analysis keeps why a compatible audio track may not be added
	// to the file ('' = it may). Earlier rows are of other kinds and have ''.
	`ALTER TABLE analyses ADD COLUMN audio_refusal TEXT NOT NULL DEFAULT '';`,
	// A forecast's key carries the file's modification time, so a file
	// replaced by another of the same size is asked about again. The key is
	// the primary key: the table is rebuilt and cached answers are dropped
	// (they are asked again).
	`DROP TABLE forecasts;
	 CREATE TABLE forecasts (
		item_id TEXT NOT NULL, source_id TEXT NOT NULL, file_size INTEGER NOT NULL, file_mtime INTEGER NOT NULL,
		player_id TEXT NOT NULL, profile_fingerprint TEXT NOT NULL, client_version TEXT NOT NULL,
		server_version TEXT NOT NULL, scenario TEXT NOT NULL, direct_play INTEGER NOT NULL,
		direct_stream INTEGER NOT NULL, transcode INTEGER NOT NULL, reasons TEXT NOT NULL,
		video_codec TEXT NOT NULL, hdr_outcome TEXT NOT NULL, checked_ns INTEGER NOT NULL,
		PRIMARY KEY (item_id, source_id, file_size, file_mtime, player_id, profile_fingerprint, client_version,
			server_version, scenario));
	 CREATE INDEX forecasts_player ON forecasts(player_id);`,
	// A subtitle analysis keeps why an SRT sidecar may not be made from the
	// file ('' = it may). Earlier rows are of other kinds and have ''.
	`ALTER TABLE analyses ADD COLUMN subtitle_refusal TEXT NOT NULL DEFAULT '';`,
	// A subtitle analysis keeps which track it was asked about, as JSON ('' =
	// the one the file's own flags choose, as every earlier row).
	`ALTER TABLE analyses ADD COLUMN subtitle_track TEXT NOT NULL DEFAULT '';`,
	// The subtitle track a person picked for a film whose evidence does not say
	// which one was on: one row per file, with the file it was picked for (its
	// size, modification time in Unix seconds and a fingerprint of the streams
	// inside it).
	`CREATE TABLE subtitle_picks (
		source_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, file_size INTEGER NOT NULL, file_mtime INTEGER NOT NULL,
		streams TEXT NOT NULL, track INTEGER NOT NULL, language TEXT NOT NULL, picked_ns INTEGER NOT NULL);`,
	// Subtitle tracks are numbered inside the film; until now what was stored
	// had the media server's number, which counts the files beside the film
	// too. Which track an old number meant cannot be told, so nothing acts on
	// one: a playback forgets its track, an analysis of a named track goes (it
	// is made again), and in a report, an open plan or a fix that is not done
	// the number is made negative, which names no track
	// (diagnose.SubtitleTrack); a report's choices get a key nothing reads. A
	// finished fix keeps its number: its SRT was read from the film's stream of
	// that number. A pick needs nothing: it counts only while its fingerprint
	// of the streams, numbers included, is the film's (diagnose.SubtitlePick).
	`UPDATE observations SET record = json_remove(record, '$.subtitle_index')
		WHERE json_valid(record) AND instr(record, '"subtitle_index":') > 0;
	 DELETE FROM analyses WHERE subtitle_track <> '';
	 UPDATE reports SET body = replace(replace(body, '"subtitle_track":{"index":', '"subtitle_track":{"index":-1'),
			'"subtitle_choices":', '"subtitle_choices_server_numbers":')
		WHERE instr(body, '"subtitle_track":{') > 0 OR instr(body, '"subtitle_choices":') > 0;
	 UPDATE plans SET body = replace(body, '"subtitle_track":{"index":', '"subtitle_track":{"index":-1')
		WHERE state IN ('proposed', 'approved', 'running');
	 UPDATE fixes SET record = replace(record, '"subtitle_track":{"index":', '"subtitle_track":{"index":-1')
		WHERE state <> 'done';`,
	// A playback's key carries what it had on for subtitles
	// (diagnose.SubtitleSelection, and the track's number inside the film for a
	// track, -1 otherwise), so a direct playback with one track on does not
	// overwrite one with another. It carries the server's reasons too
	// (reasonSet), so a conversion only for a subtitle track does not overwrite
	// one with that track on and another reason besides. The key is the primary
	// key: the table is rebuilt. Earlier rows do not say what was on and get ''
	// (not known); their reasons are in the record.
	`CREATE TABLE observations_by_subtitle (
		device_id TEXT NOT NULL, item_id TEXT NOT NULL, source_id TEXT NOT NULL,
		client TEXT NOT NULL, client_version TEXT NOT NULL, method TEXT NOT NULL,
		subtitle_selection TEXT NOT NULL, subtitle_track INTEGER NOT NULL, reasons TEXT NOT NULL,
		last_seen TEXT NOT NULL, seen INTEGER NOT NULL, record TEXT NOT NULL,
		PRIMARY KEY (device_id, item_id, source_id, client_version, method, subtitle_selection, subtitle_track, reasons));
	 INSERT INTO observations_by_subtitle(device_id, item_id, source_id, client, client_version, method,
			subtitle_selection, subtitle_track, reasons, last_seen, seen, record)
		SELECT device_id, item_id, source_id, client, client_version, method, '', -1,
			CASE WHEN json_valid(record) THEN coalesce((SELECT group_concat(value, ',') FROM
				(SELECT DISTINCT value FROM json_each(record, '$.reasons') ORDER BY value)), '') ELSE '' END,
			last_seen, seen, record FROM observations;
	 DROP TABLE observations;
	 ALTER TABLE observations_by_subtitle RENAME TO observations;
	 CREATE INDEX observations_client ON observations(client);`,
	// The owner account the first-visit set-up makes (accounts.go): one row,
	// the password only as a PBKDF2-SHA256 key with its salt and work factor.
	`CREATE TABLE IF NOT EXISTS accounts (
		name TEXT PRIMARY KEY, role TEXT NOT NULL, salt TEXT NOT NULL, key TEXT NOT NULL,
		iterations INTEGER NOT NULL, created_at INTEGER NOT NULL, password_at INTEGER NOT NULL);`,
}

// Open opens (and creates or upgrades) the database at path.
func Open(path string) (*Store, error) {
	// synchronous=FULL: a journal row must survive power loss the moment Save returns.
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; also makes an in-memory database a single database
	s := &Store{db: db}
	if err := s.migrate(path); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// BeforeUpgrade is the copy of the database Open made before it migrated it,
// "" when it migrated nothing (or the database was new).
func (s *Store) BeforeUpgrade() string { return s.beforeUpgrade }

// keepUpgradeCopies is how many pre-upgrade copies stay next to the database.
const keepUpgradeCopies = 2

// ErrNewerDatabase: the database's schema is newer than this build knows.
var ErrNewerDatabase = errors.New("this database was written by a newer version; run that version or restore the copy")

func (s *Store) migrate(path string) error {
	var v int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	s.from, s.to = v, len(migrations)
	if v > len(migrations) {
		return fmt.Errorf("%w (%s.before-v<N> next to it; schema %d, this build knows %d)", ErrNewerDatabase, filepath.Base(path), v, len(migrations))
	}
	if v > 0 && v < len(migrations) {
		// An existing database about to change shape: copy it first, so that
		// going back to the version that wrote it is a file copy.
		bk, err := s.copyBeforeUpgrade(path, v)
		if err != nil {
			return fmt.Errorf("copying the database before its upgrade: %w", err)
		}
		s.beforeUpgrade = bk
	}
	for i := v; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// copyBeforeUpgrade writes a consistent copy of the database at schema v to
// <path>.before-v<v> (VACUUM INTO reads through the write-ahead log, so the
// copy holds every committed row), then keeps only the newest
// keepUpgradeCopies such copies. A copy of the same version left by an
// earlier start whose upgrade failed is replaced by this one: the database
// has stayed at v, and may have changed since.
func (s *Store) copyBeforeUpgrade(path string, v int) (string, error) {
	if path == "" || path == ":memory:" {
		return "", nil
	}
	final := fmt.Sprintf("%s.before-v%d", path, v)
	tmp := final + ".tmp"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if _, err := s.db.Exec("VACUUM INTO ?", tmp); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Chmod(tmp, 0o600); err != nil { // it holds the media-server key, like the database
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return final, pruneUpgradeCopies(path, final)
}

// pruneUpgradeCopies removes all but the keepUpgradeCopies newest
// <path>.before-v<N> files, newest by N; the copy just made (keep) always
// stays, even when an older database was restored next to newer copies.
func pruneUpgradeCopies(path, keep string) error {
	matches, err := filepath.Glob(globEscape(path) + ".before-v*")
	if err != nil {
		return err
	}
	type copyAt struct {
		p string
		n int
	}
	var copies []copyAt
	prefix := path + ".before-v"
	for _, m := range matches {
		n, err := strconv.Atoi(strings.TrimPrefix(m, prefix))
		if err != nil || n <= 0 {
			continue // a .tmp or anything else that is not ours
		}
		copies = append(copies, copyAt{m, n})
	}
	sort.Slice(copies, func(i, j int) bool { return copies[i].n > copies[j].n })
	for i := keepUpgradeCopies; i < len(copies); i++ {
		if copies[i].p == keep {
			continue
		}
		if err := os.Remove(copies[i].p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// globEscape escapes the glob metacharacters of a literal path.
func globEscape(p string) string {
	var b strings.Builder
	for _, r := range p {
		switch r {
		case '*', '?', '[', '\\':
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ReportRow is a stored report: the summary is kept apart so that listing
// does not load every file of every report.
type ReportRow struct {
	ID         string
	CreatedAt  time.Time
	ProfileID  string
	DeviceID   string // "" when the report was not made for a named device
	DeviceName string
	Summary    json.RawMessage
	Body       json.RawMessage
}

func (s *Store) SaveReport(r ReportRow) error {
	_, err := s.db.Exec(`INSERT INTO reports(id, created_at, profile_id, device_id, device_name, summary, body)
		VALUES(?,?,?,?,?,?,?)`, r.ID, r.CreatedAt.UTC().Format(time.RFC3339Nano), r.ProfileID, r.DeviceID, r.DeviceName,
		string(r.Summary), string(r.Body))
	return err
}

func (s *Store) Report(id string) (ReportRow, error) {
	var r ReportRow
	var at, sum, body string
	err := s.db.QueryRow(`SELECT id, created_at, profile_id, device_id, device_name, summary, body FROM reports WHERE id=?`, id).
		Scan(&r.ID, &at, &r.ProfileID, &r.DeviceID, &r.DeviceName, &sum, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, at)
	r.Summary, r.Body = json.RawMessage(sum), json.RawMessage(body)
	return r, nil
}

// Reports lists the newest reports, without bodies.
func (s *Store) Reports(limit int) ([]ReportRow, error) {
	rows, err := s.db.Query(`SELECT id, created_at, profile_id, device_id, device_name, summary FROM reports
		ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReportRow
	for rows.Next() {
		var r ReportRow
		var at, sum string
		if err := rows.Scan(&r.ID, &at, &r.ProfileID, &r.DeviceID, &r.DeviceName, &sum); err != nil {
			return nil, err
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, at)
		r.Summary = json.RawMessage(sum)
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneReports keeps the newest keep reports. Reports are rebuilt from the
// media server on demand, so old ones are history, not data.
func (s *Store) PruneReports(keep int) error {
	_, err := s.db.Exec(`DELETE FROM reports WHERE id NOT IN (SELECT id FROM reports ORDER BY created_at DESC LIMIT ?)`, keep)
	return err
}

// Save implements swap.Journal: the latest record of a job, durable on return.
func (s *Store) Save(r swap.Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO jobs(job_id, state, updated_at, record) VALUES(?,?,?,?)
		ON CONFLICT(job_id) DO UPDATE SET state=excluded.state, updated_at=excluded.updated_at, record=excluded.record`,
		r.JobID, string(r.State), r.UpdatedAt.UTC().Format(time.RFC3339Nano), string(b))
	return err
}

// Unfinished returns the jobs a restart has to resume: everything that is
// neither done, parked as a conflict, nor refused.
func (s *Store) Unfinished() ([]swap.Record, error) {
	rows, err := s.db.Query(`SELECT record FROM jobs WHERE state NOT IN (?,?,?) ORDER BY updated_at`,
		string(swap.StateDone), string(swap.StateConflict), string(swap.StateRefused))
	if err != nil {
		return nil, err
	}
	return scanJobs(rows)
}

// Jobs returns the latest journal records, newest change first: at most
// limit of them, only those in state unless state is empty.
func (s *Store) Jobs(limit int, state swap.State) ([]swap.Record, error) {
	q, args := `SELECT record FROM jobs`, []any{}
	if state != "" {
		q, args = q+` WHERE state = ?`, append(args, string(state))
	}
	rows, err := s.db.Query(q+` ORDER BY updated_at DESC, job_id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	return scanJobs(rows)
}

// UndoneBy returns the finished undo of job jobID; ok is false when the
// journal holds none. The journal is small, so it filters finished records
// in Go rather than in SQL.
func (s *Store) UndoneBy(jobID string) (swap.Record, bool, error) {
	rows, err := s.db.Query(`SELECT record FROM jobs WHERE state = ? ORDER BY updated_at DESC`, string(swap.StateDone))
	if err != nil {
		return swap.Record{}, false, err
	}
	recs, err := scanJobs(rows)
	if err != nil {
		return swap.Record{}, false, err
	}
	for _, r := range recs {
		if r.Undoes == jobID && (r.Op == swap.OpUndoKeepBoth || r.Op == swap.OpUndoReplace) {
			return r, true, nil
		}
	}
	return swap.Record{}, false, nil
}

// Job returns the latest record of one job; ok is false when the journal
// holds none.
func (s *Store) Job(jobID string) (swap.Record, bool, error) {
	var b string
	err := s.db.QueryRow(`SELECT record FROM jobs WHERE job_id = ?`, jobID).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return swap.Record{}, false, nil
	}
	if err != nil {
		return swap.Record{}, false, err
	}
	var r swap.Record
	if err := json.Unmarshal([]byte(b), &r); err != nil {
		return swap.Record{}, false, err
	}
	return r, true, nil
}

func scanJobs(rows *sql.Rows) ([]swap.Record, error) {
	defer rows.Close()
	var out []swap.Record
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		var r swap.Record
		if err := json.Unmarshal([]byte(b), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// observationRecord is an observation as stored: the user id, which the API
// never shows, is kept beside it.
type observationRecord struct {
	diagnose.Observation
	UserID string `json:"user_id,omitempty"`
}

// SaveObservation records how a file was delivered to a device. One row per
// device, file, app version, delivery method, subtitle selection (which track,
// when it was one inside the film) and set of reasons the server gave
// (reasonSet). A repeat of all of these replaces the record, moves last_seen and
// counts up seen. While the selection is not known, a track number the server
// gave all the same (Plex) is no part of the key: the newest playback's
// replaces it.
func (s *Store) SaveObservation(o diagnose.Observation) error {
	b, err := json.Marshal(observationRecord{o, o.UserID})
	if err != nil {
		return err
	}
	track := -1
	if o.Selection == diagnose.SelectionTrack && o.SubtitleIndex != nil {
		track = *o.SubtitleIndex
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A conversion without reasons is one the server did not explain yet
	// (Jellyfin and Emby fill them from ffmpeg's progress, a poll can come
	// first): it never stands beside the same playback with its reasons.
	same := `device_id=? AND item_id=? AND source_id=? AND client_version=? AND method=? AND subtitle_selection=? AND subtitle_track=?`
	args := []any{o.DeviceID, o.ItemID, o.SourceID, o.ClientVersion, o.Method, string(o.Selection), track}
	if reasons := reasonSet(o.Reasons); o.Method != "DirectPlay" && reasons == "" {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM observations WHERE `+same+` AND reasons <> ''`, args...).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return tx.Commit()
		}
	} else if reasons != "" {
		if _, err := tx.Exec(`DELETE FROM observations WHERE `+same+` AND reasons = ''`, args...); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`INSERT INTO observations(device_id, item_id, source_id, client, client_version, method,
			subtitle_selection, subtitle_track, reasons, last_seen, seen, record)
		VALUES(?,?,?,?,?,?,?,?,?,?,1,?)
		ON CONFLICT(device_id, item_id, source_id, client_version, method, subtitle_selection, subtitle_track, reasons)
		DO UPDATE SET last_seen=excluded.last_seen, seen=seen+1, record=excluded.record`,
		o.DeviceID, o.ItemID, o.SourceID, o.Client, o.ClientVersion, o.Method, string(o.Selection), track,
		reasonSet(o.Reasons), o.LastSeen.UTC().Format(time.RFC3339Nano), string(b))
	if err != nil {
		return err
	}
	return tx.Commit()
}

// reasonSet is the server's reasons as a playback's key has them: each once and
// sorted, so the order the server lists them in makes no new row. The migration
// that added the column writes the same form.
func reasonSet(reasons []string) string {
	set := slices.Clone(reasons)
	slices.Sort(set)
	return strings.Join(slices.Compact(set), ",")
}

// Observations returns everything observed, newest first.
func (s *Store) Observations() ([]diagnose.Observation, error) {
	rows, err := s.db.Query(`SELECT record FROM observations ORDER BY last_seen DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []diagnose.Observation
	for rows.Next() {
		var rec string
		if err := rows.Scan(&rec); err != nil {
			return nil, err
		}
		var r observationRecord
		if err := json.Unmarshal([]byte(rec), &r); err != nil {
			return nil, err
		}
		r.Observation.UserID = r.UserID
		out = append(out, r.Observation)
	}
	return out, rows.Err()
}

// Setting returns a stored setting, or "" when it was never saved.
func (s *Store) Setting(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSettings saves several settings together: all of them or none.
func (s *Store) SetSettings(kv map[string]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range kv {
		if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}
