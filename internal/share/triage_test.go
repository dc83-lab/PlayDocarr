package share

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// goodReport is a report as the service builds it: one player, a row the
// invented profile agrees with, one it contradicts (Dolby Vision 7 played
// directly), one it does not cover (DTS) and one the sender could not judge.
func goodReport() Report {
	row := func(container, video, rng, dv, audio, observed, matches string, count int) Row {
		why := []string{}
		if observed == ObservedTranscode {
			why = []string{"ContainerNotSupported"}
		}
		return Row{Container: container, Video: video, VideoProfile: "10bit", Range: rng, DVProfile: dv, Audio: audio,
			Subtitle: Unknown, Forecast: Unknown, ForecastReasons: []string{}, HDROutcome: diagnose.HDRUnknown,
			Observed: observed, ObservedReasons: why, Matches: matches, Count: count}
	}
	return Report{Schema: Schema, Service: "0.4.0", Server: Server{Kind: "jellyfin", Version: "10.11.2"},
		Players: []Player{{ProfileID: jfProfile, App: jfApp, AppVersion: "0.20.1", Rows: []Row{
			row("mkv", "hevc", "DOVIWithEL", "7", "eac3", ObservedDirectPlay, MatchContradicts, 2),
			row("avi", "hevc", "SDR", None, "eac3", ObservedTranscode, MatchAgrees, 1),
			row("mkv", "hevc", "HDR10", None, "eac3", ObservedDirectPlay, MatchAgrees, 5),
			row("mkv", "hevc", "HDR10", None, "aac", ObservedTranscode, MatchNotJudged, 1),
		}}}}
}

func encode(t *testing.T, rep any) string {
	t.Helper()
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func triageOpts(t *testing.T, account string, issue int) TriageOptions {
	t.Helper()
	dir := t.TempDir()
	return TriageOptions{Account: account, Issue: issue, Catalogue: []diagnose.Profile{profile(jfProfile)},
		OutDir: filepath.Join(dir, "community-reports"), Ledger: filepath.Join(dir, "maintainer", "ledger.json")}
}

func TestReadReportAcceptsWhatBuildMakes(t *testing.T) {
	rep, err := ReadReport(strings.NewReader(encode(t, goodReport())))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Players) != 1 || len(rep.Players[0].Rows) != 4 {
		t.Fatalf("read %+v", rep)
	}
}

func TestReadReportRefusesMalformed(t *testing.T) {
	good := encode(t, goodReport())
	edit := func(f func(*Report)) string {
		r := goodReport()
		f(&r)
		return encode(t, r)
	}
	cases := map[string]string{
		"not json":         "Player results: it played fine",
		"array":            "[1,2]",
		"no schema":        `{"service":"0.4.0"}`,
		"newer schema":     strings.Replace(good, `"schema":1`, `"schema":2`, 1),
		"unknown field":    strings.Replace(good, `"schema":1`, `"schema":1,"title":"Invented Film"`, 1),
		"trailing":         good + `{"schema":1}`,
		"title in a field": edit(func(r *Report) { r.Players[0].Rows[0].Container = "Invented Film (2031).mkv" }),
		"path as version":  edit(func(r *Report) { r.Server.Version = "/srv/media" }),
		"address version":  edit(func(r *Report) { r.Players[0].AppVersion = "192.0.2.44" }),
		"user profile":     edit(func(r *Report) { r.Players[0].ProfileID = "my-living-room-box" }),
		"free app name":    edit(func(r *Report) { r.Players[0].App = "Living room (Sam's)" }),
		"playback reason":  edit(func(r *Report) { r.Players[0].Rows[1].ObservedReasons = []string{"see host.example"} }),
		"reason":           edit(func(r *Report) { r.Players[0].Rows[0].ForecastReasons = []string{"see host.example"} }),
		"unsorted reasons": edit(func(r *Report) {
			r.Players[0].Rows[0].ForecastReasons = []string{"VideoCodecNotSupported", "AudioCodecNotSupported"}
		}),
		"repeated reason": edit(func(r *Report) {
			r.Players[0].Rows[0].ForecastReasons = []string{"AudioCodecNotSupported", "AudioCodecNotSupported"}
		}),
		"zero count":      edit(func(r *Report) { r.Players[0].Rows[0].Count = 0 }),
		"huge count":      edit(func(r *Report) { r.Players[0].Rows[0].Count = maxCount + 1 }),
		"no players":      edit(func(r *Report) { r.Players = nil }),
		"no rows":         edit(func(r *Report) { r.Players[0].Rows = nil }),
		"repeated row":    edit(func(r *Report) { r.Players[0].Rows = append(r.Players[0].Rows, r.Players[0].Rows[0]) }),
		"repeated player": edit(func(r *Report) { r.Players = append(r.Players, r.Players[0]) }),
		"empty value":     edit(func(r *Report) { r.Players[0].Rows[0].Observed = "" }),
	}
	for name, in := range cases {
		if _, err := ReadReport(strings.NewReader(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// bigReport is goodReport with n more rows, all different and all allowed.
func bigReport(n int) Report {
	r := goodReport()
	base := r.Players[0].Rows[2]
	base.VideoProfile = "12bit" // unlike every row of goodReport
	for i := 0; i < n; i++ {
		row, k := base, i
		next := func(list []string) string {
			v := list[k%len(list)]
			k /= len(list)
			return v
		}
		row.Audio, row.Container, row.Video = next(AudioCodecs), next(Containers), next(VideoCodecs)
		row.Range, row.DVProfile = next(Ranges), next(DVProfiles)
		r.Players[0].Rows = append(r.Players[0].Rows, row)
	}
	return r
}

// The service makes no report triage would refuse for its size, and triage
// reads every report the service makes: one bound, on the same text.
func TestReportSizeBoundIsShared(t *testing.T) {
	// Far more kinds of file than a library holds, and over the issue form's
	// field: still written, and read back whole.
	r := bigReport(5000)
	b, err := Encode(r)
	if err != nil || len(b) <= 65536 {
		t.Fatalf("a large report: %d bytes, %v", len(b), err)
	}
	if back, err := ReadReport(bytes.NewReader(b)); err != nil || len(back.Players[0].Rows) != len(r.Players[0].Rows) {
		t.Fatalf("triage does not read what the service wrote: %v", err)
	}

	over := bigReport(20000)
	if err := CheckReport(over); err != nil {
		t.Fatalf("the oversized report is otherwise valid: %v", err)
	}
	if b, err := Encode(over); err == nil || b != nil || !strings.Contains(err.Error(), "larger than 4 MiB") {
		t.Fatalf("an oversized report was written: %d bytes, %v", len(b), err)
	}
	big := encode(t, over)
	if len(big) <= MaxReportBytes {
		t.Fatalf("the test report is only %d bytes", len(big))
	}
	_, err = ReadReport(strings.NewReader(big))
	if err == nil || !strings.Contains(err.Error(), "larger than 4 MiB") {
		t.Fatalf("an oversized report: %v", err)
	}
	// The limit is on bytes read, whatever the shape: a long run of spaces counts.
	_, err = ReadReport(strings.NewReader(strings.Repeat(" ", MaxReportBytes) + encode(t, goodReport())))
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("padding: %v", err)
	}
}

func TestTriageWritesRowsWithoutTheAccount(t *testing.T) {
	o := triageOpts(t, "@Example-User", 41)
	o.Form = Player{ProfileID: jfProfile, App: jfApp, AppVersion: "0.20.1"}
	res, err := Triage(goodReport(), o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Accepted() != 4 || len(res.Written) != 1 || res.Written[0] != filepath.Join(jfProfile, "41.json") {
		t.Fatalf("result %+v", res)
	}
	// What this tree's (invented) profile says now: Dolby Vision 7 is not in
	// it yet played directly; AVI is not in it and was transcoded; the HDR10
	// row agrees; the row the sender could not judge stays not judged.
	want := []string{MatchContradicts, MatchAgrees, MatchAgrees, MatchNotJudged}
	for i, r := range res.Rows {
		if r.Duplicate || r.Now != want[i] {
			t.Errorf("row %d: duplicate %v, now %s, want %s", i, r.Duplicate, r.Now, want[i])
		}
	}
	b, err := os.ReadFile(filepath.Join(o.OutDir, res.Written[0]))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(b)), "example-user") {
		t.Fatal("the account reached community-reports")
	}
	var doc struct {
		License string   `json:"license"`
		Issue   int      `json:"issue"`
		Players []Player `json:"players"`
	}
	if err := json.Unmarshal(b, &doc); err != nil || doc.License != "CC0-1.0" || doc.Issue != 41 ||
		len(doc.Players) != 1 || len(doc.Players[0].Rows) != 4 {
		t.Fatalf("written %s (%v)", b, err)
	}
	// The written file is itself a report triage would read.
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		t.Fatal(err)
	}
	m := generic.(map[string]any)
	delete(m, "license")
	delete(m, "issue")
	walk(t, "", m)
	l, err := ReadLedger(o.Ledger)
	if err != nil || l.Accounts["example-user"] == nil || len(l.Accounts["example-user"].Rows) != 4 {
		t.Fatalf("ledger %+v (%v)", l, err)
	}
}

func TestTriageDedupesByAccount(t *testing.T) {
	o := triageOpts(t, "example-user", 41)
	if _, err := Triage(goodReport(), o); err != nil {
		t.Fatal(err)
	}
	// The same report again, as a new issue by the same account: nothing new.
	again := o
	again.Issue = 42
	res, err := Triage(goodReport(), again)
	if err == nil || !strings.Contains(err.Error(), "nothing written") || len(res.Written) != 0 {
		t.Fatalf("a duplicate report: %+v (%v)", res, err)
	}
	if _, err := os.Stat(filepath.Join(o.OutDir, jfProfile, "42.json")); !os.IsNotExist(err) {
		t.Fatal("a duplicate report wrote a file")
	}
	// Same account, the same rows plus one more (the name in another case).
	more := goodReport()
	more.Players[0].Rows = append(more.Players[0].Rows, Row{Container: "mp4", Video: "h264", VideoProfile: "8bit",
		Range: "SDR", DVProfile: None, Audio: "aac", Subtitle: Unknown, Forecast: ForecastDirect,
		ForecastReasons: []string{}, HDROutcome: diagnose.HDRNone, Observed: None, Matches: MatchAgrees, Count: 3})
	again.Account = "Example-User"
	res, err = Triage(more, again)
	if err != nil || res.Accepted() != 1 || len(res.Rows) != 5 {
		t.Fatalf("one new row: %+v (%v)", res, err)
	}
	// Another account sending the same rows is an independent report.
	other := o
	other.Account, other.Issue = "another-person", 43
	if res, err := Triage(goodReport(), other); err != nil || res.Accepted() != 4 {
		t.Fatalf("another account: %+v (%v)", res, err)
	}
	// An issue is triaged once, whoever is named.
	if _, err := Triage(more, other); err == nil || !strings.Contains(err.Error(), "triaged already") {
		t.Fatalf("issue 43 twice: %v", err)
	}
	third := o
	third.Account, third.Issue = "third-person", 41
	if _, err := Triage(goodReport(), third); err == nil || !strings.Contains(err.Error(), "triaged already") {
		t.Fatalf("issue 41 under another account: %v", err)
	}
}

func TestTriageRefuses(t *testing.T) {
	bad := map[string]func(*TriageOptions){
		"no account":       func(o *TriageOptions) { o.Account = "" },
		"not an account":   func(o *TriageOptions) { o.Account = "../etc" },
		"double hyphen":    func(o *TriageOptions) { o.Account = "a--b" },
		"no issue":         func(o *TriageOptions) { o.Issue = 0 },
		"ledger inside":    func(o *TriageOptions) { o.Ledger = filepath.Join(o.OutDir, "ledger.json") },
		"form profile":     func(o *TriageOptions) { o.Form.ProfileID = "mecool-km2-plus.jellyfin-androidtv" },
		"form app version": func(o *TriageOptions) { o.Form.AppVersion = "0.19.0" },
		"no profile":       func(o *TriageOptions) { o.Catalogue = nil },
	}
	for name, f := range bad {
		o := triageOpts(t, "example-user", 7)
		f(&o)
		if _, err := Triage(goodReport(), o); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if _, err := os.Stat(o.OutDir); !os.IsNotExist(err) {
			t.Errorf("%s: wrote to the output directory", name)
		}
	}
	// A file already there for the issue is never replaced.
	o := triageOpts(t, "example-user", 7)
	path := filepath.Join(o.OutDir, jfProfile, "7.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Triage(goodReport(), o); err == nil {
		t.Fatal("an existing file was not refused")
	}
	if b, _ := os.ReadFile(path); string(b) != "kept" {
		t.Fatal("an existing file was replaced")
	}
	if _, err := os.Stat(o.Ledger); !os.IsNotExist(err) {
		t.Fatal("a refused triage wrote the ledger")
	}
}

func TestTriageUnknownProfileGoesToItsOwnDirectory(t *testing.T) {
	rep := goodReport()
	rep.Players[0].ProfileID = Unknown
	rep.Players[0].App = Other
	o := triageOpts(t, "example-user", 9)
	res, err := Triage(rep, o)
	if err != nil || len(res.Written) != 1 || res.Written[0] != filepath.Join(Unknown, "9.json") {
		t.Fatalf("%+v (%v)", res, err)
	}
	for _, r := range res.Rows {
		if r.Now != MatchNotInProfile && r.Now != MatchNotJudged {
			t.Errorf("an unbound player's row judged %s", r.Now)
		}
	}
}

// Re-judging claims no more than the row's evidence supports.
func TestRejudge(t *testing.T) {
	prof := profile(jfProfile)
	// A format the profile plays (HEVC, mkv, E-AC-3), changed per case.
	row := func(audio, observed, sender string, why ...string) Row {
		r := goodReport().Players[0].Rows[2]
		r.Audio, r.Observed, r.Matches, r.ObservedReasons = audio, observed, sender, why
		return r
	}
	for _, c := range []struct {
		name string
		row  Row
		want string
	}{
		{"named audio", row("eac3", ObservedDirectPlay, MatchAgrees), MatchAgrees},
		{"audio the profile refuses", row("dts", ObservedDirectPlay, MatchAgrees), MatchContradicts},
		{"no audio", row(None, ObservedDirectPlay, MatchAgrees), MatchAgrees},
		{"other audio", row(Other, ObservedDirectPlay, MatchAgrees), MatchNotInProfile},
		{"unknown audio", row(Unknown, ObservedDirectPlay, MatchContradicts), MatchNotInProfile},
		{"other audio, transcoded", row(Other, ObservedTranscode, MatchAgrees), MatchNotInProfile},
		// The report does not say why these were not direct.
		{"not in the sender's profile, transcoded", row("eac3", ObservedTranscode, MatchNotInProfile), MatchNotInProfile},
		{"not in the sender's profile, repackaged", row("dts", ObservedDirectStream, MatchNotInProfile), MatchNotInProfile},
		// Direct play needs no reason: the tree's profile covers it by now.
		{"not in the sender's profile, direct", row("eac3", ObservedDirectPlay, MatchNotInProfile), MatchAgrees},
		{"not in the sender's profile, transcoded for its audio", row("eac3", ObservedTranscode, MatchNotInProfile, "AudioCodecNotSupported"), MatchContradicts},
		{"judged by the sender, transcoded", row("eac3", ObservedTranscode, MatchAgrees, "AudioCodecNotSupported"), MatchContradicts},
		{"transcoded for its subtitles", row("eac3", ObservedTranscode, MatchAgrees, "SubtitleCodecNotSupported"), MatchNotJudged},
		// The forecast in the row says direct play; it does not speak for a
		// playback that was converted for no stated reason.
		{"transcoded for no stated reason", func() Row {
			r := row("eac3", ObservedTranscode, MatchAgrees)
			r.Forecast = ForecastDirect
			return r
		}(), MatchNotInProfile},
		{"not judged by the sender", row("eac3", ObservedTranscode, MatchNotJudged), MatchNotJudged},
	} {
		if got := rejudge(c.row, &prof); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestAccount(t *testing.T) {
	for in, want := range map[string]string{"Example-User": "example-user", " @a1 ": "a1", "-a": "", "a-": "",
		"a b": "", strings.Repeat("a", 40): "", strings.Repeat("a", 39): strings.Repeat("a", 39), "": ""} {
		if got := Account(in); got != want {
			t.Errorf("Account(%q) = %q, want %q", in, got, want)
		}
	}
}
