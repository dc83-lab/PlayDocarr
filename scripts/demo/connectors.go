package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/qbit"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// The connectors: the fake also answers, under its own path prefixes on the
// same loopback port, what the doctor asks a Radarr (every film of the demo
// library), a Sonarr (the one series) and a qBittorrent (two torrents, one
// still seeding). The seed connects all three with invented keys, so
// Settings → Connections lists them; run.sh tests them once at start, as the
// "Test again" button does, so each shows an ok check. Nothing is ever
// rescanned, paused or removed: the fake answers reads only, and the fix
// worker that would ask a rescan stays paused.

// fakeAddr is where the fake listens; the seed writes the connectors'
// addresses on it. main sets it from -listen.
var fakeAddr = "127.0.0.1:8096"

// The connectors' path prefixes on the fake, their invented keys and the
// versions they report.
const (
	radarrPrefix  = "/radarr"
	sonarrPrefix  = "/sonarr"
	qbitPrefix    = "/qbittorrent"
	radarrKey     = "demo-radarr-api-key"
	sonarrKey     = "demo-sonarr-api-key"
	qbitKey       = "demo-qbittorrent-api-key"
	radarrVersion = "5.14.0.9383"
	sonarrVersion = "4.0.11.2680"
	qbitVersion   = "v5.2.0"
	radarrID      = "demo-radarr"
	sonarrID      = "demo-sonarr"
)

// seedingFilm's import still seeds in qBittorrent; stoppedFilm's torrent was
// stopped after it finished. Both were imported by Radarr from a download.
const (
	seedingFilm = audioFilm // Ember and Ash: its added-track copy sits beside the original
	stoppedFilm = "Copper Skies"
)

// downloads is where the invented qBittorrent saves its torrents.
const downloads = "/downloads/complete"

// demoTorrent is one torrent of the fake qBittorrent and the film it brought.
type demoTorrent struct {
	film  string
	state string
}

var torrents = []demoTorrent{{seedingFilm, "stalledUP"}, {stoppedFilm, "stoppedUP"}}

// torrentHash is the torrent's info hash: 40 hex digits, lower case as
// qBittorrent writes it (Radarr's download id is the same in upper case).
func torrentHash(film string) string {
	h := sha1.Sum([]byte("dpd-demo torrent\x00" + film))
	return hex.EncodeToString(h[:])
}

// torrentName is the torrent's name: the film's folder name with a release tag.
func torrentName(it demoItem) string { return path.Base(path.Dir(it.Path)) + " 2160p" }

// connectorsHandler serves the three connectors, each under its prefix;
// isConnectorPath says whether a request is for one of them.
func connectorsHandler(logf func(string, ...any)) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(radarrPrefix+"/", http.StripPrefix(radarrPrefix, arrHandler(arr.KindRadarr, radarrKey, logf)))
	mux.Handle(sonarrPrefix+"/", http.StripPrefix(sonarrPrefix, arrHandler(arr.KindSonarr, sonarrKey, logf)))
	mux.Handle(qbitPrefix+"/", http.StripPrefix(qbitPrefix, qbitHandler(logf)))
	return mux
}

func isConnectorPath(p string) bool {
	for _, pre := range []string{radarrPrefix, sonarrPrefix, qbitPrefix} {
		if strings.HasPrefix(p, pre+"/") {
			return true
		}
	}
	return false
}

// radarrMovies: Radarr manages every film of the library under the same
// /media paths the media server reports; ids follow the library's order.
func radarrMovies() []arr.Movie {
	var out []arr.Movie
	for _, it := range library {
		if it.Type != "Movie" {
			continue
		}
		ms := it.MediaSources[0]
		n := len(out) + 1
		out = append(out, arr.Movie{ID: n, Title: it.Name, Path: path.Dir(ms.Path), HasFile: true,
			MovieFile: &arr.MovieFile{ID: 100 + n, Path: ms.Path, RelativePath: path.Base(ms.Path), Size: ms.Size}})
	}
	return out
}

// radarrMovie is Radarr's film of a library title.
func radarrMovie(title string) arr.Movie {
	name := byTitle(title).Name
	for _, m := range radarrMovies() {
		if m.Title == name {
			return m
		}
	}
	panic("demo: Radarr has no " + title)
}

// sonarrSeries: the one series, and the episode files Sonarr manages for it.
func sonarrSeries() ([]arr.Series, []arr.EpisodeFile) {
	var series []arr.Series
	var files []arr.EpisodeFile
	for _, it := range library {
		if it.Type != "Episode" {
			continue
		}
		if len(series) == 0 {
			series = append(series, arr.Series{ID: 1, Title: it.SeriesName, Path: serverMedia + "/shows/" + it.SeriesName})
		}
		ms := it.MediaSources[0]
		files = append(files, arr.EpisodeFile{ID: 200 + len(files) + 1, SeriesID: 1, Path: ms.Path,
			RelativePath: strings.TrimPrefix(ms.Path, series[0].Path+"/"), Size: ms.Size})
	}
	return series, files
}

// radarrHistory: the import record of each film that came from a torrent.
func radarrHistory() []arr.HistoryRecord {
	var out []arr.HistoryRecord
	for i, t := range torrents {
		it := byTitle(t.film)
		m := radarrMovie(t.film)
		name := torrentName(it)
		out = append(out, arr.HistoryRecord{ID: 900 + i, EventType: arr.EventImported, DownloadID: strings.ToUpper(torrentHash(t.film)),
			MovieID: m.ID, Date: fileMod(it),
			Data: arr.HistoryData{"importedPath": it.Path, "droppedPath": downloads + "/" + name + "/" + path.Base(it.Path)}})
	}
	return out
}

func arrHandler(kind, key string, logf func(string, ...any)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v3/system/status", func(w http.ResponseWriter, r *http.Request) {
		v := radarrVersion
		if kind == arr.KindSonarr {
			v = sonarrVersion
		}
		writeJSON(w, map[string]any{"appName": arr.Name(kind), "version": v})
	})
	mux.HandleFunc("GET /api/v3/history", func(w http.ResponseWriter, r *http.Request) {
		recs := []arr.HistoryRecord{}
		if kind == arr.KindRadarr {
			want := r.URL.Query().Get("movieIds")
			for _, h := range radarrHistory() {
				if want == "" || want == strconv.Itoa(h.MovieID) {
					recs = append(recs, h)
				}
			}
		}
		writeJSON(w, map[string]any{"page": 1, "pageSize": arr.HistoryPageSize, "totalRecords": len(recs), "records": recs})
	})
	if kind == arr.KindRadarr {
		mux.HandleFunc("GET /api/v3/movie", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, radarrMovies()) })
		mux.HandleFunc("GET /api/v3/movie/{id}", func(w http.ResponseWriter, r *http.Request) {
			for _, m := range radarrMovies() {
				if strconv.Itoa(m.ID) == r.PathValue("id") {
					writeJSON(w, m)
					return
				}
			}
			http.NotFound(w, r)
		})
	} else {
		mux.HandleFunc("GET /api/v3/series", func(w http.ResponseWriter, r *http.Request) {
			s, _ := sonarrSeries()
			writeJSON(w, s)
		})
		mux.HandleFunc("GET /api/v3/series/{id}", func(w http.ResponseWriter, r *http.Request) {
			s, _ := sonarrSeries()
			if r.PathValue("id") != "1" {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, s[0])
		})
		mux.HandleFunc("GET /api/v3/episodefile", func(w http.ResponseWriter, r *http.Request) {
			_, f := sonarrSeries()
			if r.URL.Query().Get("seriesId") != "1" {
				f = []arr.EpisodeFile{}
			}
			writeJSON(w, f)
		})
	}
	// A rescan after a fix or an undo: the one command the connector sends.
	// It is answered as already completed; nothing else changes.
	want := "RescanMovie"
	if kind == arr.KindSonarr {
		want = "RescanSeries"
	}
	mux.HandleFunc("POST /api/v3/command", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name != want {
			logf("fake %s: unknown command %q", kind, body.Name)
			http.Error(w, "unknown command", http.StatusBadRequest)
			return
		}
		writeJSON(w, arr.Command{ID: 1, Name: want, Status: "completed"})
	})
	mux.HandleFunc("GET /api/v3/command/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, arr.Command{ID: 1, Name: want, Status: "completed"})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		logf("fake %s: unknown request %s %s", kind, r.Method, r.URL.RequestURI())
		http.NotFound(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != key {
			logf("fake %s: %s %s without its API key", kind, r.Method, r.URL.Path)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// qbitTorrents is the fake qBittorrent's list.
func qbitTorrents() []qbit.Torrent {
	var out []qbit.Torrent
	for _, t := range torrents {
		it := byTitle(t.film)
		name := torrentName(it)
		out = append(out, qbit.Torrent{Hash: torrentHash(t.film), Name: name, State: t.state, ContentPath: downloads + "/" + name,
			SavePath: downloads, Size: it.MediaSources[0].Size, Progress: 1})
	}
	return out
}

func qbitHandler(logf func(string, ...any)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v2/app/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(qbitVersion))
	})
	mux.HandleFunc("GET /api/v2/torrents/info", func(w http.ResponseWriter, r *http.Request) {
		want := map[string]bool{}
		if hs := r.URL.Query().Get("hashes"); hs != "" {
			for _, h := range strings.Split(hs, "|") {
				want[strings.ToLower(h)] = true
			}
		}
		ts := []qbit.Torrent{}
		for _, t := range qbitTorrents() {
			if len(want) == 0 || want[t.Hash] {
				ts = append(ts, t)
			}
		}
		writeJSON(w, ts)
	})
	mux.HandleFunc("GET /api/v2/torrents/files", func(w http.ResponseWriter, r *http.Request) {
		for _, t := range torrents {
			if torrentHash(t.film) == strings.ToLower(r.URL.Query().Get("hash")) {
				it := byTitle(t.film)
				writeJSON(w, []qbit.File{{Name: torrentName(it) + "/" + path.Base(it.Path), Size: it.MediaSources[0].Size}})
				return
			}
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		logf("fake qbittorrent: unknown request %s %s", r.Method, r.URL.RequestURI())
		http.NotFound(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+qbitKey {
			logf("fake qbittorrent: %s %s without its API key", r.Method, r.URL.Path)
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// demoConnections is the stored connections document: Radarr and Sonarr see
// the library under /media, as the media server does, and rescan after a
// fix; qBittorrent is read with its API key and holds a seeding original.
func demoConnections() server.Connections {
	base := "http://" + fakeAddr
	pm := serverMedia + "=" + localMedia
	return server.Connections{
		Arr: []server.ArrConnection{
			{ID: radarrID, Kind: arr.KindRadarr, Name: "Radarr", URL: base + radarrPrefix, APIKey: radarrKey, PathMap: pm, RescanAfterFix: true},
			{ID: sonarrID, Kind: arr.KindSonarr, Name: "Sonarr", URL: base + sonarrPrefix, APIKey: sonarrKey, PathMap: pm, RescanAfterFix: true},
		},
		QBittorrent: &server.QBitConnection{URL: base + qbitPrefix, Auth: qbit.AuthAPIKey, APIKey: qbitKey, HoldWhileSeeding: true},
	}
}

// arrConfirmation is what Radarr said after the rescan the added-track fix
// asked for: it rescanned the film and still manages the original, the copy
// being side by side (the words are the server's rescanNote).
func arrConfirmation(r fixqueue.Record) *fixqueue.ArrRescan {
	asked := r.FinishedAt.Add(5 * time.Second)
	return &fixqueue.ArrRescan{Event: "fix", At: asked.Add(9 * time.Second), AskedAt: asked, Connection: radarrID,
		Kind: arr.KindRadarr, Name: "Radarr", ItemID: radarrMovie(r.Title).ID, State: arr.RescanOK,
		Expected: r.LocalPath, Managed: r.LocalPath, Note: "Radarr rescanned the film and still manages the original"}
}

func seedConnections(db *store.Store) error {
	b, err := json.Marshal(demoConnections())
	if err != nil {
		return err
	}
	return db.SetSettings(map[string]string{server.SettingConnections: string(b)})
}
