package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// planReportScan is how many of the newest reports are looked through for
// the latest one of a device.
const planReportScan = 200

// PlanCandidates finds the files of a proposed plan (plans.Config.Build): the
// device by id or name, its report (the named one, or its latest), and the
// files a fix may be asked for, by the same rule as the direct fix queue
// (fixCandidates). A report-wide plan also holds the report's lossy files:
// they wait for an approval there.
func (s *Server) PlanCandidates(ctx context.Context, q plans.BuildRequest) (plans.Built, error) {
	dev, err := s.deviceByRef(q.Device)
	if err != nil {
		return plans.Built{}, err
	}
	rep, err := s.planReport(dev, q.ReportID)
	if err != nil {
		return plans.Built{}, err
	}
	cands, refused, err := s.fixCandidates(ctx, rep, q.SourceIDs, true)
	var se storeError
	switch {
	case errors.As(err, &se):
		return plans.Built{}, err
	case err != nil:
		return plans.Built{}, mediaError{err}
	}
	out := plans.Built{DeviceID: dev.ID, DeviceName: dev.Name, ReportID: rep.ID, Refused: refused}
	if out.Refused == nil {
		out.Refused = []fixqueue.Refused{}
	}
	for _, c := range cands {
		out.Candidates = append(out.Candidates, plans.Candidate{Target: c.Target, Loss: c.Loss, Adds: c.Adds, Choice: c.Choice})
	}
	return out, nil
}

// deviceByRef is the named device with that id or, failing that, that name
// (letter case aside).
func (s *Server) deviceByRef(ref string) (store.Device, error) {
	if s.cfg.Devices == nil || ref == "" {
		return store.Device{}, plans.ErrUnknownDevice
	}
	devs, err := s.cfg.Devices.Devices()
	if err != nil {
		return store.Device{}, storeError{err}
	}
	for _, d := range devs {
		if d.ID == ref {
			return d, nil
		}
	}
	for _, d := range devs {
		if strings.EqualFold(d.Name, ref) {
			return d, nil
		}
	}
	return store.Device{}, plans.ErrUnknownDevice
}

// reportIsFor: the report was made for the device's current profile, and for
// the device itself or, while the device has no player bound, for no device
// (such a report heard the same players). A report for no device leaves out
// every bound player, so it is not the report of a device with players. A
// report from before the device's profile changed is not its.
func reportIsFor(deviceID, profileID string, dev store.Device) bool {
	return profileID == dev.ProfileID && (deviceID == dev.ID || (deviceID == "" && len(dev.PlayerIDs) == 0))
}

// planReport is the named report, which must be the device's, or the
// device's latest report.
func (s *Server) planReport(dev store.Device, id string) (*Report, error) {
	if id == "" {
		rows, err := s.cfg.Reports.Reports(planReportScan)
		if err != nil {
			return nil, storeError{err}
		}
		for _, r := range rows {
			if reportIsFor(r.DeviceID, r.ProfileID, dev) {
				id = r.ID
				break
			}
		}
		if id == "" {
			return nil, fmt.Errorf("%w: there is no report for this device yet; make one first", plans.ErrNotFound)
		}
	}
	rep, err := s.cfg.Reports.Report(id)
	switch {
	case err != nil:
		return nil, storeError{err}
	case rep == nil:
		return nil, fmt.Errorf("%w: no such report", plans.ErrNotFound)
	case !reportIsFor(rep.DeviceID, rep.Profile.ID, dev):
		return nil, fmt.Errorf("%w: the report was made for another device", plans.ErrNotFound)
	}
	return rep, nil
}
