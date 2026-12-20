package jellyfin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// The log folder is read for one thing only: the device report an app
// uploads there when its user presses "Report playback capabilities to server" (decision
// 2026-11-30-device-profile-source-on-jellyfin-12).

type logFile struct {
	Name         string    `json:"Name"`
	DateCreated  time.Time `json:"DateCreated"`
	DateModified time.Time `json:"DateModified"`
	Size         int64     `json:"Size"`
}

// Logs lists the server's log folder.
func (c *Client) Logs(ctx context.Context) ([]mediaserver.LogFile, error) {
	var fs []logFile
	if err := c.get(ctx, "/System/Logs", nil, &fs); err != nil {
		return nil, err
	}
	out := make([]mediaserver.LogFile, 0, len(fs))
	for _, f := range fs {
		out = append(out, mediaserver.LogFile{Name: f.Name, Created: f.DateCreated, Modified: f.DateModified, Size: f.Size})
	}
	return out, nil
}

// Log reads one file of the log folder, at most mediaserver.MaxLogRead
// bytes; a larger one is refused.
func (c *Client) Log(ctx context.Context, name string) ([]byte, error) {
	if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return nil, errors.New("jellyfin: not a log file name")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.BaseURL+"/System/Logs/Log?"+url.Values{"name": {name}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+c.APIKey+`"`)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("jellyfin: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("jellyfin: GET /System/Logs/Log: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, mediaserver.MaxLogRead+1))
	if err != nil {
		return nil, fmt.Errorf("jellyfin: %w", err)
	}
	if len(b) > mediaserver.MaxLogRead {
		return nil, mediaserver.ErrLogTooLarge
	}
	return b, nil
}
