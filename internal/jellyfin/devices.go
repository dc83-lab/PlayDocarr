package jellyfin

import (
	"context"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// deviceInfo is one entry of GET /Devices. Id is the device id a session of
// that device carries (DeviceId); AppName is the session's Client.
type deviceInfo struct {
	ID               string `json:"Id"`
	Name             string `json:"Name"`
	CustomName       string `json:"CustomName"`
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
	return knownDevices(resp.Items), nil
}

func knownDevices(items []deviceInfo) []mediaserver.KnownDevice {
	out := make([]mediaserver.KnownDevice, 0, len(items))
	for _, d := range items {
		if d.ID == "" || d.AppName == "" {
			continue
		}
		name := d.Name
		if d.CustomName != "" {
			name = d.CustomName
		}
		out = append(out, mediaserver.KnownDevice{DeviceID: d.ID, Name: name, App: d.AppName, AppVersion: d.AppVersion,
			LastUser: d.LastUserName, LastActivity: mediaserver.ServerTime(d.DateLastActivity)})
	}
	return out
}

var _ mediaserver.DeviceLister = (*Client)(nil)
