package server

import (
	"encoding/json"
	"errors"

	"github.com/dc83-lab/playdocarr/internal/store"
)

// SQLReports adapts the SQLite store to the API's report shape.
type SQLReports struct{ DB *store.Store }

const keepReports = 50

func (q SQLReports) SaveReport(r Report) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	sum, err := json.Marshal(r.Summary)
	if err != nil {
		return err
	}
	if err := q.DB.SaveReport(store.ReportRow{ID: r.ID, CreatedAt: r.CreatedAt, ProfileID: r.Profile.ID,
		DeviceID: r.DeviceID, DeviceName: r.DeviceName, Summary: sum, Body: body}); err != nil {
		return err
	}
	return q.DB.PruneReports(keepReports)
}

func (q SQLReports) Report(id string) (*Report, error) {
	row, err := q.DB.Report(id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Report
	return &r, json.Unmarshal(row.Body, &r)
}

func (q SQLReports) Reports(limit int) ([]ReportSummary, error) {
	rows, err := q.DB.Reports(limit)
	if err != nil {
		return nil, err
	}
	out := []ReportSummary{}
	for _, row := range rows {
		s := ReportSummary{ID: row.ID, CreatedAt: row.CreatedAt, ProfileID: row.ProfileID,
			DeviceID: row.DeviceID, DeviceName: row.DeviceName}
		if err := json.Unmarshal(row.Summary, &s.Summary); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}
