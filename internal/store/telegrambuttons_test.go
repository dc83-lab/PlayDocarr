package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	tgUser  = int64(7001)
	tgChat  = int64(7001)
	tgOther = int64(7002)
)

// buttonsFixture is a store with one paired chat, two open decisions and a
// three-button keyboard on decision "d1", sent as message 50.
func buttonsFixture(t *testing.T) (*Store, time.Time, []TelegramButton) {
	t.Helper()
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	t.Cleanup(func() { s.Close() })
	at := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	for _, c := range []TelegramChat{{ChatID: tgChat, UserID: tgUser, PairedAt: at}, {ChatID: tgOther, UserID: tgOther, PairedAt: at}} {
		if err := s.AddTelegramChat(c); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []DecisionRow{{ID: "d1", Kind: "plan", PlanID: "p1", CreatedAt: at}, {ID: "d2", Kind: "error", FixID: "f2", CreatedAt: at}} {
		if _, _, err := s.OpenDecision(d); err != nil {
			t.Fatal(err)
		}
	}
	bs, err := s.CreateTelegramButtons([]TelegramButton{
		{DecisionID: "d1", Verb: "a", Keyboard: "main", Row: 0, Label: "Approve", Resolution: "approve", PlanHash: "h1", ChatID: tgChat, CreatedAt: at},
		{DecisionID: "d1", Verb: "a", Keyboard: "main", Row: 1, Label: "Lossless only", Resolution: "lossless_only", PlanHash: "h1", ChatID: tgChat, CreatedAt: at},
		{DecisionID: "d1", Verb: "a", Keyboard: "main", Row: 2, Label: "Reject", Resolution: "reject", ChatID: tgChat, CreatedAt: at,
			ExpiresAt: at.Add(time.Hour)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetTelegramMessage([]string{bs[0].ID, bs[1].ID, bs[2].ID}, 50); err != nil {
		t.Fatal(err)
	}
	for i := range bs {
		bs[i].MessageID = 50
	}
	return s, at, bs
}

func TestTelegramButtonsCreate(t *testing.T) {
	s, at, bs := buttonsFixture(t)
	seen := map[string]bool{}
	for _, b := range bs {
		if len(b.ID) < 16 || strings.ContainsAny(b.ID, "/+=.") || seen[b.ID] {
			t.Fatalf("id %q is not a fresh base64url id", b.ID)
		}
		seen[b.ID] = true
		if len("v1:a:"+b.ID) > 64 {
			t.Fatalf("callback data for %q is over 64 bytes", b.ID)
		}
	}
	// No expiry and a later one both become the 7-day cap; a sooner one stays.
	if !bs[0].ExpiresAt.Equal(at.Add(MaxTelegramButtonLife)) || !bs[2].ExpiresAt.Equal(at.Add(time.Hour)) {
		t.Fatalf("expiry %v / %v", bs[0].ExpiresAt, bs[2].ExpiresAt)
	}
	got, err := s.CreateTelegramButtons([]TelegramButton{{DecisionID: "d2", Verb: "a", ChatID: tgChat, CreatedAt: at,
		ExpiresAt: at.Add(30 * 24 * time.Hour)}})
	if err != nil || !got[0].ExpiresAt.Equal(at.Add(MaxTelegramButtonLife)) {
		t.Fatalf("%+v %v", got, err)
	}
	stored, err := s.TelegramButton(bs[1].ID)
	if err != nil || !reflect.DeepEqual(stored, bs[1]) {
		t.Fatalf("stored\n %+v\nwant\n %+v (%v)", stored, bs[1], err)
	}
	if _, err := s.TelegramButton("nope-nope-nope-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}

	// All or none: one bad button keeps none.
	for name, c := range map[string]struct {
		b    TelegramButton
		want error
	}{
		"no decision":       {TelegramButton{Verb: "a", ChatID: tgChat}, ErrButtonBad},
		"no chat":           {TelegramButton{DecisionID: "d2", Verb: "a"}, ErrButtonBad},
		"no verb":           {TelegramButton{DecisionID: "d2", ChatID: tgChat}, ErrButtonBad},
		"unknown decision":  {TelegramButton{DecisionID: "zz", Verb: "a", ChatID: tgChat}, ErrNotFound},
		"chat never paired": {TelegramButton{DecisionID: "d2", Verb: "a", ChatID: 99}, ErrButtonNotAllowed},
	} {
		_, err := s.CreateTelegramButtons([]TelegramButton{{DecisionID: "d2", Verb: "a", ChatID: tgChat, Label: "kept?"}, c.b})
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if n := countButtons(t, s, `label = 'kept?'`); n != 0 {
		t.Fatalf("%d buttons kept from refused batches", n)
	}
	if _, err := s.ResolveDecision("d2", at, func(DecisionRow) (json.RawMessage, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTelegramButtons([]TelegramButton{{DecisionID: "d2", Verb: "a", ChatID: tgChat}}); !errors.Is(err, ErrDecisionResolved) {
		t.Fatalf("buttons for a resolved decision: %v", err)
	}
}

func countButtons(t *testing.T, s *Store, where string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM telegram_buttons WHERE ` + where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTelegramButtonPress(t *testing.T) {
	s, at, bs := buttonsFixture(t)
	now := at.Add(time.Minute)

	// Every refusal changes nothing.
	refusals := []struct {
		name              string
		id, verb          string
		user, chat, msgID int64
		want              error
	}{
		{"sender not paired", bs[0].ID, "a", 999, tgChat, 50, ErrButtonNotAllowed},
		{"paired user, chat of another", bs[0].ID, "a", tgUser, tgOther, 50, ErrButtonNotAllowed},
		{"other paired chat", bs[0].ID, "a", tgOther, tgOther, 50, ErrButtonChat},
		{"other message", bs[0].ID, "a", tgUser, tgChat, 51, ErrButtonChat},
		{"forged id", "AAAAAAAAAAAAAAAAAAAAAA", "a", tgUser, tgChat, 50, ErrButtonUnknown},
		{"forged verb", bs[0].ID, "m", tgUser, tgChat, 50, ErrButtonUnknown},
	}
	for _, r := range refusals {
		if _, err := s.PressTelegramButton(r.id, r.verb, r.user, r.chat, r.msgID, now); !errors.Is(err, r.want) {
			t.Errorf("%s: %v, want %v", r.name, err, r.want)
		}
	}
	if n := countButtons(t, s, `used_at != 0 OR revoked_at != 0`); n != 0 {
		t.Fatalf("%d buttons changed by refused presses", n)
	}

	// A check uses nothing.
	if b, err := s.CheckTelegramButton(bs[1].ID, "a", tgUser, tgChat, 50, now); err != nil || b.Resolution != "lossless_only" {
		t.Fatalf("%+v %v", b, err)
	}
	if n := countButtons(t, s, `used_at != 0`); n != 0 {
		t.Fatal("a check used a button")
	}

	b, err := s.PressTelegramButton(bs[0].ID, "a", tgUser, tgChat, 50, now)
	if err != nil || b.Resolution != "approve" || b.PlanHash != "h1" || b.UsedBy != bs[0].ID || !b.UsedAt.Equal(now) {
		t.Fatalf("%+v %v", b, err)
	}
	if n := countButtons(t, s, `decision_id = 'd1' AND used_by = '`+bs[0].ID+`'`); n != 3 {
		t.Fatalf("%d of the decision's buttons used, want 3", n)
	}
	// The same press again (a replay) passes while the decision is open; any
	// other button of it is used.
	if _, err := s.PressTelegramButton(bs[0].ID, "a", tgUser, tgChat, 50, now); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if b, err := s.PressTelegramButton(bs[2].ID, "a", tgUser, tgChat, 50, now); !errors.Is(err, ErrButtonUsed) || b.ID != bs[2].ID {
		t.Fatalf("other button: %+v %v", b, err)
	}
	if _, err := s.CheckTelegramButton(bs[0].ID, "a", tgUser, tgChat, 50, now); !errors.Is(err, ErrButtonUsed) {
		t.Fatalf("check of a used button: %v", err)
	}

	// The answer could not be applied: the buttons work again.
	if err := s.ReleaseTelegramPress(bs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PressTelegramButton(bs[1].ID, "a", tgUser, tgChat, 50, now); err != nil {
		t.Fatalf("after release: %v", err)
	}

	// Once the decision is resolved, a replay is refused too.
	if _, err := s.ResolveDecision("d1", now, func(DecisionRow) (json.RawMessage, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PressTelegramButton(bs[1].ID, "a", tgUser, tgChat, 50, now); !errors.Is(err, ErrDecisionResolved) {
		t.Fatalf("replay on a resolved decision: %v", err)
	}
}

func TestTelegramButtonPressDecisionResolvedElsewhere(t *testing.T) {
	s, at, bs := buttonsFixture(t)
	if _, err := s.ResolveDecision("d1", at, func(DecisionRow) (json.RawMessage, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	// Not yet revoked by a hook: the press finds the decision resolved and
	// revokes every button of it.
	if _, err := s.PressTelegramButton(bs[0].ID, "a", tgUser, tgChat, 50, at); !errors.Is(err, ErrDecisionResolved) {
		t.Fatal(err)
	}
	if n := countButtons(t, s, `decision_id = 'd1' AND revoked_at != 0 AND used_at = 0`); n != 3 {
		t.Fatalf("%d revoked, want 3", n)
	}
	if _, err := s.PressTelegramButton(bs[1].ID, "a", tgUser, tgChat, 50, at); !errors.Is(err, ErrButtonRevoked) {
		t.Fatal(err)
	}
	// A decision that is gone revokes its buttons the same way.
	if _, err := s.db.Exec(`DELETE FROM decisions WHERE id = 'd2'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO telegram_buttons(id, decision_id, verb, keyboard, row, label, resolution, arg,
		plan_hash, chat_id, message_id, created_at, expires_at) VALUES('BBBBBBBBBBBBBBBBBBBBBB','d2','a','main',0,'Retry',
		'retry','','',?,60,?,?)`, tgChat, ns(at), ns(at.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PressTelegramButton("BBBBBBBBBBBBBBBBBBBBBB", "a", tgUser, tgChat, 60, at); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if n := countButtons(t, s, `decision_id = 'd2' AND revoked_at = 0`); n != 0 {
		t.Fatal("a gone decision's button stayed live")
	}
}

func TestTelegramButtonExpiry(t *testing.T) {
	s, at, bs := buttonsFixture(t)
	later := at.Add(2 * time.Hour) // past the third button's one-hour expiry
	if _, err := s.PressTelegramButton(bs[2].ID, "a", tgUser, tgChat, 50, later); !errors.Is(err, ErrButtonExpired) {
		t.Fatalf("expired press: %v", err)
	}
	if n := countButtons(t, s, `used_at != 0`); n != 0 {
		t.Fatal("an expired press used buttons")
	}
	msgs, err := s.ExpireTelegramButtons(later)
	if err != nil || !reflect.DeepEqual(msgs, []TelegramMessage{{tgChat, 50}}) {
		t.Fatalf("%v %v", msgs, err)
	}
	// Swept as expired, it still says expired, not revoked.
	if _, err := s.PressTelegramButton(bs[2].ID, "a", tgUser, tgChat, 50, later); !errors.Is(err, ErrButtonExpired) {
		t.Fatalf("swept press: %v", err)
	}
	if _, err := s.PressTelegramButton(bs[0].ID, "a", tgUser, tgChat, 50, later); err != nil {
		t.Fatalf("unexpired button: %v", err)
	}
	if msgs, err := s.ExpireTelegramButtons(later); err != nil || len(msgs) != 0 {
		t.Fatalf("second sweep %v %v", msgs, err)
	}
	// Thirty days after closing, rows are pruned.
	if _, err := s.ExpireTelegramButtons(at.Add(40 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := countButtons(t, s, `1 = 1`); n != 0 {
		t.Fatalf("%d rows kept past retention", n)
	}
}

func TestTelegramButtonRevocation(t *testing.T) {
	s, at, bs := buttonsFixture(t)
	more, err := s.CreateTelegramButtons([]TelegramButton{
		{DecisionID: "d1", Verb: "a", Keyboard: "main", Label: "Approve", ChatID: tgOther, CreatedAt: at},
		{DecisionID: "d2", Verb: "a", Keyboard: "main", Label: "Retry", ChatID: tgChat, CreatedAt: at},
		{DecisionID: "d2", Verb: "a", Keyboard: "main", Label: "Retry", ChatID: tgOther, CreatedAt: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range []int64{70, 60, 80} {
		if err := s.SetTelegramMessage([]string{more[i].ID}, m); err != nil {
			t.Fatal(err)
		}
	}

	msgs, err := s.RevokeTelegramButtonsOfDecision("d1", at)
	if err != nil || !reflect.DeepEqual(msgs, []TelegramMessage{{tgChat, 50}, {tgOther, 70}}) {
		t.Fatalf("by decision: %v %v", msgs, err)
	}
	if _, err := s.PressTelegramButton(bs[0].ID, "a", tgUser, tgChat, 50, at); !errors.Is(err, ErrButtonRevoked) {
		t.Fatalf("press of a revoked button: %v", err)
	}
	if msgs, err := s.RevokeTelegramButtonsOfDecision("d1", at); err != nil || len(msgs) != 0 {
		t.Fatalf("again: %v %v", msgs, err)
	}

	msgs, err = s.RevokeTelegramButtonsOfChat(tgOther, at)
	if err != nil || !reflect.DeepEqual(msgs, []TelegramMessage{{tgOther, 80}}) {
		t.Fatalf("by chat: %v %v", msgs, err)
	}
	if _, err := s.PressTelegramButton(more[1].ID, "a", tgUser, tgChat, 60, at); err != nil {
		t.Fatalf("the other chat's button: %v", err)
	}
	if err := s.ReleaseTelegramPress(more[1].ID); err != nil {
		t.Fatal(err)
	}
	msgs, err = s.RevokeAllTelegramButtons(at)
	if err != nil || !reflect.DeepEqual(msgs, []TelegramMessage{{tgChat, 60}}) {
		t.Fatalf("all: %v %v", msgs, err)
	}
	if n := countButtons(t, s, `revoked_at = 0`); n != 0 {
		t.Fatalf("%d live after revoking all", n)
	}
	// A used button is not revoked afterwards: it keeps saying "used".
	s2, at2, bs2 := buttonsFixture(t)
	if _, err := s2.PressTelegramButton(bs2[0].ID, "a", tgUser, tgChat, 50, at2); err != nil {
		t.Fatal(err)
	}
	if msgs, err := s2.RevokeAllTelegramButtons(at2); err != nil || len(msgs) != 0 {
		t.Fatalf("%v %v", msgs, err)
	}
	if _, err := s2.PressTelegramButton(bs2[1].ID, "a", tgUser, tgChat, 50, at2); !errors.Is(err, ErrButtonUsed) {
		t.Fatal(err)
	}
}

func TestTelegramSecondStepKeyboard(t *testing.T) {
	s, at, bs := buttonsFixture(t)
	steps, err := s.CreateTelegramButtons([]TelegramButton{
		{DecisionID: "d1", Verb: "a", Keyboard: "symptoms", Row: 0, Label: "Picture", Resolution: "something_wrong",
			Arg: "picture", ChatID: tgChat, MessageID: 50, CreatedAt: at},
		{DecisionID: "d1", Verb: "b", Keyboard: "symptoms", Row: 1, Label: "Back", ChatID: tgChat, MessageID: 50, CreatedAt: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].Arg != "picture" {
		t.Fatalf("%+v", steps[0])
	}
	main, err := s.TelegramKeyboard(tgChat, 50, "main", at)
	if err != nil || len(main) != 3 || main[0].ID != bs[0].ID || main[2].ID != bs[2].ID {
		t.Fatalf("main %+v %v", main, err)
	}
	if _, err := s.CheckTelegramButton(steps[1].ID, "b", tgUser, tgChat, 50, at); err != nil {
		t.Fatalf("back: %v", err)
	}
	if err := s.RevokeTelegramKeyboard(tgChat, 50, "symptoms", at); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckTelegramButton(steps[0].ID, "a", tgUser, tgChat, 50, at); !errors.Is(err, ErrButtonRevoked) {
		t.Fatalf("a symptom no longer shown: %v", err)
	}
	if main, err := s.TelegramKeyboard(tgChat, 50, "main", at); err != nil || len(main) != 3 {
		t.Fatalf("main after back %+v %v", main, err)
	}
	// An expired keyboard is not shown again.
	if main, err := s.TelegramKeyboard(tgChat, 50, "main", at.Add(2*time.Hour)); err != nil || len(main) != 2 {
		t.Fatalf("main later %+v %v", main, err)
	}
}

// The schema before the telegram buttons table.
const schemaBeforeTelegramButtons = 16

// An existing database gains the table and keeps its decisions.
func TestMigrationAddsTelegramButtons(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeTelegramButtons], "CREATE TABLE telegram_buttons") {
		t.Fatalf("migration %d is not the telegram buttons one", schemaBeforeTelegramButtons+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	if _, _, err := s.OpenDecision(DecisionRow{ID: "d1", Kind: "plan", PlanID: "p1"}); err != nil {
		t.Fatal(err)
	}
	// Back to the schema before the table: drop it and what later
	// migrations added.
	for _, q := range []string{`DROP TABLE telegram_buttons`, `ALTER TABLE analyses DROP COLUMN remux_refusal`,
		`ALTER TABLE analyses DROP COLUMN audio_refusal`, `ALTER TABLE analyses DROP COLUMN subtitle_refusal`,
		`ALTER TABLE analyses DROP COLUMN subtitle_track`, `DROP TABLE subtitle_picks`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`PRAGMA user_version = ` + strconv.Itoa(schemaBeforeTelegramButtons)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeTelegramButtons || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	if d, err := s.Decision("d1"); err != nil || d.State != DecisionOpen {
		t.Fatalf("%+v %v", d, err)
	}
	if err := s.AddTelegramChat(TelegramChat{ChatID: tgChat, UserID: tgUser}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTelegramButtons([]TelegramButton{{DecisionID: "d1", Verb: "a", ChatID: tgChat}}); err != nil {
		t.Fatal(err)
	}
}

// Buttons whose message could not be sent are revoked by id; the others of
// the decision stay live.
func TestTelegramButtonsRevokedByID(t *testing.T) {
	s, at, bs := buttonsFixture(t)
	if err := s.RevokeTelegramButtons(nil, at); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeTelegramButtons([]string{bs[0].ID, bs[1].ID}, at); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.CheckTelegramButton(bs[i].ID, "a", tgUser, tgChat, 50, at); !errors.Is(err, ErrButtonRevoked) {
			t.Fatalf("button %d: %v", i, err)
		}
	}
	if _, err := s.CheckTelegramButton(bs[2].ID, "a", tgUser, tgChat, 50, at); err != nil {
		t.Fatalf("the button not named: %v", err)
	}
}

// Every message that carried a decision's buttons is listed, whatever state
// its buttons are in, once each; one not sent yet is not.
func TestTelegramMessagesOfDecision(t *testing.T) {
	s, at, _ := buttonsFixture(t)
	more, err := s.CreateTelegramButtons([]TelegramButton{
		{DecisionID: "d1", Verb: "a", Keyboard: "main", Label: "Approve", Resolution: "approve", ChatID: tgOther, CreatedAt: at},
		{DecisionID: "d1", Verb: "a", Keyboard: "main", Label: "Approve", Resolution: "approve", ChatID: tgOther, CreatedAt: at},
		{DecisionID: "d2", Verb: "a", Keyboard: "main", Label: "Dismiss", Resolution: "dismiss", ChatID: tgOther, CreatedAt: at},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetTelegramMessage([]string{more[0].ID, more[2].ID}, 60); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PressTelegramButton(more[0].ID, "a", tgOther, tgOther, 60, at); err != nil {
		t.Fatal(err)
	}
	got, err := s.TelegramMessagesOfDecision("d1")
	if err != nil {
		t.Fatal(err)
	}
	want := []TelegramMessage{{ChatID: tgChat, MessageID: 50}, {ChatID: tgOther, MessageID: 60}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got, _ := s.TelegramMessagesOfDecision("none"); len(got) != 0 {
		t.Fatalf("an unknown decision: %+v", got)
	}
}
