package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/words"
)

const purgeUsage = `usage:
  playdocarr purge [--json]          the retention purge as a dry run: every hidden copy the service
                                     left behind, its state and why; nothing is deleted
  playdocarr purge run --plan HASH [--json] a person's run: delete the eligible names of the list playdocarr purge
                                     showed with that plan hash, and nothing else (at most 20 names a run;
                                     it waits while something plays, stops when something starts, and at
                                     the first conflict); a list that changed since is refused.
  playdocarr purge run --dry-run [--json]  list what a run would act on; delete nothing
  A purge runs on its own only on a library whose person gave the purge consent (playdocarr settings originals),
  and for an original a person asked to delete that could not go at once; an agent cannot start one.`

// purgeCmd is `playdocarr purge …`, a client of a running server.
func purgeCmd(args []string, w io.Writer) error {
	run := len(args) > 0 && args[0] == "run"
	if run {
		args = args[1:]
	}
	fs := flag.NewFlagSet("purge", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	var dry *bool
	var plan *string
	if run {
		dry = fs.Bool("dry-run", false, "list what a run would act on; delete nothing")
		plan = fs.String("plan", "", "the plan hash playdocarr purge printed for the list you saw")
	}
	fs.Usage = func() { fmt.Fprintln(os.Stderr, purgeUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s", purgeUsage)
	}
	var (
		b   []byte
		err error
	)
	if run {
		if !*dry && *plan == "" {
			return fmt.Errorf("playdocarr purge run needs --plan HASH: run playdocarr purge, read the list, then playdocarr purge run --plan with the hash it prints")
		}
		body := map[string]any{"dry_run": *dry}
		if !*dry {
			body["plan_hash"] = *plan
		}
		b, err = call("POST", "/purge/runs", body)
	} else {
		b, err = call("GET", "/purge", nil)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	if run {
		return printPurgeRun(w, b, *dry)
	}
	return printPurgeList(w, b)
}

// printPurgeList prints GET /purge.
func printPurgeList(w io.Writer, b []byte) error {
	var a struct {
		On      bool                 `json:"on"`
		Off     []fixqueue.OffReason `json:"off_reasons"`
		LastRun *store.PurgeRunRow   `json:"last_run"`
		Plan    string               `json:"plan_hash"`
		Items   []purge.Candidate    `json:"items"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if a.On {
		fmt.Fprintln(w, "retention purge: on — started only by a person, on the list below")
	} else {
		var why []string
		for _, o := range a.Off {
			why = append(why, o.Reason)
		}
		fmt.Fprintf(w, "retention purge: off — %s\n", strings.Join(why, "; "))
	}
	fmt.Fprintln(w, "last run: "+lastPurgeText(a.LastRun))
	printPurgeItems(w, a.Items)
	if a.On && a.Plan != "" {
		fmt.Fprintln(w, "to delete the eligible names above, and only those: playdocarr purge run --plan "+a.Plan)
	}
	return nil
}

// printPurgeRun prints POST /purge/runs.
func printPurgeRun(w io.Writer, b []byte, dry bool) error {
	var a struct {
		Run   *fixqueue.PurgeRun `json:"run"`
		Items []purge.Candidate  `json:"items"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if dry || a.Run == nil {
		fmt.Fprintln(w, "dry run: nothing was deleted")
		printPurgeItems(w, a.Items)
		return nil
	}
	r := a.Run
	fmt.Fprintf(w, "purge run: %s deleted, %s freed, %s\n", words.Count(r.Removed, "hidden name", ""),
		notify.SizeText(r.FreedBytes), conflictText(r.Conflict))
	if r.Stopped != "" {
		fmt.Fprintln(w, "  stopped: "+r.Stopped)
	}
	for _, act := range r.Acted {
		line := fmt.Sprintf("  [%s] %s", act.Outcome, purgeName(act.Item))
		if act.JobID != "" {
			line += "  journal " + act.JobID
		}
		if act.Note != "" {
			line += " — " + act.Note
		}
		fmt.Fprintln(w, line)
	}
	fmt.Fprintln(w, "now:")
	printPurgeItems(w, a.Items)
	return nil
}

// printPurgeItems prints the list: a one-line count, then each name with its
// state and reason. The size counts each copy once: a second name frees
// nothing, the copy's last name holds the data.
func printPurgeItems(w io.Writer, items []purge.Candidate) {
	n, size := 0, int64(0)
	for _, it := range items {
		if it.State == purge.Eligible {
			n++
			if it.Kind != swap.PurgeSecondName {
				size += it.Size
			}
		}
	}
	fmt.Fprintf(w, "%s listed; %d eligible now (%s)\n", words.Count(len(items), "hidden name", ""), n, notify.SizeText(size))
	for _, it := range items {
		line := fmt.Sprintf("  [%s] %s", it.State, strings.ReplaceAll(string(it.Kind), "_", " "))
		if it.FixID != "" {
			line += " of fix " + it.FixID
		}
		if it.Size > 0 {
			line += ", " + notify.SizeText(it.Size)
		}
		if it.State == purge.Waiting && !it.EligibleAt.IsZero() {
			line += ", eligible from " + it.EligibleAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintln(w, line)
		if it.Name != "" {
			fmt.Fprintln(w, "      "+purgeName(it))
		}
		if it.Reason != "" {
			fmt.Fprintln(w, "      "+it.Reason)
		}
	}
}

// purgeName is a listed name as the library knows it, with the pool's disk that
// holds it when the job ran on one.
func purgeName(it purge.Candidate) string {
	if it.Pool == "" {
		return it.Name
	}
	return it.Pool + " (on the pool's disk " + it.Disk + ")"
}

func lastPurgeText(r *store.PurgeRunRow) string {
	if r == nil {
		return "none"
	}
	s := fmt.Sprintf("%s by %s — %d deleted, %s freed, %s", r.At.Local().Format(time.DateTime), nonBlank(r.Who, "unknown"),
		r.Removed, notify.SizeText(r.FreedBytes), conflictText(r.Conflict))
	if r.Stopped != "" {
		s += " (stopped: " + r.Stopped + ")"
	}
	return s
}

func conflictText(c bool) string {
	if c {
		return "stopped at a conflict (that name was not deleted)"
	}
	return "no conflict"
}
