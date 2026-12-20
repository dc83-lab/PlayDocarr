package jellyfin

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

var _ mediaserver.LogReader = (*Client)(nil)

func TestLogsListsAndReadsWithTheKeyInTheHeaderOnly(t *testing.T) {
	const name = "upload_App & Co_1.0_20261130100000_x.log"
	big := bytes.Repeat([]byte("a"), mediaserver.MaxLogRead+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != `MediaBrowser Token="k"` || r.URL.Query().Get("api_key") != "" {
			t.Errorf("%s %s %v", r.Method, r.URL, r.Header)
		}
		switch r.URL.Path + "?" + r.URL.Query().Get("name") {
		case "/System/Logs?":
			w.Write([]byte(`[{"DateCreated":"2026-11-30T10:00:00.1234567Z","DateModified":"2026-11-30T10:00:01Z","Size":7,"Name":"` + name + `"}]`))
		case "/System/Logs/Log?" + name:
			w.Write([]byte("a text\n"))
		case "/System/Logs/Log?max.log":
			w.Write(big[:mediaserver.MaxLogRead])
		case "/System/Logs/Log?big.log":
			w.Write(big)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, ctx := New(srv.URL, "k"), context.Background()

	fs, err := c.Logs(ctx)
	if err != nil || len(fs) != 1 {
		t.Fatalf("%v %v", fs, err)
	}
	if f := fs[0]; f.Name != name || f.Size != 7 || !f.Modified.Equal(time.Date(2026, 11, 30, 10, 0, 1, 0, time.UTC)) || f.Created.IsZero() {
		t.Fatalf("%+v", f)
	}
	if b, err := c.Log(ctx, name); err != nil || string(b) != "a text\n" {
		t.Fatalf("%q %v", b, err)
	}
	if b, err := c.Log(ctx, "max.log"); err != nil || len(b) != mediaserver.MaxLogRead {
		t.Fatalf("%d %v", len(b), err)
	}
	if _, err := c.Log(ctx, "big.log"); !errors.Is(err, mediaserver.ErrLogTooLarge) {
		t.Fatalf("over the cap: %v", err)
	}
	if _, err := c.Log(ctx, "gone.log"); err == nil {
		t.Fatal("a missing file must be an error")
	}
}

func TestLogRefusesPathLikeNamesWithoutARequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a request was made: %s", r.URL)
	}))
	defer srv.Close()
	for _, name := range []string{"", "..", "../system.xml", "a/b.log", `a\b.log`, "upload_..log"} {
		if _, err := New(srv.URL, "k").Log(context.Background(), name); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
}
