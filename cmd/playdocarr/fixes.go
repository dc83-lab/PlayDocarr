package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/words"
)

// fixQueueAnswer is the API's answer to POST /fixes.
type fixQueueAnswer struct {
	ReportID string `json:"report_id"`
	fixqueue.EnqueueResult
}

// fixListAnswer is the API's answer to GET /fixes.
type fixListAnswer struct {
	Worker   fixqueue.Status `json:"worker"`
	Counts   map[string]int  `json:"counts"`
	Awaiting int             `json:"awaiting_confirmation"`
	Fixes    []struct {
		fixqueue.Record
		Regression     *server.Regression `json:"regression"`
		Tile           string             `json:"tile"`
		DefaultVersion string             `json:"default_version"`
		TileNote       string             `json:"tile_note"`
		PurgeAt        time.Time          `json:"purge_at"`
		Undoable       bool               `json:"undoable"`
	} `json:"fixes"`
}

const fixUsage = `usage:
  playdocarr fix --report ID [--json]  queue every analysed lossless file of a report (profile 7,
                                     HDR10+ while the HDR10+ fix is on, another file type —
                                     a remux to MKV beside the original — while the remux is on,
                                     and the added compatible audio track (E-AC-3), the original
                                     track kept, while that fix is on and its library is approved)
  playdocarr fix --source ID[,ID…] [--json] queue named files of the latest report
  playdocarr fix --source ID --approve-lossy [--note TEXT]
                                     also approve the loss for named files whose fix is lossy
                                     (in a library that replaces originals, the original may be
                                     deleted later: playdocarr fix preview says when)
  playdocarr fix preview SOURCE_ID   before a fix: the copy's name, whether it shares the
                                     original's title and which version plays by default
  playdocarr fix confirm FIX_ID      a test copy played right. A test of a kind counts only when the
                                     server saw it play directly on the device: the kind is remembered and
                                     its waiting films wait for your release (playdocarr decision list). The test of
                                     an SRT file beside the film opens once the original's listing shows
                                     it, and your yes alone passes it. Any other first copy lets the rest
                                     of its batch run
  playdocarr fix reject FIX_ID       a test copy was not right. A test of a kind: that kind waits on the
                                     device (in every open plan) and a decision says what may help; any
                                     other first copy: the rest of its batch is cancelled. The copy stays
                                     until you undo it (playdocarr fix undo)
  playdocarr fix problem FIX_ID SYMPTOM  a published copy was not right on its device (its plan's, or the
                                     device of the report it was queued from): that kind holds
                                     there, and a decision says what may help (SYMPTOM: no_picture,
                                     wrong_colours, no_sound, sound_out_of_step, stutter, wont_start,
                                     cant_find_copy, server_converted)
  playdocarr fix stop                cancel every queued fix and stop the running one (originals untouched)
  playdocarr fix undo FIX_ID         undo one finished fix: its copy is hidden from the
                                     library at once and kept under a hidden name until a retention purge
                                     deletes it after the retention days: one a person starts (playdocarr purge),
                                     or the automatic one on a library with the purge consent; the
                                     original stays, and gets its name back where the copy had taken
                                     it. One fix per call; there is no undo-all
  playdocarr fixes [--json]          the queue, outcomes and why the worker waits or is off
  playdocarr fixes dismiss-complaint FIX_ID COMPLAINT_ID [--note TEXT]
                                     close one "something was wrong" about a published copy (playdocarr fixes
                                     lists the open ones with their ids). It ends the hold that complaint
                                     puts on the copy's original; it deletes nothing, confirms nothing
                                     and is not "played right". A person's act: an agent is refused`

// fixesCmd is `playdocarr fixes …`: the list, or dismiss-complaint.
func fixesCmd(args []string, w io.Writer) error {
	if len(args) > 0 && args[0] == "dismiss-complaint" {
		return dismissComplaint(args[1:], w)
	}
	return clientCmd("GET", "/fixes", nil, args, func(b []byte) error { return printFixes(w, b) })
}

// dismissComplaint is `playdocarr fixes dismiss-complaint FIX_ID COMPLAINT_ID`: a
// person closes that one complaint about a published copy.
func dismissComplaint(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("fixes dismiss-complaint", flag.ContinueOnError)
	note := fs.String("note", "", "why, kept with the complaint")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, fixUsage) }
	// The flag may stand before, between or after the ids.
	var pos []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		pos, rest = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	if len(pos) != 2 {
		return fmt.Errorf("%s", fixUsage)
	}
	body := map[string]any{}
	if *note != "" {
		body["note"] = *note
	}
	b, err := call("POST", "/fixes/"+url.PathEscape(pos[0])+"/complaints/"+url.PathEscape(pos[1])+"/dismiss", body)
	if err != nil {
		return fmt.Errorf("not dismissed: %w", err)
	}
	var r fixqueue.Record
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	fmt.Fprintf(w, "dismissed: %s\n", nonBlank(r.Title, r.ID))
	for _, c := range r.Complaints {
		if c.ID != pos[1] {
			continue
		}
		fmt.Fprintf(w, "  complaint %s\n  closed %s by %s", complaintText(c),
			c.ClosedAt.Local().Format("2006-01-02 15:04"), nonBlank(c.ClosedBy, "a person"))
		if c.Note != "" {
			fmt.Fprintf(w, ": %s", c.Note)
		}
		fmt.Fprintln(w)
	}
	if n := len(r.OpenComplaints()); n > 0 {
		fmt.Fprintf(w, "  %s still open on this copy (playdocarr fixes)\n", words.Count(n, "complaint is", "complaints are"))
	}
	fmt.Fprintln(w, "  nothing was deleted, and this does not say the copy played right")
	return nil
}

// complaintText names a complaint: its id, what was wrong, where and when.
func complaintText(c fixqueue.Complaint) string {
	s := c.ID + ": " + nonBlank(strings.ReplaceAll(c.Symptom, "_", " "), "something was wrong")
	if c.DeviceID != "" {
		s += " on device " + c.DeviceID
	}
	if !c.At.IsZero() {
		s += ", " + c.At.Local().Format("2006-01-02")
	}
	return s
}

// fixConfirm is `playdocarr fix confirm ID`: a test copy played right.
func fixConfirm(w io.Writer, id string) error {
	b, err := call("POST", "/fixes/"+url.PathEscape(id)+"/confirm", nil)
	if err != nil {
		return err
	}
	var r fixqueue.Record
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if r.PlanID != "" && r.Batch != "" && r.Batch != r.PlanID {
		// A test of a kind: its films wait for their own release.
		fmt.Fprintf(w, "confirmed: %s — the device remembers this kind of fix; the films of it that wait are "+
			"released by your own answer: playdocarr decision list\n", nonBlank(r.Title, r.ID))
		return nil
	}
	fmt.Fprintf(w, "confirmed: %s — the rest of its batch may run in the work window\n", nonBlank(r.Title, r.ID))
	return nil
}

// fixReject is `playdocarr fix reject ID`: a test copy was not right.
func fixReject(w io.Writer, id string) error {
	b, err := call("POST", "/fixes/"+url.PathEscape(id)+"/reject", nil)
	if err != nil {
		return err
	}
	var r struct {
		Fix       fixqueue.Record `json:"fix"`
		Cancelled int             `json:"cancelled"`
		Wrong     string          `json:"wrong_decision"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if r.Wrong != "" {
		fmt.Fprintf(w, "rejected: %s — this kind of fix now waits on the device, in every open plan; what may help: "+
			"playdocarr decision list (decision %s). Its copy stays in the library until you undo it: playdocarr fix undo %s\n",
			nonBlank(r.Fix.Title, r.Fix.ID), r.Wrong, r.Fix.ID)
		return nil
	}
	fmt.Fprintf(w, "rejected: %s — %s of its batch cancelled, no other batch touched; "+
		"its copy stays in the library until you undo it: playdocarr fix undo %s\n", nonBlank(r.Fix.Title, r.Fix.ID), words.Count(r.Cancelled, "fix", "fixes"), r.Fix.ID)
	return nil
}

// fixCmd is `playdocarr fix …`.
func fixCmd(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "confirm":
			if len(args) != 2 {
				return fmt.Errorf("%s", fixUsage)
			}
			return fixConfirm(os.Stdout, args[1])
		case "reject":
			if len(args) != 2 {
				return fmt.Errorf("%s", fixUsage)
			}
			return fixReject(os.Stdout, args[1])
		case "problem":
			if len(args) != 3 {
				return fmt.Errorf("%s", fixUsage)
			}
			b, err := call("POST", "/fixes/"+url.PathEscape(args[1])+"/problem", map[string]any{"symptom": args[2]})
			if err != nil {
				return err
			}
			var d decisionAnswer
			if err := json.Unmarshal(b, &d); err != nil {
				return err
			}
			fmt.Print("reported: ")
			printDecision(os.Stdout, d)
			return nil
		case "preview":
			if len(args) != 2 {
				return fmt.Errorf("%s", fixUsage)
			}
			b, err := call("GET", "/fixes/preview?source_id="+url.QueryEscape(args[1]), nil)
			if err != nil {
				return err
			}
			return printFixPreview(os.Stdout, b)
		case "undo":
			if len(args) != 2 {
				return fmt.Errorf("%s", fixUsage)
			}
			return fixUndo(os.Stdout, args[1])
		case "stop":
			b, err := call("DELETE", "/fixes/queue", nil)
			if err != nil {
				return err
			}
			var r struct {
				Dropped int `json:"dropped"`
			}
			json.Unmarshal(b, &r)
			fmt.Printf("%s cancelled (kept in playdocarr fixes); a running fix, if any, was stopped and its partial copy discarded\n", words.Count(r.Dropped, "queued fix", "queued fixes"))
			return nil
		}
	}
	fs := flag.NewFlagSet("fix", flag.ContinueOnError)
	id := fs.String("report", "", "report id (see: playdocarr report)")
	src := fs.String("source", "", "comma-separated source ids of the latest report")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	lossy := fs.Bool("approve-lossy", false, "approve the loss for the named files (full enhancement layer)")
	note := fs.String("note", "", "why, kept with the approval")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, fixUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if (*id == "") == (*src == "") {
		return fmt.Errorf("%s", fixUsage)
	}
	body := map[string]any{"report_id": *id}
	if *src != "" {
		body = map[string]any{"source_ids": strings.Split(*src, ",")}
	}
	if *lossy {
		if *src == "" {
			return fmt.Errorf("--approve-lossy needs --source: a whole report is never approved for loss")
		}
		body["approve_lossy"] = true
		if *note != "" {
			body["approval_note"] = *note
		}
	}
	b, err := call("POST", "/fixes", body)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = os.Stdout.Write(b)
		return err
	}
	return printFixQueued(os.Stdout, b)
}

// printFixPreview prints the API's answer to GET /fixes/preview.
func printFixPreview(w io.Writer, b []byte) error {
	var p struct {
		SourceID       string `json:"source_id"`
		CopyName       string `json:"copy_name"`
		Tile           string `json:"tile"`
		TileReason     string `json:"tile_reason"`
		TileAdvice     string `json:"tile_advice"`
		DefaultVersion string `json:"default_version"`
		DefaultReason  string `json:"default_reason"`
		ServerVersion  string `json:"server_version"`
		OriginalNote   string `json:"original_note"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	tile := map[string]string{"together": "one title with the original (two versions)",
		"separate": "a title of its own, apart from the original", "uncertain": "not certain — the library scan will tell"}
	def := map[string]string{"original": "the original", "copy": "the copy", "uncertain": "not certain"}
	if p.OriginalNote != "" {
		fmt.Fprintf(w, "copy name: %s (it takes the original's name when published)\n", p.CopyName)
		fmt.Fprintf(w, "original:  %s\n", p.OriginalNote)
	} else {
		fmt.Fprintf(w, "copy name: %s (the original keeps its name)\n", p.CopyName)
	}
	fmt.Fprintf(w, "title:     %s\n           %s\n", nonBlank(tile[p.Tile], p.Tile), p.TileReason)
	if p.TileAdvice != "" {
		fmt.Fprintf(w, "           to show it as one title: %s\n", p.TileAdvice)
	}
	fmt.Fprintf(w, "plays by default: %s\n           %s\n", nonBlank(def[p.DefaultVersion], p.DefaultVersion), p.DefaultReason)
	fmt.Fprintf(w, "media server version: %s\n", nonBlank(p.ServerVersion, "unknown"))
	return nil
}

// fixUndo is `playdocarr fix undo FIX_ID`: POST /fixes/{id}/undo, then what it did,
// or the refusal (which names any file a person may remove by hand).
func fixUndo(w io.Writer, id string) error {
	b, err := call("POST", "/fixes/"+url.PathEscape(id)+"/undo", nil)
	if err != nil {
		return fmt.Errorf("not undone: %w", err)
	}
	var a struct {
		Fix  fixqueue.Record `json:"fix"`
		Undo swap.Record     `json:"undo"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	days, auto := retentionOf(a.Fix.LocalPath)
	return printFixUndo(w, a.Fix, a.Undo, days, auto)
}

// isSidecar: f wrote an SRT subtitle file beside its film, not a copy of it.
func isSidecar(f fixqueue.Record) bool { return f.Remedy == fixqueue.RemedySRTSidecar }

// printFixUndo prints a finished undo the way the web page says it.
func printFixUndo(w io.Writer, f fixqueue.Record, u swap.Record, days int, auto bool) error {
	copyName := ""
	if f.Result != nil {
		copyName = filepath.Base(f.Result.Sibling)
	}
	if isSidecar(f) {
		// A subtitle file beside its film is removed; there is no copy and no original.
		fmt.Fprintf(w, "subtitles removed: %s\n", nonBlank(f.Title, f.ID))
		fmt.Fprintf(w, "  the subtitle file %s is hidden from the library at once (the media server drops it at its next library scan)\n", nonBlank(copyName, "of this fix"))
	} else {
		fmt.Fprintf(w, "undone: %s\n", nonBlank(f.Title, f.ID))
		fmt.Fprintf(w, "  the copy %s is hidden from the library at once (the media server drops it at its next library scan)\n", nonBlank(copyName, "of this fix"))
	}
	fmt.Fprintf(w, "  and %s; %s\n", purgeWords(days, auto), undoneOriginal(f))
	if u.Note != "" {
		note := u.Note
		if isSidecar(f) {
			note = sidecarWords.Replace(note)
		}
		fmt.Fprintf(w, "  journal %s: %s\n", u.JobID, note)
	} else if u.JobID != "" {
		fmt.Fprintf(w, "  journal %s (playdocarr journal)\n", u.JobID)
	}
	return nil
}

// sidecarWords tells a placement journal note, written of any published file
// as "the copy", of a subtitle file: on a library without a no-replace rename
// the undo's note says the copy's visible name was unlinked and its data
// stays under a hidden name; after removing subtitles the subtitle file's
// visible name was removed and its hidden link stays until the retention
// purge. Only the words change; the stored note does not. The web Journal
// words it the same (SRTNOTE in internal/server/ui/app.js).
var sidecarWords = strings.NewReplacer(
	" was unlinked; its data stays under the hidden name ", " was removed; its hidden link stays as ",
	"the copy's", "the subtitle file's", "the copy", "the subtitle file",
	"converted file", "subtitle file")

// undoneOriginal says what the undo of f meant for the original, as the web
// page does: "untouched" only where no replace ever touched the library.
func undoneOriginal(f fixqueue.Record) string {
	if isSidecar(f) {
		return "the film is untouched"
	}
	switch at := originalAway(f); {
	case f.Result != nil && f.Result.Replaced:
		return "the original has its name back"
	case at != "":
		return "this did not bring the original back: " + at
	case replaceStopped(f) != "":
		return "this did not touch the original"
	}
	return "the original is untouched"
}

// originalAway says where the original of a replace that did not end cleanly
// is, or "" when it is under the film's name or held.
func originalAway(f fixqueue.Record) string {
	switch r := f.Result; {
	case r == nil || r.OriginalAt == "" && !r.OriginalUnsure:
		return ""
	case r.OriginalAt == "":
		return "the original was not found, so where it is now is not known"
	case r.OriginalUnsure:
		return "the original may be at " + r.OriginalAt
	default:
		return "the original is at " + r.OriginalAt
	}
}

// replaceStopped is why a replace of the original, or a delete of it, stopped
// or is not finished; "" when neither is so.
func replaceStopped(f fixqueue.Record) string {
	if d := f.DeleteOriginal; d != nil && nonBlank(d.Stopped, d.Note) != "" {
		return nonBlank(d.Stopped, d.Note)
	}
	if lr := f.LaterReplace; lr != nil && lr.Stopped != "" {
		return "replacing the original stopped: " + lr.Stopped
	}
	return ""
}

// purgeWords says what becomes of an undone copy: it keeps its space under a
// hidden name until a retention purge deletes it, no sooner than the
// library's retention days after the undo. On a library without the purge
// consent only a run a person starts does; with it (auto), the automatic
// purge does at the first quiet moment after those days. days < 0 = the
// library is not known here, so neither is its consent; 0 = no wait.
func purgeWords(days int, auto bool) string {
	switch {
	case days < 0:
		return "it stays on disk under a hidden name until a retention purge deletes it, the library's retention days " +
			"after the undo at the earliest: one a person starts (see playdocarr purge), or the automatic purge on a library " +
			"whose person gave the purge consent"
	case auto:
		after := "at the first quiet moment after the undo (this library keeps it no days)"
		if days > 0 {
			after = "at the first quiet moment " + dayCount(days) + " after the undo"
		}
		return "it stays on disk under a hidden name until this library's automatic purge (the purge consent given in " +
			"Settings) deletes it by itself, " + after + "; a purge a person starts may delete it then too (see playdocarr purge)"
	}
	after := "as soon as the undo is done (this library keeps it no days)"
	if days > 0 {
		after = dayCount(days) + " after the undo at the earliest"
	}
	return "it stays on disk under a hidden name until a retention purge a person starts deletes it, " + after +
		" (the automatic purge does not act on this library now, so nothing deletes it on its own; see playdocarr purge)"
}

func dayCount(n int) string { return words.Count(n, "day", "") }

// retentionOf reads the retention days and the purge consent of the library
// holding a file; days -1 when the placement settings cannot be read or no
// library holds it.
func retentionOf(localPath string) (days int, auto bool) {
	b, err := call("GET", "/settings/placement", nil)
	if err != nil {
		return -1, false
	}
	return libraryRetention(b, localPath)
}

// libraryRetention picks, from GET /settings/placement, the retention days
// and whether undone copies are purged by themselves now, of the deepest library root that holds
// path; days -1 when none does.
func libraryRetention(b []byte, path string) (days int, auto bool) {
	var p struct {
		Libraries []struct {
			Root        string `json:"root"`
			UndonePurge bool   `json:"undone_copies_purge"`
			Settings    struct {
				RetentionDays int `json:"retention_days"`
			} `json:"settings"`
		} `json:"libraries"`
	}
	if path == "" || json.Unmarshal(b, &p) != nil {
		return -1, false
	}
	best, days := -1, -1
	for _, l := range p.Libraries {
		root := strings.TrimRight(l.Root, "/")
		if l.Root == "" || (path != root && !strings.HasPrefix(path, root+"/")) || len(root) <= best {
			continue
		}
		best, days, auto = len(root), l.Settings.RetentionDays, l.UndonePurge
	}
	return days, auto
}

func nonBlank(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func printFixQueued(w io.Writer, b []byte) error {
	var a fixQueueAnswer
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	fmt.Fprintf(w, "report %s: %d queued, %d already queued, %d already fixed, %d refused\n",
		a.ReportID, a.Queued, a.AlreadyQueued, a.AlreadyFixed, len(a.Refused))
	for _, r := range a.Refused {
		fmt.Fprintf(w, "  - %s: %s\n", nonBlank(r.Title, r.SourceID), r.Reason)
	}
	if a.Queued > 0 {
		fmt.Fprintln(w, "Fixes run one file at a time in the work window while nothing plays. The first copy is")
		fmt.Fprintln(w, "the canary: play it on the device, then: playdocarr fix confirm FIX_ID. Follow with: playdocarr fixes")
	}
	return nil
}

func printFixes(w io.Writer, b []byte) error {
	var a fixListAnswer
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if a.Worker.On {
		fmt.Fprintf(w, "fixes: on (keep-both) — %.1f GB started tonight\n", float64(a.Worker.TonightBytes)/1e9)
	} else {
		var why []string
		for _, o := range a.Worker.Off {
			why = append(why, o.Reason)
		}
		fmt.Fprintf(w, "fixes: off — %s\n", strings.Join(why, "; "))
	}
	for _, o := range a.Worker.RemediesOff {
		name, _ := fixqueue.RemedyTitle(o.Remedy)
		fmt.Fprintf(w, "%s fix: off — %s\n", name, o.Reason)
	}
	if v := a.Worker.PoolVisibility; v != nil {
		fmt.Fprintf(w, "pool visibility pending: %s, the oldest for %s\n", words.Count(v.Pending, "file", ""),
			time.Duration(v.OldestSeconds)*time.Second)
	}
	if r := a.Worker.Running; r != nil {
		fmt.Fprintf(w, "fixing now: %s (since %s)\n", r.Title, r.Since.Local().Format("15:04"))
	}
	if wt := a.Worker.Waiting; wt != nil {
		line := "waiting: " + fixWaitingText(wt.Reason)
		if wt.Detail != "" {
			line += " — " + wt.Detail
		}
		if !wt.Next.IsZero() {
			line += " (next opening " + wt.Next.Local().Format("Mon 15:04") + ")"
		}
		fmt.Fprintln(w, line)
	}
	fmt.Fprintf(w, "queued %d, running %d, done %d, failed %d, refused %d, undone %d", a.Counts["queued"], a.Counts["running"],
		a.Counts["done"], a.Counts["failed"], a.Counts["refused"], a.Counts["undone"])
	if n := a.Counts["cancelled"]; n > 0 {
		fmt.Fprintf(w, ", cancelled %d", n)
	}
	fmt.Fprintf(w, "; %s confirmation\n", words.Count(a.Awaiting, "copy awaits", "copies await"))
	for _, r := range a.Fixes {
		line := fmt.Sprintf("  [%s] %s  %s", r.State, r.ID, nonBlank(r.Title, r.SourceID))
		switch {
		case r.AwaitsCanaryAnswer():
			line += " — canary: play it, then playdocarr fix confirm " + r.ID
		case r.State == fixqueue.StateDone && r.CanaryStatus() == fixqueue.CanaryFailed:
			line += " — canary did not play directly; the rest of its batch was cancelled"
			if r.Undoable {
				line += "; undo it with playdocarr fix undo " + r.ID
			}
		case r.State == fixqueue.StateDone && r.Result != nil:
			line += fmt.Sprintf(" — copy published (%.0f min)", r.Seconds/60)
		case r.State == fixqueue.StateUndone:
			what := " — copy undone "
			if isSidecar(r.Record) {
				what = " — subtitles removed "
			}
			line += what + r.UndoneAt.Local().Format("2006-01-02 15:04") + ", hidden from the library; " + undoneOriginal(r.Record)
			if !r.PurgeAt.IsZero() {
				line += "; a retention purge may delete it from " + r.PurgeAt.Local().Format("2006-01-02") + " (playdocarr purge)"
			}
		case r.Error != "":
			line += " — " + r.Error
		case r.Reason != "":
			line += " — " + r.Reason
		}
		fmt.Fprintln(w, line)
		if r.State == fixqueue.StateDone {
			disk := ""
			if r.Result != nil && r.Result.Disk != "" {
				disk = "on the pool's disk " + r.Result.Disk
			}
			for _, s := range []string{disk, r.PlacementNote, replaceStopped(r.Record), originalAway(r.Record)} {
				if s != "" {
					fmt.Fprintln(w, "      "+s)
				}
			}
		}
		for _, c := range r.OpenComplaints() {
			if r.State == fixqueue.StateDone {
				fmt.Fprintf(w, "      open complaint %s; to close it: playdocarr fixes dismiss-complaint %s %s\n", complaintText(c), r.ID, c.ID)
			}
		}
		if name, explain := fixqueue.RemedyTitle(r.Remedy); r.Remedy != "" {
			if explain != "" {
				name += ": " + explain
			}
			fmt.Fprintln(w, "      fix: "+name)
		}
		if r.Tile != "" {
			tile := "      tile after the scan: " + strings.ReplaceAll(r.Tile, "_", " ")
			if r.DefaultVersion != "" {
				tile += ", plays first: " + r.DefaultVersion
			}
			fmt.Fprintln(w, tile)
		}
		if r.TileNote != "" {
			fmt.Fprintln(w, "      "+r.TileNote)
		}
		if g := r.Regression; g != nil {
			fmt.Fprintf(w, "      regression: %s (checked %s)\n", g.Reason, g.Checked.UTC().Format("2006-01-02"))
			if r.Undoable && isSidecar(r.Record) {
				fmt.Fprintln(w, "      remove these subtitles: playdocarr fix undo "+r.ID)
			} else if r.Undoable {
				fmt.Fprintln(w, "      undo this copy: playdocarr fix undo "+r.ID)
			}
		}
	}
	return nil
}

func fixWaitingText(reason string) string {
	switch reason {
	case fixqueue.WaitWindow:
		return "outside the work window or inside a blackout"
	case fixqueue.WaitConsent:
		return "the lossless consent is not given (playdocarr settings work)"
	case fixqueue.WaitLimit:
		return "tonight's rewrite limit is reached"
	case fixqueue.WaitSpace:
		return "no queued file fits above the free-space floor; free some space, or lower the floor (playdocarr settings work)"
	case fixqueue.WaitCanary:
		return "each batch waits until its first copy is confirmed"
	case fixqueue.WaitOtherWork:
		return "file analysis is reading a file"
	case fixqueue.WaitStartRecovery:
		return "the queue could not be recovered at start (a database error); it is tried again and no fix starts until then"
	case fixqueue.WaitPurgeReading:
		return "the service is reading a file whole on this library, before a purge or a replace; the fix starts when it ends"
	case fixqueue.WaitSettings:
		return "the work settings cannot be read"
	case fixqueue.WaitReplay:
		return "finishing placements an earlier run left unfinished (playdocarr journal)"
	case analysis.WaitPlayback, analysis.WaitUnreachable, analysis.WaitQuiet:
		return waitingText(reason)
	}
	return reason
}
