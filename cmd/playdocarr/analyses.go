package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// queueAnswer is the API's answer to POST /analyses.
type queueAnswer struct {
	ReportID string `json:"report_id"`
	analysis.EnqueueResult
}

// listAnswer is the API's answer to GET /analyses.
type listAnswer struct {
	Worker   analysis.Status   `json:"worker"`
	Counts   map[string]int    `json:"counts"`
	Analyses []analysis.Record `json:"analyses"`
}

// analyse queues the files of a report whose fix depends on file analysis
// (profile 7, and HDR10+, remux and added-audio-track files while their fix
// is on):
// `playdocarr analyse --report ID`.
func analyse(args []string) error {
	fs := flag.NewFlagSet("analyse", flag.ContinueOnError)
	id := fs.String("report", "", "report id (see: playdocarr report)")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" {
		return fmt.Errorf("--report is required (the id printed by: playdocarr report)")
	}
	b, err := call("POST", "/analyses", map[string]string{"report_id": *id})
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = os.Stdout.Write(b)
		return err
	}
	return printQueued(os.Stdout, b)
}

func printQueued(w io.Writer, b []byte) error {
	var a queueAnswer
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	fmt.Fprintf(w, "report %s: %d queued, %d already queued, %d already analysed, %d refused\n",
		a.ReportID, a.Queued, a.AlreadyQueued, a.AlreadyAnalysed, len(a.Refused))
	for _, r := range a.Refused {
		name := r.Title
		if name == "" {
			name = r.SourceID
		}
		fmt.Fprintf(w, "  - %s: %s\n", name, r.Reason)
	}
	if a.Queued > 0 {
		fmt.Fprintln(w, "Files are read one at a time while nothing plays. Follow with: playdocarr analyses")
	}
	return nil
}

func printAnalyses(w io.Writer, b []byte) error {
	var a listAnswer
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if a.Worker.On {
		fmt.Fprintln(w, "file analysis: on")
	} else {
		var why []string
		for _, o := range a.Worker.Off {
			why = append(why, o.Reason)
		}
		fmt.Fprintf(w, "file analysis: off — %s\n", strings.Join(why, "; "))
	}
	if r := a.Worker.Running; r != nil {
		fmt.Fprintf(w, "reading now: %s (since %s)\n", r.Title, r.Since.Local().Format("15:04"))
	}
	if wt := a.Worker.Waiting; wt != nil {
		fmt.Fprintf(w, "waiting: %s (since %s)\n", waitingText(wt.Reason), wt.Since.Local().Format("15:04"))
	}
	fmt.Fprintf(w, "queued %d, running %d, done %d, failed %d, refused %d\n",
		a.Counts["queued"], a.Counts["running"], a.Counts["done"], a.Counts["failed"], a.Counts["refused"])
	for _, r := range a.Analyses {
		line := fmt.Sprintf("  [%s] %s", r.State, r.Title)
		switch {
		case r.State == analysis.StateDone && analysis.KindOf(r) == diagnose.AnalysisHDR10Plus:
			line += fmt.Sprintf(" — HDR10+: %s (%.0f s)", r.Reason, r.Seconds)
		case r.State == analysis.StateDone && analysis.KindOf(r) == diagnose.AnalysisRemux:
			line += fmt.Sprintf(" — remux to MKV: %s (%.0f s)", r.Reason, r.Seconds)
		case r.State == analysis.StateDone && analysis.KindOf(r) == diagnose.AnalysisAudio:
			line += fmt.Sprintf(" — added audio track: %s (%.0f s)", r.Reason, r.Seconds)
		case r.State == analysis.StateDone && analysis.KindOf(r) == diagnose.AnalysisSubtitle:
			line += fmt.Sprintf(" — SRT subtitles beside the film: %s (%.0f s)", r.Reason, r.Seconds)
		case r.State == analysis.StateDone:
			line += fmt.Sprintf(" — %s: %s (%.0f s)", r.Loss, r.Reason, r.Seconds)
		case r.Error != "":
			line += " — " + r.Error
		case r.Reason != "":
			line += " — " + r.Reason
		}
		fmt.Fprintln(w, line)
	}
	return nil
}

func waitingText(reason string) string {
	switch reason {
	case analysis.WaitPlayback:
		return "someone is watching"
	case analysis.WaitUnreachable:
		return "the media server does not answer, so it is treated as busy"
	case analysis.WaitQuiet:
		return "playback just ended; waiting for it to stay quiet"
	case analysis.WaitOtherWork:
		return "a fix is using the disk"
	}
	return reason
}
