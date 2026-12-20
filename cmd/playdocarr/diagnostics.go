package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// diagnosticsCmd: playdocarr diagnostics [-o FILE] — the server's redacted
// diagnostics document (GET /diagnostics), written as the server sent it to
// stdout or to FILE, for a problem report. Owner only.
func diagnosticsCmd(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("diagnostics", flag.ContinueOnError)
	out := fs.String("o", "", "write the document to this file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("usage: playdocarr diagnostics [-o FILE]")
	}
	b, err := call("GET", "/diagnostics", nil)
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
	fmt.Fprintf(os.Stderr, "diagnostics written to %s — read it before you attach it anywhere\n", *out)
	return nil
}
