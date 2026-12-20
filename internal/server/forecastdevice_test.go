package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// addPlayer adds a forecast-ready player of the same app on another box.
func (r *forecastRig) addPlayer(box string) string {
	r.t.Helper()
	pid := players.ID(box, capClient)
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: box, Device: "Example " + box, Client: capClient,
		ClientVersion: capVersion, ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: r.now}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.db.SaveConfirmation(players.Confirmation{ID: pid, DeviceID: box, Client: capClient,
		State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: r.now}); err != nil {
		r.t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"Name":"a","MaxStreamingBitrate":%d,"DirectPlayProfiles":[{"Type":"Video","Container":"mkv"}]}`, forecastBitrate)
	cp, ok := players.NewClientProfile(box, "Example "+box, capClient, capVersion, json.RawMessage(raw), r.now)
	if !ok {
		r.t.Fatal("no profile")
	}
	cp.Origin, cp.PlayerID, cp.Captured = players.OriginClientReport, pid, r.now
	r.save(cp)
	return pid
}

// answerFor stores one player's answer for a file under its current key.
func (r *forecastRig) answerFor(pid, id string, change func(*diagnose.Forecast)) {
	r.t.Helper()
	_, url, _, _ := r.cfg.Media.snapshot()
	targets, err := r.api.forecastTargets("12.4.0", url)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, t := range targets {
		if t.player.ID == pid {
			f := diagnose.Forecast{ForecastKey: t.keyFor(diagnose.File{ItemID: id, SourceID: "s-" + id}), Checked: r.now}
			change(&f)
			if err := r.db.SaveForecast(f); err != nil {
				r.t.Fatal(err)
			}
			return
		}
	}
	r.t.Fatalf("no forecast target %s in %+v", pid, targets)
}

// Two boxes run the same app and their stored answers disagree: a report for
// one device takes only its own players' answers, and a fix asked from that
// report is supported only by that device's evidence. With no device, or a
// device with no player bound, the rule of reportHears holds: every player of
// the app but those bound to another device.
func TestForecastsComeOnlyFromTheDevicesOwnPlayers(t *testing.T) {
	r := newReportRig(t)
	a := r.pid
	b := r.addPlayer("box2")
	loose := r.addPlayer("box3") // bound to no device
	devA, err := r.db.CreateDevice(store.Device{Name: "Living room", ProfileID: "p", PlayerIDs: []string{a}}, r.now)
	if err != nil {
		t.Fatal(err)
	}
	devB, err := r.db.CreateDevice(store.Device{Name: "Study", ProfileID: "p", PlayerIDs: []string{b}}, r.now)
	if err != nil {
		t.Fatal(err)
	}
	bare, err := r.db.CreateDevice(store.Device{Name: "Bedroom", ProfileID: "p"}, r.now)
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.Devices = r.db
	r.api = New(r.cfg)

	// Only box2 says i1 needs a transcode, and was seen transcoding it; box
	// and box3 say it plays.
	r.answerFor(a, "i1", plays)
	r.answerFor(b, "i1", transcodes("VideoRangeTypeNotSupported"))
	r.answerFor(loose, "i1", plays)
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box2", Device: "Example box2", Client: capClient,
		ClientVersion: capVersion, ItemID: "i1", SourceID: "s-i1", Method: "Transcode", LastSeen: r.now}); err != nil {
		t.Fatal(err)
	}

	prof := r.cfg.Profiles[0]
	heard := func(dev *store.Device) string {
		t.Helper()
		fc, err := r.api.reportForecasts(context.Background(), prof, dev)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, f := range fc {
			ids = append(ids, f.PlayerID)
		}
		sort.Strings(ids)
		return strings.Join(ids, ",")
	}
	for name, c := range map[string]struct {
		dev  *store.Device
		want string
	}{
		"device A":         {&devA, a},
		"device B":         {&devB, b},
		"no device":        {nil, loose},
		"device unbound":   {&bare, loose},
		"device not saved": {&store.Device{ID: "gone"}, loose},
	} {
		if got := heard(c.dev); got != c.want {
			t.Errorf("%s: forecasts from %q, want %q", name, got, c.want)
		}
	}

	// Through the API: the report for each device reads its own box.
	report := func(dev store.Device) Report {
		t.Helper()
		w := httptest.NewRecorder()
		r.api.Handler().ServeHTTP(w, localRequest("POST", "/api/v1/reports", strings.NewReader(`{"device_id":"`+dev.ID+`"}`)))
		var rep Report
		if err := json.Unmarshal(w.Body.Bytes(), &rep); w.Code != 201 || err != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return rep
	}
	result := func(rep Report, id string) diagnose.Result {
		for _, x := range rep.Results {
			if x.File.ItemID == id {
				return x
			}
		}
		t.Fatalf("no %s in the report", id)
		return diagnose.Result{}
	}
	repA, repB := report(devA), report(devB)
	if x := result(repA, "i1"); x.Verdict != diagnose.Unknown || x.Findings[0].Code != diagnose.FindingForecastPlays {
		t.Fatalf("device A's report used another box's answer: %+v", x)
	}
	if x := result(repB, "i1"); x.Verdict != diagnose.NoDirectPlay || x.Provenance.Tier == diagnose.TierCommunityProfile {
		t.Fatalf("device B's report did not use its own box: %+v", x)
	}

	// A fix asked from a report is checked against that report's device only.
	file := result(repB, "i1").File
	for name, c := range map[string]struct {
		rep     Report
		players string
		ok      bool
	}{
		"from A's report": {repA, a, false},
		"from B's report": {repB, b, true},
	} {
		dev, err := r.api.reportDevice(&c.rep)
		if err != nil || dev == nil {
			t.Fatalf("%s: %v %v", name, dev, err)
		}
		ev, err := r.api.currentEvidence(context.Background(), prof, dev)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, p := range ev.players {
			ids = append(ids, p.ID)
		}
		if strings.Join(ids, ",") != c.players {
			t.Errorf("%s: evidence from players %v, want %s", name, ids, c.players)
		}
		if got := ev.supports(diagnose.FindingDVProfile7, file); got != c.ok {
			t.Errorf("%s: supported %v, want %v", name, got, c.ok)
		}
	}

	// A report for a device since removed reads as one for no device.
	if err := r.db.DeleteDevice(devB.ID); err != nil {
		t.Fatal(err)
	}
	if dev, err := r.api.reportDevice(&repB); err != nil || dev != nil {
		t.Fatalf("removed device: %v %v", dev, err)
	}
	if dev, err := r.api.reportDevice(&Report{}); err != nil || dev != nil {
		t.Fatalf("no device: %v %v", dev, err)
	}
}
