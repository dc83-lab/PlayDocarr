// Package qbit reads qBittorrent through its Web API v2. Besides the login it
// only reads: it never pauses, deletes, rechecks or otherwise changes a
// torrent. Standard library only; every call has a timeout.
package qbit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

// How the client proves who it is.
const (
	AuthPassword = "password" // POST /api/v2/auth/login, then the session cookie
	AuthAPIKey   = "api_key"  // Authorization: Bearer (qBittorrent 5.2 and later)
	AuthNone     = "none"     // qBittorrent lets this address in without a login
)

// AuthModes lists them in the order a page offers them.
var AuthModes = []string{AuthPassword, AuthAPIKey, AuthNone}

// Failure codes: why a connection test or a read did not work.
const (
	FailUnreachable = "unreachable"   // nothing answered at the address
	FailKeyRefused  = "key_refused"   // the username and password, or the API key, were refused
	FailBanned      = "ip_banned"     // qBittorrent banned this address after failed logins
	FailNotThisKind = "not_this_kind" // something answered, but not as qBittorrent does
)

// DefaultTimeout bounds one call when the caller's client sets none.
const DefaultTimeout = 15 * time.Second

// maxBody caps an answer read into memory.
const maxBody = 64 << 20

// StatusError is an answer with an HTTP status other than 2xx.
type StatusError struct {
	Code int
	Path string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("qbit: %s answered HTTP %d", e.Path, e.Code)
}

var (
	// ErrLoginRefused: the login answered "Fails." (or 401): wrong username
	// or password.
	ErrLoginRefused = errors.New("qbit: the username or password was refused")
	// ErrBanned: the login answered 403: too many failed logins from here.
	ErrBanned = errors.New("qbit: qBittorrent has banned this address after failed logins")
	// errNotQBit: an answer that is not what qBittorrent sends.
	errNotQBit = errors.New("qbit: the answer is not qBittorrent's")
	// ErrNoSuchTorrent: qBittorrent does not know the torrent asked for.
	ErrNoSuchTorrent = errors.New("qbit: no such torrent")
)

// Failure turns an error from this package into one of the Fail codes.
func Failure(err error) string {
	switch {
	case errors.Is(err, ErrBanned):
		return FailBanned
	case errors.Is(err, ErrLoginRefused):
		return FailKeyRefused
	}
	var se *StatusError
	if errors.As(err, &se) {
		if se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden {
			return FailKeyRefused
		}
		return FailNotThisKind
	}
	if errors.Is(err, errNotQBit) {
		return FailNotThisKind
	}
	var ue *url.Error
	var ne net.Error
	if errors.As(err, &ue) || errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
		return FailUnreachable
	}
	return FailNotThisKind
}

// Config is one qBittorrent connection.
type Config struct {
	URL      string // http://host:8080
	Auth     string // AuthPassword, AuthAPIKey or AuthNone ("" = AuthPassword)
	Username string
	Password string
	APIKey   string
}

// Client is one qBittorrent. It is safe for concurrent use.
type Client struct {
	cfg Config
	hc  *http.Client

	mu       sync.Mutex
	loggedIn bool
}

// New makes a client. hc nil = a client with DefaultTimeout; the client's
// cookie jar is replaced by one of its own, which keeps the session cookie,
// and it follows a redirect only to the same host (sameHostRedirect).
func New(cfg Config, hc *http.Client) *Client {
	c := &http.Client{Timeout: DefaultTimeout}
	if hc != nil {
		cp := *hc
		c = &cp
	}
	c.Jar, _ = cookiejar.New(nil)
	c.CheckRedirect = sameHostRedirect
	if cfg.Auth == "" {
		cfg.Auth = AuthPassword
	}
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	return &Client{cfg: cfg, hc: c}
}

// sameHostRedirect follows a redirect only to the same host and port, never
// from https to http, at most ten times. A 307 or 308 replays the login form
// (the password) and an API key goes on in its header; another host gets
// neither: the 3xx answer is returned instead.
// hostPort is a URL's host and port in one comparable form: lower case,
// the scheme's default port spelled out ("example:80" = "example").
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(u.Scheme)]
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

func sameHostRedirect(req *http.Request, via []*http.Request) error {
	first := via[0].URL
	if len(via) >= 10 || hostPort(req.URL) != hostPort(first) ||
		(first.Scheme == "https" && req.URL.Scheme != "https") {
		return http.ErrUseLastResponse
	}
	return nil
}

// Test proves that cfg reaches a qBittorrent that lets this service in: the
// login (or the key), then its version. It only reads.
func Test(ctx context.Context, cfg Config, hc *http.Client) (version string, err error) {
	return New(cfg, hc).Version(ctx)
}

// Version is qBittorrent's own version ("v4.6.2").
func (c *Client) Version(ctx context.Context) (string, error) {
	b, err := c.get(ctx, "/api/v2/app/version")
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if !looksLikeVersion(v) {
		return "", errNotQBit
	}
	return v, nil
}

// What a torrent's state says about seeding.
const (
	// Seeding: complete and offered to peers (or about to be: queued,
	// rechecking, moving its files).
	Seeding = "seeding"
	// NotSeeding: complete and stopped, or no such torrent.
	NotSeeding = "not_seeding"
	// NotComplete: still downloading (or stopped before it finished).
	NotComplete = "not_complete"
	// NotKnown: a state that says neither (error, missing files, a state
	// this version does not know). Never read as "not seeding".
	NotKnown = "not_known"
)

// SeedingOf maps a qBittorrent torrent state to Seeding, NotSeeding,
// NotComplete or NotKnown. qBittorrent 5 renamed paused* to stopped*.
func SeedingOf(state string) string {
	switch state {
	case "uploading", "stalledUP", "queuedUP", "forcedUP", "checkingUP", "moving":
		return Seeding
	case "pausedUP", "stoppedUP":
		return NotSeeding
	case "downloading", "stalledDL", "queuedDL", "forcedDL", "checkingDL", "pausedDL", "stoppedDL",
		"metaDL", "forcedMetaDL", "allocating":
		return NotComplete
	}
	return NotKnown
}

// Torrent is one entry of GET /api/v2/torrents/info.
type Torrent struct {
	Hash        string  `json:"hash"`
	Name        string  `json:"name"`
	State       string  `json:"state"`
	ContentPath string  `json:"content_path"`
	SavePath    string  `json:"save_path"`
	Size        int64   `json:"size"`
	Progress    float64 `json:"progress"`
}

// Seeding is SeedingOf the torrent's state.
func (t Torrent) Seeding() string { return SeedingOf(t.State) }

// File is one entry of GET /api/v2/torrents/files: its path inside the
// torrent ("/"-separated) and its size in bytes.
type File struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// normHash returns the lower-case form of a torrent hash (a v1 SHA-1 or a
// v2 SHA-256 in hex), or "" when id is not one. An *arr download id of
// another download client (a Usenet job id) is not a hash.
func normHash(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if len(id) != 40 && len(id) != 64 {
		return ""
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return id
}

// Torrents reads the torrents with these hashes (an *arr download id is the
// hash in upper case; case does not matter here). Ids that are not torrent
// hashes are skipped; a hash qBittorrent does not know is simply absent from
// the answer. No usable hash = no call and no torrents — never the whole list.
func (c *Client) Torrents(ctx context.Context, hashes ...string) ([]Torrent, error) {
	var hs []string
	seen := map[string]bool{}
	for _, h := range hashes {
		if n := normHash(h); n != "" && !seen[n] {
			seen[n] = true
			hs = append(hs, n)
		}
	}
	if len(hs) == 0 {
		return nil, nil
	}
	ts, err := c.torrents(ctx, "?"+url.Values{"hashes": {strings.Join(hs, "|")}}.Encode())
	if err != nil {
		return nil, err
	}
	out := ts[:0]
	for _, t := range ts {
		if seen[strings.ToLower(t.Hash)] {
			out = append(out, t)
		}
	}
	return out, nil
}

// Torrent reads one torrent by hash; ok is false when qBittorrent does not
// know it (or id is not a torrent hash).
func (c *Client) Torrent(ctx context.Context, hash string) (t Torrent, ok bool, err error) {
	ts, err := c.Torrents(ctx, hash)
	if err != nil || len(ts) == 0 {
		return Torrent{}, false, err
	}
	return ts[0], true, nil
}

// AllTorrents reads every torrent qBittorrent has.
func (c *Client) AllTorrents(ctx context.Context) ([]Torrent, error) {
	return c.torrents(ctx, "")
}

func (c *Client) torrents(ctx context.Context, query string) ([]Torrent, error) {
	var ts []Torrent
	if err := c.getJSON(ctx, "/api/v2/torrents/info"+query, &ts); err != nil {
		return nil, err
	}
	return ts, nil
}

// Files reads the files of one torrent. ErrNoSuchTorrent when qBittorrent
// does not know the hash.
func (c *Client) Files(ctx context.Context, hash string) ([]File, error) {
	h := normHash(hash)
	if h == "" {
		return nil, ErrNoSuchTorrent
	}
	var fs []File
	err := c.getJSON(ctx, "/api/v2/torrents/files?"+url.Values{"hash": {h}}.Encode(), &fs)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusNotFound) {
		return nil, ErrNoSuchTorrent
	}
	return fs, err
}

// WithFile finds the torrents that hold a file whose own name (the last
// path element) is name and whose size is size bytes. It is a hint only: a
// same-named, same-sized file is very likely the same file, but not proof.
// Only torrents at least size bytes large are opened.
func (c *Client) WithFile(ctx context.Context, name string, size int64) ([]Torrent, error) {
	if name == "" || size <= 0 {
		return nil, nil
	}
	all, err := c.AllTorrents(ctx)
	if err != nil {
		return nil, err
	}
	var out []Torrent
	for _, t := range all {
		if t.Size < size {
			continue
		}
		fs, err := c.Files(ctx, t.Hash)
		if errors.Is(err, ErrNoSuchTorrent) {
			continue // removed between the two reads
		}
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			if f.Size == size && baseName(f.Name) == name {
				out = append(out, t)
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

// getJSON reads path into v.
func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	b, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errNotQBit
	}
	return nil
}

// looksLikeVersion: qBittorrent answers "v4.6.2" or "v5.1.0beta1".
func looksLikeVersion(v string) bool {
	if len(v) < 2 || len(v) > 40 || v[0] != 'v' || v[1] < '0' || v[1] > '9' {
		return false
	}
	return !strings.ContainsAny(v, " <>\n")
}

// login signs in with the username and password once per session. Success
// is 200 "Ok." (before 5.2) or 204 with the session cookie (5.2 and later);
// "Fails." or 401 is a refused password, 403 a ban.
func (c *Client) login(ctx context.Context) error {
	form := url.Values{"username": {c.cfg.Username}, "password": {c.cfg.Password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<12))
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return ErrBanned
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrLoginRefused
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return &StatusError{Code: resp.StatusCode, Path: "/api/v2/auth/login"}
	case resp.StatusCode == http.StatusNoContent:
		// qBittorrent 5.2 and later: 204, no body, and the session cookie.
		if len(resp.Cookies()) > 0 {
			return nil
		}
		return errNotQBit
	}
	switch strings.TrimSpace(string(b)) {
	case "Ok.":
		return nil
	case "Fails.":
		return ErrLoginRefused
	}
	return errNotQBit
}

// get reads path. With a password it logs in first, and once more when the
// session ran out (403).
func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	if c.cfg.Auth == AuthPassword {
		c.mu.Lock()
		if !c.loggedIn {
			if err := c.login(ctx); err != nil {
				c.mu.Unlock()
				return nil, err
			}
			c.loggedIn = true
		}
		c.mu.Unlock()
	}
	b, err := c.fetch(ctx, path)
	var se *StatusError
	if c.cfg.Auth == AuthPassword && errors.As(err, &se) && se.Code == http.StatusForbidden {
		c.mu.Lock()
		lerr := c.login(ctx)
		c.loggedIn = lerr == nil
		c.mu.Unlock()
		if lerr != nil {
			return nil, lerr
		}
		return c.fetch(ctx, path)
	}
	return b, err
}

func (c *Client) fetch(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.URL+path, nil)
	if err != nil {
		return nil, err
	}
	if c.cfg.Auth == AuthAPIKey {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		p, _, _ := strings.Cut(path, "?")
		return nil, &StatusError{Code: resp.StatusCode, Path: p}
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxBody))
}
