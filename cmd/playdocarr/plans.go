package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/words"
)

const planUsage = `usage:
  playdocarr plan propose --device ID|NAME (--report ID | --file ID…) [--when tonight|now]
                   [--mode test_first|untested] [--test-when now|tonight] [--key K] [--json]
                                propose a plan of fixes for a named device: a report's fixable files, or
                                source ids of the device's latest report (--file repeats or takes ID,ID).
                                Lossless files, and files that get an added audio track in a library you
                                approved for it, are approved by the server when your standing rules allow
                                it; a lossy file always waits for a person. --mode test_first (default): one test film per kind of fix
                                the device has not confirmed, the rest held until you answer; untested:
                                fix everything without a test. --key makes a retry safe
  playdocarr plan swap-test ID SOURCE_ID [--json]
                                make a held film the test of its kind instead (owner), before the test starts
  playdocarr plan list [--state S] [--json]  plans, newest first
  playdocarr plan show ID [--json]  one plan: its files, their class, size, loss (or what an added audio
                                track adds) and state, its canary and what it waits for
  playdocarr plan approve ID [--lossless-only] [--hash H] [--json]
                                approve a plan's waiting files (owner); --hash is the plan_hash you read
                                (playdocarr plan show); without it the plan as it is now is approved
  playdocarr plan cancel ID [--json]  cancel a plan: its queued fixes are cancelled, a running one finishes`

const decisionUsage = `usage:
  playdocarr decision list [--all] [--json]  the decisions that need you (--all: resolved ones too)
  playdocarr decision resolve ID RESOLUTION [--note TEXT] [--symptom S] [--remind-on YYYY-MM-DD]
                       [--when tonight|now_when_idle] [--lossy-yes ID,ID] [--json]
                                answer one (owner): plan approve|lossless_only|reject, lossy approve|reject,
                                when_now approve|reject, regression undo|dismiss, error retry|dismiss;
                                a test: played_right, something_wrong --symptom S, didnt_watch [--remind-on],
                                release_untested [--when]; a release: tonight|now_when_idle|later
                                [--lossy-yes]; something wrong: test_another|dont_offer|hide_copy|hide_kind|dismiss.
                                Symptoms: no_picture, wrong_colours, no_sound, sound_out_of_step, stutter,
                                wont_start, cant_find_copy, server_converted`

// planAnswer is a plan as the plans routes answer it.
type planAnswer struct {
	plans.Plan
	Items []struct {
		plans.Item
		Result *struct {
			State       string `json:"state"`
			CanaryState string `json:"canary_state"`
			Sibling     string `json:"sibling"`
			Error       string `json:"error"`
		} `json:"result"`
	} `json:"items"`
	Progress map[string]int `json:"progress"`
	Canary   *struct {
		FixID string `json:"fix_id"`
		Title string `json:"title"`
		State string `json:"state"`
		By    string `json:"by"`
	} `json:"canary"`
	Approval  string           `json:"approval"`
	Decisions []decisionAnswer `json:"decisions"`
}

// decisionAnswer is a decision as the decisions routes answer it.
type decisionAnswer struct {
	plans.Decision
	Link        string      `json:"link"`
	Resolutions []string    `json:"resolutions"`
	Plan        *planAnswer `json:"plan"`
}

// writeOr writes the raw answer with --json, else the human form.
func writeOr(w io.Writer, b []byte, asJSON bool, human func() error) error {
	if asJSON {
		_, err := w.Write(b)
		return err
	}
	return human()
}

// positionalThenFlags takes the leading positional arguments, then parses
// the flags after them (Go's flag parser stops at the first positional
// argument, so `cmd ID X --json` would otherwise keep --json as an argument).
// It returns every positional argument, those after the flags included.
func positionalThenFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return append(pos, fs.Args()...), nil
}

// planCmd is `playdocarr plan …`, a client of a running server (propose and cancel:
// agent; approve: owner; reads: read).
func planCmd(args []string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New(planUsage)
	}
	switch args[0] {
	case "propose":
		return planPropose(args[1:], w)
	case "swap-test":
		fs := flag.NewFlagSet("plan swap-test", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, planUsage) }
		pos, err := positionalThenFlags(fs, args[1:])
		if err != nil {
			return err
		}
		if len(pos) != 2 {
			return errors.New(planUsage)
		}
		id, src := pos[0], pos[1]
		b, err := call("POST", "/plans/"+url.PathEscape(id)+"/test-item", map[string]any{"source_id": src})
		if err != nil {
			return err
		}
		return writeOr(w, b, *asJSON, func() error {
			fmt.Fprint(w, "test film changed: ")
			return printPlan(w, b)
		})
	case "list", "ls":
		fs := flag.NewFlagSet("plan list", flag.ContinueOnError)
		state := fs.String("state", "", "only plans in this state (proposed, approved, running, done, cancelled, rejected, expired)")
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, planUsage) }
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			return errors.New(planUsage)
		}
		path := "/plans"
		if *state != "" {
			path += "?state=" + url.QueryEscape(*state)
		}
		b, err := call("GET", path, nil)
		if err != nil {
			return err
		}
		return writeOr(w, b, *asJSON, func() error {
			var a struct {
				Plans []planAnswer `json:"plans"`
			}
			if err := json.Unmarshal(b, &a); err != nil {
				return err
			}
			if len(a.Plans) == 0 {
				fmt.Fprintln(w, "no plans")
			}
			for _, p := range a.Plans {
				printPlanLine(w, p)
			}
			return nil
		})
	case "show":
		fs := flag.NewFlagSet("plan show", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, planUsage) }
		id, err := positional(fs, args[1:], planUsage)
		if err != nil {
			return err
		}
		b, err := call("GET", "/plans/"+url.PathEscape(id), nil)
		if err != nil {
			return err
		}
		return writeOr(w, b, *asJSON, func() error { return printPlan(w, b) })
	case "approve":
		fs := flag.NewFlagSet("plan approve", flag.ContinueOnError)
		losslessOnly := fs.Bool("lossless-only", false, "approve only the files whose fix loses nothing; lossy ones keep waiting for a decision")
		hash := fs.String("hash", "", "the plan_hash you read (playdocarr plan show); default: the plan as it is now")
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, planUsage) }
		id, err := positional(fs, args[1:], planUsage)
		if err != nil {
			return err
		}
		h := *hash
		if h == "" {
			b, err := call("GET", "/plans/"+url.PathEscape(id), nil)
			if err != nil {
				return err
			}
			var p planAnswer
			if err := json.Unmarshal(b, &p); err != nil {
				return err
			}
			h = p.PlanHash
		}
		body := map[string]any{"plan_hash": h}
		if *losslessOnly {
			body["lossless_only"] = true
		}
		b, err := call("POST", "/plans/"+url.PathEscape(id)+"/approve", body)
		if err != nil {
			return err
		}
		return writeOr(w, b, *asJSON, func() error {
			fmt.Fprint(w, "approved: ")
			return printPlan(w, b)
		})
	case "cancel":
		fs := flag.NewFlagSet("plan cancel", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, planUsage) }
		id, err := positional(fs, args[1:], planUsage)
		if err != nil {
			return err
		}
		b, err := call("POST", "/plans/"+url.PathEscape(id)+"/cancel", nil)
		if err != nil {
			return err
		}
		return writeOr(w, b, *asJSON, func() error {
			fmt.Fprint(w, "cancelled (a running fix finishes): ")
			return printPlan(w, b)
		})
	}
	return errors.New(planUsage)
}

func planPropose(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("plan propose", flag.ContinueOnError)
	device := fs.String("device", "", "device id or name (see: playdocarr device list)")
	report := fs.String("report", "", "report id: its fixable files (see: playdocarr report)")
	var files manyFlag
	fs.Var(&files, "file", "a source id of the device's latest report (repeat, or ID,ID)")
	when := fs.String("when", "", "tonight (in the work window; the default) or now")
	mode := fs.String("mode", "", "test_first (the default: one test film per kind first) or untested (fix everything without a test)")
	testWhen := fs.String("test-when", "", "when the tests run: now (an owner's default) or tonight")
	key := fs.String("key", "", "idempotency key: the same key answers the plan it made before")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, planUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New(planUsage)
	}
	if *device == "" {
		return errors.New("--device is required (see: playdocarr device list)")
	}
	if (*report == "") == (len(files) == 0) {
		return errors.New("give either --report ID or --file ID…")
	}
	body := map[string]any{"device": *device}
	if *report != "" {
		body["report_id"] = *report
	}
	var ids []string
	for _, f := range files {
		for _, id := range strings.Split(f, ",") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) > 0 {
		body["source_ids"] = ids
	}
	if *when != "" {
		body["when"] = *when
	}
	if *mode != "" {
		body["mode"] = *mode
	}
	if *testWhen != "" {
		body["test_when"] = *testWhen
	}
	if *key != "" {
		body["idempotency_key"] = *key
	}
	b, err := call("POST", "/plans", body)
	if err != nil {
		return err
	}
	return writeOr(w, b, *asJSON, func() error {
		fmt.Fprint(w, "proposed: ")
		return printPlan(w, b)
	})
}

// printPlanLine is one plan in a list.
func printPlanLine(w io.Writer, p planAnswer) {
	who := nonBlank(p.CreatedBy.TokenName, p.CreatedBy.Role)
	fmt.Fprintf(w, "%s  %-9s  %s  by %s  %s\n", p.ID, p.State, words.Count(len(p.Items), "file", ""), who,
		p.CreatedAt.Local().Format("2006-01-02 15:04"))
	if n := len(p.Decisions); n > 0 {
		fmt.Fprintf(w, "    needs you: %s (playdocarr decision list)\n", words.Count(n, "decision", ""))
	}
}

func printPlan(w io.Writer, b []byte) error {
	var p planAnswer
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	fmt.Fprintf(w, "plan %s  %s\n", p.ID, p.State)
	fmt.Fprintf(w, "    device: %s · when: %s · by %s", p.DeviceID, nonBlank(p.When, plans.WhenTonight),
		nonBlank(p.CreatedBy.TokenName, p.CreatedBy.Role))
	if p.CreatedBy.Client != "" {
		fmt.Fprintf(w, " (%s)", p.CreatedBy.Client)
	}
	fmt.Fprintln(w)
	switch p.Mode {
	case plans.ModeTestFirst:
		fmt.Fprintf(w, "    mode: test first (tests run %s)\n", nonBlank(p.TestWhen, plans.WhenTonight))
	case plans.ModeUntested:
		fmt.Fprintln(w, "    mode: untested (no test copy, nothing remembered)")
	}
	fmt.Fprintf(w, "    plan_hash: %s\n", p.PlanHash)
	switch p.Approval {
	case "auto_approved":
		fmt.Fprintln(w, "    approved by the server under your standing rules")
	case "needs_owner":
		fmt.Fprintln(w, "    waits for your decision")
	}
	if p.Waiting != nil {
		fmt.Fprintf(w, "    waiting: %s", p.Waiting.Reason)
		if p.Waiting.Detail != "" {
			fmt.Fprintf(w, " — %s", p.Waiting.Detail)
		}
		fmt.Fprintln(w)
	}
	if !p.ExpiresAt.IsZero() {
		fmt.Fprintf(w, "    expires: %s\n", p.ExpiresAt.Local().Format("2006-01-02 15:04"))
	}
	for _, it := range p.Items {
		state := it.State
		if it.Result != nil && it.Result.Error != "" {
			state += ": " + it.Result.Error
		} else if it.Reason != "" {
			state += ": " + it.Reason
		}
		if it.Test {
			state += " (test of its kind)"
		}
		fmt.Fprintf(w, "    %s  %s  %s  %s  %s\n", nonBlank(it.Title, it.SourceID), it.ActionClass,
			humanSize(it.Size), it.Remedy, state)
		if it.Loss != "" {
			fmt.Fprintf(w, "        loss: %s\n", it.Loss)
		}
		if it.Adds != "" {
			// An added audio track loses nothing: what it adds, never "loss".
			fmt.Fprintf(w, "        adds: %s\n", it.Adds)
		}
		if it.Alternative != nil {
			fmt.Fprintf(w, "        instead: %s\n", routeWords(*it.Alternative))
		}
		if len(it.Also) > 0 {
			fmt.Fprintf(w, "        also stops direct play: %s\n", strings.Join(it.Also, ", "))
		}
	}
	for _, r := range p.Refused {
		fmt.Fprintf(w, "    not in the plan: %s — %s\n", r.SourceID, r.Reason)
	}
	if c := p.Canary; c != nil {
		fmt.Fprintf(w, "    canary: %s %s", nonBlank(c.Title, c.FixID), c.State)
		if c.By != "" {
			fmt.Fprintf(w, " (by %s)", c.By)
		}
		fmt.Fprintln(w)
	}
	for _, d := range p.Decisions {
		fmt.Fprintf(w, "    needs you: %s %s (playdocarr decision resolve %s …)\n", d.Kind, d.ID, d.ID)
	}
	return nil
}

// humanSize is a byte count for a person.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// decisionCmd is `playdocarr decision …` (reads: read role; resolve: owner).
func decisionCmd(args []string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New(decisionUsage)
	}
	switch args[0] {
	case "list", "ls":
		fs := flag.NewFlagSet("decision list", flag.ContinueOnError)
		all := fs.Bool("all", false, "resolved decisions too")
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, decisionUsage) }
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			return errors.New(decisionUsage)
		}
		path := "/decisions?state=open"
		if *all {
			path = "/decisions"
		}
		b, err := call("GET", path, nil)
		if err != nil {
			return err
		}
		return writeOr(w, b, *asJSON, func() error {
			var a struct {
				Decisions []decisionAnswer `json:"decisions"`
			}
			if err := json.Unmarshal(b, &a); err != nil {
				return err
			}
			if len(a.Decisions) == 0 {
				fmt.Fprintln(w, "nothing needs you")
			}
			for _, d := range a.Decisions {
				printDecision(w, d)
			}
			return nil
		})
	case "resolve":
		fs := flag.NewFlagSet("decision resolve", flag.ContinueOnError)
		note := fs.String("note", "", "why, kept with the decision")
		symptom := fs.String("symptom", "", "what was wrong (something_wrong)")
		remindOn := fs.String("remind-on", "", "the reminder day, YYYY-MM-DD (didnt_watch)")
		when := fs.String("when", "", "tonight or now_when_idle (release_untested)")
		lossyYes := fs.String("lossy-yes", "", "comma-separated source ids of lossy films approved with a release")
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, decisionUsage) }
		pos, err := positionalThenFlags(fs, args[1:])
		if err != nil {
			return err
		}
		if len(pos) != 2 {
			return errors.New(decisionUsage)
		}
		body := map[string]any{"resolution": pos[1]}
		for k, v := range map[string]string{"note": *note, "symptom": *symptom, "when": *when} {
			if v != "" {
				body[k] = v
			}
		}
		if *remindOn != "" {
			day, err := time.ParseInLocation(time.DateOnly, *remindOn, time.Local)
			if err != nil {
				return fmt.Errorf("--remind-on wants a day as YYYY-MM-DD: %w", err)
			}
			body["remind_on"] = day.UTC().Format(time.RFC3339)
		}
		if *lossyYes != "" {
			body["lossy_yes"] = strings.Split(*lossyYes, ",")
		}
		b, err := call("POST", "/decisions/"+url.PathEscape(pos[0])+"/resolve", body)
		if err != nil {
			return err
		}
		return writeOr(w, b, *asJSON, func() error {
			var d decisionAnswer
			if err := json.Unmarshal(b, &d); err != nil {
				return err
			}
			fmt.Fprint(w, "resolved: ")
			printDecision(w, d)
			return nil
		})
	}
	return errors.New(decisionUsage)
}

func printDecision(w io.Writer, d decisionAnswer) {
	fmt.Fprintf(w, "%s  %s  %s", d.ID, d.Kind, d.State)
	if d.Resolution != "" {
		fmt.Fprintf(w, ": %s", d.Resolution)
	}
	fmt.Fprintf(w, "  %s\n", d.CreatedAt.Local().Format(time.DateTime))
	if d.PlanID != "" {
		fmt.Fprintf(w, "    plan: %s\n", d.PlanID)
	}
	if d.FixID != "" {
		fmt.Fprintf(w, "    fix: %s\n", d.FixID)
	}
	if d.Note != "" {
		fmt.Fprintf(w, "    %s\n", d.Note)
	}
	if d.AnswerWords != "" {
		fmt.Fprintf(w, "    %s\n", d.AnswerWords)
	}
	for _, a := range d.Advice {
		fmt.Fprintf(w, "    - %s\n", a)
	}
	if d.State == "open" {
		rs := d.Resolutions // as the server answered: it leaves out what it would refuse now
		if rs == nil {
			rs = plans.Resolutions[d.Kind] // an older server that does not say
		}
		if len(rs) > 0 {
			fmt.Fprintf(w, "    answer: playdocarr decision resolve %s %s\n", d.ID, strings.Join(rs, "|"))
		}
	}
}
