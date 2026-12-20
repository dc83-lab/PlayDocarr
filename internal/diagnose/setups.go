package diagnose

import (
	"sort"
	"strings"
)

// Setup is one server × device × playback app combination a shipped profile
// describes, with how strong the claim is — read from the profile's own
// fields, so the tables in the README, the API and the page cannot say more
// than the profile does.
type Setup struct {
	Server     string `json:"server"`
	Device     string `json:"device"`
	App        string `json:"app"`
	AppVersion string `json:"app_version,omitempty"`
	Verified   bool   `json:"verified"`
	CheckedOn  string `json:"checked_on,omitempty"`
	Source     string `json:"source"`
	ProfileID  string `json:"profile_id"`
}

// AnyServer is the Server of a setup whose profile names no server.
const AnyServer = "any"

// Setups lists one row per profile — every profile, verified or not —
// sorted by server, device and app.
func Setups(ps []Profile) []Setup {
	out := make([]Setup, 0, len(ps))
	for _, p := range ps {
		server := p.Server
		if server == "" {
			server = AnyServer
		}
		out = append(out, Setup{Server: server, Device: p.Device, App: p.Client, AppVersion: p.ClientVersion,
			Verified: p.Verified, CheckedOn: p.CheckedOn, Source: p.Source, ProfileID: p.ID})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Server != b.Server {
			return a.Server < b.Server
		}
		if a.Device != b.Device {
			return a.Device < b.Device
		}
		if a.App != b.App {
			return a.App < b.App
		}
		return a.ProfileID < b.ProfileID
	})
	return out
}

// Status is the row's status in words: "Verified (checked YYYY-MM-DD)" or
// "Tested on one device".
func (s Setup) Status() string {
	if !s.Verified {
		return "Tested on one device"
	}
	if s.CheckedOn == "" {
		return "Verified"
	}
	return "Verified (checked " + s.CheckedOn + ")"
}

// AppLabel is the app with its version when the profile names one.
func (s Setup) AppLabel() string {
	if s.AppVersion == "" {
		return s.App
	}
	return s.App + " " + s.AppVersion
}

// SetupsMarkdown renders rows as a Markdown table: Server | Device | App |
// Status, plus "Based on" (the profile's source) when withSource.
func SetupsMarkdown(rows []Setup, withSource bool) string {
	var b strings.Builder
	head, rule := "| Server | Device | App | Status |", "|---|---|---|---|"
	if withSource {
		head, rule = head+" Based on |", rule+"---|"
	}
	b.WriteString(head + "\n" + rule + "\n")
	for _, r := range rows {
		cells := []string{r.Server, r.Device, r.AppLabel(), r.Status()}
		if withSource {
			cells = append(cells, r.Source)
		}
		b.WriteString("|")
		for _, c := range cells {
			b.WriteString(" " + mdCell(c) + " |")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// mdCell keeps a value inside its cell: a pipe is escaped and a line break
// becomes a space.
func mdCell(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.ReplaceAll(s, "|", `\|`)
}
