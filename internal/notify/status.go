package notify

import (
	"sync"
	"time"
)

// Status is the last known health of one channel, safe to show in the UI
// and API: errors are only "op: code". The last error is kept after a
// success; the channel is healthy when LastOK is after LastErrorAt.
type Status struct {
	LastOK      time.Time `json:"last_ok,omitzero"`
	LastError   string    `json:"last_error,omitempty"`
	LastErrorAt time.Time `json:"last_error_at,omitzero"`
	// WebhookSet: the Telegram bot has a Bot API webhook configured, so
	// polling cannot work. The owner removes it; this service never does.
	WebhookSet bool `json:"webhook_set,omitempty"`
	// Conflict: Telegram answered 409, another client is polling this bot.
	Conflict bool `json:"conflict,omitempty"`
	// RetryAt is when the channel tries again after a failure, if waiting.
	RetryAt time.Time `json:"retry_at,omitzero"`
}

// tracker holds a Status behind a lock.
type tracker struct {
	mu sync.Mutex
	s  Status
}

func (t *tracker) get() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.s
}

func (t *tracker) update(f func(*Status)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f(&t.s)
}

func (t *tracker) ok(now time.Time) {
	t.update(func(s *Status) {
		s.LastOK, s.Conflict, s.RetryAt = now, false, time.Time{}
	})
}

// fail records err as a safe string; non-*Error errors become fallback.
func (t *tracker) fail(now time.Time, err error, fallback string) {
	t.update(func(s *Status) {
		s.LastError, s.LastErrorAt = SafeString(err, fallback), now
	})
}
