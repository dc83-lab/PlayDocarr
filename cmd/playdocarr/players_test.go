package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func wantText(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
}

func TestCLIPrintsTheEvidenceOfAReport(t *testing.T) {
	rep := `{"id":"r1","profile":{"id":"p","name":"P","verified":true},"summary":{"files":2},"results":[
		{"file":{"title":"Sample Film (2020)"},"verdict":"will_not_direct_play","findings":[{"reason":"the player cannot play it","remedy":"advice"}]%s}]}`
	var out bytes.Buffer
	if err := printReport(&out, []byte(fmt.Sprintf(rep, `,"evidence":{"ground":"forecast","profile_origin":"client-report",
		"profile_date":"2026-11-29","checked":"2026-11-30","reasons":["HDR type not supported"],"hdr":"sdr"}`))); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "report r1: 2 files for P", "Sample Film (2020)  [will_not_direct_play]", "  - the player cannot play it (advice)\n"+
		"  evidence: forecast, 2026-11-30 (the app's own device report, 2026-11-29) — HDR type not supported; HDR drops to SDR\n")
	out.Reset()
	if err := printReport(&out, []byte(fmt.Sprintf(rep, ""))); err != nil || strings.Contains(out.String(), "evidence") {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestCLIPrintsTheRegressionOfAFix(t *testing.T) {
	var out bytes.Buffer
	if err := printFixes(&out, []byte(`{"worker":{"on":true},"counts":{"done":1},"fixes":[{"id":"f1","title":"Sample Film (2020)","state":"done",
		"regression":{"player_id":"x","player":"Example TV Box","reason":"the copy would drop to SDR on Example TV Box","checked":"2026-11-30T02:00:00Z"}}]}`)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "[done] f1  Sample Film (2020)\n      regression: the copy would drop to SDR on Example TV Box (checked 2026-11-30)\n")
}

func TestCLIPrintsTheScannedTileOfAFix(t *testing.T) {
	var out bytes.Buffer
	if err := printFixes(&out, []byte(`{"worker":{"on":true},"counts":{"done":2},"fixes":[
		{"id":"f1","title":"Sample Film (2020)","state":"done","tile":"separate","default_version":"original","tile_note":"The scan decides."},
		{"id":"f2","title":"Other Film (2021)","state":"done","tile":"not_scanned"}]}`)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "[done] f1  Sample Film (2020)\n      tile after the scan: separate, plays first: original\n      The scan decides.\n")
	wantText(t, out.String(), "[done] f2  Other Film (2021)\n      tile after the scan: not scanned\n")
}

func TestCLIPrintsPlayersAndForecastStatus(t *testing.T) {
	var out bytes.Buffer
	if err := printPlayers(&out, []byte(`{"players":[
		{"id":"a","device":"Example TV Box","client":"Jellyfin for Android TV","client_version":"0.20.1","forecast_ready":true},
		{"id":"b","client":"Other App","forecast_why":"no device report yet"}]}`)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "a  Example TV Box\n    Jellyfin for Android TV 0.20.1\n    forecast: ready\n",
		"b  unnamed device\n    Other App\n    forecast: not ready — no device report yet\n")
	out.Reset()
	if err := printForecastStatus(&out, []byte(`{"on":true,"every_seconds":5,"waiting":{"reason":"window","detail":"outside the work window"},
		"pending":3,"calls":2,"refused":{"strm":1,"live":4},"errors":1,"last_error":"the server answered 500"}`)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "forecasts: on, one question at most every 5s", "waiting: outside the work window\n", "to ask 3, asked 2, errors 1",
		"  not asked (live): 4\n  not asked (strm): 1\n", "last error: the server answered 500")
	for body, want := range map[string]string{
		`{"on":false,"set_by":"settings"}`:    "forecasts: off — turn them on in Settings\n",
		`{"on":false,"set_by":"environment"}`: "forecasts: off — set by PLAYDOCARR_FORECAST in the service's environment\n",
		`{"on":true,"set_by":"settings","every_seconds":5}`: "forecasts: on, one question at most every 5s — set in Settings\n" +
			"to ask 0, asked 0, errors 0\n",
		`{"on":true,"set_by":"environment","every_seconds":5}`: "forecasts: on, one question at most every 5s — set by PLAYDOCARR_FORECAST in the service's environment\n" +
			"to ask 0, asked 0, errors 0\n",
	} {
		out.Reset()
		if err := printForecastStatus(&out, []byte(body)); err != nil || out.String() != want {
			t.Errorf("%s: %v %q", body, err, out.String())
		}
	}
}

func TestCLICapturesADeviceReport(t *testing.T) {
	state, closes := "", time.Now().Add(10*time.Minute).UTC().Format(time.RFC3339)
	var asked []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asked = append(asked, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1")+" "+string(b))
		switch {
		case r.URL.Path == "/api/v1/forecast/status":
			fmt.Fprint(w, `{"on":false}`)
			return
		case r.Method == "GET" && state == "":
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":"no_capture","message":"no capture window was opened for this player"}`)
			return
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/confirm"):
			state = "confirmed"
		case r.Method == "POST":
			state = "waiting"
		}
		model := ""
		if state == "found" {
			model = "Example TV Box"
		}
		fmt.Fprintf(w, `{"state":%q,"closes":%q,"model":%q,"client_version":"0.20.1"}`, state, closes, model)
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	run := func(wantAsked string, args ...string) string {
		t.Helper()
		asked = nil
		var out bytes.Buffer
		if err := playersCmd(args, &out); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(asked, ";"); got != wantAsked {
			t.Fatalf("asked %q, want %q", got, wantAsked)
		}
		return out.String()
	}
	wantText(t, run("GET /players/a/profile-capture ;POST /players/a/profile-capture ", "capture", "a"), "capture window: waiting", "Report playback capabilities to server")
	// An open window is shown, not opened twice.
	run("GET /players/a/profile-capture ", "capture", "a")
	state = "found"
	wantText(t, run("GET /players/a/profile-capture ", "capture", "a"), "report found: Example TV Box, app version 0.20.1",
		`playdocarr players capture a --confirm "Example TV Box"`)
	wantText(t, run(`POST /players/a/profile-capture/confirm {"model":"Example TV Box"}`, "capture", "a", "--confirm", "Example TV Box"),
		"confirmed: Example TV Box")
	// A finished window is followed by a new one.
	wantText(t, run("GET /players/a/profile-capture ;POST /players/a/profile-capture ", "capture", "a"), "waiting")
	wantText(t, run("GET /players/a/profile-capture ", "capture", "a", "--json"), `"state":"waiting"`)

	asked = nil
	for _, args := range [][]string{{"capture"}, {"capture", "--confirm", "x"}, {"capture", "a", "--confirm", " "}, {"capture", "a", "b"}, {"forget", "a"}} {
		if err := playersCmd(args, io.Discard); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("a refused command asked the server: %v", asked)
	}
	var out bytes.Buffer
	if err := forecastCmd([]string{"status"}, &out); err != nil || !strings.Contains(out.String(), "forecasts: off") {
		t.Fatalf("%v %s", err, out.String())
	}
	if err := forecastCmd(nil, io.Discard); err == nil {
		t.Fatal("playdocarr forecast without status accepted")
	}
}
