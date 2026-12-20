package server

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// A plan's files are found by the direct fix queue's own rule: the device
// by id or name, its latest report, and the same refusals; a report-wide
// plan also holds the lossy file, which waits for an approval there.
func TestPlanCandidatesFollowTheFixQueueRule(t *testing.T) {
	var db *store.Store
	rig := newRigWithFixWorker(t, "", (&fakeFixer{}).run, func(_ *fixqueue.Config, d *store.Store) { db = d },
		func(cfg *Config) { cfg.Devices = db })
	ctx := context.Background()
	if _, err := rig.api.PlanCandidates(ctx, plans.BuildRequest{Device: "TV"}); !errors.Is(err, plans.ErrUnknownDevice) {
		t.Fatalf("no devices: %v", err)
	}
	_, dev := do(t, "POST", rig.url+"/api/v1/devices", "", `{"name":"Living room TV","profile_id":"p"}`)
	devID, _ := dev["id"].(string)
	if devID == "" {
		t.Fatalf("device: %v", dev)
	}
	if _, err := rig.api.PlanCandidates(ctx, plans.BuildRequest{Device: devID}); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("no report yet: %v", err)
	}
	_, other := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"device_id":"`+devID+`"}`)
	repID := rep["id"].(string)
	do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+repID+`"}`)
	waitDone(t, rig.url, 2)

	b, err := rig.api.PlanCandidates(ctx, plans.BuildRequest{Device: "living room tv"})
	if err != nil || b.DeviceID != devID || b.ReportID != repID || len(b.Refused) != 0 {
		t.Fatalf("by name: %+v %v", b, err)
	}
	got := map[string]plans.Candidate{}
	for _, c := range b.Candidates {
		got[c.Target.SourceID] = c
	}
	mel, fel := got["s-mel"], got["s-fel"]
	if len(got) != 2 || mel.Target.Remedy != fixqueue.RemedyP7MELToP81 || mel.Loss != "" || mel.Target.AnalysedSize <= 0 ||
		fel.Target.Remedy != fixqueue.RemedyP7FELToP81 || !strings.Contains(fel.Loss, "FEL") {
		t.Fatalf("report-wide candidates: %+v", b.Candidates)
	}

	b, err = rig.api.PlanCandidates(ctx, plans.BuildRequest{Device: devID, SourceIDs: []string{"s-mel", "s-plain", "nope"}})
	if err != nil || len(b.Candidates) != 1 || b.Candidates[0].Target.SourceID != "s-mel" || len(b.Refused) != 2 ||
		b.Refused[0].Code != RefuseNotLossless || b.Refused[1].Code != RefuseNotInReport {
		t.Fatalf("named: %+v %v", b, err)
	}
	// A report made for the device's profile alone (as before devices were
	// held by the server) is the device's too; an unknown report is not found.
	if b, err := rig.api.PlanCandidates(ctx, plans.BuildRequest{Device: devID, ReportID: other["id"].(string),
		SourceIDs: []string{"s-mel"}}); err != nil || b.ReportID != other["id"] {
		t.Fatalf("the profile's report: %+v %v", b, err)
	}
	if _, err := rig.api.PlanCandidates(ctx, plans.BuildRequest{Device: devID, ReportID: "nope"}); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("unknown report: %v", err)
	}
}

// Revmux round 02: a report made before the device's profile changed is not
// the device's any more.
func TestAReportIsForTheDevicesCurrentProfileOnly(t *testing.T) {
	dev := store.Device{ID: "d1", ProfileID: "new"}
	for _, c := range []struct {
		device, profile string
		want            bool
	}{{"d1", "new", true}, {"", "new", true}, {"d1", "old", false}, {"", "old", false}, {"d2", "new", false}} {
		if got := reportIsFor(c.device, c.profile, dev); got != c.want {
			t.Errorf("report device %q profile %q: %v, want %v", c.device, c.profile, got, c.want)
		}
	}
}
