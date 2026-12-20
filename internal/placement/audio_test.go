package placement

import (
	"testing"
	"time"
)

// The approval of added audio tracks is off by default and its time is the
// server's: stamped when it turns on, kept while it stays on, cleared when
// it turns off, whatever a client sent.
func TestAddAudioTracksApprovalStamp(t *testing.T) {
	if Defaults().AddAudioTracks {
		t.Fatal("on by default")
	}
	now := time.Date(2026, 12, 10, 3, 4, 5, 600, time.UTC)
	client := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	off := Defaults()
	on := off
	on.AddAudioTracks, on.AddAudioTracksSince = true, &client
	got := on.StampAudioApproval(off, now)
	if got.AddAudioTracksSince == nil || !got.AddAudioTracksSince.Equal(now.Truncate(time.Second)) {
		t.Fatalf("turned on: %v", got.AddAudioTracksSince)
	}
	again := on.StampAudioApproval(got, now.Add(time.Hour))
	if !again.AddAudioTracksSince.Equal(*got.AddAudioTracksSince) {
		t.Fatalf("kept: %v", again.AddAudioTracksSince)
	}
	off.AddAudioTracksSince = &client
	if x := off.StampAudioApproval(got, now); x.AddAudioTracksSince != nil {
		t.Fatalf("turned off: %v", x.AddAudioTracksSince)
	}
}
