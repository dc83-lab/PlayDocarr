package emby

import (
	"context"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// deviceInfo is one entry of GET /Devices (Emby's OpenAPI document, server
// 4.10). Emby keeps its own Id for the row and the id the app sent as
// ReportedDeviceId; a session's DeviceId is the reported one.
type deviceInfo struct {
	ID               string `json:"Id"`
	ReportedDeviceID string `json:"ReportedDeviceId"`
	Name             string `json:"Name"`
	AppName          string `json:"AppName"`
	AppVersion       string `json:"AppVersion"`
	LastUserName     string `json:"LastUserName"`
	DateLastActivity string `json:"DateLastActivity"`
}

// devicesPage is the answer of GET /Devices.
type devicesPage struct {
	Items []deviceInfo `json:"Items"`
}

// KnownDevices lists every device that ever signed in to the server, so a
// player can be chosen before the doctor has seen it play. It only reads.
func (c *Client) KnownDevices(ctx context.Context) ([]mediaserver.KnownDevice, error) {
	var resp devicesPage
	if err := c.get(ctx, "/Devices", nil, &resp); err != nil {
		return nil, err
	}
	out := make([]mediaserver.KnownDevice, 0, len(resp.Items))
	for _, d := range resp.Items {
		id := d.ReportedDeviceID
		if id == "" {
			id = d.ID
		}
		if id == "" || d.AppName == "" {
			continue
		}
		out = append(out, mediaserver.KnownDevice{DeviceID: id, Name: d.Name, App: d.AppName, AppVersion: d.AppVersion,
			LastUser: d.LastUserName, LastActivity: mediaserver.ServerTime(d.DateLastActivity)})
	}
	return out, nil
}

var _ mediaserver.DeviceLister = (*Client)(nil)
