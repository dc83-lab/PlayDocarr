// Package seeding answers one question for a library file: is it still
// seeding? It follows docs/decisions/2026-12-09-seeding-signal-from-arr-history.md
// exactly, signal by signal:
//
//  1. The Radarr or Sonarr import record of this file names a download id, and
//     qBittorrent knows that torrent: its state decides (seeding, not seeding,
//     or, still downloading, a hold). A download id qBittorrent does not know
//     is a torrent removed from it: not seeding.
//  2. No import record (a manual import, pruned history, a file no *arr
//     manages): a qBittorrent torrent holding a file of the same name and
//     size can only hold ("may still be seeding"), never release.
//  3. Otherwise the link count, as without connectors: another link holds,
//     one link is not seeding (not known while qBittorrent cannot be read), an
//     unknown count is not known.
//
// Any signal that says seeding holds. A connector that fails is "not known":
// the next signal answers and the failure is reported in Answer.Notes, never
// read as "not seeding". The package only reads: it never acts on a torrent
// or an *arr item.
package seeding

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/qbit"
)

// The answers and sources, as placement names them.
const (
	Seeding    = placement.SeedingYes
	NotSeeding = placement.SeedingNo
	NotKnown   = placement.SeedingUnknown

	SourceQBittorrent     = placement.SourceQBittorrent
	SourceQBittorrentHint = placement.SourceQBittorrentHint
	SourceLinks           = placement.SourceLinks
)

// Answer is what the check found for one file.
type Answer struct {
	State string `json:"state"` // seeding, not_seeding or not_known
	// Source is the signal that gave the answer: qbittorrent,
	// qbittorrent_hint or links; empty when nothing could tell.
	Source string `json:"source,omitempty"`
	// Reason says it for a person: "qBittorrent: still seeding as <name>",
	// "another link to this file exists", ...
	Reason string `json:"reason,omitempty"`
	// Torrent is the name of the torrent qBittorrent answered about.
	Torrent string `json:"torrent,omitempty"`
	// Notes are the connectors that could not answer and were passed over:
	// "qBittorrent could not be read: unreachable".
	Notes []string `json:"notes,omitempty"`
}

// Fact is the answer as the placement decisions read it.
func (a Answer) Fact() placement.Seeding {
	return placement.Seeding{State: a.State, Source: a.Source, Reason: a.Reason}
}

// Holds says whether the answer keeps the original where it is: seeding.
func (a Answer) Holds() bool { return a.State == Seeding }

// Imports is the Radarr and Sonarr side: which item manages a file and the
// download ids of the imports that put it there. *arr.Index is one; a nil
// *arr.Index knows nothing.
type Imports interface {
	Lookup(local string) (arr.Entry, bool)
	ImportDownloadIDs(ctx context.Context, local string) ([]string, error)
}

// Torrents is the qBittorrent side, read only. *qbit.Client is one.
type Torrents interface {
	Torrents(ctx context.Context, hashes ...string) ([]qbit.Torrent, error)
	AllTorrents(ctx context.Context) ([]qbit.Torrent, error)
	Files(ctx context.Context, hash string) ([]qbit.File, error)
}

// File is the library file asked about: its local path, its size in bytes
// and its link count (0 = not known).
type File struct {
	Path  string
	Size  int64
	Links int
}

// Checker answers the question. With neither side set it is the link rule
// alone, exactly as without connectors.
type Checker struct {
	// Imports nil: no Radarr or Sonarr connected (or not read yet).
	Imports Imports
	// Torrents nil: no qBittorrent connected, or its "hold while seeding"
	// switch is off.
	Torrents Torrents
	// Hints, when set, keeps qBittorrent's torrent list and their files
	// between checks for a short while, so that a listing of many files does
	// not read every torrent for each one. nil reads them for each check.
	Hints *HintCache
	// OnQBit is told how each qBittorrent read went (err nil = it answered),
	// for the connection's last check. nil tells no one.
	OnQBit func(err error)
}

// Check answers for one file. It never fails: a connector error falls to the
// next signal and is named in Notes.
func (c Checker) Check(ctx context.Context, f File) Answer {
	var notes []string
	answered := func(a Answer) Answer { a.Notes = notes; return a }
	if c.Torrents == nil {
		return byLinks(f.Links) // signals 1 and 2 both need qBittorrent
	}
	ids, note := c.importIDs(ctx, f.Path)
	if note != "" {
		notes = append(notes, note)
	}
	qbitDown := false
	if len(ids) > 0 {
		// The first id is the import of the file there now; any other is an
		// earlier file at the same path, since replaced.
		a, note, ok := c.byImport(ctx, ids[0])
		if ok {
			return answered(a)
		}
		if note != "" {
			notes = append(notes, note)
			qbitDown = a.State == "" && strings.HasPrefix(note, qbitDownNote)
		}
	}
	// No import record, or one qBittorrent could not tell about: the
	// same-name hint may hold, never release. A qBittorrent that just failed
	// is not asked again.
	if !qbitDown {
		a, note, ok := c.byHint(ctx, f)
		if note != "" {
			notes = append(notes, note)
		}
		if ok {
			return answered(a)
		}
	}
	return linksAfter(f.Links, notes)
}

// importIDs reads the download ids of the imports of this file, newest first;
// a history that could not be read answers a note and no ids.
func (c Checker) importIDs(ctx context.Context, path string) ([]string, string) {
	if c.Imports == nil {
		return nil, ""
	}
	e, ok := c.Imports.Lookup(path)
	if !ok {
		return nil, ""
	}
	ids, err := c.Imports.ImportDownloadIDs(ctx, path)
	if err != nil {
		return nil, arr.Name(e.Kind) + " history could not be read: " + arr.Failure(err)
	}
	return ids, ""
}

// byImport is signal 1: the torrent the newest import of this file came
// from. ok false = qBittorrent could not tell (not a torrent hash, a read
// failure, a state that says neither); the next signal answers.
func (c Checker) byImport(ctx context.Context, downloadID string) (Answer, string, bool) {
	if !isHash(downloadID) {
		return Answer{}, "", false // another download client's id: qBittorrent cannot tell
	}
	ts, err := c.Torrents.Torrents(ctx, downloadID)
	c.told(err)
	if err != nil {
		return Answer{}, qbitNote(err), false
	}
	if len(ts) == 0 {
		return Answer{State: NotSeeding, Source: SourceQBittorrent,
			Reason: "qBittorrent: the torrent this file was imported from is no longer there"}, "", true
	}
	t := ts[0]
	switch t.Seeding() {
	case qbit.Seeding:
		return Answer{State: Seeding, Source: SourceQBittorrent, Torrent: t.Name,
			Reason: "qBittorrent: still seeding as " + t.Name}, "", true
	case qbit.NotComplete:
		return Answer{State: Seeding, Source: SourceQBittorrent, Torrent: t.Name,
			Reason: "qBittorrent: " + t.Name + " has not finished downloading"}, "", true
	case qbit.NotSeeding:
		return Answer{State: NotSeeding, Source: SourceQBittorrent, Torrent: t.Name,
			Reason: "qBittorrent: " + t.Name + " is stopped, no longer seeding"}, "", true
	}
	return Answer{}, fmt.Sprintf("qBittorrent could not tell: %s is in state %q", t.Name, t.State), false
}

// byHint is signal 2: a torrent holding a file of the same name and size.
// It only ever answers seeding; ok false = no such torrent seeds.
func (c Checker) byHint(ctx context.Context, f File) (Answer, string, bool) {
	name := filepath.Base(f.Path)
	if f.Path == "" || f.Size <= 0 {
		return Answer{}, "", false
	}
	var ts []qbit.Torrent
	var err error
	if c.Hints != nil {
		ts, err = c.Hints.withFile(ctx, c.Torrents, name, f.Size)
	} else {
		ts, err = withFile(ctx, c.Torrents, nil, name, f.Size)
	}
	c.told(err)
	if err != nil {
		return Answer{}, qbitNote(err), false
	}
	for _, t := range ts {
		if s := t.Seeding(); s == qbit.Seeding || s == qbit.NotComplete {
			return Answer{State: Seeding, Source: SourceQBittorrentHint, Torrent: t.Name,
				Reason: "may still be seeding: qBittorrent has a file of the same name and size in " + t.Name}, "", true
		}
	}
	return Answer{}, "", false
}

// WithLinks completes an answer checked before the link count was read (a
// Check with Links 0, made outside a lock): an answer from qBittorrent stands;
// anything else is decided again by this link count, keeping the notes.
func WithLinks(a Answer, links int) Answer {
	if a.Source == SourceQBittorrent || a.Source == SourceQBittorrentHint {
		return a
	}
	return linksAfter(links, a.Notes)
}

// Decide completes pre as WithLinks does and says what the placement rules read
// (placement.Seeding.Quiet): with no connector asked (the zero Answer) that is
// the zero Seeding, and the link count alone decides.
func Decide(pre Answer, links int) (Answer, placement.Seeding) {
	a := WithLinks(pre, links)
	if pre.State == "" {
		return a, placement.Seeding{}
	}
	return a, a.Fact()
}

// LinksOnly is the answer without connectors: the link count alone.
func LinksOnly(links int) Answer { return byLinks(links) }

// Unread is the answer while qBittorrent, whose word is needed, cannot give it.
func Unread(why string) Answer {
	n := qbitDownNote + why
	return Answer{State: NotKnown, Reason: n, Notes: []string{n}}
}

// linksAfter is signal 3 after the connectors in notes did not answer. One link
// says nothing about a torrent that seeds from this very file, so while
// qBittorrent cannot be read it is not known, never "not seeding".
func linksAfter(links int, notes []string) Answer {
	a := byLinks(links)
	if a.State == NotSeeding {
		for _, n := range notes {
			if strings.HasPrefix(n, qbitDownNote) {
				a = Answer{State: NotKnown, Reason: n}
				break
			}
		}
	}
	a.Notes = notes
	return a
}

// byLinks is signal 3, the rule without connectors.
func byLinks(links int) Answer {
	switch {
	case links <= 0:
		return Answer{State: NotKnown, Reason: "the link count is unknown"}
	case links > 1:
		return Answer{State: Seeding, Source: SourceLinks, Reason: "another link to this file exists"}
	}
	return Answer{State: NotSeeding, Source: SourceLinks, Reason: "no other link to this file exists"}
}

func (c Checker) told(err error) {
	if c.OnQBit != nil {
		c.OnQBit(err)
	}
}

const qbitDownNote = "qBittorrent could not be read: "

func qbitNote(err error) string {
	return qbitDownNote + qbit.Failure(err)
}

// isHash: a torrent info hash in hex (v1 SHA-1 or v2 SHA-256). An *arr
// writes another download client's job id (Usenet) in the same field.
func isHash(id string) bool {
	id = strings.TrimSpace(id)
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		switch c := id[i]; {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// HintCacheTTL is how long a HintCache keeps qBittorrent's torrent list.
const HintCacheTTL = time.Minute

// HintCache keeps qBittorrent's torrent list for HintCacheTTL, and the files
// of each torrent as long as the torrent is in the list (a torrent's files do
// not change). Safe for concurrent use. Reset it when the connection changes.
type HintCache struct {
	Now func() time.Time // nil = time.Now

	mu    sync.Mutex
	at    time.Time
	list  []qbit.Torrent
	files map[string][]qbit.File
}

// Reset forgets everything read.
func (h *HintCache) Reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.at, h.list, h.files = time.Time{}, nil, nil
}

func (h *HintCache) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *HintCache) withFile(ctx context.Context, t Torrents, name string, size int64) ([]qbit.Torrent, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.list == nil || h.now().Sub(h.at) >= HintCacheTTL {
		all, err := t.AllTorrents(ctx)
		if err != nil {
			return nil, err
		}
		keep := map[string][]qbit.File{}
		for _, x := range all {
			if fs, ok := h.files[strings.ToLower(x.Hash)]; ok {
				keep[strings.ToLower(x.Hash)] = fs
			}
		}
		h.list, h.files, h.at = all, keep, h.now()
		if h.list == nil {
			h.list = []qbit.Torrent{}
		}
	}
	return withFile(ctx, t, h, name, size)
}

// withFile finds the torrents of the list (read now when h is nil) holding a
// file named name of size bytes. h, when set, is locked by the caller.
func withFile(ctx context.Context, t Torrents, h *HintCache, name string, size int64) ([]qbit.Torrent, error) {
	var all []qbit.Torrent
	if h != nil {
		all = h.list
	} else {
		var err error
		if all, err = t.AllTorrents(ctx); err != nil {
			return nil, err
		}
	}
	var out []qbit.Torrent
	for _, x := range all {
		if x.Size < size {
			continue
		}
		key := strings.ToLower(x.Hash)
		fs, ok := []qbit.File(nil), false
		if h != nil {
			fs, ok = h.files[key]
		}
		if !ok {
			var err error
			fs, err = t.Files(ctx, x.Hash)
			if errors.Is(err, qbit.ErrNoSuchTorrent) {
				continue // removed between the two reads
			}
			if err != nil {
				return nil, err
			}
			if h != nil {
				h.files[key] = fs
			}
		}
		for _, f := range fs {
			if f.Size == size && baseName(f.Name) == name {
				out = append(out, x)
				break
			}
		}
	}
	return out, nil
}

// baseName is the last element of a path inside a torrent; qBittorrent
// writes "/", a Windows host may write "\".
func baseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}
