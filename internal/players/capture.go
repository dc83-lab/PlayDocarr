package players

import (
	"encoding/json"
	"time"
)

// Capture is one guided capture window: the user asks the doctor to read the
// device report a player's app is about to send, the doctor watches the media
// server's log folder until the window closes, and the user confirms the one
// report it found. Decision: docs/decisions/2026-11-30-device-profile-source-on-jellyfin-12.md.
type Capture struct {
	ID       string    `json:"id"`
	PlayerID string    `json:"player_id"`
	Opened   time.Time `json:"opened"`
	Closes   time.Time `json:"closes"`
	State    string    `json:"state"`
	// CandidateFile is the log file holding the report found in the window;
	// Model and ClientVersion are what that report says, shown to the user
	// before they confirm it.
	CandidateFile string `json:"candidate_file"`
	Model         string `json:"model"`
	ClientVersion string `json:"client_version"`
	// Note is one plain sentence on why the window ended as it did.
	Note string `json:"note"`
	// Baseline is the media server's log listing when the window opened, so
	// that only files new or changed since then are read.
	Baseline json.RawMessage `json:"-"`
}

// Capture window states.
const (
	CaptureWaiting   = "waiting"   // open, no report yet
	CaptureFound     = "found"     // exactly one valid report; waits for the user
	CaptureAmbiguous = "ambiguous" // more than one valid report: rejected
	CaptureInvalid   = "invalid"   // a file appeared but is not a usable report
	CaptureExpired   = "expired"   // nothing arrived before the window closed
	CaptureConfirmed = "confirmed" // the user confirmed; the profile is stored
	CaptureCancelled = "cancelled" // the user closed the window
)
