package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/server"
)

const playersUsage = `usage:
  playdocarr players [--json]                players seen, their ids and whether a forecast is ready
  playdocarr players capture ID [--json]     read this app's device report: opens a 10-minute window,
                                             or shows the one that is open
  playdocarr players capture ID --confirm MODEL  use the report found, if it came from this device`

// playersCmd is `playdocarr players …`.
func playersCmd(args []string, w io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return clientCmd("GET", "/players", nil, args, func(b []byte) error { return printPlayers(w, b) })
	}
	if args[0] != "capture" || len(args) < 2 || strings.HasPrefix(args[1], "-") {
		return errors.New(playersUsage)
	}
	id := args[1]
	fs := flag.NewFlagSet("players capture", flag.ContinueOnError)
	model := fs.String("confirm", "", "the model the report names")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, playersUsage) }
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New(playersUsage)
	}
	confirm := false
	fs.Visit(func(f *flag.Flag) { confirm = confirm || f.Name == "confirm" })
	path := "/players/" + url.PathEscape(id) + "/profile-capture"
	if confirm {
		if strings.TrimSpace(*model) == "" {
			return errors.New("--confirm needs the model the report names")
		}
		b, err := call("POST", path+"/confirm", map[string]string{"model": *model})
		if err != nil {
			return err
		}
		if *asJSON {
			_, err = w.Write(b)
			return err
		}
		fmt.Fprintf(w, "confirmed: %s's own device report is now used for this player\n", *model)
		return nil
	}
	// A window still open, or a report found and not yet answered, is shown as
	// it is; anything else opens a new one.
	b, err := call("GET", path, nil)
	var c players.Capture
	if err != nil || json.Unmarshal(b, &c) != nil || !unanswered(c, time.Now()) {
		if b, err = call("POST", path, nil); err != nil {
			return err
		}
	}
	if *asJSON {
		_, err = w.Write(b)
		return err
	}
	return printCapture(w, id, b)
}

func unanswered(c players.Capture, now time.Time) bool {
	switch c.State {
	case players.CaptureFound:
		return true
	case players.CaptureWaiting, players.CaptureInvalid:
		return now.Before(c.Closes)
	}
	return false
}

func printPlayers(w io.Writer, b []byte) error {
	var a struct {
		Players []players.Player `json:"players"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if len(a.Players) == 0 {
		fmt.Fprintln(w, "no players yet; a player appears after something is watched on it")
	}
	for _, p := range a.Players {
		fmt.Fprintf(w, "%s  %s\n    %s\n", p.ID, nonBlank(p.Device, "unnamed device"),
			strings.TrimSpace(p.Client+" "+p.ClientVersion))
		switch {
		case p.ForecastReady:
			fmt.Fprintln(w, "    forecast: ready")
		case p.ForecastWhy != "":
			fmt.Fprintln(w, "    forecast: not ready — "+p.ForecastWhy)
		}
	}
	return nil
}

// printCapture prints one capture window and the step it waits for.
func printCapture(w io.Writer, playerID string, b []byte) error {
	var c players.Capture
	if err := json.Unmarshal(b, &c); err != nil {
		return err
	}
	fmt.Fprintf(w, "capture window: %s\n", c.State)
	if c.Note != "" {
		fmt.Fprintln(w, "  "+c.Note)
	}
	switch c.State {
	case players.CaptureWaiting, players.CaptureInvalid:
		fmt.Fprintf(w, "  open until %s. In the app on that device go to Settings › Playback › Advanced playback preferences › Troubleshooting and press \"Report playback capabilities to server\", then run this again.\n",
			c.Closes.Local().Format("15:04"))
	case players.CaptureFound:
		fmt.Fprintf(w, "  report found: %s, app version %s\n  if that is the device: playdocarr players capture %s --confirm %q\n"+
			"  if not, cancel it in the web page (Devices)\n",
			c.Model, nonBlank(c.ClientVersion, "not stated"), playerID, c.Model)
	}
	return nil
}

// forecastCmd is `playdocarr forecast status`.
func forecastCmd(args []string, w io.Writer) error {
	if len(args) == 0 || args[0] != "status" {
		return errors.New("usage: playdocarr forecast status [--json]")
	}
	return clientCmd("GET", "/forecast/status", nil, args[1:], func(b []byte) error { return printForecastStatus(w, b) })
}

func printForecastStatus(w io.Writer, b []byte) error {
	var st server.ForecastStatus
	if err := json.Unmarshal(b, &st); err != nil {
		return err
	}
	source := "set in Settings"
	if st.SetBy == server.ForecastSetByEnvironment {
		source = "set by " + server.EnvForecast + " in the service's environment"
	}
	if !st.On {
		if st.SetBy != server.ForecastSetByEnvironment {
			source = "turn them on in Settings"
		}
		fmt.Fprintln(w, "forecasts: off — "+source)
		return nil
	}
	fmt.Fprintf(w, "forecasts: on, one question at most every %gs — %s\n", st.EverySeconds, source)
	if wt := st.Waiting; wt != nil {
		line := "waiting: " + nonBlank(wt.Detail, wt.Reason)
		if wt.Next != nil {
			line += " (next opening " + wt.Next.Local().Format("Mon 15:04") + ")"
		}
		fmt.Fprintln(w, line)
	}
	fmt.Fprintf(w, "to ask %d, asked %d, errors %d\n", st.Pending, st.Calls, st.Errors)
	for _, reason := range slices.Sorted(maps.Keys(st.Refused)) {
		fmt.Fprintf(w, "  not asked (%s): %d\n", reason, st.Refused[reason])
	}
	if st.LastError != "" {
		fmt.Fprintln(w, "last error: "+st.LastError)
	}
	if st.LastRun != nil {
		fmt.Fprintln(w, "last look: "+st.LastRun.Local().Format("2006-01-02 15:04"))
	}
	return nil
}
