package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// playdocarr fixes dismiss-complaint closes one complaint and prints it closed; a
// refusal is told as one.
func TestCLIDismissesAComplaint(t *testing.T) {
	var bodies []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/fixes/f1/complaints/c1/dismiss":
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
			fmt.Fprint(w, `{"id":"f1","title":"A film","state":"done","complaints":[
				{"id":"c1","device_id":"dev1","symptom":"no_sound","from":"report","at":"2026-01-02T12:00:00Z",
					"closed":"dismissed","closed_at":"2026-01-05T12:00:00Z","closed_by":"owner","note":"the cable was loose"},
				{"id":"c2","device_id":"dev1","symptom":"stutter","from":"report","at":"2026-01-03T12:00:00Z"}]}`)
		default:
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error":"complaint_closed","message":"this complaint was dismissed already"}`)
		}
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)

	var out bytes.Buffer
	for _, args := range [][]string{
		{"dismiss-complaint", "f1", "c1", "--note", "the cable was loose"},
		{"dismiss-complaint", "--note", "the cable was loose", "f1", "c1"},
	} {
		out.Reset()
		if err := fixesCmd(args, &out); err != nil {
			t.Fatal(err)
		}
		wantText(t, out.String(), "dismissed: A film", "complaint c1: no sound on device dev1, 2026-01-02",
			"closed 2026-01-05", "by owner: the cable was loose", "1 complaint is still open on this copy",
			"nothing was deleted, and this does not say the copy played right")
	}
	if len(bodies) != 2 || bodies[0] != `{"note":"the cable was loose"}` || bodies[1] != bodies[0] {
		t.Errorf("sent %q", bodies)
	}
	if err := fixesCmd([]string{"dismiss-complaint", "f1", "gone"}, &out); err == nil ||
		!strings.Contains(err.Error(), "not dismissed: server answered 409: this complaint was dismissed already") {
		t.Errorf("twice: %v", err)
	}
	for _, args := range [][]string{{"dismiss-complaint"}, {"dismiss-complaint", "f1"}, {"dismiss-complaint", "f1", "c1", "c2"}} {
		if err := fixesCmd(args, &out); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, text := range []string{fixUsage, usage} {
		if !strings.Contains(text, "playdocarr fixes dismiss-complaint FIX_ID COMPLAINT_ID [--note TEXT]") {
			t.Error("playdocarr fixes dismiss-complaint missing from the help")
		}
	}
}

// The fix list names an open complaint with the command that closes it, and
// leaves a dismissed one out.
func TestCLIListsOpenComplaints(t *testing.T) {
	var out bytes.Buffer
	if err := printFixes(&out, []byte(`{"worker":{"on":true},"counts":{"done":1},"fixes":[{"id":"f1","title":"A film","state":"done",
		"complaints":[{"id":"c1","from":"report","symptom":"stutter","closed":"dismissed"},
			{"id":"c2","from":"report","symptom":"no_picture","device_id":"dev1","at":"2026-01-03T12:00:00Z"}]}]}`)); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "open complaint c2: no picture on device dev1, 2026-01-03; to close it: playdocarr fixes dismiss-complaint f1 c2")
	if strings.Contains(out.String(), "c1") {
		t.Errorf("a dismissed complaint is listed:\n%s", out.String())
	}
}
