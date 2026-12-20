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
	"time"

	"github.com/dc83-lab/playdocarr/internal/store"
)

const tokenUsage = `usage:
  playdocarr token create NAME --role agent|read|owner [--expires-days N] [--json]
                              make a named API token; its secret is printed once, here
  playdocarr token list [--json]  every named token: role, state, created, last used, expires
  playdocarr token revoke ID [--json]  revoke a token for good`

// tokenView is a token as GET /tokens lists it.
type tokenView struct {
	store.Token
	State  string `json:"state"`
	Secret string `json:"secret,omitempty"` // only in the answer to its creation
}

// tokenCmd is `playdocarr token …`, a client of a running server (role owner).
func tokenCmd(args []string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New(tokenUsage)
	}
	switch args[0] {
	case "create":
		return tokenCreate(args[1:], w)
	case "list":
		return clientCmd("GET", "/tokens", nil, args[1:], func(b []byte) error { return printTokens(w, b) })
	case "revoke":
		fs := flag.NewFlagSet("token revoke", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, tokenUsage) }
		id, err := onePositional(fs, args[1:])
		if err != nil {
			return err
		}
		b, err := call("DELETE", "/tokens/"+url.PathEscape(id), nil)
		if err != nil {
			return err
		}
		if *asJSON {
			_, err = w.Write(b)
			return err
		}
		var t tokenView
		if err := json.Unmarshal(b, &t); err != nil {
			return err
		}
		fmt.Fprintf(w, "revoked: %s %q (%s); its secret is refused from now on\n", t.ID, t.Name, t.Role)
		return nil
	}
	return errors.New(tokenUsage)
}

func tokenCreate(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	role := fs.String("role", "", "agent, read or owner")
	days := fs.Int("expires-days", 0, "the token expires after this many days (1–3650); 0 = never")
	asJSON := fs.Bool("json", false, "print the API answer as JSON (it holds the secret)")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, tokenUsage) }
	name, err := onePositional(fs, args)
	if err != nil {
		return err
	}
	if *role == "" {
		return errors.New("--role is required: agent, read or owner")
	}
	body := map[string]any{"name": name, "role": *role}
	if *days != 0 {
		body["expires_in_days"] = *days
	}
	b, err := call("POST", "/tokens", body)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	return printCreatedToken(w, b)
}

// onePositional parses fs from args that hold exactly one positional argument,
// before or after the flags.
func onePositional(fs *flag.FlagSet, args []string) (string, error) {
	return positional(fs, args, tokenUsage)
}

func printCreatedToken(w io.Writer, b []byte) error {
	var t tokenView
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	if t.Secret == "" {
		return errors.New("the server's answer holds no secret")
	}
	// One write, and its error returned: the secret exists nowhere else, so a
	// failed delivery must not exit 0.
	_, err := fmt.Fprintf(w, "created %s token %q, id %s%s\n%s\n%s\n", t.Role, t.Name, t.ID, expiresText(t.ExpiresAt), t.Secret,
		"Shown once: store it in your agent's settings now — the server keeps only its hash and cannot show it again.")
	return err
}

func expiresText(at time.Time) string {
	if at.IsZero() {
		return ", does not expire"
	}
	return ", expires " + at.Local().Format("2006-01-02")
}

func printTokens(w io.Writer, b []byte) error {
	var a struct {
		Tokens []tokenView `json:"tokens"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if len(a.Tokens) == 0 {
		fmt.Fprintln(w, "no named tokens; make one with: playdocarr token create NAME --role agent")
		return nil
	}
	for _, t := range a.Tokens {
		used := "never used"
		if !t.LastUsedAt.IsZero() {
			used = "last used " + t.LastUsedAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "%s  %q  %s  [%s]\n    created %s, %s%s\n", t.ID, t.Name, t.Role, t.State,
			t.CreatedAt.Local().Format("2006-01-02"), used, expiresText(t.ExpiresAt))
	}
	return nil
}

// auditCmd is `playdocarr audit [--limit N] [--json]`: the newest audit entries.
func auditCmd(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	limit := fs.Int("limit", 0, "at most this many entries (the server's default when 0; at most 200)")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("usage: playdocarr audit [--limit N] [--json]")
	}
	path := "/audit"
	if *limit > 0 {
		path += "?limit=" + strconv.Itoa(*limit)
	}
	b, err := call("GET", path, nil)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	return printAudit(w, b)
}

func printAudit(w io.Writer, b []byte) error {
	var a struct {
		Entries []store.AuditRow `json:"entries"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if len(a.Entries) == 0 {
		fmt.Fprintln(w, "the audit journal is empty")
		return nil
	}
	for _, e := range a.Entries {
		who := nonBlank(e.TokenName, "unidentified")
		if e.Role != "" {
			who += " (" + e.Role
			if e.Client != "" {
				who += ", " + e.Client
			}
			who += ")"
		} else if e.Client != "" {
			who += " (" + e.Client + ")"
		}
		what := nonBlank(e.Route, e.Method+" (no route)")
		if e.Target != "" {
			what += " " + e.Target
		}
		outcome := e.Outcome + " " + strconv.Itoa(e.Status)
		if e.Code != "" {
			outcome += " " + e.Code
		}
		line := fmt.Sprintf("%s  %s  %s  %s", e.At.Local().Format("2006-01-02 15:04:05"), outcome, who, what)
		if e.Fields != "" {
			line += "  fields: " + e.Fields
		}
		fmt.Fprintln(w, line)
	}
	return nil
}
