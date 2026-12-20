package server

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/work"
)

// openWork is the work-settings body the rigs PUT to let a fix run at once:
// the lossless consent, and a window that stays open for the whole test.
//
// A window always has an end, so it is shut for at least one minute a day.
// A fixed 00:00–23:59 is shut from 23:59 to midnight on the real clock, and a
// test run in that minute waited for the window and failed. Here the shut
// minute is twelve hours away from the moment the test starts, so no test
// run can reach it.
func openWork() string { return openWorkAt(time.Now()) }

// openWorkAt is openWork for a test that starts at now (local wall clock,
// as the fix queue reads it).
func openWorkAt(now time.Time) string {
	shut := now.Add(12 * time.Hour)
	m := shut.Hour()*60 + shut.Minute()
	hhmm := func(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }
	return fmt.Sprintf(`{"window_start":%q,"window_end":%q,"lossless_consent":{"granted":true}}`,
		hhmm((m+1)%(24*60)), hhmm(m))
}

// The rig's window holds through the last minute of the day, where the old
// 00:00–23:59 window shut, and for hours after the test starts.
func TestOpenWorkHoldsAtTheEndOfTheDay(t *testing.T) {
	for _, start := range []time.Time{
		time.Date(2026, 12, 10, 23, 59, 30, 0, time.Local),
		time.Date(2026, 12, 10, 23, 59, 0, 0, time.Local),
		time.Date(2026, 12, 10, 0, 0, 0, 0, time.Local),
		time.Date(2026, 12, 10, 11, 59, 30, 0, time.Local), // the shut minute is then 23:59
		time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local),
	} {
		ws := workSettingsOf(t, openWorkAt(start))
		for d := time.Duration(0); d <= 6*time.Hour; d += 30 * time.Second {
			if open, why, _ := work.Open(start.Add(d), ws); !open {
				t.Fatalf("started %s: shut at %s (%s): %+v", start.Format("15:04:05"), start.Add(d).Format("15:04:05"), why, ws)
			}
		}
	}
	// The window this replaces shuts at 23:59:30: the failure the rig avoids.
	old := workSettingsOf(t, `{"window_start":"00:00","window_end":"23:59","lossless_consent":{"granted":true}}`)
	if open, _, _ := work.Open(time.Date(2026, 12, 10, 23, 59, 30, 0, time.Local), old); open {
		t.Fatal("00:00–23:59 is open at 23:59:30; the test no longer shows the failure it guards against")
	}
}

func workSettingsOf(t *testing.T, body string) work.Settings {
	t.Helper()
	ws := work.Defaults()
	if err := json.Unmarshal([]byte(body), &ws); err != nil {
		t.Fatal(err)
	}
	ws.LosslessConsent = work.Consent{} // the server stamps the time; the window is what is checked here
	if err := ws.Validate(); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return ws
}
