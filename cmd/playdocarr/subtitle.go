package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

const subtitleUsage = `usage:
  playdocarr subtitle pick SOURCE_ID TRACK [--report ID] [--json]
                         say which subtitle track you turn on in one film, by the track number playdocarr report
                         lists for it (--report: the report you read it in; the latest one without it).
                         The SRT sidecar is then offered for that track; no file is changed and nothing
                         is approved. Dropped when the film's file changes (owner)
  playdocarr subtitle clear SOURCE_ID [--json]
                         forget the pick: the report asks again (owner)`

// subtitleCmd is `playdocarr subtitle`, a client of a running server.
func subtitleCmd(args []string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New(subtitleUsage)
	}
	fs := flag.NewFlagSet("subtitle", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	report := fs.String("report", "", "the report the track number was read in")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, subtitleUsage) }
	// The flags may stand before, between or after the ids.
	var pos []string
	for rest := args[1:]; ; {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		pos, rest = append(pos, fs.Arg(0)), fs.Args()[1:]
	}

	var b []byte
	var err error
	switch {
	case args[0] == "pick" && len(pos) == 2:
		track, convErr := strconv.Atoi(pos[1])
		if convErr != nil {
			return fmt.Errorf("%q is not a track number; playdocarr report lists the film's tracks by number", pos[1])
		}
		body := map[string]any{"index": track}
		if *report != "" {
			body["report_id"] = *report
		}
		b, err = call("PUT", "/settings/subtitle-tracks/"+url.PathEscape(pos[0]), body)
	case args[0] == "clear" && len(pos) == 1 && *report == "":
		b, err = call("DELETE", "/settings/subtitle-tracks/"+url.PathEscape(pos[0]), nil)
	default:
		return errors.New(subtitleUsage)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	if args[0] == "clear" {
		fmt.Fprintln(w, "cleared: the report asks again which subtitle track is turned on")
		return nil
	}
	return printSubtitlePick(w, b)
}

// printSubtitlePick says what the film's finding reads with the pick.
func printSubtitlePick(w io.Writer, b []byte) error {
	var a struct {
		Finding diagnose.Finding `json:"finding"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	fmt.Fprintf(w, "picked: %s (%s)\n  %s\n", a.Finding.Reason, a.Finding.Remedy, a.Finding.Explain)
	return nil
}

// printSubtitleChoices lists the tracks a finding lets a person pick from and
// the command that picks one; nothing for any other finding.
func printSubtitleChoices(w io.Writer, sourceID, reportID string, f diagnose.Finding) {
	if len(f.SubtitleChoices) == 0 {
		return
	}
	fmt.Fprintln(w, "    which subtitle track you turn on:")
	for _, c := range f.SubtitleChoices {
		mark := ""
		if f.SubtitleTrack != nil && f.SubtitleTrack.Index == c.Index {
			mark = "  [picked]"
		}
		fmt.Fprintf(w, "      %d  %s%s\n", c.Index, c.Label, mark)
	}
	fmt.Fprintf(w, "    pick one: playdocarr subtitle pick %s TRACK --report %s\n", sourceID, reportID)
}
