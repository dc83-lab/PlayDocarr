package mediaserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
)

// StatusError is an HTTP answer other than 200 from a media server. Every
// adapter returns it for such an answer, so the core can tell a refused key
// from a server that is not the kind it was told.
type StatusError struct {
	Kind   string // the adapter's kind ("jellyfin", "emby", "plex")
	Method string
	Path   string
	Code   int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: %s %s: HTTP %d", e.Kind, e.Method, e.Path, e.Code)
}

// ErrNotMediaServer is a connection test that got an answer, but not one a
// server of the kind it was told would give (an empty identity).
var ErrNotMediaServer = errors.New("the answer does not name a media server")

// Why a connection test failed, as the API names it.
const (
	// FailUnreachable: nothing answered at this address (connection refused,
	// timeout, unknown host, a failed TLS handshake).
	FailUnreachable = "server_unreachable"
	// FailKeyRefused: a server answered and refused the key (HTTP 401 or 403).
	FailKeyRefused = "api_key_refused"
	// FailNotThisKind: something answered, but not as this kind of media
	// server does (another HTTP status, an answer that is not its JSON).
	FailNotThisKind = "not_a_media_server"
)

// KeyRefused says whether err is the server refusing the key (HTTP 401 or
// 403) — for a sessions read after the key already read the library, a key
// that may see the library but not what is playing.
func KeyRefused(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden)
}

// ConnectFailure sorts a failed connection test into one of the Fail* codes.
func ConnectFailure(err error) string {
	if KeyRefused(err) {
		return FailKeyRefused
	}
	var se *StatusError
	if errors.As(err, &se) {
		return FailNotThisKind
	}
	var ue *url.Error
	var ne net.Error
	if errors.As(err, &ue) || errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
		return FailUnreachable
	}
	return FailNotThisKind
}
