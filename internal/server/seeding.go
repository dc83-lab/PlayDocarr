package server

import (
	"context"
	"net/http"
	"slices"
	"sync"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/qbit"
	"github.com/dc83-lab/playdocarr/internal/seeding"
)

// The seeding question for the fix worker
// (docs/decisions/2026-12-09-seeding-signal-from-arr-history.md): the Radarr
// and Sonarr index (an instance with no list yet is read here), and the connected qBittorrent
// with "hold while seeding" on. Without that qBittorrent nothing is asked and
// the link count decides, exactly as without connectors.

// seedingState keeps one qBittorrent client (its login cookie) and the hint
// cache while the connection stays the same.
type seedingState struct {
	mu     sync.Mutex
	cfg    qbit.Config
	client *qbit.Client
	hints  *seeding.HintCache
	hc     *http.Client // the client qBittorrent is read with; nil = one with qbit.DefaultTimeout
}

func (st *seedingState) clientFor(cfg qbit.Config) (*qbit.Client, *seeding.HintCache) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.client == nil || st.cfg != cfg {
		st.cfg, st.client = cfg, qbit.New(cfg, st.hc)
		st.hints = &seeding.HintCache{}
	}
	return st.client, st.hints
}

// holdsSeeding: a connected qBittorrent is asked about every film.
func (c Connections) holdsSeeding() bool {
	q := c.QBittorrent
	return q != nil && q.HoldWhileSeeding && q.URL != ""
}

// SeedingOf answers whether a library file is still seeding, for the fix
// worker. It never fails: a connector that does not answer is named in the
// answer's notes and the next signal decides. With no qBittorrent connected,
// or its "hold while seeding" off, it answers the zero Answer (not asked), but
// "not known" in a library that replaces only on qBittorrent's word.
func (s *Server) SeedingOf(ctx context.Context, f seeding.File) seeding.Answer {
	conns, err := s.Connections()
	if err != nil {
		s.logf("connections: %v", err)
	}
	q := conns.QBittorrent
	if !conns.holdsSeeding() {
		root, _ := fixqueue.RootOf(f.Path, s.libraryRoots()) // the path may come with its links resolved
		if a, err := s.replaceAnswer(); err != nil || slices.Contains(a.ByQBit, root) {
			return seeding.Unread("it no longer says what seeds here; answer under Settings → Replace files whether torrents download into this folder")
		}
		return seeding.Answer{}
	}
	client, hints := s.seedState.clientFor(q.QBitConfig())
	c := seeding.Checker{Torrents: client, Hints: hints, OnQBit: func(err error) {
		s.RecordConnectionCheck(qbitCheckKey, err, qbit.Failure(err))
	}}
	s.readUnreadArr(ctx, conns.Arr) // without the import record a stopped torrent cannot release its film
	if ix := s.ArrIndex(); ix != nil {
		c.Imports = ix
	}
	return c.Check(ctx, f)
}
