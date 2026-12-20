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

	"github.com/dc83-lab/playdocarr/internal/store"
)

const deviceUsage = `usage:
  playdocarr device list [--json]  your named devices: profile, bound players, which is the default
  playdocarr device add NAME --profile ID [--player ID]… [--default] [--json]
                                name a device and the catalogue profile it plays as (see: playdocarr profiles);
                                --player binds a player (see: playdocarr players)
  playdocarr device set ID|NAME [--name NAME] [--profile ID] [--player ID]… [--no-players] [--default] [--json]
                                change a device; --player replaces the bound players with those named,
                                --no-players unbinds them all, --default makes it the default device
  playdocarr device rm ID|NAME [--json]  delete a device (its players and reports stay)
  playdocarr device kinds ID|NAME [--json]
                                what the device remembers about each kind of fix: confirmed,
                                not tested or does not work, how, the test film and the date
  playdocarr device kinds clear ID|NAME RECORD_ID [--json]
                                forget one app's record; the kind then counts from the device's other
                                records (a test is asked again when none confirms it or rules it out)`

// deviceView is a device as the devices routes answer it.
type deviceView struct {
	store.Device
	ProfileName string `json:"profile_name"`
	Players     []struct {
		ID            string     `json:"id"`
		Device        string     `json:"device"`
		Client        string     `json:"client"`
		ClientVersion string     `json:"client_version"`
		LastSeen      *time.Time `json:"last_seen"`
	} `json:"players"`
}

// manyFlag is a flag that may be given more than once.
type manyFlag []string

func (m *manyFlag) String() string     { return strings.Join(*m, ",") }
func (m *manyFlag) Set(v string) error { *m = append(*m, v); return nil }

// deviceCmd is `playdocarr device …`, a client of a running server (reads: read
// role; writes: owner).
func deviceCmd(args []string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New(deviceUsage)
	}
	switch args[0] {
	case "list", "ls":
		fs := flag.NewFlagSet("device list", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, deviceUsage) }
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			return errors.New(deviceUsage)
		}
		b, err := call("GET", "/devices", nil)
		if err != nil {
			return err
		}
		if *asJSON {
			_, err = w.Write(b)
			return err
		}
		return printDevices(w, b)
	case "add":
		return deviceWrite(args[1:], w, true)
	case "set":
		return deviceWrite(args[1:], w, false)
	case "rm", "remove", "delete":
		fs := flag.NewFlagSet("device rm", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the API answer as JSON")
		fs.Usage = func() { fmt.Fprintln(os.Stderr, deviceUsage) }
		ref, err := positional(fs, args[1:], deviceUsage)
		if err != nil {
			return err
		}
		d, err := findDevice(ref)
		if err != nil {
			return err
		}
		b, err := call("DELETE", "/devices/"+url.PathEscape(d.ID), nil)
		if err != nil {
			return err
		}
		if *asJSON {
			_, err = w.Write(b)
			return err
		}
		fmt.Fprintf(w, "deleted: %s %q; its players and reports stay\n", d.ID, d.Name)
		return printDevices(w, b)
	case "kinds", "kind":
		return deviceKinds(args[1:], w)
	}
	return errors.New(deviceUsage)
}

// deviceKinds is `playdocarr device kinds …`: read (any role) or clear one record
// (owner).
func deviceKinds(args []string, w io.Writer) error {
	forget := len(args) > 0 && args[0] == "clear"
	if forget {
		args = args[1:]
	}
	fs := flag.NewFlagSet("device kinds", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, deviceUsage) }
	var pos []string
	for len(args) > 0 {
		if !strings.HasPrefix(args[0], "-") {
			pos, args = append(pos, args[0]), args[1:]
			continue
		}
		if err := fs.Parse(args); err != nil {
			return err
		}
		args = fs.Args()
	}
	want := 1
	if forget {
		want = 2
	}
	if len(pos) != want {
		return errors.New(deviceUsage)
	}
	d, err := findDevice(pos[0])
	if err != nil {
		return err
	}
	path := "/devices/" + url.PathEscape(d.ID) + "/fix-kinds"
	var b []byte
	if forget {
		b, err = call("DELETE", path+"/"+url.PathEscape(pos[1]), nil)
	} else {
		b, err = call("GET", path, nil)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	var a deviceKindsView
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if a.Cleared != nil {
		fmt.Fprintf(w, "cleared: %s %s r%d on %s (%s); the kind now counts from the device's other records, below\n",
			a.Cleared.ID, a.Cleared.Recipe, a.Cleared.Revision, a.Cleared.Client, a.Cleared.State)
	}
	printDeviceKinds(w, d, a)
	return nil
}

// kindRecordView is a fix kind record as GET /devices/{id}/fix-kinds answers it.
type kindRecordView struct {
	store.FixKind
	Name    string `json:"name"`
	Bound   bool   `json:"bound"`
	Current bool   `json:"current"`
}

type deviceKindsView struct {
	Kinds []struct {
		Recipe   string         `json:"recipe"`
		Revision int            `json:"revision"`
		Name     string         `json:"name"`
		State    string         `json:"state"`
		Record   *store.FixKind `json:"record"`
	} `json:"kinds"`
	Records []kindRecordView `json:"records"`
	Cleared *store.FixKind   `json:"cleared"`
}

// kindStateWords says a kind's state in plain words.
func kindStateWords(st string) string {
	switch st {
	case "confirmed":
		return "confirmed"
	case "does_not_work":
		return "does not work"
	}
	return "not tested"
}

func printDeviceKinds(w io.Writer, d deviceView, a deviceKindsView) {
	fmt.Fprintf(w, "%s  %q\n", d.ID, d.Name)
	for _, k := range a.Kinds {
		line := fmt.Sprintf("  %s (%s r%d): %s", nonBlank(k.Name, k.Recipe), k.Recipe, k.Revision, kindStateWords(k.State))
		if r := k.Record; r != nil {
			line += " — " + kindDetail(*r, true)
		}
		fmt.Fprintln(w, line)
	}
	if len(a.Records) == 0 {
		fmt.Fprintln(w, "  nothing remembered yet: a plan tests one film of each kind first")
		return
	}
	fmt.Fprintln(w, "  records:")
	for _, r := range a.Records {
		var marks []string
		if !r.Bound {
			marks = append(marks, "app not bound now")
		}
		if !r.Current {
			marks = append(marks, "older revision")
		}
		line := fmt.Sprintf("    %s  %s r%d  %s  %s — %s", r.ID, r.Recipe, r.Revision, r.Client, kindStateWords(r.State), kindDetail(r.FixKind, false))
		if len(marks) > 0 {
			line += "  [does not count: " + strings.Join(marks, ", ") + "]"
		}
		fmt.Fprintln(w, line)
	}
	fmt.Fprintf(w, "  forget one: playdocarr device kinds clear %s RECORD_ID\n", d.ID)
}

// kindDetail is how a record was known, its test film and its date.
func kindDetail(r store.FixKind, withClient bool) string {
	parts := []string{}
	if r.How != "" {
		parts = append(parts, r.How)
	}
	if r.TestTitle != "" {
		parts = append(parts, fmt.Sprintf("test film %q", r.TestTitle))
	}
	if r.Note != "" {
		parts = append(parts, r.Note)
	}
	parts = append(parts, r.UpdatedAt.Local().Format("2006-01-02"))
	if withClient && r.Client != "" {
		parts = append(parts, "on "+r.Client)
	}
	return strings.Join(parts, " · ")
}

// deviceWrite is `playdocarr device add` (create) and `playdocarr device set` (change).
func deviceWrite(args []string, w io.Writer, create bool) error {
	name := "device set"
	if create {
		name = "device add"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	newName := fs.String("name", "", "the device's new name")
	profile := fs.String("profile", "", "catalogue profile id the device plays as (see: playdocarr profiles)")
	var ps manyFlag
	fs.Var(&ps, "player", "a player id to bind (repeat for several; see: playdocarr players)")
	noPlayers := fs.Bool("no-players", false, "unbind every player")
	def := fs.Bool("default", false, "make it the default device")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, deviceUsage) }
	ref, err := positional(fs, args, deviceUsage)
	if err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if *noPlayers && len(ps) > 0 {
		return errors.New("--player and --no-players cannot go together")
	}
	body := map[string]any{}
	if given["profile"] {
		body["profile_id"] = *profile
	}
	if len(ps) > 0 {
		body["player_ids"] = []string(ps)
	} else if *noPlayers {
		body["player_ids"] = []string{}
	}
	if *def {
		body["default"] = true
	}
	var b []byte
	if create {
		if given["name"] {
			return errors.New("the name is the first argument: playdocarr device add NAME --profile ID")
		}
		if *profile == "" {
			return errors.New("--profile is required (see: playdocarr profiles)")
		}
		body["name"] = ref
		b, err = call("POST", "/devices", body)
	} else {
		if given["name"] {
			body["name"] = *newName
		}
		if len(body) == 0 {
			return errors.New("nothing to change: give --name, --profile, --player, --no-players or --default")
		}
		var d deviceView
		if d, err = findDevice(ref); err != nil {
			return err
		}
		b, err = call("PUT", "/devices/"+url.PathEscape(d.ID), body)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	var d deviceView
	if err := json.Unmarshal(b, &d); err != nil {
		return err
	}
	if create {
		fmt.Fprint(w, "created: ")
	} else {
		fmt.Fprint(w, "changed: ")
	}
	printDevice(w, d)
	return nil
}

// findDevice is the device ref names: its id, else its name (letter case
// ignored, as the server compares names).
func findDevice(ref string) (deviceView, error) {
	b, err := call("GET", "/devices", nil)
	if err != nil {
		return deviceView{}, err
	}
	var a struct {
		Devices []deviceView `json:"devices"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return deviceView{}, err
	}
	for _, d := range a.Devices {
		if d.ID == ref {
			return d, nil
		}
	}
	for _, d := range a.Devices {
		if strings.EqualFold(d.Name, ref) {
			return d, nil
		}
	}
	return deviceView{}, fmt.Errorf("no device with the id or name %q (see: playdocarr device list)", ref)
}

func printDevices(w io.Writer, b []byte) error {
	var a struct {
		Devices   []deviceView `json:"devices"`
		Recording *bool        `json:"recording"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if len(a.Devices) == 0 {
		if a.Recording != nil && !*a.Recording {
			fmt.Fprintln(w, "this server keeps no devices")
			return nil
		}
		fmt.Fprintln(w, "no devices yet: playdocarr device add NAME --profile ID")
	}
	for _, d := range a.Devices {
		printDevice(w, d)
	}
	return nil
}

func printDevice(w io.Writer, d deviceView) {
	mark := ""
	if d.IsDefault {
		mark = "  [default]"
	}
	fmt.Fprintf(w, "%s  %q%s\n", d.ID, d.Name, mark)
	fmt.Fprintf(w, "    profile: %s\n", nonBlank(d.ProfileName, d.ProfileID+" (no longer in the catalogue)"))
	if len(d.Players) == 0 {
		fmt.Fprintln(w, "    players: none bound")
	}
	for _, p := range d.Players {
		if p.LastSeen == nil {
			fmt.Fprintf(w, "    player %s  (not seen any more)\n", p.ID)
			continue
		}
		fmt.Fprintf(w, "    player %s  %s, %s · last seen %s\n", p.ID, nonBlank(p.Device, "unnamed device"),
			strings.TrimSpace(p.Client+" "+p.ClientVersion), p.LastSeen.Local().Format("2006-01-02 15:04"))
	}
}

// positional parses fs from args that hold exactly one positional argument,
// before or after the flags; anything else is the usage error.
func positional(fs *flag.FlagSet, args []string, usage string) (string, error) {
	var pos []string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = args[:1], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 1 {
		return "", errors.New(usage)
	}
	return pos[0], nil
}
