package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The schema before named devices were kept.
const schemaBeforeDevices = 12

func ptr[T any](v T) *T { return &v }

func defaults(t *testing.T, s *Store) []string {
	t.Helper()
	ds, err := s.Devices()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range ds {
		if d.IsDefault {
			out = append(out, d.Name)
		}
	}
	return out
}

func TestDeviceNames(t *testing.T) {
	for _, ok := range []string{"Living-room TV", "Mum’s iPad", "Kid's tablet (old)", "TV — App", "Téléviseur_2.0", "a",
		strings.Repeat("x", DeviceNameMax)} {
		if !ValidDeviceName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", " TV", "TV ", "TV/2", "TV<script>", "a\nb", "TV:1", "TV+", strings.Repeat("x", DeviceNameMax+1), "\xff"} {
		if ValidDeviceName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestFirstDeviceIsTheDefaultAndOnlyOneStaysIt(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	a, err := s.CreateDevice(Device{Name: "Living-room TV", ProfileID: "p1", PlayerIDs: []string{"pa", "pa", "pb"}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !a.IsDefault || !ValidDeviceID(a.ID) || strings.Join(a.PlayerIDs, ",") != "pa,pb" || !a.CreatedAt.Equal(t0) {
		t.Fatalf("first device: %+v", a)
	}
	b, err := s.CreateDevice(Device{Name: "Bedroom", ProfileID: "p2"}, t0.Add(time.Minute))
	if err != nil || b.IsDefault || len(b.PlayerIDs) != 0 || b.PlayerIDs == nil {
		t.Fatalf("second device: %+v %v", b, err)
	}
	c, err := s.CreateDevice(Device{Name: "Phone", ProfileID: "p2", IsDefault: true}, t0.Add(2*time.Minute))
	if err != nil || !c.IsDefault {
		t.Fatalf("asked default: %+v %v", c, err)
	}
	if d := defaults(t, s); len(d) != 1 || d[0] != "Phone" {
		t.Fatalf("defaults %v", d)
	}
	if _, err := s.UpdateDevice(b.ID, DeviceChange{MakeDefault: true}, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if d := defaults(t, s); len(d) != 1 || d[0] != "Bedroom" {
		t.Fatalf("defaults %v", d)
	}
	all, _ := s.Devices()
	if len(all) != 3 || all[0].Name != "Living-room TV" || all[2].Name != "Phone" {
		t.Fatalf("oldest first: %+v", all)
	}
	got, err := s.Device(a.ID)
	if err != nil || got.Name != a.Name || strings.Join(got.PlayerIDs, ",") != "pa,pb" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.Device("0000000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestDeviceNamesAreUniqueWhateverTheCase(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	now := time.Now()
	a, err := s.CreateDevice(Device{Name: "Téléviseur", ProfileID: "p"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateDevice(Device{Name: "TÉLÉVISEUR", ProfileID: "p"}, now); !errors.Is(err, ErrDeviceNameTaken) {
		t.Fatalf("case-insensitive duplicate: %v", err)
	}
	b, err := s.CreateDevice(Device{Name: "Phone", ProfileID: "p"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDevice(b.ID, DeviceChange{Name: ptr("téléviseur")}, now); !errors.Is(err, ErrDeviceNameTaken) {
		t.Fatalf("rename onto another's name: %v", err)
	}
	// A device may change the case of its own name.
	if got, err := s.UpdateDevice(a.ID, DeviceChange{Name: ptr("TÉLÉVISEUR")}, now); err != nil || got.Name != "TÉLÉVISEUR" {
		t.Fatalf("%+v %v", got, err)
	}
	for _, c := range []struct {
		d    Device
		want error
	}{
		{Device{Name: "bad/name", ProfileID: "p"}, ErrDeviceName},
		{Device{Name: "No profile"}, ErrUnknownProfile},
		{Device{Name: "Empty player", ProfileID: "p", PlayerIDs: []string{""}}, ErrBadPlayerID},
	} {
		if _, err := s.CreateDevice(c.d, now); !errors.Is(err, c.want) {
			t.Errorf("%+v: %v, want %v", c.d, err, c.want)
		}
	}
	if _, err := s.UpdateDevice(a.ID, DeviceChange{ProfileID: ptr("")}, now); !errors.Is(err, ErrUnknownProfile) {
		t.Fatalf("empty profile: %v", err)
	}
	if _, err := s.UpdateDevice("0000000000000000", DeviceChange{Name: ptr("X")}, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestAPlayerIsBoundToOneDevice(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	a, _ := s.CreateDevice(Device{Name: "A", ProfileID: "p", PlayerIDs: []string{"p1"}}, t0)
	if _, err := s.CreateDevice(Device{Name: "B", ProfileID: "p", PlayerIDs: []string{"p2", "p1"}}, t0); !errors.Is(err, ErrPlayerBoundElsewhere) {
		t.Fatalf("create: %v", err)
	}
	if all, _ := s.Devices(); len(all) != 1 {
		t.Fatalf("a refused create left a device: %+v", all)
	}
	b, err := s.CreateDevice(Device{Name: "B", ProfileID: "p", PlayerIDs: []string{"p2"}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDevice(b.ID, DeviceChange{Name: ptr("B2"), PlayerIDs: &[]string{"p2", "p1"}}, t0); !errors.Is(err, ErrPlayerBoundElsewhere) {
		t.Fatalf("update: %v", err)
	}
	// The refused update changed nothing, its rename included.
	if got, _ := s.Device(b.ID); got.Name != "B" || strings.Join(got.PlayerIDs, ",") != "p2" {
		t.Fatalf("%+v", got)
	}
	// Unbinding from A frees the player for B; the device keeps its other fields.
	t1 := t0.Add(time.Hour)
	got, err := s.UpdateDevice(a.ID, DeviceChange{PlayerIDs: &[]string{}}, t1)
	if err != nil || len(got.PlayerIDs) != 0 || got.ProfileID != "p" || !got.UpdatedAt.Equal(t1) || !got.CreatedAt.Equal(t0) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := s.UpdateDevice(b.ID, DeviceChange{PlayerIDs: &[]string{"p1", "p2"}, ProfileID: ptr("q")}, t1); err != nil ||
		strings.Join(got.PlayerIDs, ",") != "p1,p2" || got.ProfileID != "q" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestDeletingTheDefaultMakesTheOldestRemainingOneIt(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	a, _ := s.CreateDevice(Device{Name: "A", ProfileID: "p", PlayerIDs: []string{"p1"}}, t0)
	b, _ := s.CreateDevice(Device{Name: "B", ProfileID: "p"}, t0.Add(time.Minute))
	c, _ := s.CreateDevice(Device{Name: "C", ProfileID: "p", IsDefault: true}, t0.Add(2*time.Minute))
	// Deleting a device that is not the default leaves the default alone and
	// frees its players.
	if err := s.DeleteDevice(a.ID); err != nil {
		t.Fatal(err)
	}
	if d := defaults(t, s); len(d) != 1 || d[0] != "C" {
		t.Fatalf("defaults %v", d)
	}
	if _, err := s.UpdateDevice(b.ID, DeviceChange{PlayerIDs: &[]string{"p1"}}, t0); err != nil {
		t.Fatalf("a deleted device's player stays bound: %v", err)
	}
	if err := s.DeleteDevice(c.ID); err != nil {
		t.Fatal(err)
	}
	if d := defaults(t, s); len(d) != 1 || d[0] != "B" {
		t.Fatalf("defaults %v", d)
	}
	if err := s.DeleteDevice(c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("twice: %v", err)
	}
	if err := s.DeleteDevice(b.ID); err != nil {
		t.Fatal(err)
	}
	if all, err := s.Devices(); err != nil || len(all) != 0 || all == nil {
		t.Fatalf("%+v %v", all, err)
	}
	// After the last one is gone, the next device is the default again.
	if d, err := s.CreateDevice(Device{Name: "D", ProfileID: "p"}, t0); err != nil || !d.IsDefault {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestSeedingFromConfirmedPlayers(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	long := strings.Repeat("L", 70)
	seeds := []DeviceSeed{
		{PlayerID: "p1", Device: "Living room", Client: "TV App", ProfileID: "tv", LastSeen: t0},
		{PlayerID: "p2", Device: "Living room", Client: "TV App", ProfileID: "tv", LastSeen: t0.Add(time.Hour)},
		{PlayerID: "p3", Device: "Kodi: Den/1", Client: "", ProfileID: "kodi", LastSeen: t0.Add(-time.Hour)},
		{PlayerID: "p4", Device: long, Client: "App", ProfileID: "tv", LastSeen: t0.Add(-2 * time.Hour)},
		{PlayerID: "p5", Device: long, Client: "App", ProfileID: "tv", LastSeen: t0.Add(-3 * time.Hour)},
		{PlayerID: "p6", Device: "<>", Client: "", ProfileID: "tv", LastSeen: t0.Add(-4 * time.Hour)},
		{PlayerID: "p7", Device: "No profile", Client: "App", ProfileID: "", LastSeen: t0},
		{PlayerID: "p2", Device: "Again", Client: "App", ProfileID: "tv", LastSeen: t0},
	}
	made, err := s.SeedDevices(seeds, t0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range made {
		if !ValidDeviceName(d.Name) {
			t.Errorf("seeded an invalid name %q", d.Name)
		}
		got = append(got, fmt.Sprintf("%s|%s|%s|%v", d.Name, d.ProfileID, strings.Join(d.PlayerIDs, ","), d.IsDefault))
	}
	want := []string{
		"Living room — TV App|tv|p2|true", // the most recently seen is the default
		"Living room — TV App (2)|tv|p1|false",
		"Kodi Den 1|kodi|p3|false",
		long[:60] + "|tv|p4|false",
		long[:56] + " (2)|tv|p5|false",
		"Device|tv|p6|false",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("seeded\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	all, _ := s.Devices()
	if len(all) != len(want) || all[0].ID != made[0].ID || all[5].ID != made[5].ID {
		t.Fatalf("the list keeps the seeding order: %+v", all)
	}
	// It runs once: a second start changes nothing, and neither does a start
	// after the user deleted every device.
	if again, err := s.SeedDevices(seeds, t0); err != nil || len(again) != 0 {
		t.Fatalf("second run: %+v %v", again, err)
	}
	for _, d := range all {
		if err := s.DeleteDevice(d.ID); err != nil {
			t.Fatal(err)
		}
	}
	if again, err := s.SeedDevices(seeds, t0); err != nil || len(again) != 0 {
		t.Fatalf("after deleting every device: %+v %v", again, err)
	}
}

// A user who made a device before seeding ever ran (not possible through the
// start-up order, but a database restored from elsewhere can be like that)
// gets no seeded devices, and seeding is marked done.
func TestSeedingSkipsADatabaseThatHasDevices(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	now := time.Now()
	if _, err := s.CreateDevice(Device{Name: "Mine", ProfileID: "p"}, now); err != nil {
		t.Fatal(err)
	}
	seeds := []DeviceSeed{{PlayerID: "p1", Device: "TV", Client: "App", ProfileID: "p", LastSeen: now}}
	if made, err := s.SeedDevices(seeds, now); err != nil || len(made) != 0 {
		t.Fatalf("%+v %v", made, err)
	}
	if v, _ := s.Setting(settingDevicesSeeded); v == "" {
		t.Fatal("seeding is not marked done")
	}
	// Nothing to seed is a finished seeding too.
	s2 := open(t, filepath.Join(t.TempDir(), "empty.db"))
	defer s2.Close()
	if made, err := s2.SeedDevices(nil, now); err != nil || len(made) != 0 {
		t.Fatalf("%+v %v", made, err)
	}
	if made, _ := s2.SeedDevices(seeds, now); len(made) != 0 {
		t.Fatalf("a second start seeded: %+v", made)
	}
}

// An existing database gains the tables and keeps its rows.
func TestMigrationAddsDevices(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeDevices], "CREATE TABLE devices") {
		t.Fatalf("migration %d is not the devices one", schemaBeforeDevices+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeDevices] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeDevices)); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO players(id, device_id, client, state, opens_in, profile_id, updated_ns) VALUES('pl','box','App','mine','in_app','p',1)`,
		`INSERT INTO reports(id, created_at, profile_id, summary, body) VALUES('r1','2026-12-01T00:00:00Z','p','{}','{}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeDevices || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	if conf, err := s.Confirmations(); err != nil || len(conf) != 1 || conf[0].ProfileID != "p" {
		t.Fatalf("%+v %v", conf, err)
	}
	if r, err := s.Report("r1"); err != nil || r.ProfileID != "p" {
		t.Fatalf("%+v %v", r, err)
	}
	if all, err := s.Devices(); err != nil || len(all) != 0 {
		t.Fatalf("%+v %v", all, err)
	}
	if _, err := s.CreateDevice(Device{Name: "TV", ProfileID: "p", PlayerIDs: []string{"pl"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The report from before the upgrade has no device; a new one keeps its own.
	if r, err := s.Report("r1"); err != nil || r.DeviceID != "" || r.DeviceName != "" {
		t.Fatalf("%+v %v", r, err)
	}
	at := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	if err := s.SaveReport(ReportRow{ID: "r2", CreatedAt: at, ProfileID: "p", DeviceID: "0123456789abcdef",
		DeviceName: "TV", Summary: []byte(`{}`), Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.Report("r2"); err != nil || r.DeviceID != "0123456789abcdef" || r.DeviceName != "TV" {
		t.Fatalf("%+v %v", r, err)
	}
	rows, err := s.Reports(10)
	if err != nil || len(rows) != 2 || rows[0].ID != "r2" || rows[0].DeviceName != "TV" || rows[1].DeviceID != "" {
		t.Fatalf("%+v %v", rows, err)
	}
}
