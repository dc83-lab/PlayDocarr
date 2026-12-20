package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The schema before the audit journal was kept.
const schemaBeforeAudit = 11

func TestAuditAppendAndPage(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		r, err := s.AppendAudit(AuditRow{At: t0.Add(time.Duration(i) * time.Second), TokenName: "agent", Role: RoleAgent,
			Client: "mcp", Method: "POST", Route: "POST /api/v1/fixes/{id}/undo", Target: fmt.Sprint("f", i),
			Outcome: AuditOK, Status: 202})
		if err != nil || r.ID == 0 {
			t.Fatalf("%+v %v", r, err)
		}
	}
	page, err := s.AuditRows(2, 0)
	if err != nil || len(page) != 2 || page[0].Target != "f4" || page[1].Target != "f3" {
		t.Fatalf("first page: %+v %v", page, err)
	}
	if !page[0].At.Equal(t0.Add(4*time.Second)) || page[0].Route != "POST /api/v1/fixes/{id}/undo" || page[0].Status != 202 {
		t.Fatalf("row: %+v", page[0])
	}
	next, err := s.AuditRows(10, page[1].ID)
	if err != nil || len(next) != 3 || next[0].Target != "f2" || next[2].Target != "f0" {
		t.Fatalf("next page: %+v %v", next, err)
	}
	if _, err := s.AppendAudit(AuditRow{At: t0, Outcome: "maybe"}); err == nil {
		t.Fatal("an unknown outcome was kept")
	}
	if _, err := s.AppendAudit(AuditRow{Outcome: AuditOK}); err == nil {
		t.Fatal("a row without a time was kept")
	}
}

// The client label and the target come from the caller: control characters
// go, the length is capped.
func TestAuditCleansCallerText(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	r, err := s.AppendAudit(AuditRow{At: time.Now(), Method: "POST", Outcome: AuditRefused, Status: 401,
		Client: "web\r\nX-Injected: 1" + strings.Repeat("c", 100), Target: strings.Repeat("t", 300) + "\x00",
		Code: "unauthorized"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.AuditRows(1, 0)
	if len(got) != 1 {
		t.Fatal(got)
	}
	for _, row := range []AuditRow{r, got[0]} {
		if strings.ContainsAny(row.Client, "\r\n\x00") || len([]rune(row.Client)) != AuditClientMax ||
			!strings.HasPrefix(row.Client, "webX-Injected: 1") {
			t.Errorf("client %q", row.Client)
		}
		if len(row.Target) != AuditTargetMax || strings.Contains(row.Target, "\x00") {
			t.Errorf("target %d chars", len(row.Target))
		}
	}
}

func TestAuditPruneKeepsTheNewest(t *testing.T) {
	old := auditKeep
	auditKeep = 3
	defer func() { auditKeep = old }()
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	for i := 0; i < 7; i++ {
		if _, err := s.AppendAudit(AuditRow{At: time.Now(), Method: "POST", Route: "POST /api/v1/reports",
			Target: fmt.Sprint(i), Outcome: AuditOK, Status: 201}); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM audit`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("%d rows kept (%v)", n, err)
	}
	got, _ := s.AuditRows(10, 0)
	if len(got) != 3 || got[0].Target != "6" || got[1].Target != "5" || got[2].Target != "4" {
		t.Fatalf("%+v", got)
	}
}

// An existing database gains the table and keeps its rows.
func TestMigrationAddsAudit(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeAudit], "CREATE TABLE audit") {
		t.Fatalf("migration %d is not the audit one", schemaBeforeAudit+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforeAudit] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforeAudit)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO api_tokens(id, name, role, secret_hash, created_at) VALUES('t1','agent','agent','h',1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeAudit || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	if tok, found, err := s.TokenByHash("h"); err != nil || !found || tok.Name != "agent" {
		t.Fatalf("%+v %v %v", tok, found, err)
	}
	if _, err := s.AppendAudit(AuditRow{At: time.Now(), Method: "POST", Outcome: AuditOK, Status: 200}); err != nil {
		t.Fatal(err)
	}
}

// Refusals prune only refusals: a flood of refused requests can never push a
// recorded write out of the journal.
func TestAuditRefusalsDoNotPushWritesOut(t *testing.T) {
	oldKeep, oldRefused := auditKeep, auditRefusedKeep
	auditKeep, auditRefusedKeep = 3, 2
	defer func() { auditKeep, auditRefusedKeep = oldKeep, oldRefused }()
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	add := func(outcome string, status int, target string) {
		if _, err := s.AppendAudit(AuditRow{At: time.Now(), Method: "POST", Route: "POST /api/v1/reports",
			Target: target, Outcome: outcome, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	add(AuditOK, 201, "w1")
	add(AuditOK, 201, "w2")
	for i := 0; i < 50; i++ {
		add(AuditRefused, 401, fmt.Sprint("r", i))
	}
	rows, err := s.AuditRows(200, 0)
	if err != nil {
		t.Fatal(err)
	}
	var writes, refused []string
	for _, r := range rows {
		if r.Outcome == AuditRefused {
			refused = append(refused, r.Target)
		} else {
			writes = append(writes, r.Target)
		}
	}
	if strings.Join(writes, ",") != "w2,w1" || strings.Join(refused, ",") != "r49,r48" {
		t.Fatalf("writes %v refused %v", writes, refused)
	}
}
