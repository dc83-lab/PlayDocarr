package share

// The maintainer's side of shared reports: a report a person posted through
// the issue form is read offline, checked value by value against the same
// allow-list it was built with, stripped of whoever sent it, compared with
// the profiles of this source tree, and its rows are written to
// community-reports/ (CC0). Triage never edits a profile: a profile changes
// only by a reviewed commit after an independent confirmation.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// maxCount bounds a row's count: more files than any library holds is a
// hand-made report, not a measured one.
const maxCount = 1_000_000

// License is the licence of everything in community-reports/.
const License = "CC0-1.0"

// accountPattern is a GitHub account name: letters, digits and single
// hyphens, up to 39 characters, compared in lower case.
var accountPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,37}[a-z0-9])?$`)

// ReadReport reads one posted report: at most MaxReportBytes, one JSON
// object of the current schema with no field the schema does not have, and
// every string a value the allow-list admits.
func ReadReport(r io.Reader) (Report, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxReportBytes+1))
	if err != nil {
		return Report{}, err
	}
	if len(b) > MaxReportBytes {
		return Report{}, errTooLarge
	}
	var probe struct {
		Schema *int `json:"schema"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return Report{}, fmt.Errorf("the report is not a JSON object: %w", err)
	}
	if probe.Schema == nil {
		return Report{}, errors.New("the report names no schema")
	}
	if *probe.Schema != Schema {
		return Report{}, fmt.Errorf("schema %d: this version reads schema %d", *probe.Schema, Schema)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var rep Report
	if err := dec.Decode(&rep); err != nil {
		return Report{}, fmt.Errorf("the report does not have the schema's shape: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Report{}, errors.New("the report has more after its JSON object")
	}
	return rep, CheckReport(rep)
}

// CheckReport checks every value of a report against the allow-list, and
// that it is one the service could have built: at least one player, each
// once, each with rows, each row once with a count.
func CheckReport(rep Report) error {
	check := func(where, field, v string) error {
		if !AllowedValue(field, v) {
			return fmt.Errorf("%s: %s %q is not an allowed value", where, field, v)
		}
		return nil
	}
	if err := errors.Join(check("report", "service", rep.Service), check("server", "kind", rep.Server.Kind),
		check("server", "version", rep.Server.Version)); err != nil {
		return err
	}
	if len(rep.Players) == 0 {
		return errors.New("the report has no players")
	}
	players := map[string]bool{}
	for i, p := range rep.Players {
		where := fmt.Sprintf("player %d", i+1)
		if err := errors.Join(check(where, "profile_id", p.ProfileID), check(where, "app", p.App),
			check(where, "app_version", p.AppVersion)); err != nil {
			return err
		}
		if players[playerKey(p)] {
			return fmt.Errorf("%s: the same profile, app and version twice", where)
		}
		players[playerKey(p)] = true
		if len(p.Rows) == 0 {
			return fmt.Errorf("%s has no rows", where)
		}
		rows := map[string]bool{}
		for j, r := range p.Rows {
			where := fmt.Sprintf("player %d row %d", i+1, j+1)
			for _, f := range []struct{ field, v string }{{"container", r.Container}, {"video", r.Video},
				{"video_profile", r.VideoProfile}, {"range", r.Range}, {"dv_profile", r.DVProfile},
				{"audio", r.Audio}, {"subtitle", r.Subtitle}, {"forecast", r.Forecast},
				{"hdr_outcome", r.HDROutcome}, {"observed", r.Observed}, {"matches", r.Matches}} {
				if err := check(where, f.field, f.v); err != nil {
					return err
				}
			}
			// The service writes the reasons sorted, each once (reasonsOf). In any
			// other order the same row would pass for a new one.
			for _, l := range []struct {
				field, name string
				reasons     []string
			}{{"forecast_reasons", "forecast", r.ForecastReasons}, {"observed_reasons", "observed", r.ObservedReasons}} {
				for k, x := range l.reasons {
					if err := check(where, l.field, x); err != nil {
						return err
					}
					if k > 0 && l.reasons[k-1] >= x {
						return fmt.Errorf("%s: the %s reasons are not sorted, each once", where, l.name)
					}
				}
			}
			if r.Count < 1 || r.Count > maxCount {
				return fmt.Errorf("%s: count %d is outside 1..%d", where, r.Count, maxCount)
			}
			if rows[rowKey(r)] {
				return fmt.Errorf("%s repeats an earlier row", where)
			}
			rows[rowKey(r)] = true
		}
	}
	return nil
}

func playerKey(p Player) string { return p.ProfileID + "\x00" + p.App + "\x00" + p.AppVersion }

// Account is a GitHub account name in the form triage compares: trimmed,
// without a leading "@", in lower case; "" when it is not one.
func Account(name string) string {
	a := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), "@"))
	if !accountPattern.MatchString(a) || strings.Contains(a, "--") {
		return ""
	}
	return a
}

// Ledger is the maintainer's own record of who sent which rows, kept outside
// community-reports/ (it names accounts; the published rows do not). It is
// what lets triage count one account's rows once.
type Ledger struct {
	Version  int                       `json:"version"`
	Accounts map[string]*LedgerAccount `json:"accounts"`
}

// LedgerAccount is what one account has sent.
type LedgerAccount struct {
	Issues []int    `json:"issues"`
	Rows   []string `json:"rows"` // dedupe keys of accepted rows
}

// ReadLedger reads the ledger at path; a missing file is an empty ledger.
func ReadLedger(path string) (*Ledger, error) {
	l := &Ledger{Version: 1, Accounts: map[string]*LedgerAccount{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, l); err != nil {
		return nil, fmt.Errorf("ledger %s: %w", path, err)
	}
	if l.Version != 1 {
		return nil, fmt.Errorf("ledger %s: version %d is not 1", path, l.Version)
	}
	if l.Accounts == nil {
		l.Accounts = map[string]*LedgerAccount{}
	}
	return l, nil
}

// TriageOptions are the maintainer's inputs for one posted report.
type TriageOptions struct {
	Account string // the GitHub account that posted the issue
	Issue   int    // the issue number; kept with the rows
	// Form is what the issue form's own fields say (profile id, app, app
	// version); a field left empty is not compared. The report must hold a
	// player matching every field given.
	Form Player
	// Catalogue is this source tree's profile catalogue; rows are compared
	// with its shipped profiles.
	Catalogue []diagnose.Profile
	OutDir    string // community-reports/
	Ledger    string // the ledger file; must not be inside OutDir
}

// TriageRow is one row of the report as triage judged it.
type TriageRow struct {
	Player    Player // the row's player, without rows
	Row       Row
	Duplicate bool   // this account already sent this row
	Now       string // what the row says of this tree's profile: a Matches value
}

// TriageResult is what triage found and wrote.
type TriageResult struct {
	Rows    []TriageRow
	Written []string // files written, relative to OutDir
}

// Accepted is how many rows were written.
func (t TriageResult) Accepted() int {
	n := 0
	for _, r := range t.Rows {
		if !r.Duplicate {
			n++
		}
	}
	return n
}

// Triage checks one posted report, drops the rows the account already sent,
// compares each row with this tree's profiles and writes the new rows to
// OutDir/<profile>/<issue>.json. It writes nothing when every row is a
// duplicate, and never replaces a file: an issue is triaged once.
func Triage(rep Report, o TriageOptions) (TriageResult, error) {
	var res TriageResult
	if err := CheckReport(rep); err != nil {
		return res, err
	}
	account := Account(o.Account)
	if account == "" {
		return res, fmt.Errorf("account %q is not a GitHub account name", o.Account)
	}
	if o.Issue < 1 {
		return res, errors.New("the issue number must be 1 or more")
	}
	if o.OutDir == "" || o.Ledger == "" {
		return res, errors.New("the output directory and the ledger file are both needed")
	}
	if inside(o.Ledger, o.OutDir) {
		return res, errors.New("the ledger names accounts: keep it outside the community-reports directory")
	}
	if err := checkForm(rep, o.Form); err != nil {
		return res, err
	}
	catalogue := map[string]diagnose.Profile{}
	for _, p := range o.Catalogue {
		if slices.Contains(ShippedProfileIDs, p.ID) {
			catalogue[p.ID] = p
		}
	}
	for _, p := range rep.Players {
		if _, ok := catalogue[p.ProfileID]; p.ProfileID != Unknown && !ok {
			return res, fmt.Errorf("profile %s is not in the loaded catalogue: give the source tree's profiles directory", p.ProfileID)
		}
	}
	ledger, err := ReadLedger(o.Ledger)
	if err != nil {
		return res, err
	}
	for name, a := range ledger.Accounts {
		if slices.Contains(a.Issues, o.Issue) {
			if name == account {
				return res, fmt.Errorf("issue %d was triaged already", o.Issue)
			}
			return res, fmt.Errorf("issue %d was triaged already, under another account", o.Issue)
		}
	}
	mine := ledger.Accounts[account]
	if mine == nil {
		mine = &LedgerAccount{}
	}

	// Judge each row; group the new ones by profile.
	byProfile := map[string][]Player{}
	var profiles []string
	var keys []string
	for _, p := range rep.Players {
		head := Player{ProfileID: p.ProfileID, App: p.App, AppVersion: p.AppVersion}
		var prof *diagnose.Profile
		if pr, ok := catalogue[p.ProfileID]; ok {
			prof = &pr
		}
		kept := head
		for _, r := range p.Rows {
			if r.ForecastReasons == nil {
				r.ForecastReasons = []string{}
			}
			if r.ObservedReasons == nil {
				r.ObservedReasons = []string{}
			}
			k := playerKey(head) + "\x00" + rowKey(r)
			dup := slices.Contains(mine.Rows, k)
			res.Rows = append(res.Rows, TriageRow{Player: head, Row: r, Duplicate: dup, Now: rejudge(r, prof)})
			if dup {
				continue
			}
			kept.Rows = append(kept.Rows, r)
			keys = append(keys, k)
		}
		if len(kept.Rows) == 0 {
			continue
		}
		if byProfile[p.ProfileID] == nil {
			profiles = append(profiles, p.ProfileID)
		}
		byProfile[p.ProfileID] = append(byProfile[p.ProfileID], kept)
	}
	if len(keys) == 0 {
		return res, fmt.Errorf("every row of issue %d was sent by this account before: nothing written", o.Issue)
	}

	// Refuse before writing anything if a file of this issue is there.
	for _, id := range profiles {
		path := filepath.Join(o.OutDir, id, strconv.Itoa(o.Issue)+".json")
		if _, err := os.Lstat(path); err == nil {
			return res, fmt.Errorf("%s exists: issue %d was triaged already", path, o.Issue)
		}
	}
	for _, id := range profiles {
		rel := filepath.Join(id, strconv.Itoa(o.Issue)+".json")
		doc := communityReport{License: License, Issue: o.Issue, Schema: rep.Schema, Service: rep.Service,
			Server: rep.Server, Players: byProfile[id]}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return res, err
		}
		if err := writeNew(filepath.Join(o.OutDir, rel), append(b, '\n')); err != nil {
			return res, err
		}
		res.Written = append(res.Written, rel)
	}
	mine.Issues = append(mine.Issues, o.Issue)
	mine.Rows = append(mine.Rows, keys...)
	ledger.Accounts[account] = mine
	b, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return res, err
	}
	if err := os.MkdirAll(filepath.Dir(o.Ledger), 0o700); err != nil {
		return res, err
	}
	tmp := o.Ledger + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return res, err
	}
	// The ledger is the maintainer's own file, not a library file: a plain
	// rename over it is how it is kept whole.
	return res, os.Rename(tmp, o.Ledger)
}

// communityReport is one file of community-reports/: the rows of one issue
// for one profile. It names no account.
type communityReport struct {
	License string   `json:"license"`
	Issue   int      `json:"issue"`
	Schema  int      `json:"schema"`
	Service string   `json:"service"`
	Server  Server   `json:"server"`
	Players []Player `json:"players"`
}

func checkForm(rep Report, form Player) error {
	if form.ProfileID == "" && form.App == "" && form.AppVersion == "" {
		return nil
	}
	for _, p := range rep.Players {
		if (form.ProfileID == "" || form.ProfileID == p.ProfileID) && (form.App == "" || form.App == p.App) &&
			(form.AppVersion == "" || form.AppVersion == p.AppVersion) {
			return nil
		}
	}
	return fmt.Errorf("the form says profile %q, app %q, version %q; the report has no such player",
		form.ProfileID, form.App, form.AppVersion)
}

// rejudge is what the row says of this tree's profile, from the row's own
// format and outcome: the Matches value the service would give it now.
// A row whose format, the audio included, the report could not name is not in
// the profile; a row the sender's service could not judge stays not judged. A
// playback that was not direct for a reason the media server did not give is no
// evidence for or against what this tree's profile says now, whatever the
// forecast was: not in the profile. So is one of an unknown method with no
// forecast.
func rejudge(r Row, p *diagnose.Profile) string {
	if r.Matches == MatchNotJudged {
		return MatchNotJudged
	}
	if p == nil {
		return MatchNotInProfile
	}
	for _, v := range []string{r.Container, r.Video, r.Range, r.DVProfile, r.Audio} {
		if v == Unknown || v == Other {
			return MatchNotInProfile
		}
	}
	ev := observedEvidence(r.Observed, r.ObservedReasons)
	if ev == evNone {
		if unexplained(r) {
			return MatchNotInProfile
		}
		switch r.Forecast {
		case ForecastDirect:
			ev = evDirect
		case ForecastTranscode:
			ev = evNot
			if besideTheFile(r.ForecastReasons) {
				ev = evSetting
			}
		default:
			return MatchNotInProfile
		}
	}
	return matches(diagnose.Diagnose(fileOf(r), *p).Verdict, ev)
}

// fileOf is a file of the row's format, for the profile's rules. Only "none"
// is a file without audio; rejudge never asks about an audio it cannot name.
func fileOf(r Row) diagnose.File {
	v := &diagnose.Video{Codec: r.Video, Range: r.Range}
	if n, err := strconv.Atoi(strings.TrimSuffix(r.VideoProfile, "bit")); err == nil {
		v.BitDepth = n
	}
	if n, err := strconv.Atoi(r.DVProfile); err == nil {
		v.DVProfile = n
	}
	f := diagnose.File{Container: r.Container, Video: v}
	if r.Audio != None {
		f.Audio = []diagnose.Audio{{Codec: r.Audio, Default: true}}
	}
	return f
}

// inside says whether path is dir or below it.
func inside(path, dir string) bool {
	p, err1 := filepath.Abs(path)
	d, err2 := filepath.Abs(dir)
	if err1 != nil || err2 != nil {
		return true
	}
	rel, err := filepath.Rel(d, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// writeNew writes a file that must not exist yet.
func writeNew(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
