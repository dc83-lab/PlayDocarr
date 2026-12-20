package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/dc83-lab/playdocarr/internal/words"
)

const seedingUsage = `usage:
  playdocarr seeding [--json]  copies waiting for seeding to end before they replace their originals (the
                         copy plays now; the original stays until seeding ends), and the waits that
                         ended in the last 7 days. Nothing is changed. Empty in this version: copies
                         replace originals only once the replace acceptance test passes.`

// seedingCmd is `playdocarr seeding`, a client of a running server.
func seedingCmd(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("seeding", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, seedingUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s", seedingUsage)
	}
	b, err := call("GET", "/seeding", nil)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	return printSeeding(w, b)
}

func printSeeding(w io.Writer, b []byte) error {
	var a struct {
		ReplaceEnabled bool `json:"replace_enabled"`
		Waiting        []struct {
			FixID   string    `json:"fix_id"`
			Title   string    `json:"title"`
			Since   time.Time `json:"since"`
			Seeding *struct {
				Reason string `json:"reason"`
			} `json:"seeding"`
			Note string `json:"note"`
		} `json:"waiting"`
		Ended []struct {
			FixID    string    `json:"fix_id"`
			Title    string    `json:"title"`
			EndedAt  time.Time `json:"ended_at"`
			Replaced bool      `json:"replaced"`
			Stopped  bool      `json:"stopped"`
			Where    string    `json:"where"`
		} `json:"ended"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if !a.ReplaceEnabled {
		fmt.Fprintln(w, "nothing waits for seeding: in this version copies never replace their originals")
		return nil
	}
	fmt.Fprintf(w, "%s waiting for seeding to end (each film takes twice its space until then)\n",
		words.Count(len(a.Waiting), "copy", "copies"))
	for _, x := range a.Waiting {
		fmt.Fprintf(w, "  [waiting] %s (fix %s) — since %s\n", nonBlank(x.Title, x.FixID), x.FixID, x.Since.Local().Format("2006-01-02 15:04"))
		switch {
		case x.Note != "":
			fmt.Fprintln(w, "      "+x.Note)
		case x.Seeding != nil && x.Seeding.Reason != "":
			fmt.Fprintln(w, "      "+x.Seeding.Reason)
		}
	}
	fmt.Fprintf(w, "%s in the last 7 days\n", words.Count(len(a.Ended), "wait", "")+" ended")
	for _, x := range a.Ended {
		state, what := "ended", "seeding ended; it replaces its original when nothing plays, or once its test is answered"
		switch {
		case x.Stopped:
			state, what = "stopped", "no longer waiting: "+nonBlank(x.Where, "its replace stopped")+" (see playdocarr fixes)"
		case x.Where != "":
			what = "the replace did not end cleanly: " + x.Where + " (see playdocarr fixes)"
		case x.Replaced:
			what = "seeding ended; the copy replaced its original"
		}
		fmt.Fprintf(w, "  [%s] %s (fix %s) — %s, %s\n", state, nonBlank(x.Title, x.FixID), x.FixID,
			x.EndedAt.Local().Format("2006-01-02 15:04"), what)
	}
	return nil
}
