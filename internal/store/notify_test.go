package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/notify"
)

func TestTelegramAllowlist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := s.AddTelegramChat(TelegramChat{ChatID: 7, UserID: 7, PairedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTelegramChat(TelegramChat{ChatID: 9, UserID: 9, PairedAt: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	defer s.Close()
	for _, c := range []struct {
		user, chat int64
		want       bool
	}{{7, 7, true}, {9, 9, true}, {7, 9, false}, {8, 8, false}} {
		got, err := s.TelegramChatAllowed(c.user, c.chat)
		if err != nil || got != c.want {
			t.Errorf("allowed(%d,%d) = %v %v", c.user, c.chat, got, err)
		}
	}
	list, err := s.TelegramChats()
	if err != nil || len(list) != 2 || list[0].ChatID != 7 || !list[0].PairedAt.Equal(t0) {
		t.Fatalf("%+v %v", list, err)
	}
	if ok, err := s.DeleteTelegramChat(7); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := s.DeleteTelegramChat(7); ok {
		t.Fatal("a second delete found the chat")
	}
	if got, _ := s.TelegramChatAllowed(7, 7); got {
		t.Fatal("a removed chat is still allowed")
	}
}

func TestNotificationStatusSurvivesAReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := s.SaveNotificationStatus("webhook", notify.Status{LastError: "webhook_send: http_502", LastErrorAt: t0}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	defer s.Close()
	m, err := s.NotificationStatuses()
	if err != nil || m["webhook"].LastError != "webhook_send: http_502" || !m["webhook"].LastErrorAt.Equal(t0) {
		t.Fatalf("%+v %v", m, err)
	}
}
