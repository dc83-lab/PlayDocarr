// Package notify sends notifications out of the service and runs the
// interactive Telegram bot (connectors decision, 2026-11-21).
//
// Every outbound call goes through Client, which never lets a request URL —
// and so never a bot token or webhook secret in a path or query — reach an
// error string: errors carry only an operation name and a short code.
package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"syscall"
	"time"
)

// Error is a redacted outbound-call failure: the operation and a short code,
// such as "getUpdates: timeout" or "webhook_send: http_502". It is the only
// error type this package returns for network work, and it is safe to log,
// store and show.
type Error struct {
	Op   string // operation, e.g. "getUpdates" or "webhook_send"
	Code string // e.g. "timeout", "dns", "tls", "http_429"
	// RetryAfter is the wait the remote side asked for (HTTP 429), or zero.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Op + ": " + e.Code }

// HTTPStatus returns the HTTP status behind an "http_NNN" code, or 0.
func (e *Error) HTTPStatus() int {
	if len(e.Code) != 8 || e.Code[:5] != "http_" {
		return 0
	}
	n, _ := strconv.Atoi(e.Code[5:])
	return n
}

// Temporary reports whether repeating the same call may succeed: network
// failures, HTTP 5xx and 429. Cancellation, refused addresses, bad
// configuration and other HTTP statuses are final.
func (e *Error) Temporary() bool {
	switch e.Code {
	case "timeout", "dns", "connection_refused", "connection_reset", "network":
		return true
	}
	s := e.HTTPStatus()
	return s == http.StatusTooManyRequests || s >= 500
}

// AnswerLost reports whether the call may have reached the remote side with
// its answer lost on the way back: a timeout, a dropped connection or another
// network failure, as opposed to a refused connection, a failed name lookup
// or any HTTP answer. Repeating such a call can do its work twice.
func (e *Error) AnswerLost() bool {
	switch e.Code {
	case "timeout", "connection_reset", "network":
		return true
	}
	return false
}

func opError(op, code string) *Error { return &Error{Op: op, Code: code} }

// SafeString renders any error for logs, SQLite, UI or API: an *Error as
// "op: code", anything else as a fixed fallback (host errors may carry
// anything).
func SafeString(err error, fallback string) string {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Error()
	}
	return fallback
}

// errBlockedAddress is returned by the dialer for link-local and other
// never-legitimate targets such as the cloud metadata service.
var errBlockedAddress = errors.New("blocked address")

// awsIMDSv6 is the IPv6 address of the AWS instance metadata service, which
// is not link-local and so is listed on its own.
var awsIMDSv6 = netip.MustParseAddr("fd00:ec2::254")

// blockedDial refuses link-local (169.254.0.0/16 including the metadata
// address 169.254.169.254, fe80::/10), unspecified and the AWS IPv6 metadata
// addresses. It runs after name resolution, so a DNS name pointing there is
// refused too. Loopback and private LAN addresses stay allowed: self-hosted
// ntfy, Gotify or Apprise usually live there.
func blockedDial(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errBlockedAddress
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return errBlockedAddress
	}
	ip = ip.Unmap().WithZone("")
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip == awsIMDSv6 {
		return errBlockedAddress
	}
	return nil
}

// DefaultTimeout bounds one outbound call when the request sets none.
const DefaultTimeout = 30 * time.Second

// DefaultMaxBody caps how much of a response body is read.
const DefaultMaxBody = 1 << 20

// Client is the one outbound HTTP path: no redirects, a timeout on every
// call, a capped response body, link-local targets refused and every error
// redacted to an *Error.
type Client struct {
	hc      *http.Client
	timeout time.Duration
	maxBody int64
}

// NewClient returns a Client with the given per-call timeout and body cap;
// zero values take DefaultTimeout and DefaultMaxBody. Proxies from the
// environment are honoured, since some networks reach Telegram only that way.
func NewClient(timeout time.Duration, maxBody int64) *Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if maxBody <= 0 {
		maxBody = DefaultMaxBody
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: blockedDial}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &Client{
		hc: &http.Client{
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		timeout: timeout,
		maxBody: maxBody,
	}
}

// Request is one outbound call. URL may hold secrets; it never leaves Send.
type Request struct {
	Method  string
	URL     string
	Header  http.Header
	Body    []byte
	Timeout time.Duration // zero takes the Client's timeout
}

// Response is a fully read, capped response.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Send performs r and reads the whole body. Any status is returned as a
// Response; only failures to get one become an *Error named op. A 3xx is a
// Response too: redirects are never followed.
func (c *Client) Send(ctx context.Context, op string, r Request) (*Response, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = c.timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, body)
	if err != nil {
		// url.Parse errors quote the URL: drop it.
		return nil, opError(op, "invalid_request")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return nil, opError(op, "invalid_request")
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		// err is a *url.Error quoting the full request URL; keep only a code.
		return nil, opError(op, classify(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBody+1))
	if err != nil {
		return nil, opError(op, classify(err))
	}
	if int64(len(data)) > c.maxBody {
		return nil, opError(op, "body_too_large")
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}

// classify maps a transport error to a short code without keeping any of
// its text.
func classify(err error) string {
	var (
		dnsErr   *net.DNSError
		netErr   net.Error
		certErr  *tls.CertificateVerificationError
		recErr   tls.RecordHeaderError
		alertErr tls.AlertError
		unkAuth  x509.UnknownAuthorityError
		hostErr  x509.HostnameError
		invErr   x509.CertificateInvalidError
	)
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, errBlockedAddress):
		return "blocked_address"
	case errors.As(err, &dnsErr):
		return "dns"
	case errors.As(err, &certErr), errors.As(err, &recErr), errors.As(err, &alertErr),
		errors.As(err, &unkAuth), errors.As(err, &hostErr), errors.As(err, &invErr):
		return "tls"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection_reset"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	}
	return "network"
}

// statusError is the *Error for a non-success HTTP status.
func statusError(op string, resp *Response) *Error {
	e := opError(op, "http_"+strconv.Itoa(resp.Status))
	if resp.Status == http.StatusTooManyRequests {
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			e.RetryAfter = time.Duration(s) * time.Second
		}
	}
	return e
}

// sleepCtx waits d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
