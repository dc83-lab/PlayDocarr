package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DeviceNameMax is the longest device name, in characters.
const DeviceNameMax = 60

// settingDevicesSeeded marks that the one-time seeding from confirmed players
// has run, so that deleting every device later does not bring them back.
const settingDevicesSeeded = "devices.seeded"

var (
	ErrDeviceName           = errors.New("a device name is 1–60 letters, digits, spaces or - _ . ' ( ), with no space at either end")
	ErrDeviceNameTaken      = errors.New("another device already has this name")
	ErrUnknownProfile       = errors.New("no such device profile in the catalogue")
	ErrPlayerBoundElsewhere = errors.New("the player is bound to another device")
	ErrBadPlayerID          = errors.New("a player id must not be empty")
)

// Device is a named playback device the user keeps on the server (design
// product-surface-v1 §2): the name is what a person or an agent says, the
// profile is the catalogue profile reports are made with, and the players are
// the discovered apps (internal/players) that play on it. Exactly one device is
// the default while any exist.
type Device struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	ProfileID string    `json:"profile_id"`
	PlayerIDs []string  `json:"player_ids"`
	IsDefault bool      `json:"is_default"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DeviceChange is an update: nil fields stay as they are. PlayerIDs replaces
// the bound set. MakeDefault makes the device the default; a device stops
// being the default only when another one becomes it.
type DeviceChange struct {
	Name        *string
	ProfileID   *string
	PlayerIDs   *[]string
	MakeDefault bool
}

// ValidDeviceName reports whether name may name a device. The typographic
// apostrophe and dashes (’ – —) count as ' and -: phone keyboards type them,
// and a device seeded from a player is named "<device> — <client>".
func ValidDeviceName(name string) bool {
	n := utf8.RuneCountInString(name)
	if n < 1 || n > DeviceNameMax || !utf8.ValidString(name) || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		if !deviceNameRune(r) {
			return false
		}
	}
	return true
}

func deviceNameRune(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r) {
		return true
	}
	return strings.ContainsRune(" -_.'()’–—", r)
}

// ValidDeviceID is the shape of an id CreateDevice makes: 16 lower-case hex
// characters.
func ValidDeviceID(id string) bool {
	return len(id) == 16 && strings.Trim(id, "0123456789abcdef") == ""
}

func deviceNameKey(name string) string { return strings.ToLower(name) }

// Devices lists every device, oldest first.
func (s *Store) Devices() ([]Device, error) {
	return devicesIn(s.db)
}

// Device returns one device, or ErrNotFound.
func (s *Store) Device(id string) (Device, error) {
	return deviceIn(s.db, id)
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

const deviceCols = `id, name, profile_id, is_default, created_at, updated_at`

func scanDevice(sc scanner) (Device, error) {
	var d Device
	var def int
	var created, updated int64
	if err := sc.Scan(&d.ID, &d.Name, &d.ProfileID, &def, &created, &updated); err != nil {
		return Device{}, err
	}
	d.IsDefault, d.CreatedAt, d.UpdatedAt = def == 1, fromNS(created), fromNS(updated)
	d.PlayerIDs = []string{}
	return d, nil
}

func devicesIn(q querier) ([]Device, error) {
	rows, err := q.Query(`SELECT ` + deviceCols + ` FROM devices ORDER BY created_at, rowid`)
	if err != nil {
		return nil, err
	}
	out := []Device{}
	at := map[string]int{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		at[d.ID] = len(out)
		out = append(out, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	bound, err := q.Query(`SELECT device_id, player_id FROM device_players ORDER BY device_id, player_id`)
	if err != nil {
		return nil, err
	}
	defer bound.Close()
	for bound.Next() {
		var dev, pl string
		if err := bound.Scan(&dev, &pl); err != nil {
			return nil, err
		}
		if i, ok := at[dev]; ok {
			out[i].PlayerIDs = append(out[i].PlayerIDs, pl)
		}
	}
	return out, bound.Err()
}

func deviceIn(q querier, id string) (Device, error) {
	d, err := scanDevice(q.QueryRow(`SELECT `+deviceCols+` FROM devices WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrNotFound
	}
	if err != nil {
		return Device{}, err
	}
	rows, err := q.Query(`SELECT player_id FROM device_players WHERE device_id = ? ORDER BY player_id`, id)
	if err != nil {
		return Device{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var pl string
		if err := rows.Scan(&pl); err != nil {
			return Device{}, err
		}
		d.PlayerIDs = append(d.PlayerIDs, pl)
	}
	return d, rows.Err()
}

// CreateDevice keeps a new device: d.Name, d.ProfileID and d.PlayerIDs are
// used, and d.IsDefault asks to make it the default. The first device is the
// default whatever is asked. The caller checks the profile against the
// catalogue; an empty one is ErrUnknownProfile.
func (s *Store) CreateDevice(d Device, at time.Time) (Device, error) {
	if !ValidDeviceName(d.Name) {
		return Device{}, ErrDeviceName
	}
	if d.ProfileID == "" {
		return Device{}, ErrUnknownProfile
	}
	pids, err := cleanPlayerIDs(d.PlayerIDs)
	if err != nil {
		return Device{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Device{}, err
	}
	defer tx.Rollback()
	id, err := insertDevice(tx, d.Name, d.ProfileID, pids, d.IsDefault, at)
	if err != nil {
		return Device{}, err
	}
	out, err := deviceIn(tx, id)
	if err != nil {
		return Device{}, err
	}
	return out, tx.Commit()
}

// insertDevice inserts a device and its players inside tx, keeping the
// invariants; the name and players are already checked for shape.
func insertDevice(tx *sql.Tx, name, profileID string, pids []string, makeDefault bool, at time.Time) (string, error) {
	if err := nameFree(tx, name, ""); err != nil {
		return "", err
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM devices`).Scan(&count); err != nil {
		return "", err
	}
	if count == 0 {
		makeDefault = true
	}
	if makeDefault {
		if _, err := tx.Exec(`UPDATE devices SET is_default = 0 WHERE is_default = 1`); err != nil {
			return "", err
		}
	}
	id := randomHex(8)
	def := 0
	if makeDefault {
		def = 1
	}
	if _, err := tx.Exec(`INSERT INTO devices(id, name, name_key, profile_id, is_default, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?)`, id, name, deviceNameKey(name), profileID, def, ns(at), ns(at)); err != nil {
		return "", fmt.Errorf("create device: %w", err)
	}
	return id, bindPlayers(tx, id, pids)
}

// UpdateDevice changes a device; an unknown id is ErrNotFound.
func (s *Store) UpdateDevice(id string, c DeviceChange, at time.Time) (Device, error) {
	if c.Name != nil && !ValidDeviceName(*c.Name) {
		return Device{}, ErrDeviceName
	}
	if c.ProfileID != nil && *c.ProfileID == "" {
		return Device{}, ErrUnknownProfile
	}
	var pids []string
	if c.PlayerIDs != nil {
		var err error
		if pids, err = cleanPlayerIDs(*c.PlayerIDs); err != nil {
			return Device{}, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Device{}, err
	}
	defer tx.Rollback()
	if _, err := deviceIn(tx, id); err != nil {
		return Device{}, err
	}
	if c.Name != nil {
		if err := nameFree(tx, *c.Name, id); err != nil {
			return Device{}, err
		}
		if _, err := tx.Exec(`UPDATE devices SET name = ?, name_key = ? WHERE id = ?`, *c.Name, deviceNameKey(*c.Name), id); err != nil {
			return Device{}, err
		}
	}
	if c.ProfileID != nil {
		if _, err := tx.Exec(`UPDATE devices SET profile_id = ? WHERE id = ?`, *c.ProfileID, id); err != nil {
			return Device{}, err
		}
	}
	if c.PlayerIDs != nil {
		if _, err := tx.Exec(`DELETE FROM device_players WHERE device_id = ?`, id); err != nil {
			return Device{}, err
		}
		if err := bindPlayers(tx, id, pids); err != nil {
			return Device{}, err
		}
	}
	if c.MakeDefault {
		if _, err := tx.Exec(`UPDATE devices SET is_default = 0 WHERE is_default = 1 AND id <> ?`, id); err != nil {
			return Device{}, err
		}
		if _, err := tx.Exec(`UPDATE devices SET is_default = 1 WHERE id = ?`, id); err != nil {
			return Device{}, err
		}
	}
	if _, err := tx.Exec(`UPDATE devices SET updated_at = ? WHERE id = ?`, ns(at), id); err != nil {
		return Device{}, err
	}
	out, err := deviceIn(tx, id)
	if err != nil {
		return Device{}, err
	}
	return out, tx.Commit()
}

// DeleteDevice removes a device, its player bindings (the players stay what
// they are) and what it remembered about kinds of fix. Deleting the default makes the oldest remaining device the
// default. An unknown id is ErrNotFound.
func (s *Store) DeleteDevice(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	d, err := deviceIn(tx, id)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM device_players WHERE device_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM device_fix_kinds WHERE device_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM devices WHERE id = ?`, id); err != nil {
		return err
	}
	if d.IsDefault {
		if _, err := tx.Exec(`UPDATE devices SET is_default = 1
			WHERE rowid = (SELECT rowid FROM devices ORDER BY created_at, rowid LIMIT 1)`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// nameFree fails with ErrDeviceNameTaken when a device other than except has
// the name in any case.
func nameFree(tx *sql.Tx, name, except string) error {
	var taken int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM devices WHERE name_key = ? AND id <> ?`, deviceNameKey(name), except).Scan(&taken); err != nil {
		return err
	}
	if taken > 0 {
		return ErrDeviceNameTaken
	}
	return nil
}

// bindPlayers binds players to device id; a player bound to another device is
// ErrPlayerBoundElsewhere (it is never moved silently).
func bindPlayers(tx *sql.Tx, id string, pids []string) error {
	for _, p := range pids {
		var other string
		err := tx.QueryRow(`SELECT device_id FROM device_players WHERE player_id = ?`, p).Scan(&other)
		switch {
		case err == nil && other != id:
			return fmt.Errorf("%w: player %s", ErrPlayerBoundElsewhere, p)
		case err == nil:
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if _, err := tx.Exec(`INSERT INTO device_players(device_id, player_id) VALUES(?,?)`, id, p); err != nil {
			return err
		}
	}
	return nil
}

// cleanPlayerIDs drops repeats; an empty id is ErrBadPlayerID. The caller
// checks that each names a discovered player.
func cleanPlayerIDs(in []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range in {
		if p == "" {
			return nil, ErrBadPlayerID
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// DeviceSeed is a player confirmed as the user's with a catalogue profile:
// what the one-time seeding turns into a device.
type DeviceSeed struct {
	PlayerID  string
	Device    string // the device name the media server reports
	Client    string // the app
	ProfileID string
	LastSeen  time.Time
}

// SeedDevices is the one-time start-up step after the upgrade to
// server-held devices: while no device exists and seeding never ran, every
// seed becomes a device named "<device> — <client>" (made fit for a name and
// unique with " (2)", " (3)"…), bound to its player; the most recently seen
// becomes the default. It marks itself done in the same transaction, so it
// runs once — also when there is nothing to seed, and never again after the
// user deletes every device. It returns the devices it made.
func (s *Store) SeedDevices(seeds []DeviceSeed, at time.Time) ([]Device, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var done string
	err = tx.QueryRow(`SELECT value FROM settings WHERE key = ?`, settingDevicesSeeded).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if done != "" {
		return nil, nil
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM devices`).Scan(&count); err != nil {
		return nil, err
	}
	var made []string
	if count == 0 {
		ordered := append([]DeviceSeed(nil), seeds...)
		sort.SliceStable(ordered, func(i, j int) bool {
			if !ordered[i].LastSeen.Equal(ordered[j].LastSeen) {
				return ordered[i].LastSeen.After(ordered[j].LastSeen)
			}
			return ordered[i].PlayerID < ordered[j].PlayerID
		})
		taken := map[string]bool{}
		bound := map[string]bool{}
		for i, sd := range ordered {
			if sd.PlayerID == "" || sd.ProfileID == "" || bound[sd.PlayerID] {
				continue
			}
			bound[sd.PlayerID] = true
			name := uniqueName(seedName(sd.Device, sd.Client), taken)
			taken[deviceNameKey(name)] = true
			// Created a nanosecond apart, most recently seen first, so that the
			// oldest-first order is the seeding order.
			id, err := insertDevice(tx, name, sd.ProfileID, []string{sd.PlayerID}, len(made) == 0, at.Add(time.Duration(i)))
			if err != nil {
				return nil, err
			}
			made = append(made, id)
		}
	}
	if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES(?, '1')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, settingDevicesSeeded); err != nil {
		return nil, err
	}
	out := []Device{}
	for _, id := range made {
		d, err := deviceIn(tx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, tx.Commit()
}

// seedName is "<device> — <client>" made fit for a device name: characters a
// name cannot hold become spaces, runs of spaces one, and the result is cut to
// the longest name. A seed with nothing usable is "Device".
func seedName(device, client string) string {
	device, client = fitName(device), fitName(client)
	var name string
	switch {
	case device != "" && client != "":
		name = device + " — " + client
	case device != "":
		name = device
	default:
		name = client
	}
	name = cutName(name, DeviceNameMax)
	if name == "" {
		return "Device"
	}
	return name
}

func fitName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == utf8.RuneError || !deviceNameRune(r) {
			r = ' '
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// cutName cuts s to at most max characters, with no space at the end.
func cutName(s string, max int) string {
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return strings.TrimSpace(s)
}

// uniqueName returns base, or base with " (2)", " (3)"… when its key is taken,
// cutting base so that the whole stays a valid length.
func uniqueName(base string, taken map[string]bool) string {
	if !taken[deviceNameKey(base)] {
		return base
	}
	for n := 2; ; n++ {
		suffix := fmt.Sprintf(" (%d)", n)
		name := cutName(base, DeviceNameMax-utf8.RuneCountInString(suffix)) + suffix
		if !taken[deviceNameKey(name)] {
			return name
		}
	}
}
