package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/notify"
	"github.com/dc83-lab/playdocarr/internal/words"
)

const originalsUsage = `usage:
  playdocarr originals [--json]      films kept as both (a verified copy next to its untouched original):
                                     what deleting each original frees, or why it cannot be deleted now;
                                     nothing is deleted
  playdocarr originals delete FIX_ID --token TOKEN [--json]
                                     delete one film's original: the copy takes the original's name and
                                     the original is deleted (TOKEN is the one playdocarr originals printed)
  playdocarr originals delete --all --list TOKEN [--json]
                                     delete the originals of every eligible film of the list playdocarr originals
                                     showed with that list token, and nothing else (at most 20 a request)
  A deleted original cannot be brought back. It waits while something plays and is refused while the
  original is still seeding. Not offered in this version: until the replace acceptance test passes the
  server answers that it is not offered. An agent cannot delete an original.`

// originalsCmd is `playdocarr originals …`, a client of a running server.
func originalsCmd(args []string, w io.Writer) error {
	del := len(args) > 0 && args[0] == "delete"
	if del {
		args = args[1:]
	}
	id := ""
	if del && len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		id, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("originals", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	var token, list *string
	var all *bool
	if del {
		token = fs.String("token", "", "the film's confirm token playdocarr originals printed")
		all = fs.Bool("all", false, "every eligible film of the list")
		list = fs.String("list", "", "with --all: the list token playdocarr originals printed")
	}
	fs.Usage = func() { fmt.Fprintln(os.Stderr, originalsUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s", originalsUsage)
	}
	var (
		b   []byte
		err error
	)
	switch {
	case !del:
		b, err = call("GET", "/originals", nil)
	case *all && id == "" && *list != "" && *token == "":
		b, err = call("POST", "/originals", map[string]any{"list_token": *list})
	case !*all && id != "" && *token != "" && *list == "":
		b, err = call("POST", "/fixes/"+url.PathEscape(id)+"/delete-original", map[string]any{"confirm_token": *token})
	default:
		return fmt.Errorf("playdocarr originals delete needs FIX_ID --token TOKEN, or --all --list TOKEN: run playdocarr originals, read the list, then delete with the token it prints")
	}
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	if del {
		return printDeleteRun(w, b)
	}
	return printKeptOriginals(w, b)
}

func printKeptOriginals(w io.Writer, b []byte) error {
	var a struct {
		Items   []fixqueue.KeptOriginal `json:"items"`
		Waiting []fixqueue.KeptOriginal `json:"waiting"`
		Frees   int64                   `json:"frees_bytes"`
		List    string                  `json:"list_token"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	fmt.Fprintf(w, "%s kept as both; %s may be deleted now (frees %s)\n",
		words.Count(len(a.Items)+len(a.Waiting), "film", ""), words.Count(len(a.Items), "original", ""), notify.SizeText(a.Frees))
	for _, k := range a.Items {
		fmt.Fprintf(w, "  [eligible] %s — frees %s   playdocarr originals delete %s --token %s\n", nonBlank(k.Title, k.FixID),
			notify.SizeText(k.FreesBytes), k.FixID, k.ConfirmToken)
		fmt.Fprintln(w, "      "+k.Original)
	}
	for _, k := range a.Waiting {
		fmt.Fprintf(w, "  [not now] %s (fix %s)\n      %s\n", nonBlank(k.Title, k.FixID), k.FixID, k.Reason)
	}
	if a.List != "" {
		fmt.Fprintln(w, "to delete every eligible original above, and only those (it cannot be undone): playdocarr originals delete --all --list "+a.List)
	}
	return nil
}

func printDeleteRun(w io.Writer, b []byte) error {
	var a struct {
		Run fixqueue.DeleteOriginalsRun `json:"run"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	r := a.Run
	fmt.Fprintf(w, "%s deleted, %s freed\n", words.Count(r.Removed, "original", ""), notify.SizeText(r.FreedBytes))
	if r.Stopped != "" {
		fmt.Fprintln(w, "  stopped: "+r.Stopped)
	}
	for _, f := range r.Films {
		line := fmt.Sprintf("  [%s] %s", f.Outcome, nonBlank(f.Title, f.FixID))
		if f.Note != "" {
			line += " — " + f.Note
		}
		fmt.Fprintln(w, line)
	}
	return nil
}
