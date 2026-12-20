package jellyfin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A recorded shape of GET /Devices (Jellyfin 10.10/12): the device id a
// session carries, the app, its version, the last user and activity.
const devicesAnswer = `{"Items":[
 {"Name":"Living room","CustomName":"","Id":"dev-tv","LastUserName":"viewer","AppName":"Jellyfin Android TV","AppVersion":"0.18.11",
  "LastUserId":"u1","DateLastActivity":"2026-12-08T21:14:03.1234567Z","Capabilities":{}},
 {"Name":"Firefox","CustomName":"Study laptop","Id":"dev-web","LastUserName":"viewer","AppName":"Jellyfin Web","AppVersion":"10.10.3",
  "DateLastActivity":"2026-12-01T08:00:00Z"},
 {"Name":"no app","Id":"dev-x","AppName":""},
 {"Name":"no id","Id":"","AppName":"Some App"}],"TotalRecordCount":4,"StartIndex":0}`

func TestKnownDevicesParsesTheServersDeviceList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/Devices" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("Authorization") != `MediaBrowser Token="k"` {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(devicesAnswer))
	}))
	defer srv.Close()
	got, err := New(srv.URL, "k").KnownDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("a row without an id or an app is no player: %+v", got)
	}
	tv, web := got[0], got[1]
	if tv.DeviceID != "dev-tv" || tv.Name != "Living room" || tv.App != "Jellyfin Android TV" || tv.AppVersion != "0.18.11" ||
		tv.LastUser != "viewer" || !tv.LastActivity.Equal(time.Date(2026, 12, 8, 21, 14, 3, 123456700, time.UTC)) {
		t.Fatalf("%+v", tv)
	}
	if web.Name != "Study laptop" {
		t.Fatalf("the name the owner gave the device on the server wins: %+v", web)
	}
	if _, err := New(srv.URL, "wrong").KnownDevices(context.Background()); err == nil {
		t.Fatal("a refused key gave a list")
	}
}
