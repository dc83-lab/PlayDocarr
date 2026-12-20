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

// The schema before devices remembered kinds of fix.
const schemaBeforeFixKinds = 15

func TestFixKinds(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	at := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)
	base := FixKind{DeviceID: "d1", Client: "App", Recipe: "dv_p7_to_p81", Revision: 1, State: "confirmed",
		How: "seen playing directly", TestFixID: "f1", TestTitle: "A film", Note: "n", UpdatedAt: at}

	for _, bad := range []func(*FixKind){
		func(k *FixKind) { k.DeviceID = "" }, func(k *FixKind) { k.Client = "" }, func(k *FixKind) { k.Recipe = "" },
		func(k *FixKind) { k.Revision = 0 }, func(k *FixKind) { k.State = "" },
	} {
		k := base
		bad(&k)
		if _, err := s.UpsertFixKind(k); !errors.Is(err, ErrFixKind) {
			t.Errorf("%+v: %v", k, err)
		}
	}

	first, err := s.UpsertFixKind(base)
	if err != nil || first.ID == "" || first.State != "confirmed" || first.TestTitle != "A film" || !first.UpdatedAt.Equal(at) {
		t.Fatalf("%+v %v", first, err)
	}
	// The same device, app, recipe and revision is the same record: its id stays.
	later := base
	later.State, later.How, later.TestFixID, later.TestTitle, later.Note = "not_tested", "", "", "", "rest fixed"
	later.UpdatedAt = at.Add(time.Hour)
	second, err := s.UpsertFixKind(later)
	if err != nil || second.ID != first.ID || second.State != "not_tested" || second.TestTitle != "" ||
		second.Note != "rest fixed" || !second.UpdatedAt.Equal(later.UpdatedAt) {
		t.Fatalf("%+v %v", second, err)
	}
	// Another revision, another app and another device are records of their own.
	for _, change := range []func(*FixKind){
		func(k *FixKind) { k.Revision = 2 }, func(k *FixKind) { k.Client = "Other app" },
		func(k *FixKind) { k.DeviceID = "d2" }, func(k *FixKind) { k.Recipe = "hdr10plus_to_hdr10" },
	} {
		k := base
		change(&k)
		got, err := s.UpsertFixKind(k)
		if err != nil || got.ID == first.ID {
			t.Fatalf("%+v %v", got, err)
		}
	}
	d1, err := s.FixKinds("d1")
	if err != nil || len(d1) != 4 {
		t.Fatalf("%+v %v", d1, err)
	}
	// Ordered by recipe, then the newest revision first, then app.
	var order []string
	for _, k := range d1 {
		order = append(order, fmt.Sprintf("%s/%d/%s", k.Recipe, k.Revision, k.Client))
	}
	if got := strings.Join(order, " "); got != "dv_p7_to_p81/2/App dv_p7_to_p81/1/App dv_p7_to_p81/1/Other app hdr10plus_to_hdr10/1/App" {
		t.Fatalf("order %s", got)
	}
	if all, err := s.FixKinds(""); err != nil || len(all) != 5 {
		t.Fatalf("%d %v", len(all), err)
	}
	if got, err := s.FixKind(first.ID); err != nil || got != second {
		t.Fatalf("%+v %v", got, err)
	}

	gone, err := s.ClearFixKind(first.ID)
	if err != nil || gone != second {
		t.Fatalf("%+v %v", gone, err)
	}
	if _, err := s.FixKind(first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.ClearFixKind(first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if d1, _ := s.FixKinds("d1"); len(d1) != 3 {
		t.Fatalf("%+v", d1)
	}
}

// Deleting a device forgets what it showed about kinds of fix; other devices keep theirs.
func TestDeleteDeviceForgetsFixKinds(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	now := time.Now()
	a, err := s.CreateDevice(Device{Name: "A", ProfileID: "p"}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateDevice(Device{Name: "B", ProfileID: "p"}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, b.ID} {
		if _, err := s.UpsertFixKind(FixKind{DeviceID: id, Client: "App", Recipe: "r", Revision: 1, State: "confirmed", UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteDevice(a.ID); err != nil {
		t.Fatal(err)
	}
	if ks, _ := s.FixKinds(a.ID); len(ks) != 0 {
		t.Fatalf("%+v", ks)
	}
	if ks, _ := s.FixKinds(b.ID); len(ks) != 1 {
		t.Fatalf("%+v", ks)
	}
}

// A database from before the table opens, keeps its plans and gains the table.
func TestMigrateFixKinds(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeFixKinds], "device_fix_kinds") {
		t.Fatalf("migration %d is not the fix kinds one", schemaBeforeFixKinds+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeFixKinds] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeFixKinds)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plans(id, device_id, state, plan_hash, created_at, updated_at, body)
		VALUES('p1','d1','proposed','h',1,1,'{}')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeFixKinds || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	if p, err := s.Plan("p1"); err != nil || p.DeviceID != "d1" {
		t.Fatalf("%+v %v", p, err)
	}
	if ks, err := s.FixKinds(""); err != nil || len(ks) != 0 {
		t.Fatalf("%+v %v", ks, err)
	}
}
