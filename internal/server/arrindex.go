package server

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// The Radarr and Sonarr library index: which library file each connected
// *arr manages. Every library read (a report) starts a read of each instance
// in the background — unless one is still running — and waits for them at
// most a few seconds (arrReportWait); a report never waits on a slow *arr.
// Each instance keeps its last good list until a newer read succeeds, so a
// large Sonarr still being read, or one that did not answer, leaves the rest
// of the index and its own last list in use. The report says once, per
// instance, that it is still being read or could not be read. The seeding
// check and the rescan after a fix read the index, and read an instance that has
// no list yet themselves (after a restart, no library read may come for a day). A connection that is
// edited or removed drops its list at once (forgetArr).

// arrReadTimeout bounds one instance's read in the background: a large
// Sonarr is one call per series, a few at a time, each bounded by the
// client's own timeout.
const arrReadTimeout = 30 * time.Minute

// arrReportWait is how long a library read waits for the *arr reads it
// started before it goes on with the last good lists.
const arrReportWait = 5 * time.Second

// CodeBadPathMap: a stored path map that no longer parses (the document was
// edited by hand); the instance is left out of the index.
const CodeBadPathMap = "bad_path_map"

// CodeStillReading: the instance's read had not ended when the report was
// made; the index holds its last good list, if any.
const CodeStillReading = "still_reading"

// ConnectionNote is a connection a report could not use, said once in the
// report.
type ConnectionNote struct {
	Connection string `json:"connection"` // the instance's id
	Kind       string `json:"kind"`       // radarr or sonarr
	Code       string `json:"code"`       // unreachable, key_refused, not_this_kind, bad_path_map, still_reading
	Message    string `json:"message"`    // "Radarr could not be read: unreachable"
}

// arrIndexHolder keeps the index and what it is made of.
type arrIndexHolder struct {
	mu    sync.Mutex
	ix    *arr.Index
	order []string            // the connected instances' ids, in the connections' order
	parts map[string]arrPart  // the last good list of each instance
	reads map[string]*arrRead // the read running, or the last one that ended, of each instance
	// wait overrides arrReportWait (tests).
	wait time.Duration
}

// arrPart is an instance's last good list and the settings it was read with.
type arrPart struct {
	fp   string
	part arr.Part
}

// arrRead is one background read of an instance.
type arrRead struct {
	fp   string
	done chan struct{} // closed when the read ends
	// cancel stops the read; forgetArr calls it when the instance's
	// settings changed or it was removed, so a dropped read sends nothing more.
	cancel context.CancelFunc
	fail   *arr.ReadFailure // set before done is closed; nil = the read worked
	at     time.Time        // when it was started
}

func (r *arrRead) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// arrFingerprint is what a list depends on: another address, key, kind or
// path map makes the instance another one.
func arrFingerprint(a ArrConnection) string {
	return a.Kind + "\x00" + a.URL + "\x00" + a.APIKey + "\x00" + a.PathMap
}

// rebuild makes the index from the parts, in the connections' order. The
// caller holds mu. No part = no index (nil).
func (h *arrIndexHolder) rebuild() {
	var parts []arr.Part
	var built time.Time
	for _, id := range h.order {
		p, ok := h.parts[id]
		if !ok {
			continue
		}
		if built.IsZero() || p.part.Read.Before(built) {
			built = p.part.Read // the index is as old as its oldest list
		}
		parts = append(parts, p.part)
	}
	h.ix = nil
	if len(parts) > 0 {
		h.ix = arr.Assemble(built, parts)
	}
}

// ArrIndex is the index of the instances read so far: nil before the first
// read ends, or when no Radarr or Sonarr is connected.
func (s *Server) ArrIndex() *arr.Index {
	s.arrIndex.mu.Lock()
	defer s.arrIndex.mu.Unlock()
	return s.arrIndex.ix
}

// arrPathMap is the path map in force for a connection: the one its last read
// checked on files, else the one saved with it.
func (s *Server) arrPathMap(a ArrConnection) (libpath.PathMap, error) {
	s.arrIndex.mu.Lock()
	p, ok := s.arrIndex.parts[a.ID]
	s.arrIndex.mu.Unlock()
	if ok && p.fp == arrFingerprint(a) {
		return p.part.Instance.PathMap, nil
	}
	return a.ArrPathMap()
}

// arrPaths says how the last read matched a connection's folders; nil before one.
func (s *Server) arrPaths(a ArrConnection) *arr.Paths {
	s.arrIndex.mu.Lock()
	defer s.arrIndex.mu.Unlock()
	if p, ok := s.arrIndex.parts[a.ID]; ok && p.fp == arrFingerprint(a) {
		paths := p.part.Paths
		return &paths
	}
	return nil
}

// forgetArr keeps the index to the connections in conns: the list (and its
// client) and any running read of an instance that was removed, or whose
// address, key, kind or path map changed, are dropped at once. A read
// dropped while running stores nothing when it ends.
func (s *Server) forgetArr(conns []ArrConnection) {
	h := &s.arrIndex
	h.mu.Lock()
	defer h.mu.Unlock()
	fps := make(map[string]string, len(conns))
	h.order = h.order[:0]
	for _, a := range conns {
		fps[a.ID] = arrFingerprint(a)
		h.order = append(h.order, a.ID)
	}
	for id, p := range h.parts {
		if fp, ok := fps[id]; !ok || fp != p.fp {
			delete(h.parts, id)
		}
	}
	for id, r := range h.reads {
		if fp, ok := fps[id]; !ok || fp != r.fp {
			if r.cancel != nil {
				r.cancel()
			}
			delete(h.reads, id)
		}
	}
	h.rebuild()
}

// readArr starts a read of every connected *arr whose last read has ended,
// waits for them at most arrReportWait, and answers the notes a report
// shows: a bad path map, a read that failed, a read still running. With no
// *arr connected it does nothing and answers nil, so a report is exactly as
// without connectors.
func (s *Server) readArr(ctx context.Context) []ConnectionNote { return s.readArrWaiting(ctx, 0) }

// readArrWaiting is readArr with its own wait (0 = arrReportWait): the rescan
// after a fix runs off the fix's path and may wait for a first read.
func (s *Server) readArrWaiting(ctx context.Context, wait time.Duration) []ConnectionNote {
	return s.readArrPicked(ctx, wait, nil)
}

// arrRetryAfter is how long after a failed read readUnreadArr tries that
// instance again: a count over many films must not ask a down *arr for each.
const arrRetryAfter = time.Minute

// readUnreadArr reads the instances that have no list yet, for a question that
// comes before any library read: a restart forgets the lists, and an *arr may
// start later than this service. It waits (arrReportWait at most) only for a
// read it starts itself; one already running is left to end, and the lists
// that are there are not read again.
func (s *Server) readUnreadArr(ctx context.Context, conns []ArrConnection) {
	due := s.unreadArr(conns)
	h := &s.arrIndex
	h.mu.Lock()
	for _, a := range conns {
		if r := h.reads[a.ID]; r != nil && r.fp == arrFingerprint(a) && (!r.ended() || s.now().Sub(r.at) < arrRetryAfter) {
			delete(due, a.ID)
		}
	}
	h.mu.Unlock()
	if len(due) > 0 {
		s.readArrPicked(ctx, 0, due)
	}
}

// unreadArr is the instances that have no list with their present settings,
// without those whose path map does not parse: a library read reports these.
func (s *Server) unreadArr(conns []ArrConnection) map[string]bool {
	h := &s.arrIndex
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]bool{}
	for _, a := range conns {
		if p, ok := h.parts[a.ID]; ok && p.fp == arrFingerprint(a) {
			continue
		}
		if _, err := a.ArrPathMap(); err == nil {
			out[a.ID] = true
		}
	}
	return out
}

// readArrPicked is readArrWaiting for the instances in only; nil = all.
func (s *Server) readArrPicked(ctx context.Context, wait time.Duration, only map[string]bool) []ConnectionNote {
	conns, err := s.Connections()
	if err != nil {
		s.logf("connections: %v", err)
	}
	s.forgetArr(conns.Arr)
	if len(conns.Arr) == 0 {
		return nil
	}
	var notes []ConnectionNote
	type want struct {
		in   arr.Instance
		read *arrRead
	}
	var wants []want
	h := &s.arrIndex
	for _, a := range conns.Arr {
		if only != nil && !only[a.ID] {
			continue
		}
		pm, err := a.ArrPathMap()
		if err != nil {
			f := arr.ReadFailure{Instance: a.ID, Kind: a.Kind, Name: a.Name, Code: CodeBadPathMap}
			s.logf("%s %q: path map: %v", arr.Name(a.Kind), a.Name, err)
			s.RecordConnectionCheck(a.ID, err, f.Code)
			notes = append(notes, ConnectionNote{Connection: a.ID, Kind: a.Kind, Code: f.Code, Message: f.Message()})
			continue
		}
		in := arr.Instance{ID: a.ID, Kind: a.Kind, Name: a.Name, Client: arr.New(a.URL, a.APIKey, s.arrHTTP), PathMap: pm, Roots: s.libraryRoots()}
		h.mu.Lock()
		if h.reads == nil {
			h.reads, h.parts = map[string]*arrRead{}, map[string]arrPart{}
		}
		r := h.reads[a.ID]
		if r == nil || r.ended() {
			rctx, cancel := context.WithTimeout(context.Background(), arrReadTimeout)
			r = &arrRead{fp: arrFingerprint(a), done: make(chan struct{}), cancel: cancel, at: s.now()}
			h.reads[a.ID] = r
			go s.readArrInstance(rctx, in, r)
		}
		h.mu.Unlock()
		wants = append(wants, want{in, r})
	}
	if wait <= 0 {
		wait = h.wait
	}
	if wait <= 0 {
		wait = arrReportWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
waiting:
	for _, w := range wants {
		select {
		case <-w.read.done:
		case <-timer.C:
			break waiting
		case <-ctx.Done():
			break waiting
		}
	}
	for _, w := range wants {
		h.mu.Lock()
		_, kept := h.parts[w.in.ID]
		h.mu.Unlock()
		in := w.in
		if !w.read.ended() {
			msg := arrWho(in.Kind, in.Name) + " is still being read; "
			if kept {
				msg += "its last list is used"
			} else {
				msg += "the files it manages are not known yet"
			}
			notes = append(notes, ConnectionNote{Connection: in.ID, Kind: in.Kind, Code: CodeStillReading, Message: msg})
			continue
		}
		if f := w.read.fail; f != nil {
			msg := f.Message()
			if kept {
				msg += "; its last list is used"
			}
			notes = append(notes, ConnectionNote{Connection: f.Instance, Kind: f.Kind, Code: f.Code, Message: msg})
		}
	}
	return notes
}

// readArrInstance is one background read. Its list replaces the instance's
// last one when it worked and the read was not dropped meanwhile.
func (s *Server) readArrInstance(ctx context.Context, in arr.Instance, r *arrRead) {
	defer close(r.done)
	part, err := arr.ReadInstance(ctx, in, s.now())
	r.cancel()
	h := &s.arrIndex
	h.mu.Lock()
	current := h.reads[in.ID] == r
	if err != nil {
		r.fail = &arr.ReadFailure{Instance: in.ID, Kind: in.Kind, Name: in.Name, Code: arr.Failure(err), Err: err}
	} else if current {
		h.parts[in.ID] = arrPart{fp: r.fp, part: part}
		h.rebuild()
	}
	h.mu.Unlock()
	if !current {
		return
	}
	if err != nil {
		s.logf("%s %q could not be read: %v", arr.Name(in.Kind), in.Name, err)
	}
	s.RecordConnectionCheck(in.ID, err, arr.Failure(err))
}

// arrWho names an instance: "Radarr", or "Radarr (Radarr 4K)" when the owner
// gave it its own name.
func arrWho(kind, name string) string {
	who := arr.Name(kind)
	if n := strings.TrimSpace(name); n != "" && !strings.EqualFold(n, who) {
		who += " (" + n + ")"
	}
	return who
}
