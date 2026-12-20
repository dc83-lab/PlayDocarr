package arr

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestTestNamesWhatAnswered(t *testing.T) {
	var gotKey, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotMethod = r.Header.Get("X-Api-Key"), r.Method
		switch r.URL.Path {
		case "/radarr/api/v3/system/status":
			io.WriteString(w, `{"appName":"Radarr","version":"5.14.0"}`)
		case "/sonarr/api/v3/system/status":
			io.WriteString(w, `{"appName":"Sonarr","version":"4.0.11"}`)
		case "/none/api/v3/system/status":
			io.WriteString(w, `{}`)
		case "/page/api/v3/system/status":
			io.WriteString(w, `<!doctype html>`)
		case "/locked/api/v3/system/status":
			w.WriteHeader(401)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	st, err := Test(ctx, KindRadarr, srv.URL+"/radarr/", "key-1", nil)
	if err != nil || st.Version != "5.14.0" || gotKey != "key-1" || gotMethod != http.MethodGet {
		t.Fatalf("radarr: %+v %v key %q %s", st, err, gotKey, gotMethod)
	}
	cases := []struct {
		kind, path, code string
	}{
		{KindRadarr, "/sonarr", FailNotThisKind},
		{KindSonarr, "/none", FailNotThisKind},
		{KindSonarr, "/page", FailNotThisKind},
		{KindRadarr, "/locked", FailKeyRefused},
		{KindRadarr, "/missing", FailNotThisKind},
	}
	for _, c := range cases {
		if _, err := Test(ctx, c.kind, srv.URL+c.path, "k", nil); err == nil || Failure(err) != c.code {
			t.Errorf("%s at %s: %v → %s, want %s", c.kind, c.path, err, Failure(err), c.code)
		}
	}
	if _, err := Test(ctx, KindSonarr, srv.URL+"/sonarr", "k", nil); err != nil {
		t.Fatalf("sonarr: %v", err)
	}
}

func TestUnreachableAndSlowAreUnreachable(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	u := closed.URL
	closed.Close()
	if _, err := Test(context.Background(), KindRadarr, u, "k", nil); Failure(err) != FailUnreachable {
		t.Fatalf("closed: %v", err)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer slow.Close()
	_, err := Test(context.Background(), KindRadarr, slow.URL, "k", &http.Client{Timeout: 50 * time.Millisecond})
	if Failure(err) != FailUnreachable {
		t.Fatalf("slow: %v", err)
	}
}

func TestNames(t *testing.T) {
	if Name(KindRadarr) != "Radarr" || Name(KindSonarr) != "Sonarr" || Name("lidarr") != "" {
		t.Fatal("names")
	}
}

// A redirect to another host is not followed: that host never sees the API
// key. One on the same host is followed.
func TestNoRedirectToAnotherHost(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "" {
			leaked.Add(1)
		}
		io.WriteString(w, `{"appName":"Radarr","version":"5.14.0"}`)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away/api/v3/system/status":
			http.Redirect(w, r, other.URL+"/api/v3/system/status", http.StatusTemporaryRedirect)
		case "/here/api/v3/system/status":
			http.Redirect(w, r, "/radarr/api/v3/system/status", http.StatusPermanentRedirect)
		case "/radarr/api/v3/system/status":
			if r.Header.Get("X-Api-Key") != "key-1" {
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, `{"appName":"Radarr","version":"5.14.0"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	_, err := Test(context.Background(), KindRadarr, srv.URL+"/away", "key-1", &http.Client{})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusTemporaryRedirect || Failure(err) != FailNotThisKind || leaked.Load() != 0 {
		t.Fatalf("another host: %v, leaked %d", err, leaked.Load())
	}
	if st, err := Test(context.Background(), KindRadarr, srv.URL+"/here", "key-1", nil); err != nil || st.Version != "5.14.0" {
		t.Fatalf("same host: %+v %v", st, err)
	}
}

func TestHostPortSpellsTheDefaultPort(t *testing.T) {
	for _, c := range []struct{ a, b string }{
		{"http://radarr/api", "http://RADARR:80/api"},
		{"https://radarr.example/x", "https://radarr.example:443/y"},
	} {
		ua, _ := url.Parse(c.a)
		ub, _ := url.Parse(c.b)
		if hostPort(ua) != hostPort(ub) {
			t.Fatalf("%s and %s should be one host", c.a, c.b)
		}
	}
	ua, _ := url.Parse("http://radarr:7878")
	ub, _ := url.Parse("http://radarr:80")
	if hostPort(ua) == hostPort(ub) {
		t.Fatal("another port is another host")
	}
}
