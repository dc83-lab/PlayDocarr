package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/share"
)

const shareUsage = `usage: playdocarr share report [--out FILE]
       playdocarr share triage FILE|- --account NAME --issue N [--profile-id ID] [--app APP] [--app-version V]
                        [--profiles DIR] [--out DIR] [--ledger FILE]`

// shareCmd: playdocarr share report [--out FILE] — the shareable player results
// (GET /share/report), as the server built them, to stdout or FILE. The
// service sends them nowhere: the person reads them and posts them through
// the project's issue form themself.
//
// playdocarr share triage — the maintainer's side, offline: check one posted report
// and write its new rows to community-reports/.
func shareCmd(args []string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New(shareUsage)
	}
	switch args[0] {
	case "report":
		return shareReportCmd(args[1:], w)
	case "triage":
		return shareTriageCmd(args[1:], os.Stdin, w)
	}
	return errors.New(shareUsage)
}

// shareTriageCmd reads one report a person posted (a file, or - for stdin),
// checks every value, drops rows the same account sent before, compares the
// rows with this tree's profiles and writes the new ones to
// <out>/<profile>/<issue>.json. It never edits a profile and opens no
// connection.
func shareTriageCmd(args []string, stdin io.Reader, w io.Writer) error {
	if len(args) == 0 || (strings.HasPrefix(args[0], "-") && args[0] != "-") {
		return errors.New(shareUsage)
	}
	src := args[0]
	fs := flag.NewFlagSet("share triage", flag.ContinueOnError)
	account := fs.String("account", "", "the GitHub account that posted the issue (for dedupe; never written to the reports)")
	issue := fs.Int("issue", 0, "the issue number; kept with the rows")
	profileID := fs.String("profile-id", "", "the issue form's profile id field, checked against the report")
	app := fs.String("app", "", "the issue form's app field, checked against the report")
	appVersion := fs.String("app-version", "", "the issue form's app version field, checked against the report")
	profiles := fs.String("profiles", env("PLAYDOCARR_PROFILES_DIR", "profiles"), "this source tree's profiles directory")
	out := fs.String("out", "community-reports", "where accepted rows are written")
	ledger := fs.String("ledger", "", "the maintainer's record of who sent which rows (default: in the user config directory)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 || *account == "" || *issue == 0 {
		return errors.New(shareUsage)
	}
	if *ledger == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("no user config directory for the ledger, give --ledger: %w", err)
		}
		*ledger = filepath.Join(dir, "playdocarr", "triage-ledger.json")
	}
	in := stdin
	if src != "-" {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	rep, err := share.ReadReport(in)
	if err != nil {
		return fmt.Errorf("refused: %w", err)
	}
	catalogue, err := loadProfiles(*profiles)
	if err != nil {
		return err
	}
	res, err := share.Triage(rep, share.TriageOptions{Account: *account, Issue: *issue,
		Form:      share.Player{ProfileID: *profileID, App: *app, AppVersion: *appVersion},
		Catalogue: catalogue, OutDir: *out, Ledger: *ledger})
	printTriage(w, res)
	if err != nil {
		return fmt.Errorf("refused: %w", err)
	}
	fmt.Fprintf(w, "accepted %d of %d rows; wrote %s (CC0-1.0). No profile was changed: a change needs an independent confirmation and a reviewed commit.\n",
		res.Accepted(), len(res.Rows), strings.Join(res.Written, ", "))
	return nil
}

// printTriage lists each row: its player, its format, what the sender's
// service said of the profile and what this tree's profile says now.
func printTriage(w io.Writer, res share.TriageResult) {
	for _, t := range res.Rows {
		r := t.Row
		mark := "new"
		if t.Duplicate {
			mark = "duplicate"
		}
		judged := r.Matches
		if t.Now != r.Matches {
			judged += " -> " + t.Now + " (this tree)"
		}
		fmt.Fprintf(w, "%-9s %s / %s %s: %s %s %s %s DV:%s %s; forecast %s, observed %s, x%d: %s\n",
			mark, t.Player.ProfileID, t.Player.App, t.Player.AppVersion, r.Container, r.Video, r.VideoProfile,
			r.Range, r.DVProfile, r.Audio, r.Forecast, r.Observed, r.Count, judged)
	}
}

func shareReportCmd(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("share report", flag.ContinueOnError)
	out := fs.String("out", "", "write the report to this file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New(shareUsage)
	}
	b, err := call("GET", "/share/report", nil)
	if err != nil {
		return err
	}
	if *out == "" {
		_, err = w.Write(b)
		return err
	}
	if err := os.WriteFile(*out, b, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "player results written to %s — read them before you post them; attaching the file in GitHub uploads it at once\n", *out)
	return nil
}
