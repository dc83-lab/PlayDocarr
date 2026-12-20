package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// The device commands against a real server: add, list, set by name, a
// second device made the default, the server's refusals passed on, rm.
func TestCLIDeviceCommandsAgainstTheServer(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	api := httptest.NewServer(server.New(server.Config{Profiles: []diagnose.Profile{{ID: "tv", Name: "Example TV"}, {ID: "box", Name: "Example Box"}},
		Observed: db, Players: db, Devices: db, Tokens: db, Audit: db, Version: "t"}).Handler())
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	t.Setenv("PLAYDOCARR_API_TOKEN", "")

	var out bytes.Buffer
	if err := deviceCmd([]string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "no devices yet: playdocarr device add NAME --profile ID")

	out.Reset()
	if err := deviceCmd([]string{"add", "Living-room TV", "--profile", "tv"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), `created: `, `"Living-room TV"  [default]`, "profile: Example TV", "players: none bound")

	out.Reset()
	if err := deviceCmd([]string{"add", "Bedroom", "--profile", "box"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "[default]") {
		t.Fatalf("a second device became the default:\n%s", out.String())
	}

	// set by name, letter case ignored; the default moves.
	out.Reset()
	if err := deviceCmd([]string{"set", "bedroom", "--name", "Bedroom box", "--default"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), `changed: `, `"Bedroom box"  [default]`, "profile: Example Box")

	out.Reset()
	if err := deviceCmd([]string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "[default]") != 1 || !strings.Contains(out.String(), `"Bedroom box"  [default]`) {
		t.Fatalf("list:\n%s", out.String())
	}

	// The server's refusals reach the user.
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "living-room tv", "--profile", "tv"}, "409"},
		{[]string{"add", "Bad/name", "--profile", "tv"}, "400"},
		{[]string{"add", "Spare", "--profile", "nope"}, `no device profile "nope" in the catalogue`},
		{[]string{"set", "Bedroom box", "--player", "never-seen"}, "400"},
		{[]string{"set", "Bedroom box"}, "nothing to change"},
		{[]string{"set", "Bedroom box", "--player", "x", "--no-players"}, "cannot go together"},
		{[]string{"add", "Spare"}, "--profile is required"},
		{[]string{"set", "Nobody", "--default"}, `no device with the id or name "Nobody"`},
		{[]string{"rm"}, "usage:"},
		{[]string{"frobnicate"}, "usage:"},
	} {
		out.Reset()
		if err := deviceCmd(c.args, &out); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}

	// rm of the default: the oldest remaining device becomes it.
	out.Reset()
	if err := deviceCmd([]string{"rm", "Bedroom box"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), `deleted: `, `"Bedroom box"; its players and reports stay`, `"Living-room TV"  [default]`)

	// --json passes the API answer through.
	out.Reset()
	if err := deviceCmd([]string{"list", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var a struct {
		Devices []map[string]any `json:"devices"`
	}
	if err := json.Unmarshal(out.Bytes(), &a); err != nil || len(a.Devices) != 1 || a.Devices[0]["name"] != "Living-room TV" {
		t.Fatalf("%v %s", err, out.String())
	}
}

// A read token lists devices and is refused a change.
func TestCLIDeviceWritesNeedAnOwner(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	api := httptest.NewServer(server.New(server.Config{Profiles: []diagnose.Profile{{ID: "tv", Name: "Example TV"}},
		Observed: db, Players: db, Devices: db, Tokens: db, Audit: db, Version: "t"}).Handler())
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	t.Setenv("PLAYDOCARR_API_TOKEN", "")
	var out bytes.Buffer
	if err := tokenCmd([]string{"create", "viewer", "--role", "read"}, &out); err != nil {
		t.Fatal(err)
	}
	secret := strings.Split(out.String(), "\n")[1]
	if err := deviceCmd([]string{"add", "TV", "--profile", "tv"}, &out); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLAYDOCARR_API_TOKEN", secret)
	out.Reset()
	if err := deviceCmd([]string{"list"}, &out); err != nil || !strings.Contains(out.String(), `"TV"  [default]`) {
		t.Fatalf("%v %s", err, out.String())
	}
	if err := deviceCmd([]string{"set", "TV", "--name", "Other"}, &out); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a read token changed a device: %v", err)
	}
}

// playdocarr report sends profile_id, device_id (a name resolved to its id) or
// neither, and prints the device's name before the profile's.
func TestCLIReportByDevice(t *testing.T) {
	var bodies []map[string]string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/devices":
			io.WriteString(w, `{"devices":[{"id":"0123456789abcdef","name":"Living-room TV","profile_id":"tv","is_default":true,"players":[]}],"recording":true}`)
		case r.Method == "POST" && r.URL.Path == "/api/v1/reports":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			bodies = append(bodies, b)
			w.WriteHeader(201)
			io.WriteString(w, `{"id":"r1","profile":{"id":"tv","name":"Example TV","verified":true},"device_id":"0123456789abcdef","device_name":"Living-room TV","summary":{"files":3},"results":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	t.Setenv("PLAYDOCARR_API_TOKEN", "")
	for _, args := range [][]string{{"--device", "living-room tv", "--json"}, {"--device", "0123456789abcdef", "--json"}, {"--json"}, {"--profile", "tv", "--json"}} {
		if err := report(args); err != nil {
			t.Fatal(args, err)
		}
	}
	want := []string{`map[device_id:0123456789abcdef]`, `map[device_id:0123456789abcdef]`, `map[]`, `map[profile_id:tv]`}
	if len(bodies) != len(want) {
		t.Fatalf("%v", bodies)
	}
	for i, b := range bodies {
		if got := fmt.Sprint(b); got != want[i] {
			t.Errorf("request %d sent %s, want %s", i, got, want[i])
		}
	}
	if err := report([]string{"--device", "x", "--profile", "tv"}); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("both: %v", err)
	}
	if err := report([]string{"--device", "Kitchen"}); err == nil || !strings.Contains(err.Error(), `"Kitchen"`) {
		t.Fatalf("unknown device: %v", err)
	}
	var out bytes.Buffer
	if err := printReport(&out, []byte(`{"id":"r1","profile":{"id":"tv","name":"Example TV","verified":true},"device_name":"Living-room TV","summary":{"files":3}}`)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "report r1: 3 files for Living-room TV (Example TV)")
}
