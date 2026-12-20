package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// Real error texts, as the packages and Go's HTTP client write them, and
// what a person reads in the answer.
func TestClientMessageDropsPackagePrefixesAndTransportText(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"fixqueue: no such fix", "no such fix"},
		{"fixqueue: a purge run is in progress", "a purge run is in progress"},
		{"fixes: replacing is not enabled in this version", "replacing is not enabled in this version"},
		{"notify: webhook url must be an http or https url", "webhook url must be an http or https url"},
		{"store: plans: no such plan", "no such plan"},
		{"load the plan: store: sql: database is locked", "load the plan: database is locked"},
		{"swap: undo: the copy changed since it was published", "undo: the copy changed since it was published"},
		{"jellyfin: GET /System/Info: HTTP 500", "GET /System/Info: HTTP 500"},
		{`jellyfin: Get "http://10.1.2.3:8096/System/Info": dial tcp 10.1.2.3:8096: connect: connection refused`,
			"the server refused the connection"},
		{`plex: Get "http://plex.lan:32400/library/sections?X-Plex-Token=abc": dial tcp: lookup plex.lan on 127.0.0.11:53: no such host`,
			"the address was not found"},
		{`emby: Get "https://media.example:8920/System/Info": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`,
			"the server did not answer in time"},
		{`list the library: jellyfin: Get "https://m:8920/Items": tls: failed to verify certificate: x509: certificate signed by unknown authority`,
			"list the library: the secure (https) connection failed"},
		{`read tcp 172.17.0.2:40112->10.1.2.3:8096: read: connection reset by peer`, "the connection was cut off"},
		{`jellyfin: Get "http://m:8096/Sessions": EOF`, "the connection was cut off"},
		{`jellyfin: Get "http://m:8096/Sessions": net/http: request canceled`, "the connection failed"},
		{"store: ", "something went wrong; the service's log has the details"},
		// Left alone: a field name, a sentence with a colon, a word that is
		// not a package.
		{"window.start: must be a time as HH:MM, 00:00 to 23:59", "window.start: must be a time as HH:MM, 00:00 to 23:59"},
		{"label: must be 1 to 40 bytes", "label: must be 1 to 40 bytes"},
		{"fixes are off: no library folders are set; tools missing", "fixes are off: no library folders are set; tools missing"},
		{"the plan changed since it was shown", "the plan changed since it was shown"},
	} {
		if got := clientMessage(c.in); got != c.want {
			t.Errorf("clientMessage(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
		if got := clientMessage(c.in); strings.Contains(got, "10.1.2.3") || strings.Contains(got, "X-Plex-Token") {
			t.Errorf("clientMessage(%q) kept transport text: %q", c.in, got)
		}
	}
}

// Every package of this module is a prefix the boundary drops: a new package
// is added to codePrefixes with it.
func TestCodePrefixesNameEveryPackage(t *testing.T) {
	dirs, err := os.ReadDir("..")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if d.IsDir() && !codePrefixes[d.Name()] {
			t.Errorf("package %s is not in codePrefixes", d.Name())
		}
	}
}

// writeJSON cleans the message of an error answer, keeps the rest of the
// body, and logs the full text through the request's audit writer.
func TestErrorAnswerIsCleanedAndTheLogKeepsTheFullError(t *testing.T) {
	var logged []string
	rec := httptest.NewRecorder()
	w := &auditWriter{ResponseWriter: rec, req: "PUT /api/v1/settings/work",
		logf: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }}
	writeJSON(w, 409, map[string]any{"error": "busy", "message": "fixqueue: a purge run is in progress", "run": 7})
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["message"] != "a purge run is in progress" || body["error"] != "busy" || body["run"] != float64(7) {
		t.Fatalf("answer = %v", body)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "PUT /api/v1/settings/work answered 409 busy: fixqueue: a purge run is in progress") {
		t.Fatalf("log = %q", logged)
	}

	// writeErr goes through the same boundary; a clean message is not logged.
	logged, rec = nil, httptest.NewRecorder()
	w.ResponseWriter = rec
	writeErr(w, 500, "store_error", "store: sql: database is locked")
	if !strings.Contains(rec.Body.String(), `"message":"database is locked"`) || len(logged) != 1 {
		t.Fatalf("answer %s, log %q", rec.Body.String(), logged)
	}
	logged = nil
	writeErr(w, 400, "bad_request", "body must be JSON")
	if len(logged) != 0 {
		t.Fatalf("a clean message was logged: %q", logged)
	}

	// A success answer is never touched.
	rec = httptest.NewRecorder()
	writeJSON(rec, 200, map[string]string{"message": "store: kept as is"})
	if !strings.Contains(rec.Body.String(), "store: kept as is") {
		t.Fatalf("200 answer changed: %s", rec.Body.String())
	}
}
