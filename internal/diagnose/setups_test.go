package diagnose

import "testing"

func TestSetupsOneRowPerProfileSorted(t *testing.T) {
	ps := []Profile{
		{ID: "c", Server: "plex", Device: "Box", Client: "Plex app", ClientVersion: "1.0", Source: "rig"},
		{ID: "b", Server: "jellyfin", Device: "Stick", Client: "Jellyfin app", Verified: true, CheckedOn: "2026-12-01", Source: "two reports"},
		{ID: "a", Server: "jellyfin", Device: "Box", Client: "Jellyfin app", Source: "history"},
		{ID: "d", Device: "Box", Client: "Any app", Source: "spec"},
	}
	got := Setups(ps)
	want := []string{"d", "a", "b", "c"} // "any" < "jellyfin" < "plex"; then device
	if len(got) != len(want) {
		t.Fatalf("%d rows", len(got))
	}
	for i, id := range want {
		if got[i].ProfileID != id {
			t.Errorf("row %d: %s, want %s", i, got[i].ProfileID, id)
		}
	}
	if got[0].Server != AnyServer {
		t.Errorf("empty server: %q", got[0].Server)
	}
	if got[3].App != "Plex app" || got[3].AppVersion != "1.0" || got[3].AppLabel() != "Plex app 1.0" || got[1].AppLabel() != "Jellyfin app" {
		t.Errorf("app: %+v", got[3])
	}
	if got[2].Status() != "Verified (checked 2026-12-01)" || got[1].Status() != "Tested on one device" {
		t.Errorf("status: %q %q", got[2].Status(), got[1].Status())
	}
	if (Setup{Verified: true}).Status() != "Verified" {
		t.Error("verified without date")
	}
}

func TestSetupsMarkdown(t *testing.T) {
	rows := []Setup{
		{Server: "jellyfin", Device: "Box | 4K", App: "App", AppVersion: "2", Source: "a|b\nc"},
		{Server: "plex", Device: "Stick", App: "P", Verified: true, CheckedOn: "2026-12-09", Source: "rig"},
	}
	short := SetupsMarkdown(rows, false)
	wantShort := "| Server | Device | App | Status |\n|---|---|---|---|\n" +
		"| jellyfin | Box \\| 4K | App 2 | Tested on one device |\n" +
		"| plex | Stick | P | Verified (checked 2026-12-09) |\n"
	if short != wantShort {
		t.Errorf("short:\n%s\nwant:\n%s", short, wantShort)
	}
	long := SetupsMarkdown(rows, true)
	wantLong := "| Server | Device | App | Status | Based on |\n|---|---|---|---|---|\n" +
		"| jellyfin | Box \\| 4K | App 2 | Tested on one device | a\\|b c |\n" +
		"| plex | Stick | P | Verified (checked 2026-12-09) | rig |\n"
	if long != wantLong {
		t.Errorf("long:\n%s\nwant:\n%s", long, wantLong)
	}
	if SetupsMarkdown(nil, false) != "| Server | Device | App | Status |\n|---|---|---|---|\n" {
		t.Error("empty")
	}
}
