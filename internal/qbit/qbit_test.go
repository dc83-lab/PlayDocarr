package qbit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// fake is a qBittorrent whose session cookie can be expired by the test.
type fake struct {
	logins  atomic.Int32
	session atomic.Int32 // the session number a valid cookie carries
	banned  bool
	v52     bool // answer a good login as qBittorrent 5.2 does: 204, no body
}

func (f *fake) handler(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v2/auth/login":
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		if f.banned {
			w.WriteHeader(403)
			return
		}
		r.ParseForm()
		f.logins.Add(1)
		if r.PostForm.Get("username") != "admin" || r.PostForm.Get("password") != "pw" {
			io.WriteString(w, "Fails.")
			return
		}
		n := f.session.Add(1)
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: string(rune('a' + n)), Path: "/"})
		if f.v52 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		io.WriteString(w, "Ok.")
	case "/api/v2/app/version":
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		c, _ := r.Cookie("SID")
		ok := c != nil && c.Value == string(rune('a'+f.session.Load()))
		if !ok && r.Header.Get("Authorization") != "Bearer key-1" {
			w.WriteHeader(403)
			return
		}
		io.WriteString(w, "v4.6.7\n")
	default:
		w.WriteHeader(404)
	}
}

func TestLoginKeyAndExpiredSession(t *testing.T) {
	f := &fake{}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	defer srv.Close()
	ctx := context.Background()

	c := New(Config{URL: srv.URL + "/", Username: "admin", Password: "pw"}, nil)
	if v, err := c.Version(ctx); err != nil || v != "v4.6.7" || f.logins.Load() != 1 {
		t.Fatalf("login: %q %v logins %d", v, err, f.logins.Load())
	}
	if _, err := c.Version(ctx); err != nil || f.logins.Load() != 1 {
		t.Fatalf("the session was not reused: %v, logins %d", err, f.logins.Load())
	}
	f.session.Add(1) // the session ran out on qBittorrent's side
	if _, err := c.Version(ctx); err != nil || f.logins.Load() != 2 {
		t.Fatalf("re-login: %v, logins %d", err, f.logins.Load())
	}

	if _, err := Test(ctx, Config{URL: srv.URL, Username: "admin", Password: "wrong"}, nil); Failure(err) != FailKeyRefused {
		t.Fatalf("wrong password: %v", err)
	}
	if v, err := Test(ctx, Config{URL: srv.URL, Auth: AuthAPIKey, APIKey: "key-1"}, nil); err != nil || v != "v4.6.7" {
		t.Fatalf("key: %q %v", v, err)
	}
	logins := f.logins.Load()
	if _, err := Test(ctx, Config{URL: srv.URL, Auth: AuthAPIKey, APIKey: "nope"}, nil); Failure(err) != FailKeyRefused || f.logins.Load() != logins {
		t.Fatalf("wrong key: %v (a key never logs in: %d → %d)", err, logins, f.logins.Load())
	}
	if _, err := Test(ctx, Config{URL: srv.URL, Auth: AuthNone}, nil); Failure(err) != FailKeyRefused {
		t.Fatalf("no login where one is needed: %v", err)
	}
	f.banned = true
	if _, err := Test(ctx, Config{URL: srv.URL, Username: "admin", Password: "pw"}, nil); Failure(err) != FailBanned {
		t.Fatalf("banned: %v", err)
	}
}

// qBittorrent 5.2 answers a good login with 204 and the cookie, and a wrong
// password still with "Fails.".
func TestLoginOf52(t *testing.T) {
	f := &fake{v52: true}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	defer srv.Close()
	ctx := context.Background()
	if v, err := Test(ctx, Config{URL: srv.URL, Username: "admin", Password: "pw"}, nil); err != nil || v != "v4.6.7" {
		t.Fatalf("5.2 login: %q %v", v, err)
	}
	if _, err := Test(ctx, Config{URL: srv.URL, Username: "admin", Password: "wrong"}, nil); Failure(err) != FailKeyRefused {
		t.Fatalf("5.2 wrong password: %v", err)
	}
	// A 204 without a session cookie is not qBittorrent signing anyone in.
	bare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer bare.Close()
	if _, err := Test(ctx, Config{URL: bare.URL, Username: "admin", Password: "pw"}, nil); Failure(err) != FailNotThisKind {
		t.Fatalf("204 without a cookie: %v", err)
	}
}

// A redirect to another host is not followed: the login form (the password)
// is not replayed there, nor the API key sent.
func TestNoRedirectToAnotherHost(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("password") != "" || r.Header.Get("Authorization") != "" {
			leaked.Add(1)
		}
		io.WriteString(w, "Ok.")
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	ctx := context.Background()
	for _, cfg := range []Config{
		{URL: srv.URL, Username: "admin", Password: "pw"},
		{URL: srv.URL, Auth: AuthAPIKey, APIKey: "key-1"},
	} {
		_, err := Test(ctx, cfg, &http.Client{})
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusTemporaryRedirect || leaked.Load() != 0 {
			t.Fatalf("%s: %v, leaked %d", cfg.Auth, err, leaked.Load())
		}
	}
}

func TestNotQBittorrent(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<!doctype html><title>Router</title>")
	}))
	defer page.Close()
	for _, auth := range []string{AuthNone, AuthPassword} {
		if _, err := Test(context.Background(), Config{URL: page.URL, Auth: auth, Username: "u"}, nil); Failure(err) != FailNotThisKind {
			t.Errorf("%s: %v → %s", auth, err, Failure(err))
		}
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	u := closed.URL
	closed.Close()
	if _, err := Test(context.Background(), Config{URL: u, Auth: AuthNone}, nil); Failure(err) != FailUnreachable {
		t.Fatalf("closed: %v", err)
	}
}

func TestLooksLikeVersion(t *testing.T) {
	for v, want := range map[string]bool{"v4.6.7": true, "v5.1.0beta1": true, "": false, "4.6.7": false, "v": false, "<html>": false, "version 4": false} {
		if looksLikeVersion(v) != want {
			t.Errorf("%q: want %v", v, want)
		}
	}
}
