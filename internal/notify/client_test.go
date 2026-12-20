package notify

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// sentinel stands for a bot token or webhook secret.
const sentinel = "123456789:SENTINEL-TOKEN-must-never-leak"

// closedURL returns an http URL on a port nothing listens on.
func closedURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return "http://" + addr
}

// hangHandler never answers. It drains the body first: the server notices
// the client hanging up only once the body is read.
func hangHandler(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	<-r.Context().Done()
}

func wantCode(t *testing.T, err error, op, code string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is not *Error", err)
	}
	if e.Op != op || e.Code != code {
		t.Fatalf("got %q, want %q", e.Error(), op+": "+code)
	}
	if strings.Contains(err.Error(), "SENTINEL") {
		t.Fatalf("secret leaked: %q", err.Error())
	}
}

func TestSendRedactsTransportErrors(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(hangHandler))
	defer hang.Close()
	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	tlsSrv.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshake is expected
	tlsSrv.StartTLS()
	defer tlsSrv.Close()
	secretPath := "/bot" + sentinel + "/getUpdates?token=" + sentinel

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	cases := []struct {
		name string
		ctx  context.Context
		url  string
		code string
	}{
		{"closed listener", context.Background(), closedURL(t) + secretPath, "connection_refused"},
		{"timeout", context.Background(), hang.URL + secretPath, "timeout"},
		{"canceled", canceled, hang.URL + secretPath, "canceled"},
		{"untrusted tls", context.Background(), tlsSrv.URL + secretPath, "tls"},
		{"metadata address", context.Background(), "http://169.254.169.254" + secretPath, "blocked_address"},
		{"mapped metadata address", context.Background(), "http://[::ffff:169.254.169.254]" + secretPath, "blocked_address"},
		{"unparsable url", context.Background(), "http://exa mple.com" + secretPath, "invalid_request"},
		{"not http", context.Background(), "ftp://example.com" + secretPath, "invalid_request"},
		{"dns", context.Background(), "http://name-that-does-not-exist.invalid" + secretPath, "dns"},
	}
	c := NewClient(0, 0)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.Send(tc.ctx, "getUpdates", Request{Method: "GET", URL: tc.url, Timeout: 200 * time.Millisecond})
			wantCode(t, err, "getUpdates", tc.code)
		})
	}
}

func TestSendDoesNotFollowRedirects(t *testing.T) {
	hit := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer target.Close()
	redir := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
	defer redir.Close()

	resp, err := NewClient(0, 0).Send(context.Background(), "webhook_send", Request{Method: "POST", URL: redir.URL})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusFound || hit {
		t.Fatalf("status %d, target hit %v: redirect was followed", resp.Status, hit)
	}
}

func TestSendCapsBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", 11)))
	}))
	defer srv.Close()
	if _, err := NewClient(0, 11).Send(context.Background(), "op", Request{Method: "GET", URL: srv.URL}); err != nil {
		t.Fatalf("body at the cap: %v", err)
	}
	_, err := NewClient(0, 10).Send(context.Background(), "op", Request{Method: "GET", URL: srv.URL})
	wantCode(t, err, "op", "body_too_large")
}

func TestBlockedDial(t *testing.T) {
	cases := []struct {
		addr    string
		blocked bool
	}{
		{"127.0.0.1:80", false},
		{"192.168.1.5:8080", false},
		{"[::1]:80", false},
		{"93.184.215.14:443", false},
		{"169.254.169.254:80", true},
		{"169.254.1.1:80", true},
		{"[fe80::1%en0]:80", true},
		{"[::ffff:169.254.169.254]:80", true},
		{"[fd00:ec2::254]:80", true},
		{"0.0.0.0:80", true},
		{"[::]:80", true},
		{"not-an-address", true},
	}
	for _, tc := range cases {
		if got := blockedDial("tcp", tc.addr, nil) != nil; got != tc.blocked {
			t.Errorf("%s: blocked %v, want %v", tc.addr, got, tc.blocked)
		}
	}
}

func TestErrorHelpers(t *testing.T) {
	cases := []struct {
		code      string
		status    int
		temporary bool
		lost      bool
	}{
		{"timeout", 0, true, true},
		{"connection_reset", 0, true, true},
		{"network", 0, true, true},
		{"connection_refused", 0, true, false},
		{"dns", 0, true, false},
		{"canceled", 0, false, false},
		{"blocked_address", 0, false, false},
		{"tls", 0, false, false},
		{"http_502", 502, true, false},
		{"http_429", 429, true, false},
		{"http_400", 400, false, false},
		{"http_409", 409, false, false},
	}
	for _, tc := range cases {
		e := &Error{Op: "op", Code: tc.code}
		if e.HTTPStatus() != tc.status || e.Temporary() != tc.temporary || e.AnswerLost() != tc.lost {
			t.Errorf("%s: status %d temporary %v lost %v", tc.code, e.HTTPStatus(), e.Temporary(), e.AnswerLost())
		}
	}
	if got := SafeString(errors.New("host error with "+sentinel), "press: failed"); got != "press: failed" {
		t.Errorf("SafeString kept a foreign error: %q", got)
	}
	if got := SafeString(&Error{Op: "getMe", Code: "dns"}, "x"); got != "getMe: dns" {
		t.Errorf("SafeString = %q", got)
	}
}
