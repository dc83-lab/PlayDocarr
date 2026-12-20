// Package lane keeps disk-heavy work to one file at a time across workers
// (spec §2.10): file analysis and conversion each take the lane before they
// start a file and give it back when the file is finished.
package lane

import "sync"

// Lane is held by at most one worker. A worker that may only use the disk in
// a short window (conversion, bound to the night window) asks with priority:
// while it waits, nobody else may take the lane, so a long analysis queue
// cannot use up the window. A nil *Lane is always free.
type Lane struct {
	mu     sync.Mutex
	holder string
	wanted string // a priority worker waiting for the lane
}

// TryAcquire takes the lane for who when it is free and no other worker
// waits for it with priority. With priority, a refused worker is remembered
// as waiting until it acquires the lane or calls Unwant.
func (l *Lane) TryAcquire(who string, priority bool) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder == "" && (l.wanted == "" || l.wanted == who) {
		l.holder = who
		if l.wanted == who {
			l.wanted = ""
		}
		return true
	}
	if priority && l.wanted == "" && l.holder != who {
		l.wanted = who
	}
	return false
}

// Release gives the lane back if who holds it.
func (l *Lane) Release(who string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder == who {
		l.holder = ""
	}
}

// Unwant withdraws who's priority wait (its window closed, its queue emptied).
func (l *Lane) Unwant(who string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.wanted == who {
		l.wanted = ""
	}
}

// Holder is who holds the lane now ("" when free).
func (l *Lane) Holder() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holder
}
