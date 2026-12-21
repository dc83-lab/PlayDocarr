package server

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Sign-in rate limit: a page that anyone on the network can reach must not
// let them try tokens or setup codes as fast as they can send them. Failed
// sign-ins (POST /session) and wrong bearer tokens on any route (/api/ and
// /mcp, counted in identify) share one count per client address. After
// signInMaxFails of them within signInWindow, every sign-in and every bearer
// from that address is refused with 429 — the right token too, before it is
// compared — until the oldest of those failures has aged out. A successful
// owner sign-in clears the address; a read-token sign-in and a valid bearer do
// not (a guesser holding one lesser token must not reset its count). The counts live in memory: a restart
// forgets them. A 429 from the limit is audited on any route and any method,
// at most once per address per signInWindow (auditDue).
//
// The address is the TCP peer's, never a forwarded-for header a client can
// write itself. Behind a reverse proxy every browser shares the proxy's
// address, so a stranger's guesses can lock the owner out for up to
// signInWindow; that is the price of not trusting a header.
const (
	signInMaxFails = 10
	signInWindow   = 10 * time.Minute
	// signInAddrCap bounds the memory: past it, addresses with no failure
	// left in the window are dropped, then the one seen longest ago.
	signInAddrCap = 4096
)

type signInLimit struct {
	mu    sync.Mutex
	fails map[string][]time.Time // per address, oldest first, at most signInMaxFails
	// audited is, per address, when a lock-out refusal (429) was last written
	// to the audit journal: one row per address per signInWindow, so a locked
	// address hammering any route leaves a trace without flooding the journal.
	audited map[string]time.Time
}

// clientAddr is the host part of the request's peer address.
func clientAddr(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

// recent is addr's failures still inside the window at now. Caller holds mu.
func (l *signInLimit) recent(addr string, now time.Time) []time.Time {
	f := l.fails[addr]
	i := 0
	for i < len(f) && !f[i].After(now.Add(-signInWindow)) {
		i++
	}
	f = f[i:]
	if len(f) == 0 {
		delete(l.fails, addr)
	} else {
		l.fails[addr] = f
	}
	return f
}

// blocked says whether addr has used up its failures, and how long until the
// oldest of them leaves the window.
func (l *signInLimit) blocked(addr string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.recent(addr, now)
	if len(f) < signInMaxFails {
		return false, 0
	}
	return true, f[0].Add(signInWindow).Sub(now)
}

// reserve counts one password attempt from addr before it is checked, under
// the same lock as the check: a password check is slow (PBKDF2), so checking
// first and recording after would let parallel guesses all pass the limit. A
// right password then clears the address (succeeded). over is true, and nothing
// is counted, when addr has used up its failures.
func (l *signInLimit) reserve(addr string, now time.Time) (over bool, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.recent(addr, now)
	if len(f) >= signInMaxFails {
		return true, f[0].Add(signInWindow).Sub(now)
	}
	if l.fails == nil {
		l.fails = map[string][]time.Time{}
	}
	l.fails[addr] = append(f, now)
	if len(l.fails) > signInAddrCap {
		l.shrink(now)
	}
	return false, 0
}

// failed records one failed sign-in from addr.
func (l *signInLimit) failed(addr string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fails == nil {
		l.fails = map[string][]time.Time{}
	}
	f := append(l.recent(addr, now), now)
	if len(f) > signInMaxFails {
		f = f[len(f)-signInMaxFails:]
	}
	l.fails[addr] = f
	if len(l.fails) > signInAddrCap {
		l.shrink(now)
	}
}

// shrink drops addresses with nothing left in the window, then, while still
// over the cap, the address whose latest failure is oldest. Caller holds mu.
func (l *signInLimit) shrink(now time.Time) {
	for a := range l.fails {
		l.recent(a, now)
	}
	for len(l.fails) > signInAddrCap {
		var oldest string
		var at time.Time
		for a, f := range l.fails {
			if last := f[len(f)-1]; oldest == "" || last.Before(at) {
				oldest, at = a, last
			}
		}
		delete(l.fails, oldest)
	}
}

// succeeded clears addr: its failures, and its last audited lock-out, so a
// new lock-out later is audited again.
func (l *signInLimit) succeeded(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, addr)
	delete(l.audited, addr)
}

// auditDue says whether a lock-out refusal for addr at now is to be written
// to the audit journal, and if so remembers that it was: true for the first
// one, then not again until signInWindow has passed since the last audited one.
func (l *signInLimit) auditDue(addr string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if at, ok := l.audited[addr]; ok && now.Sub(at) < signInWindow {
		return false
	}
	if l.audited == nil {
		l.audited = map[string]time.Time{}
	}
	l.audited[addr] = now
	if len(l.audited) > signInAddrCap {
		for a, at := range l.audited {
			if now.Sub(at) >= signInWindow {
				delete(l.audited, a)
			}
		}
		for len(l.audited) > signInAddrCap {
			var oldest string
			var at time.Time
			for a, t := range l.audited {
				if oldest == "" || t.Before(at) {
					oldest, at = a, t
				}
			}
			delete(l.audited, oldest)
		}
	}
	return true
}

// waitWords is d for a person: "1 minute", "7 minutes", "40 seconds".
func waitWords(d time.Duration) string {
	n, unit := retryAfterSeconds(d), "second"
	if n >= 60 {
		n, unit = int((d+time.Minute-1)/time.Minute), "minute"
	}
	if n != 1 {
		unit += "s"
	}
	return strconv.Itoa(n) + " " + unit
}

// retryAfterSeconds rounds d up to whole seconds, at least 1.
func retryAfterSeconds(d time.Duration) int {
	s := int((d + time.Second - 1) / time.Second)
	if s < 1 {
		s = 1
	}
	return s
}
