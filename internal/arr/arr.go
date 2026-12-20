// Package arr talks to Radarr (films) and Sonarr (series) through their API
// v3. It only reads, with one exception the caller switches on: asking the
// *arr to rescan an item. It never deletes, moves, renames, monitors or
// searches anything. Standard library only; every call has a timeout.
package arr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The kinds of *arr this package speaks to.
const (
	KindRadarr = "radarr"
	KindSonarr = "sonarr"
)

// Kinds lists them in the order a page offers them.
var Kinds = []string{KindRadarr, KindSonarr}

// Name is how a person writes the kind: "Radarr", "Sonarr"; "" for an
// unknown kind.
func Name(kind string) string {
	switch kind {
	case KindRadarr:
		return "Radarr"
	case KindSonarr:
		return "Sonarr"
	}
	return ""
}

// Failure codes: why a connection test or a read did not work.
const (
	// FailUnreachable: nothing answered at this address (refused, timeout,
	// unknown host, a failed https handshake).
	FailUnreachable = "unreachable"
	// FailKeyRefused: something answered and refused the API key (401, 403).
	FailKeyRefused = "key_refused"
	// FailNotThisKind: something answered, but not as this kind of *arr: a
	// web page, another HTTP status, or the other *arr.
	FailNotThisKind = "not_this_kind"
)

// DefaultTimeout bounds one call when the caller's client sets none.
const DefaultTimeout = 15 * time.Second

// maxBody caps an answer read into memory: a large library list is a few
// megabytes; anything far beyond that is not an *arr answering.
const maxBody = 256 << 20

// StatusError is an answer with an HTTP status other than 2xx.
type StatusError struct {
	Code int
	Path string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("arr: %s answered HTTP %d", e.Path, e.Code)
}

// KindError is an answer from the other *arr, or from something that calls
// itself neither.
type KindError struct {
	Want, Got string // Got is the appName the server gave ("" when none)
}

func (e *KindError) Error() string {
	if e.Got == "" {
		return "arr: the answer names no application, not " + Name(e.Want)
	}
	return "arr: this is " + e.Got + ", not " + Name(e.Want)
}

// errNotJSON is an answer that is not the JSON an *arr sends.
var errNotJSON = errors.New("arr: the answer is not an *arr's JSON")

// Failure turns an error from this package into one of the Fail codes.
func Failure(err error) string {
	var se *StatusError
	if errors.As(err, &se) {
		if se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden {
			return FailKeyRefused
		}
		return FailNotThisKind
	}
	var ke *KindError
	if errors.As(err, &ke) || errors.Is(err, errNotJSON) {
		return FailNotThisKind
	}
	var ue *url.Error
	var ne net.Error
	if errors.As(err, &ue) || errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
		return FailUnreachable
	}
	return FailNotThisKind
}

// Client is one *arr instance.
type Client struct {
	base string
	key  string
	hc   *http.Client
}

// New makes a client for the *arr at base (http://host:7878) with its API
// key. hc nil = a client with DefaultTimeout; a given client is copied, and
// the copy follows a redirect only to the same host (sameHostRedirect).
func New(base, key string, hc *http.Client) *Client {
	c := &http.Client{Timeout: DefaultTimeout}
	if hc != nil {
		cp := *hc
		c = &cp
	}
	c.CheckRedirect = sameHostRedirect
	return &Client{base: strings.TrimRight(base, "/"), key: key, hc: c}
}

// sameHostRedirect is the redirect rule of every client here: a redirect is
// followed only to the same host and port, never from https to http, at
// most ten times. Go sends the X-Api-Key header on to wherever a redirect
// points, so a redirect to another host would hand it the key; the 3xx
// answer is returned instead (a StatusError: not this kind).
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

// Status is what GET /api/v3/system/status says about the instance.
type Status struct {
	AppName string `json:"appName"`
	Version string `json:"version"`
}

// Status reads the instance's name and version.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.get(ctx, "/api/v3/system/status", &st)
	return st, err
}

// Test proves that base is an instance of kind that accepts key: it answers
// its status, and its appName is the kind's. It only reads.
func Test(ctx context.Context, kind, base, key string, hc *http.Client) (Status, error) {
	st, err := New(base, key, hc).Status(ctx)
	if err != nil {
		return st, err
	}
	if !strings.EqualFold(strings.TrimSpace(st.AppName), Name(kind)) {
		return st, &KindError{Want: kind, Got: strings.TrimSpace(st.AppName)}
	}
	return st, nil
}

// get reads path (with its query) into v.
func (c *Client) get(ctx context.Context, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	return c.do(req, path, v)
}

func (c *Client) do(req *http.Request, path string, v any) error {
	req.Header.Set("X-Api-Key", c.key)
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		p, _, _ := strings.Cut(path, "?")
		return &StatusError{Code: resp.StatusCode, Path: p}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(v); err != nil {
		var ne net.Error
		if errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return err
		}
		return errNotJSON
	}
	return nil
}
