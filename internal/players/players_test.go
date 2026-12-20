package players

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

func TestNewClientProfileSkipsEmptyAndHashesTheCompactForm(t *testing.T) {
	now := time.Now()
	for _, raw := range []string{``, `null`, `{}`, `{bad`} {
		if _, ok := NewClientProfile("d", "tv", "App", "1", json.RawMessage(raw), now); ok {
			t.Fatalf("%q accepted", raw)
		}
	}
	a, _ := NewClientProfile("d", "tv", "App", "1", json.RawMessage(`{"Name": "x"}`), now)
	b, _ := NewClientProfile("d", "tv", "App", "1", json.RawMessage(`{"Name":"x"}`), now)
	if a.Hash != b.Hash || string(a.Profile) != `{"Name":"x"}` {
		t.Fatalf("%s %s %s", a.Hash, b.Hash, a.Profile)
	}
}

func TestBuildJoinsObservationsProfilesAndWhatTheUserSaid(t *testing.T) {
	t1, t2 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	obs := []diagnose.Observation{
		{DeviceID: "box", Device: "Living room", Client: "TV App", ClientVersion: "1.0", Method: "Transcode", Reasons: []string{"VideoCodecNotSupported"}, LastSeen: t1},
		{DeviceID: "box", Device: "Living room", Client: "TV App", ClientVersion: "1.1", Method: "DirectPlay", LastSeen: t2},
		{DeviceID: "phone", Client: "Mobile", Method: "DirectPlay", LastSeen: t1},
	}
	cp, _ := NewClientProfile("box", "Living room", "TV App", "1.1", json.RawMessage(`{"a":1}`), t2)
	conf := []Confirmation{{ID: ID("box", "TV App"), State: StateMine, OpensIn: OpensInApp}}
	cat := []diagnose.Profile{{ID: "tv-profile", MatchClients: []string{"TV App"}}}
	ps := Build(obs, []ClientProfile{cp}, conf, cat)
	if len(ps) != 2 || ps[0].DeviceID != "box" {
		t.Fatalf("%+v", ps)
	}
	tv := ps[0]
	if tv.ClientVersion != "1.1" || tv.Plays["Transcode"] != 1 || tv.Plays["DirectPlay"] != 1 ||
		tv.LastReasons[0] != "VideoCodecNotSupported" || !tv.ProfileCaptured || tv.SuggestedProfile != "tv-profile" {
		t.Fatalf("%+v", tv)
	}
	// What the app said in its session is not its own device report.
	if tv.ForecastReady || !strings.HasPrefix(tv.ForecastWhy, "this app has not sent its device report yet") {
		t.Fatalf("%v %q", tv.ForecastReady, tv.ForecastWhy)
	}
	cp.Origin, cp.PlayerID, cp.Captured = OriginClientReport, tv.ID, t2
	if tv = Build(obs, []ClientProfile{cp}, conf, cat)[0]; !tv.ForecastReady || tv.ForecastWhy != "" {
		t.Fatalf("a bound report of this version — should be ready: %s", tv.ForecastWhy)
	}
	// A newer app version was seen: the report no longer describes the player.
	newer := append(obs, diagnose.Observation{DeviceID: "box", Client: "TV App", ClientVersion: "1.2", Method: "DirectPlay", LastSeen: t2.Add(time.Hour)})
	if tv = Build(newer, []ClientProfile{cp}, conf, cat)[0]; tv.ForecastReady || tv.ForecastWhy != StaleVersion("1.2") {
		t.Fatalf("%v %q", tv.ForecastReady, tv.ForecastWhy)
	}
	if ps[1].ForecastReady || ps[1].ForecastWhy == "" {
		t.Fatalf("an unconfirmed player must not be forecast: %+v", ps[1])
	}
}

// A film seen with several subtitle selections is one file per delivery method,
// and the last conversion's reasons are the ones shown.
func TestBuildCountsAFilmOncePerMethod(t *testing.T) {
	at, three, four := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 3, 4
	saw := func(item, method string, minute int, track *int, reasons ...string) diagnose.Observation {
		return diagnose.Observation{DeviceID: "box", Client: "TV App", ClientVersion: "1.0", ItemID: item, SourceID: item,
			Method: method, Selection: diagnose.SelectionTrack, SubtitleIndex: track, Reasons: reasons, LastSeen: at.Add(time.Duration(minute) * time.Minute)}
	}
	ps := Build([]diagnose.Observation{
		saw("a", "Transcode", 5, &four, "AudioCodecNotSupported"),
		saw("a", "Transcode", 4, &three, "SubtitleCodecNotSupported"),
		saw("a", "DirectPlay", 3, &three),
		saw("a", "DirectPlay", 2, &four),
		saw("b", "DirectPlay", 1, &four),
	}, nil, nil, nil)
	if len(ps) != 1 || ps[0].Plays["DirectPlay"] != 2 || ps[0].Plays["Transcode"] != 1 {
		t.Fatalf("%+v", ps)
	}
	if r := ps[0].LastReasons; len(r) != 1 || r[0] != "AudioCodecNotSupported" {
		t.Fatalf("last reasons %v", r)
	}
}

// Rule 2: a film handed to another app is played by a decoder the app's
// profile does not describe.
func TestForecastIsNotReadyWhenFilmsOpenElsewhere(t *testing.T) {
	cps := []ClientProfile{bound}
	for _, o := range []string{OpensOtherApp, OpensVaries, OpensUnknown, OpensUnasked} {
		if ok, why := forecastReady(Player{ID: "p", ClientVersion: "2", State: StateMine, OpensIn: o}, cps); ok || why == "" {
			t.Fatalf("opens_in=%q was ready", o)
		}
	}
}

var bound = ClientProfile{PlayerID: "p", Origin: OriginClientReport, ClientVersion: "2",
	Profile: json.RawMessage(`{"DirectPlayProfiles":[{"Type":"Video","Container":"mkv"}]}`)}

func TestForecastReadySaysWhyNotInOneSentence(t *testing.T) {
	mine := Player{ID: "p", ClientVersion: "2", State: StateMine, OpensIn: OpensInApp}
	if ok, why := forecastReady(mine, []ClientProfile{bound}); !ok || why != "" {
		t.Fatalf("%v %q", ok, why)
	}
	for want, change := range map[string]func(*Player, *ClientProfile){
		"not confirmed as one of your players": func(p *Player, _ *ClientProfile) { p.State = StateUnasked },
		"this app has not sent its device report yet — on the Android TV app: Settings › Playback › Advanced playback preferences › Troubleshooting › \"Report playback capabilities to server\" (other apps cannot send one; their verdicts come from what you watch)": func(_ *Player, c *ClientProfile) { c.PlayerID = "q" },
		"a newer version was seen": func(_ *Player, c *ClientProfile) { c.StaleReason = "a newer version was seen" },
		StaleVersion("3"):          func(p *Player, _ *ClientProfile) { p.ClientVersion = "3" },
		"the app's device report accepts every file, so it forecasts nothing": func(_ *Player, c *ClientProfile) {
			c.Profile = json.RawMessage(`{"DirectPlayProfiles":[{"Type":"Video"}]}`)
		},
	} {
		p, cp := mine, bound
		change(&p, &cp)
		if ok, why := forecastReady(p, []ClientProfile{cp}); ok || why != want {
			t.Errorf("%v %q, want %q", ok, why, want)
		}
	}
}

func TestForecastProfileIsTheNewestUsableReportOfThatPlayer(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	p := Player{ID: "p", ClientVersion: "2", ForecastReady: true}
	good := ClientProfile{PlayerID: "p", Origin: OriginClientReport, ClientVersion: "2", Hash: "good", Captured: now,
		Profile: json.RawMessage(`{"DirectPlayProfiles":[{"Type":"Video","Container":"mkv"}]}`)}
	with := func(change func(*ClientProfile)) ClientProfile {
		cp := good
		change(&cp)
		return cp
	}
	other := with(func(c *ClientProfile) { c.PlayerID = "q"; c.Captured = now.Add(time.Hour) })
	session := with(func(c *ClientProfile) { c.Origin = OriginSession; c.Captured = now.Add(time.Hour) })
	older := with(func(c *ClientProfile) { c.Hash = "older"; c.Captured = now.Add(-time.Hour) })
	if cp, why := ForecastProfile(p, []ClientProfile{older, good, other, session}); why != "" || cp.Hash != "good" {
		t.Fatalf("%q %q", cp.Hash, why)
	}
	for name, cps := range map[string][]ClientProfile{
		"none":        {other, session},
		"stale":       {older, with(func(c *ClientProfile) { c.StaleReason = "old" })},
		"old version": {with(func(c *ClientProfile) { c.ClientVersion = "1" })},
		"permissive":  {with(func(c *ClientProfile) { c.Profile = json.RawMessage(`{"DirectPlayProfiles":[{"Type":"Video"}]}`) })},
	} {
		if _, why := ForecastProfile(p, cps); why == "" {
			t.Errorf("%s: may be asked", name)
		}
	}
	if _, why := ForecastProfile(Player{ID: "p", ClientVersion: "2", ForecastWhy: "no"}, []ClientProfile{good}); why != "no" {
		t.Fatalf("not ready: %q", why)
	}
}

func TestValidation(t *testing.T) {
	if (Confirmation{State: "maybe"}).Validate() == nil || (Confirmation{OpensIn: "tv"}).Validate() == nil {
		t.Fatal("bad confirmation accepted")
	}
	if (Symptom{Kind: "stutter"}).Validate() == nil || (Symptom{Kind: "loud", ItemID: "i"}).Validate() == nil {
		t.Fatal("bad symptom accepted")
	}
	if err := (Symptom{Kind: "no_sound", ItemID: "i"}).Validate(); err != nil {
		t.Fatal(err)
	}
}

// diagnose groups playback by player with its own key, a mirror of ID (it
// cannot import this package). The two agree: an older app version's playback
// that names another reason vetoes the remux exactly when a newer playback
// belongs to another player by ID, and is stale when ID calls it the same.
func TestDiagnoseGroupsPlaybackByTheSamePlayerID(t *testing.T) {
	file := diagnose.File{ItemID: "i", SourceID: "s"}
	for _, c := range []struct{ a, b [2]string }{
		{[2]string{"living-room", "Example TV"}, [2]string{"living-room", "Example TV"}},
		{[2]string{"living-room", "Example TV"}, [2]string{"bedroom", "Example TV"}},
		{[2]string{"living-room", "Example TV"}, [2]string{"living-room", "Example Box"}},
		{[2]string{"", ""}, [2]string{"", ""}},
		{[2]string{"ab", "c"}, [2]string{"a", "bc"}},
		{[2]string{"a\x00b", "c"}, [2]string{"a", "b\x00c"}},
	} {
		obs := []diagnose.Observation{
			{ItemID: "i", SourceID: "s", DeviceID: c.a[0], Client: c.a[1], ClientVersion: "1.0", Method: "Transcode",
				Reasons: []string{"ContainerNotSupported", "VideoRangeTypeNotSupported"}, LastSeen: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
			{ItemID: "i", SourceID: "s", DeviceID: c.b[0], Client: c.b[1], ClientVersion: "2.0", Method: "Transcode",
				Reasons: []string{"ContainerNotSupported"}, LastSeen: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)},
		}
		other := ID(c.a[0], c.a[1]) != ID(c.b[0], c.b[1])
		if got := diagnose.OtherCause(diagnose.FindingContainer, file, nil, obs); got != other {
			t.Errorf("%q vs %q: diagnose sees another player %v, ID says %v", c.a, c.b, got, other)
		}
	}
}
