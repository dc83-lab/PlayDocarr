package arr

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Movie is one film as Radarr lists it (GET /api/v3/movie).
type Movie struct {
	ID        int        `json:"id"`
	Title     string     `json:"title"`
	Path      string     `json:"path"`
	HasFile   bool       `json:"hasFile"`
	MovieFile *MovieFile `json:"movieFile"`
}

// MovieFile is the file Radarr manages for a film.
type MovieFile struct {
	ID           int        `json:"id"`
	Path         string     `json:"path"`
	RelativePath string     `json:"relativePath"`
	Size         int64      `json:"size"`
	MediaInfo    *MediaInfo `json:"mediaInfo"` // nil: not told
}

// Series is one series as Sonarr lists it (GET /api/v3/series).
type Series struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Path  string `json:"path"`
}

// EpisodeFile is one file Sonarr manages (GET /api/v3/episodefile).
type EpisodeFile struct {
	ID           int        `json:"id"`
	SeriesID     int        `json:"seriesId"`
	Path         string     `json:"path"`
	RelativePath string     `json:"relativePath"`
	Size         int64      `json:"size"`
	MediaInfo    *MediaInfo `json:"mediaInfo"` // nil: not told
}

// EventImported is the history event of a file imported from a download.
const EventImported = "downloadFolderImported"

// HistoryRecord is one entry of an *arr's history.
type HistoryRecord struct {
	ID         int       `json:"id"`
	EventType  string    `json:"eventType"`
	DownloadID string    `json:"downloadId"`
	MovieID    int       `json:"movieId"`
	SeriesID   int       `json:"seriesId"`
	EpisodeID  int       `json:"episodeId"`
	Date       time.Time `json:"date"`
	// Data holds the event's details; an import names importedPath (where
	// the file now is) and droppedPath (where it was downloaded).
	Data HistoryData `json:"data"`
}

// HistoryData is a history record's details. The *arr sends strings; a value
// of any other JSON type is kept as its JSON text rather than failing the
// whole page.
type HistoryData map[string]string

func (d *HistoryData) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := make(HistoryData, len(raw))
	for k, v := range raw {
		var s string
		switch {
		case string(v) == "null":
		case json.Unmarshal(v, &s) == nil:
			out[k] = s
		default:
			out[k] = string(v)
		}
	}
	*d = out
	return nil
}

// historyPage is one page of GET /api/v3/history.
type historyPage struct {
	Page         int             `json:"page"`
	PageSize     int             `json:"pageSize"`
	TotalRecords int             `json:"totalRecords"`
	Records      []HistoryRecord `json:"records"`
}

// History paging: records per page, and the most pages one question reads.
// An item's history is short; the cap only matters when an *arr ignores the
// item filter and pages through everything it ever did.
const (
	HistoryPageSize = 250
	historyMaxPages = 40
)

// Movies lists every film Radarr knows.
func (c *Client) Movies(ctx context.Context) ([]Movie, error) {
	var out []Movie
	err := c.get(ctx, "/api/v3/movie", &out)
	return out, err
}

// Series lists every series Sonarr knows.
func (c *Client) Series(ctx context.Context) ([]Series, error) {
	var out []Series
	err := c.get(ctx, "/api/v3/series", &out)
	return out, err
}

// EpisodeFiles lists the files Sonarr manages for one series.
func (c *Client) EpisodeFiles(ctx context.Context, seriesID int) ([]EpisodeFile, error) {
	var out []EpisodeFile
	err := c.get(ctx, "/api/v3/episodefile?seriesId="+strconv.Itoa(seriesID), &out)
	return out, err
}

// HistoryQuery names the item whose history is read: a film (MovieID) or a
// series (SeriesID, optionally one EpisodeID). Exactly one of MovieID and
// SeriesID is set.
type HistoryQuery struct {
	MovieID   int
	SeriesID  int
	EpisodeID int
}

func (q HistoryQuery) keeps(r HistoryRecord) bool {
	switch {
	case q.MovieID != 0:
		return r.MovieID == q.MovieID
	case q.EpisodeID != 0:
		return r.EpisodeID == q.EpisodeID
	default:
		return r.SeriesID == q.SeriesID
	}
}

// History reads an item's history, newest first, every page. The item filter
// is sent to the *arr (Radarr movieIds, Sonarr seriesIds and episodeId) and
// checked again here on every record, so an *arr that ignores a filter costs
// pages, never a wrong answer.
func (c *Client) History(ctx context.Context, q HistoryQuery) ([]HistoryRecord, error) {
	v := url.Values{}
	v.Set("pageSize", strconv.Itoa(HistoryPageSize))
	v.Set("sortKey", "date")
	v.Set("sortDirection", "descending")
	switch {
	case q.MovieID != 0:
		v.Set("movieIds", strconv.Itoa(q.MovieID))
	case q.SeriesID != 0:
		v.Set("seriesIds", strconv.Itoa(q.SeriesID))
		if q.EpisodeID != 0 {
			v.Set("episodeId", strconv.Itoa(q.EpisodeID))
		}
	}
	var out []HistoryRecord
	seen := 0
	for page := 1; page <= historyMaxPages; page++ {
		v.Set("page", strconv.Itoa(page))
		var p historyPage
		if err := c.get(ctx, "/api/v3/history?"+v.Encode(), &p); err != nil {
			return nil, err
		}
		for _, r := range p.Records {
			if q.keeps(r) {
				out = append(out, r)
			}
		}
		seen += len(p.Records)
		if len(p.Records) == 0 || seen >= p.TotalRecords {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date.After(out[j].Date) })
	return out, nil
}

// Command is an *arr command as POST /api/v3/command and GET
// /api/v3/command/{id} answer it.
type Command struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // queued, started, completed, failed, …
}

// Done reports whether the command has finished, either way.
func (c Command) Done() bool {
	return c.Status == "completed" || c.Status == "failed" || c.Status == "aborted" || c.Status == "cancelled"
}

// Rescan asks the *arr of kind to rescan one item from disk: RescanMovie for
// a Radarr film, RescanSeries for a Sonarr series. It is the one call of this
// package that changes anything in the *arr, and it only makes the *arr look
// at its own files again.
func (c *Client) Rescan(ctx context.Context, kind string, itemID int) (Command, error) {
	body := map[string]any{}
	switch kind {
	case KindRadarr:
		body["name"], body["movieId"] = "RescanMovie", itemID
	case KindSonarr:
		body["name"], body["seriesId"] = "RescanSeries", itemID
	default:
		return Command{}, &KindError{Want: kind}
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/v3/command", bytes.NewReader(b))
	if err != nil {
		return Command{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	var cmd Command
	err = c.do(req, "/api/v3/command", &cmd)
	return cmd, err
}

// CommandStatus reads a command the *arr was asked to run.
func (c *Client) CommandStatus(ctx context.Context, id int) (Command, error) {
	var cmd Command
	err := c.get(ctx, "/api/v3/command/"+strconv.Itoa(id), &cmd)
	return cmd, err
}

// joinArr joins an *arr folder and a relative path the way the *arr wrote
// them: backslashes for a Windows *arr, slashes otherwise.
func joinArr(dir, rel string) string {
	if dir == "" || rel == "" {
		return ""
	}
	if strings.Contains(dir, `\`) {
		return strings.TrimRight(dir, `\`) + `\` + strings.ReplaceAll(rel, "/", `\`)
	}
	return path.Join(dir, rel)
}
