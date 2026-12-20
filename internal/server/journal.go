package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// JournalReader reads the placement journal (*store.Store in production).
type JournalReader interface {
	Jobs(limit int, state swap.State) ([]swap.Record, error)
}

const (
	journalDefaultLimit = 50
	journalMaxLimit     = 500
)

// listJournal shows the placement journal read-only: every library change
// the service planned or made, newest change first, undos included. An undo
// is started per fix (POST /fixes/{id}/undo), never from the journal.
func (s *Server) listJournal(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Journal == nil {
		writeErr(w, 503, "journal_unavailable", "this server runs without a placement journal")
		return
	}
	q := r.URL.Query()
	limit := journalDefaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > journalMaxLimit {
			writeErr(w, 400, "bad_request", "limit must be a whole number from 1 to "+strconv.Itoa(journalMaxLimit))
			return
		}
		limit = n
	}
	state := swap.State(q.Get("state"))
	switch state {
	case "", swap.StatePlanned, swap.StateExchanged, swap.StateUnlinking, swap.StateDone, swap.StateConflict, swap.StateRefused:
	default:
		writeErr(w, 400, "bad_request", "state must be one of planned, exchanged, unlinking, done, conflict, refused")
		return
	}
	recs, err := s.cfg.Journal.Jobs(limit, state)
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"records": s.journalView(recs)})
}

// journalEntry is a journal record as GET /journal shows it: the record as
// stored, and whether the file it places or takes is an SRT subtitle file
// beside a film rather than a copy, so that a client words it without a
// second request. PoolPath and Disk are set for a job on the disk of a mergerfs
// pool, whose own names are that disk's: the same library name as the pool has
// it, and the disk's top folder.
type journalEntry struct {
	swap.Record
	SubtitleFile bool   `json:"subtitle_file,omitempty"`
	PoolPath     string `json:"pool_path,omitempty"`
	Disk         string `json:"disk,omitempty"`
}

// journalView tells each record's subtitle file from a copy: by the fix the
// job belongs to (an undo or a purge by the job it acts on) when the fix
// store answers, else by the record itself, whose library name of a
// publication or of its undo ends in .srt only for a subtitle file.
func (s *Server) journalView(recs []swap.Record) []journalEntry {
	sidecar := map[string]bool{}
	if s.cfg.Fixes != nil {
		if fixes, err := s.cfg.Fixes.Records(); err == nil {
			for _, f := range fixes {
				sidecar[f.ID] = f.Remedy == fixqueue.RemedySRTSidecar
			}
		} else {
			s.logf("journal: the fix records could not be read, so a subtitle file is told by its name: %v", err)
		}
	}
	out := make([]journalEntry, 0, len(recs))
	for _, r := range recs {
		job := r.JobID
		if r.Undoes != "" {
			job = r.Undoes
		} else if r.Purges != "" {
			job = r.Purges
		}
		sub, known := false, false
		if i := strings.LastIndexByte(job, '-'); i > 0 {
			sub, known = sidecar[job[:i]]
		}
		if !known && (r.Op == swap.OpKeepBoth || r.Op == swap.OpUndoKeepBoth) {
			sub = strings.HasSuffix(strings.ToLower(r.Path), ".srt")
		}
		e := journalEntry{Record: r, SubtitleFile: sub}
		if r.Member != nil {
			e.PoolPath, e.Disk = swap.PoolName(r, r.Path), r.Member.Branch
		}
		out = append(out, e)
	}
	return out
}
