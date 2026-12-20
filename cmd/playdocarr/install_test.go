package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestInstallSettingsNeverCarrySecrets(t *testing.T) {
	env := map[string]string{
		"PLAYDOCARR_API_TOKEN":        "tok-secret",
		"PLAYDOCARR_JELLYFIN_API_KEY": "key-secret",
		"PLAYDOCARR_MEDIA_TOKEN":      "key-secret",
		"PLAYDOCARR_LISTEN":           "0.0.0.0:9000",
	}
	rows := installSettings(func(k string) string { return env[k] }, "data/scratch")
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r.Env] = true
		if r.Value == "tok-secret" || r.Value == "key-secret" || r.Default == "tok-secret" {
			t.Fatalf("%s leaks a secret: %+v", r.Env, r)
		}
		switch r.Env {
		case "PLAYDOCARR_API_TOKEN", "PLAYDOCARR_JELLYFIN_API_KEY", "PLAYDOCARR_MEDIA_TOKEN":
			if !r.Secret || !r.IsSet {
				t.Fatalf("%s: want secret and set, got %+v", r.Env, r)
			}
		case "PLAYDOCARR_LISTEN":
			if r.Value != "0.0.0.0:9000" || !r.IsSet {
				t.Fatalf("PLAYDOCARR_LISTEN: %+v", r)
			}
		case "PLAYDOCARR_SCRATCH_DIR":
			if r.Value != "data/scratch" || r.IsSet {
				t.Fatalf("default not in force: %+v", r)
			}
		}
	}
	for _, k := range []string{"PLAYDOCARR_LISTEN", "PLAYDOCARR_DATA_DIR", "PLAYDOCARR_LIBRARY_ROOTS", "PLAYDOCARR_PATH_MAP", "PLAYDOCARR_ANALYSE", "PLAYDOCARR_WATCH_PLAYBACK", "PLAYDOCARR_FORECAST", "PLAYDOCARR_FORECAST_EVERY"} {
		if !seen[k] {
			t.Errorf("%s missing from the list", k)
		}
	}
}

// The usage text's Environment list and the Settings → System table name the
// same variables, so neither drifts when a variable is added or renamed. The
// one exception is PLAYDOCARR_SERVER: only the client commands read it, serve never
// does, so the System table (what serve read at start) cannot show it.
func TestUsageEnvironmentMatchesSystemTable(t *testing.T) {
	_, envPart, ok := strings.Cut(usage, "\nEnvironment:\n")
	if !ok {
		t.Fatal("usage has no Environment section")
	}
	inUsage := map[string]bool{}
	for _, line := range strings.Split(envPart, "\n") {
		// A variable starts its line (two spaces in); continuation lines are
		// indented further. One line may name two, comma-separated.
		if !strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "   ") {
			continue
		}
		head := strings.Fields(line)[0]
		if strings.HasSuffix(head, ",") {
			inUsage[strings.TrimSuffix(head, ",")] = true
			head = strings.Fields(line)[1]
		}
		inUsage[head] = true
	}
	delete(inUsage, "PLAYDOCARR_SERVER")
	inTable := map[string]bool{}
	for _, r := range installSettings(func(string) string { return "" }, "data/scratch") {
		inTable[r.Env] = true
	}
	for k := range inUsage {
		if !inTable[k] {
			t.Errorf("%s is in the usage text but not in the Settings → System table", k)
		}
	}
	for k := range inTable {
		if !inUsage[k] {
			t.Errorf("%s is in the Settings → System table but not in the usage text", k)
		}
	}
	if !inUsage["PLAYDOCARR_FFPROBE"] || !inUsage["PLAYDOCARR_HDR10PLUS_FIX"] || !inUsage["PLAYDOCARR_REMUX_FIX"] {
		t.Fatalf("parsed %v", inUsage)
	}
}

// A short owner token and an unknown TZ are warned about at start; neither
// stops the service. A zone name works whatever the host has installed: the
// zone database is built in.
func TestStartWarnings(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if w := startWarnings(get(map[string]string{"PLAYDOCARR_API_TOKEN": strings.Repeat("x", 24), "TZ": "America/Argentina/Ushuaia"})); len(w) != 0 {
		t.Fatalf("a long token and a known zone: %q", w)
	}
	if w := startWarnings(get(map[string]string{"TZ": ":Europe/Paris"})); len(w) != 0 {
		t.Fatalf("POSIX ':' prefix: %q", w)
	}
	w := startWarnings(get(map[string]string{"PLAYDOCARR_API_TOKEN": "short", "TZ": "Mars/Olympus"}))
	if len(w) != 2 || !strings.Contains(w[0], "24 or more random characters") || !strings.Contains(w[1], `TZ="Mars/Olympus"`) {
		t.Fatalf("warnings %q", w)
	}
	if w := startWarnings(get(map[string]string{})); len(w) != 0 {
		t.Fatalf("nothing set: %q", w)
	}
}

// The binary carries the zone database: the image has no zone files.
func TestZoneDataIsBuiltIn(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `_ "time/tzdata"`) {
		t.Fatal(`cmd/playdocarr must import _ "time/tzdata"`)
	}
	if _, err := time.LoadLocation("Pacific/Chatham"); err != nil {
		t.Fatalf("zone data: %v", err)
	}
}

func TestMediaEnvPrefersTheGenericNamesAndKeepsTheOlderOnes(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if k, u, tok := mediaEnv(get(map[string]string{"PLAYDOCARR_JELLYFIN_URL": "http://j", "PLAYDOCARR_JELLYFIN_API_KEY": "old"})); k != "jellyfin" || u != "http://j" || tok != "old" {
		t.Fatalf("older names: %s %s %s", k, u, tok)
	}
	if k, u, tok := mediaEnv(get(map[string]string{"PLAYDOCARR_MEDIA_URL": "http://m", "PLAYDOCARR_MEDIA_TOKEN": "new", "PLAYDOCARR_JELLYFIN_URL": "http://j"})); k != "jellyfin" || u != "http://m" || tok != "new" {
		t.Fatalf("generic names must win: %s %s %s", k, u, tok)
	}
	// Jellyfin's older names are never handed to another kind of server.
	if k, u, tok := mediaEnv(get(map[string]string{"PLAYDOCARR_MEDIA_SERVER": "Plex", "PLAYDOCARR_JELLYFIN_URL": "http://j", "PLAYDOCARR_JELLYFIN_API_KEY": "old"})); k != "plex" || u != "" || tok != "" {
		t.Fatalf("plex took jellyfin settings: %s %s %s", k, u, tok)
	}
}
