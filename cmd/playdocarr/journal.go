package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// journalCmd: playdocarr journal [--state S] [--limit N] [--json] — the placement
// journal, read-only, as a client of a running server.
func journalCmd(args []string) error {
	fs := flag.NewFlagSet("journal", flag.ContinueOnError)
	state := fs.String("state", "", "only records in this state: planned, exchanged, unlinking, done, conflict, refused")
	limit := fs.Int("limit", 0, "at most this many records (the server's default when 0; at most 500)")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := call("GET", journalPath(*state, *limit), nil)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = os.Stdout.Write(b)
		return err
	}
	return printJournal(os.Stdout, b)
}

func journalPath(state string, limit int) string {
	q := url.Values{}
	if state != "" {
		q.Set("state", state)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if len(q) == 0 {
		return "/journal"
	}
	return "/journal?" + q.Encode()
}

func printJournal(w io.Writer, b []byte) error {
	var a struct {
		Records []struct {
			swap.Record
			SubtitleFile bool   `json:"subtitle_file"` // the server tells an SRT file beside a film from a copy
			PoolPath     string `json:"pool_path"`     // a job on a pool's disk: path as the pool has it
			Disk         string `json:"disk"`
		} `json:"records"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if len(a.Records) == 0 {
		fmt.Fprintln(w, "the journal holds no placements")
		return nil
	}
	for _, r := range a.Records {
		op := string(r.Op)
		if op == "" {
			op = string(swap.OpReplace)
		}
		if r.SubtitleFile {
			op += " (subtitle file)"
		}
		path := r.Path
		if r.PoolPath != "" {
			path = r.PoolPath + " (on the pool's disk " + r.Disk + ")"
		}
		line := fmt.Sprintf("%s  [%s] %s %s  %s", r.UpdatedAt.Local().Format("2006-01-02 15:04"), r.State, op, r.JobID, path)
		if r.Undoes != "" {
			line += " (undoes " + r.Undoes + ")"
		}
		if r.Note != "" {
			note := r.Note
			if r.SubtitleFile {
				note = sidecarWords.Replace(note)
			}
			line += " — " + note
		}
		fmt.Fprintln(w, line)
	}
	return nil
}
