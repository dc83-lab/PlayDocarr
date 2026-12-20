package share

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
)

const (
	jfProfile = "google-tv-streamer-4k.jellyfin-androidtv"
	jfApp     = "Jellyfin for Android TV"
)

// profile is an invented rule set under a shipped id: mkv/mp4, HEVC and
// H.264, E-AC-3 and AAC, Dolby Vision 8 only.
func profile(id string) diagnose.Profile {
	return diagnose.Profile{ID: id, Name: "Example", Tier: diagnose.TierCommunityProfile, Source: "test",
		Containers: []string{"mkv", "mp4"}, VideoCodecs: []string{"hevc", "h264"}, AudioCodecs: []string{"eac3", "aac"},
		DVProfiles: []int{8}}
}

func player(deviceID, client, version, profileID string) players.Player {
	return players.Player{ID: players.ID(deviceID, client), DeviceID: deviceID, Device: "Example Box", Client: client,
		ClientVersion: version, State: players.StateMine, OpensIn: players.OpensInApp, ProfileID: profileID}
}

func file(item, container, codec string, depth int, rng string, dv int, audio string) diagnose.File {
	return diagnose.File{ItemID: item, SourceID: "s-" + item, Title: "Invented Film " + item,
		Path: "/media/films/" + item + ".mkv", Container: container, Size: 1000, MTime: 7,
		Video: &diagnose.Video{Codec: codec, Range: rng, BitDepth: depth, DVProfile: dv},
		Audio: []diagnose.Audio{{Codec: audio, Default: true}}}
}

func observe(p players.Player, f diagnose.File, method string, reasons ...string) diagnose.Observation {
	return diagnose.Observation{DeviceID: p.DeviceID, Device: p.Device, Client: p.Client, ClientVersion: p.ClientVersion,
		ItemID: f.ItemID, SourceID: f.SourceID, Method: method, Reasons: reasons, LastSeen: time.Unix(100, 0)}
}

// keys are the players' current forecast keys, under one server version.
func keys(ps ...players.Player) map[string]diagnose.ForecastKey {
	out := map[string]diagnose.ForecastKey{}
	for _, p := range ps {
		out[p.ID] = diagnose.ForecastKey{PlayerID: p.ID, ProfileFingerprint: "fp-1", ClientVersion: p.ClientVersion,
			ServerVersion: "10.11.0", Scenario: diagnose.Scenario(80_000_000, true)}
	}
	return out
}

// forecast is an answer under the player's current key.
func forecast(p players.Player, f diagnose.File, direct bool, reasons ...string) diagnose.Forecast {
	k := keys(p)[p.ID]
	k.ItemID, k.SourceID, k.FileSize, k.FileMTime = f.ItemID, f.SourceID, f.Size, f.MTime
	fc := diagnose.Forecast{ForecastKey: k, DirectPlay: direct, Transcode: !direct,
		Reasons: reasons, HDROutcome: diagnose.HDRKept, Checked: time.Unix(200, 0)}
	if direct {
		fc.HDROutcome = diagnose.HDRNone
	}
	return fc
}

// walk checks every string of the encoded JSON against the allow-list of the
// field it stands in; an array element counts as its array's field.
func walk(t *testing.T, field string, v any) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			walk(t, k, e)
		}
	case []any:
		for _, e := range x {
			walk(t, field, e)
		}
	case string:
		if !AllowedValue(field, x) {
			t.Errorf("field %q carries %q, outside the allow-list", field, x)
		}
	case float64, bool, nil:
	default:
		t.Errorf("field %q: unexpected %T", field, v)
	}
}

func checkAllowed(t *testing.T, rep Report) []byte {
	t.Helper()
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	walk(t, "", doc)
	return b
}

func TestAllowedValueRefusesUnknownFields(t *testing.T) {
	if AllowedValue("title", Unknown) || AllowedValue("", "x") || AllowedValue("path", "unknown") {
		t.Fatal("a field outside the report allowed a value")
	}
	if !AllowedValue("app_version", "0.20.1") || AllowedValue("app_version", "0.20.1 beta") ||
		AllowedValue("app_version", "1.2.3.4.5") || !AllowedValue("service", "0.1.0-dev") ||
		AllowedValue("service", "0.1.0-5-gabcdef") {
		t.Fatal("version patterns")
	}
	// Four numbers of 0..255 read as an IPv4 address; a build number past 255 does not.
	if AllowedValue("version", "192.0.2.44") || AllowedValue("service", "10.0.0.1-rc1") ||
		!AllowedValue("version", "1.41.3.9314") {
		t.Fatal("address-like versions")
	}
}

// Only a Plex server's version loses its build suffix; any other suffix names
// another version, so it is never cut off.
func TestVersionsKeepTheirSuffixOrAreUnknown(t *testing.T) {
	for v, want := range map[string]string{"0.20.1": "0.20.1", " 0.20.1 ": "0.20.1", "0.20.1-beta": Unknown,
		"0.20.1-a0bfb8370": Unknown, "192.0.2.44-beta": Unknown, "": Unknown} {
		if got := version(v); got != want {
			t.Errorf("version(%q) = %q, want %q", v, got, want)
		}
	}
	for _, c := range []struct{ kind, v, want string }{
		{"plex", "1.41.3.9314-a0bfb8370", "1.41.3.9314"},
		{"Plex", "1.41.3.9314", "1.41.3.9314"},
		{"plex", "192.0.2.44-a0bfb8370", Unknown},
		{"jellyfin", "10.11.0-rc1", Unknown},
		{"jellyfin", "10.11.0", "10.11.0"},
		{"", "1.41.3.9314-a0bfb8370", Unknown},
	} {
		if got := serverVersion(c.kind, c.v); got != c.want {
			t.Errorf("serverVersion(%q, %q) = %q, want %q", c.kind, c.v, got, c.want)
		}
	}
	p := player("dev-1", jfApp, "0.20.1-beta", jfProfile)
	f := file("a", "mkv", "hevc", 10, "SDR", 0, "eac3")
	rep := Build(Input{ServerKind: "plex", ServerVersion: "1.41.3.9314-a0bfb8370", Files: []diagnose.File{f},
		Players: []players.Player{p}, Catalogue: []diagnose.Profile{profile(jfProfile)},
		Observations: []diagnose.Observation{observe(p, f, "DirectPlay")}})
	checkAllowed(t, rep)
	if rep.Server.Version != "1.41.3.9314" || len(rep.Players) != 1 || rep.Players[0].AppVersion != Unknown {
		t.Fatalf("%+v", rep)
	}
}

// An answer counts only under the player's whole current key. Any other is
// not used: a row without playback goes, one with playback says "unknown".
func TestBuildUsesOnlyCurrentForecasts(t *testing.T) {
	p := player("dev-1", jfApp, "0.20.1", jfProfile)
	f := file("a", "mkv", "hevc", 10, "SDR", 0, "eac3") // the profile says it plays
	build := func(fc diagnose.Forecast, ks map[string]diagnose.ForecastKey, obs ...diagnose.Observation) []Player {
		t.Helper()
		rep := Build(Input{Files: []diagnose.File{f}, Players: []players.Player{p}, Catalogue: []diagnose.Profile{profile(jfProfile)},
			Forecasts: []diagnose.Forecast{fc}, CurrentKeys: ks, Observations: obs})
		checkAllowed(t, rep)
		return rep.Players
	}
	current := forecast(p, f, false, "VideoCodecNotSupported")
	if ps := build(current, keys(p)); len(ps) != 1 || ps[0].Rows[0].Matches != MatchContradicts || ps[0].Rows[0].Forecast != ForecastTranscode {
		t.Fatalf("the current answer is not used: %+v", ps)
	}
	for name, change := range map[string]func(*diagnose.Forecast){
		"older server version": func(fc *diagnose.Forecast) { fc.ServerVersion = "10.10.7" },
		"older profile":        func(fc *diagnose.Forecast) { fc.ProfileFingerprint = "fp-0" },
		"older app":            func(fc *diagnose.Forecast) { fc.ClientVersion = "0.19.0" },
		"another scenario":     func(fc *diagnose.Forecast) { fc.Scenario = diagnose.Scenario(1, false) },
		"another player":       func(fc *diagnose.Forecast) { fc.PlayerID = "someone" },
		"replaced file":        func(fc *diagnose.Forecast) { fc.FileSize = 999 },
	} {
		t.Run(name, func(t *testing.T) {
			old := current
			change(&old)
			old.Checked = time.Unix(900, 0) // newest, and still not current
			if ps := build(old, keys(p)); len(ps) != 0 {
				t.Fatalf("a stale answer alone made a row: %+v", ps)
			}
			ps := build(old, keys(p), observe(p, f, "DirectPlay"))
			if len(ps) != 1 || len(ps[0].Rows) != 1 {
				t.Fatalf("%+v", ps)
			}
			if r := ps[0].Rows[0]; r.Forecast != Unknown || len(r.ForecastReasons) != 0 || r.HDROutcome != diagnose.HDRUnknown ||
				r.Matches != MatchAgrees {
				t.Fatalf("%+v", r)
			}
		})
	}
	if ps := build(current, nil); len(ps) != 0 {
		t.Fatalf("a player without a current key used an answer: %+v", ps)
	}
}

// Only a streaming limit stopped these files: that is not judged even where
// the profile does not cover the file, or no shipped profile is bound.
func TestLimitOnlyPlaybackIsNeverNotInProfile(t *testing.T) {
	const limit = "ContainerBitrateExceedsLimit"
	f := file("g", "mkv", "hevc", 10, "DOVIWithHDR10", 4, "eac3") // no rule for Dolby Vision 4
	for _, profileID := range []string{jfProfile, ""} {
		p := player("dev-1", jfApp, "0.20.1", profileID)
		in := Input{Files: []diagnose.File{f}, Players: []players.Player{p}, Catalogue: []diagnose.Profile{profile(jfProfile)}}
		check := func(what, want string, in Input) {
			t.Helper()
			rep := Build(in)
			if len(rep.Players) != 1 || rep.Players[0].Rows[0].Matches != want {
				t.Errorf("profile %q, %s: %+v, want %s", profileID, what, rep.Players, want)
			}
		}
		played := in
		played.Observations = []diagnose.Observation{observe(p, f, "Transcode", limit)}
		check("played over the limit", MatchNotJudged, played)
		asked := in
		asked.Forecasts, asked.CurrentKeys = []diagnose.Forecast{forecast(p, f, false, limit)}, keys(p)
		check("forecast over the limit", MatchNotJudged, asked)
		both := in
		both.Observations = []diagnose.Observation{observe(p, f, "Transcode", limit, "VideoRangeTypeNotSupported")}
		check("another reason besides the limit", MatchNotInProfile, both)
	}
}

func TestBuildCollapsesAndOrders(t *testing.T) {
	p := player("dev-1", jfApp, "0.20.1", jfProfile)
	// Three HEVC/mkv/E-AC-3 files played directly: one row, count 3.
	a := file("a", "mkv", "hevc", 10, "HDR10", 0, "eac3")
	b := file("b", "mkv", "hevc", 10, "HDR10", 0, "eac3")
	c := file("c", "mkv", "hevc", 10, "HDR10", 0, "eac3")
	// DTS: the profile says it will not play; it was transcoded — agrees.
	d := file("d", "mkv", "hevc", 10, "HDR10", 0, "dts")
	// AVI: the profile says it will not play; it played — contradicts.
	e := file("e", "avi", "h264", 8, "SDR", 0, "aac")
	// Dolby Vision 4: the profile has no rule for profile 4 — not in profile.
	g := file("g", "mkv", "hevc", 10, "DOVIWithHDR10", 4, "eac3")
	// Forecast only, transcode for a bitrate limit — not judged.
	h := file("h", "mkv", "h264", 8, "SDR", 0, "aac")
	in := Input{ServiceVersion: "0.1.0-dev", ServerKind: "Jellyfin", ServerVersion: "10.11.0",
		Files: []diagnose.File{a, b, c, d, e, g, h}, Players: []players.Player{p},
		Catalogue: []diagnose.Profile{profile(jfProfile)}, CurrentKeys: keys(p),
		Observations: []diagnose.Observation{observe(p, a, "DirectPlay"), observe(p, b, "DirectPlay"),
			observe(p, c, "DirectPlay"), observe(p, d, "Transcode", "AudioCodecNotSupported"),
			observe(p, e, "DirectPlay"), observe(p, g, "Transcode", "VideoRangeTypeNotSupported")},
		Forecasts: []diagnose.Forecast{forecast(p, d, false, "AudioCodecNotSupported", "SomethingNew"),
			forecast(p, h, false, "ContainerBitrateExceedsLimit")},
	}
	rep := Build(in)
	checkAllowed(t, rep)
	if rep.Schema != 1 || rep.Service != "0.1.0-dev" || rep.Server != (Server{"jellyfin", "10.11.0"}) {
		t.Fatalf("head: %+v", rep)
	}
	if len(rep.Players) != 1 {
		t.Fatalf("players: %+v", rep.Players)
	}
	pl := rep.Players[0]
	if pl.ProfileID != jfProfile || pl.App != jfApp || pl.AppVersion != "0.20.1" {
		t.Fatalf("player: %+v", pl)
	}
	var got []string
	for _, r := range pl.Rows {
		got = append(got, r.Matches+":"+r.Container+"/"+r.Audio+"/"+r.DVProfile+"/"+r.Observed)
	}
	want := []string{
		"contradicts:avi/aac/none/direct_play",
		"not_in_profile:mkv/eac3/4/transcode",
		"not_judged:mkv/aac/none/none",
		"agrees:mkv/eac3/none/direct_play",
		"agrees:mkv/dts/none/transcode",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("rows\n got %q\nwant %q", got, want)
	}
	if pl.Rows[3].Count != 3 || pl.Rows[4].Count != 1 {
		t.Fatalf("counts: %+v", pl.Rows)
	}
	dts := pl.Rows[4]
	if dts.Forecast != ForecastTranscode || !slices.Equal(dts.ForecastReasons, []string{"AudioCodecNotSupported", Other}) ||
		dts.HDROutcome != diagnose.HDRKept || dts.VideoProfile != "10bit" || dts.Range != "HDR10" || dts.Subtitle != Unknown {
		t.Fatalf("dts row: %+v", dts)
	}
	if r := pl.Rows[0]; r.Forecast != Unknown || len(r.ForecastReasons) != 0 || r.HDROutcome != diagnose.HDRUnknown {
		t.Fatalf("a row without a forecast: %+v", r)
	}
}

func TestBuildMarksUnknownsAndSkipsOthersPlayers(t *testing.T) {
	custom := profile("my-living-room-box") // the user's own profile: its id is their text
	p1 := player("dev-1", "Some Homebrew Player", "2.0 (build 77)", custom.ID)
	p2 := player("dev-2", jfApp, "0.20.1", "")
	guest := player("dev-3", jfApp, "0.20.1", jfProfile)
	guest.State = "not_mine"
	external := player("dev-4", jfApp, "0.20.1", jfProfile)
	external.OpensIn = "external"
	f := file("x", "flv", "theora", 9, "HDR12", 3, "wma")
	in := Input{ServiceVersion: "built by hand", ServerKind: "kodi", ServerVersion: "v10",
		Files: []diagnose.File{f}, Players: []players.Player{p1, p2, guest, external},
		Catalogue: []diagnose.Profile{custom, profile(jfProfile)},
		Observations: []diagnose.Observation{observe(p1, f, "DirectPlay"), observe(p2, f, "Teleport"),
			observe(guest, f, "DirectPlay"), observe(external, f, "DirectPlay")}}
	rep := Build(in)
	checkAllowed(t, rep)
	if rep.Service != Unknown || rep.Server.Kind != Unknown || rep.Server.Version != Unknown {
		t.Fatalf("head: %+v", rep)
	}
	if len(rep.Players) != 2 {
		t.Fatalf("only the person's own in-app players: %+v", rep.Players)
	}
	for _, pl := range rep.Players {
		if pl.ProfileID != Unknown {
			t.Fatalf("a profile id that is not shipped: %+v", pl)
		}
		r := pl.Rows[0]
		if r.Container != Other || r.Video != Other || r.VideoProfile != Unknown || r.Range != Other ||
			r.DVProfile != Other || r.Audio != Other || r.Matches != MatchNotInProfile {
			t.Fatalf("format: %+v", r)
		}
	}
	byApp := map[string]Player{}
	for _, pl := range rep.Players {
		byApp[pl.App] = pl
	}
	if pl := byApp[Other]; pl.AppVersion != Unknown || pl.Rows[0].Observed != ObservedDirectPlay {
		t.Fatalf("homebrew app: %+v", pl)
	}
	if pl := byApp[jfApp]; pl.AppVersion != "0.20.1" || pl.Rows[0].Observed != Unknown {
		t.Fatalf("unknown method: %+v", pl)
	}
}

func TestBuildCountsOnlyTheCurrentAppVersionAndFile(t *testing.T) {
	p := player("dev-1", jfApp, "0.20.1", jfProfile)
	f := file("a", "mkv", "hevc", 10, "SDR", 0, "eac3")
	old := observe(p, f, "Transcode", "VideoCodecNotSupported")
	old.ClientVersion = "0.19.0"
	replaced := forecast(p, f, false, "VideoCodecNotSupported")
	replaced.FileSize = 999 // an answer about a file since replaced
	rep := Build(Input{Files: []diagnose.File{f}, Players: []players.Player{p},
		Catalogue: []diagnose.Profile{profile(jfProfile)}, CurrentKeys: keys(p),
		Observations: []diagnose.Observation{old}, Forecasts: []diagnose.Forecast{replaced}})
	if len(rep.Players) != 0 {
		t.Fatalf("stale evidence reported: %+v", rep.Players)
	}
	b, _ := json.Marshal(rep)
	if !strings.Contains(string(b), `"players":[]`) {
		t.Fatalf("an empty report must list no players, not null: %s", b)
	}
}

// A film seen with several subtitle selections counts once per delivery method,
// by the newest playback: the streaming limit an older conversion named is gone.
func TestBuildCountsAFilmOncePerMethod(t *testing.T) {
	p := player("dev-1", jfApp, "0.20.1", jfProfile)
	f := file("a", "mkv", "hevc", 10, "SDR", 0, "eac3")
	with := func(track int, at int64, o diagnose.Observation) diagnose.Observation {
		o.Selection, o.SubtitleIndex, o.LastSeen = diagnose.SelectionTrack, &track, time.Unix(at, 0)
		return o
	}
	rep := Build(Input{Files: []diagnose.File{f}, Players: []players.Player{p}, Catalogue: []diagnose.Profile{profile(jfProfile)},
		Observations: []diagnose.Observation{
			with(4, 400, observe(p, f, "Transcode", "VideoCodecNotSupported")),
			with(3, 300, observe(p, f, "DirectPlay")),
			with(4, 200, observe(p, f, "DirectPlay")),
			observe(p, f, "Transcode", "ContainerBitrateExceedsLimit"),
		}})
	if len(rep.Players) != 1 || len(rep.Players[0].Rows) != 2 {
		t.Fatalf("%+v", rep.Players)
	}
	for i, want := range []Row{{Observed: ObservedTranscode, Matches: MatchContradicts}, {Observed: ObservedDirectPlay, Matches: MatchAgrees}} {
		if r := rep.Players[0].Rows[i]; r.Observed != want.Observed || r.Matches != want.Matches || r.Count != 1 {
			t.Errorf("row %d: %+v", i, r)
		}
	}
}

func TestBuildMergesAlikePlayers(t *testing.T) {
	p1 := player("dev-1", jfApp, "0.20.1", jfProfile)
	p2 := player("dev-2", jfApp, "0.20.1", jfProfile)
	f := file("a", "mkv", "hevc", 10, "SDR", 0, "eac3")
	rep := Build(Input{Files: []diagnose.File{f}, Players: []players.Player{p1, p2},
		Catalogue:    []diagnose.Profile{profile(jfProfile)},
		Observations: []diagnose.Observation{observe(p1, f, "DirectPlay"), observe(p2, f, "DirectPlay")}})
	if len(rep.Players) != 1 || len(rep.Players[0].Rows) != 1 || rep.Players[0].Rows[0].Count != 2 {
		t.Fatalf("%+v", rep.Players)
	}
}

func TestHostileLibraryLeaksNothing(t *testing.T) {
	long := strings.Repeat("Ω\"'<>/\\", 2000)
	hostile := []string{`"; DROP TABLE files; --`, `/mnt/secret/films/Family Holiday 2019.mkv`, `C:\Users\someone\`,
		"192.0.2.44", "nas.example.lan", "user@example.com", "Ünïcødé 名前 🎬", "\u202eevil", "line\nbreak", long}
	var files []diagnose.File
	var obs []diagnose.Observation
	var fcs []diagnose.Forecast
	var ps []players.Player
	current := map[string]diagnose.ForecastKey{}
	for i, h := range hostile {
		p := player("device "+h, h, h, h)
		if i%2 == 0 { // half carry a shipped profile and a known app
			p = player("device "+h, jfApp, "0.20.1", jfProfile)
		}
		p.Device = h
		ps = append(ps, p)
		f := diagnose.File{ItemID: h, SourceID: h, Title: h, Path: h, Container: h, Size: 5,
			Video: &diagnose.Video{Codec: h, Range: h, BitDepth: 10, DVProfile: 8},
			Audio: []diagnose.Audio{{Codec: h, Profile: h, Language: h, Default: true}}}
		files = append(files, f)
		o := observe(p, f, h, h, "AudioCodecNotSupported")
		o.Device, o.UserID = h, h
		obs = append(obs, o, observe(p, f, "Transcode", h))
		fc := forecast(p, f, false, h)
		fc.ServerVersion, fc.Scenario, fc.ProfileFingerprint, fc.VideoCodec, fc.HDROutcome = h, h, h, h, h
		fc.Player = h
		fcs = append(fcs, fc)
		current[p.ID] = diagnose.ForecastKey{PlayerID: p.ID, ClientVersion: p.ClientVersion, ServerVersion: h, Scenario: h,
			ProfileFingerprint: h}
	}
	custom := profile(hostile[1])
	rep := Build(Input{ServiceVersion: hostile[0], ServerKind: hostile[3], ServerVersion: hostile[4],
		Files: files, Players: ps, Observations: obs, Forecasts: fcs, CurrentKeys: current,
		Catalogue: []diagnose.Profile{profile(jfProfile), custom}})
	b := checkAllowed(t, rep)
	if len(rep.Players) == 0 || rep.Players[0].Rows[0].Forecast != ForecastTranscode {
		t.Fatal("the hostile library produced no rows with a forecast; the test proves nothing")
	}
	for _, h := range hostile {
		for _, piece := range []string{h, "DROP", "secret", "192.0.2", "example", "Ω", "名前", "evil", "break", `\u`} {
			if strings.Contains(string(b), piece) && strings.Contains(h, piece) {
				t.Fatalf("%q reached the report: %s", piece, b)
			}
		}
	}
}

// The compiled lists name what profiles/ ships: every shipped id, and every
// app name a shipped profile matches.
func TestVocabularyMatchesTheShippedProfiles(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "profiles", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no shipped profiles: %v", err)
	}
	var ids []string
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var p diagnose.Profile
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		ids = append(ids, p.ID)
		for _, app := range append([]string{p.Client}, p.MatchClients...) {
			if !slices.Contains(KnownApps, app) {
				t.Errorf("%s: app %q is not in KnownApps", p.ID, app)
			}
		}
	}
	slices.Sort(ids)
	shipped := slices.Clone(ShippedProfileIDs)
	slices.Sort(shipped)
	if !slices.Equal(ids, shipped) {
		t.Fatalf("ShippedProfileIDs %q, profiles/ ships %q", shipped, ids)
	}
}

// A playback that was not direct says why, and judges the profile only by
// reasons the row's own format holds.
func TestAPlaybackSaysWhyItWasNotDirect(t *testing.T) {
	p := player("dev-1", jfApp, "0.20.1", jfProfile)
	f := file("a", "mkv", "hevc", 10, "HDR10", 0, "eac3") // the profile plays it
	for name, tc := range map[string]struct {
		why, want []string
		matches   string
	}{
		"its audio":              {[]string{"AudioCodecNotSupported"}, []string{"AudioCodecNotSupported"}, MatchContradicts},
		"the subtitles that ran": {[]string{"SubtitleCodecNotSupported"}, []string{"SubtitleCodecNotSupported"}, MatchNotJudged},
		"no reason given":        {nil, []string{}, MatchNotJudged},
	} {
		rep := Build(Input{ServerKind: "jellyfin", Files: []diagnose.File{f}, Players: []players.Player{p},
			Catalogue:    []diagnose.Profile{profile(jfProfile)},
			Observations: []diagnose.Observation{observe(p, f, "Transcode", tc.why...)}})
		if len(rep.Players) != 1 || len(rep.Players[0].Rows) != 1 {
			t.Fatalf("%s: %+v", name, rep)
		}
		if r := rep.Players[0].Rows[0]; r.Matches != tc.matches || !slices.Equal(r.ObservedReasons, tc.want) {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// A forecast does not speak for a playback that was converted for no stated
// reason: the row neither agrees with the profile nor contradicts it.
func TestAForecastDoesNotExplainAConvertedPlayback(t *testing.T) {
	p := player("dev-1", jfApp, "0.20.1", jfProfile)
	f := file("a", "mkv", "hevc", 10, "HDR10", 0, "eac3") // the profile plays it
	for name, fc := range map[string]diagnose.Forecast{
		"direct play": forecast(p, f, true),
		"transcode":   forecast(p, f, false, "VideoCodecNotSupported"),
	} {
		rep := Build(Input{ServerKind: "jellyfin", Files: []diagnose.File{f}, Players: []players.Player{p},
			Catalogue: []diagnose.Profile{profile(jfProfile)}, CurrentKeys: keys(p), Forecasts: []diagnose.Forecast{fc},
			Observations: []diagnose.Observation{observe(p, f, "Transcode")}})
		if len(rep.Players) != 1 || len(rep.Players[0].Rows) != 1 {
			t.Fatalf("%s: %+v", name, rep)
		}
		if r := rep.Players[0].Rows[0]; r.Matches != MatchNotJudged || r.Observed != ObservedTranscode || r.Forecast == Unknown {
			t.Errorf("forecast %s: %+v", name, r)
		}
	}
}
