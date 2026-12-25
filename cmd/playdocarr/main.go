// Command playdocarr finds the files a media server has to transcode and fixes them: one binary that serves the API and
// the web page, and is also the command-line client of that API.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	// The zone database travels in the binary: the image has no
	// /usr/share/zoneinfo, and TZ=Europe/Paris must still mean Paris.
	_ "time/tzdata"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/emby"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/lane"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/plex"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/words"
	"github.com/dc83-lab/playdocarr/internal/work"
)

var version = "0.1.0-dev"

const usage = `playdocarr — finds the files your media server has to transcode, and fixes them

  playdocarr serve              run the API and the web page
  playdocarr profiles [--json]  list device profiles           (client of a running server)
  playdocarr report [--profile ID | --device ID|NAME] [--json]  diagnose the library for a profile, a named
                                device, or with neither the default device (client of a running server)
  playdocarr device list | add | set | rm | kinds  your named devices: the profile each plays as, its players
                                and what it confirmed about each kind of fix
                                (client of a running server; playdocarr device -h lists the flags)
  playdocarr analyse --report ID [--json]  queue that report's profile 7 files (and HDR10+, remux and
                                     added-audio-track files, while their fix is on) for file analysis
                                     (read-only; one file at a time while nothing plays)
  playdocarr analyses [--json]  file-analysis queue, results and why the worker waits or is off
  playdocarr subtitle pick SOURCE_ID TRACK | clear SOURCE_ID  which subtitle track you turn on in a film
                                whose report asks it, so that the SRT sidecar is made from that one
                                (owner; playdocarr report lists the tracks)
  playdocarr fix --report ID | --source ID,…  queue lossless fixes: a verified copy next to each original, or in
                                     its place in a library that replaces originals (needs the
                                     lossless consent and a library that is not report only)
  playdocarr fix --source ID --approve-lossy [--note TEXT]  also approve the loss for named files whose
                                     fix is lossy (owner; never a whole report)
  playdocarr fix preview SOURCE_ID  before a fix: the copy's name and which version plays by default
  playdocarr fix confirm FIX_ID | stop  confirm a batch's first copy played directly / empty the queue
  playdocarr fix reject FIX_ID  a test copy was not right: its kind waits on the device, or the rest
                                of its batch is cancelled; the copy stays until you undo it
  playdocarr fix problem FIX_ID SYMPTOM  a published copy was not right on its device (playdocarr fix -h lists
                                the symptoms)
  playdocarr fix undo FIX_ID    undo one finished fix: its copy is hidden from the library at once
                                and deleted by a retention purge a person starts after the retention
                                days; the original stays, and gets its name back where the copy had taken it
  playdocarr fixes [--json]     fix queue, outcomes and why the worker waits or is off
  playdocarr fixes dismiss-complaint FIX_ID COMPLAINT_ID [--note TEXT]  close one "something was wrong" about
                                a copy (owner in person; deletes nothing, and is not "played right")
  playdocarr plan propose | list | show | approve | cancel | swap-test  plans: a device's proposed fixes,
                                what was approved and by whom, their tests (playdocarr plan -h lists the flags)
  playdocarr decision list | resolve ID RESOLUTION  what needs you, and your answer to it (owner)
  playdocarr purge [--json]     retention purge, a dry run: every hidden copy the service left behind,
                                whether a run would delete it now, and why the others wait or stay
  playdocarr purge run --plan HASH [--json]  delete the eligible hidden copies of the list playdocarr purge showed
                                (a person's run; it waits for the idle rule, stops when something starts
                                playing and at the first conflict); playdocarr purge run --dry-run only lists
  playdocarr originals [delete …]  films kept as both and what deleting each original frees; delete one
                                (FIX_ID --token T) or all eligible (--all --list T); cannot be undone
                                (owner; not on a mergerfs pool; playdocarr originals -h)
  playdocarr seeding [--json]   copies waiting for seeding to end before they replace their originals,
                                and the waits that ended in the last 7 days
  playdocarr journal [--state S] [--limit N] [--json]  placement journal, newest first: every library
                                change planned or made, and how it ended (read-only)
  playdocarr players [--json]   players seen, their ids and whether a forecast is ready
  playdocarr players capture ID [--confirm MODEL]  read the app's own device report: open the 10-minute
                                window or show it; --confirm uses the report found
  playdocarr forecast status [--json]  how playback forecasts are doing and why they wait or are off
  playdocarr probe [DIR] [--json]  each library root's filesystem probe and the presets it allows;
                                with DIR (a library root) probe it now (client of a running server)
  playdocarr settings [SECTION [set]]  show or change settings: media-server, notifications, work, placement,
                                originals (what happens to the original of a fixed file)
                                (client of a running server; playdocarr settings -h lists the flags)
  playdocarr token create NAME --role agent|read|owner [--expires-days N]  a named API token; its secret
                                is printed once (client of a running server; owner)
  playdocarr token list | revoke ID  the named tokens and their state; revoke one for good
  playdocarr audit [--limit N] [--json]  the audit journal: every API write and every refused request
  playdocarr diagnostics [-o FILE]  one redacted JSON file to attach to a problem report: version, setup,
                                counts and recent failures, no paths, addresses, keys or titles (owner)
  playdocarr share report [--out FILE]  the shareable player results (needs Settings → Share results on):
                                what each player did with each kind of file, no titles, paths or ids;
                                you read it and post it yourself, the service sends nothing
  playdocarr share triage FILE|- --account NAME --issue N  maintainers, offline: check a posted report,
                                drop rows the account sent before, compare with profiles/ and write
                                the new rows to community-reports/PROFILE/ISSUE.json (never edits a profile)
  playdocarr mcp               the agent tools for a desktop MCP client: relays stdin/stdout to the
                                server's /mcp (needs an agent token in PLAYDOCARR_API_TOKEN)
  playdocarr version

Environment:
  PLAYDOCARR_LISTEN            address for serve (default 127.0.0.1:8787)
  PLAYDOCARR_WATCH_PLAYBACK    "off" stops serve from recording how files are played (default on)
  PLAYDOCARR_MEDIA_SERVER      jellyfin | emby | plex (default jellyfin)   (all three can be entered in the
  PLAYDOCARR_MEDIA_URL         media server address                         web page instead; what is saved
  PLAYDOCARR_MEDIA_TOKEN       media server API key or token                there wins over these)
  PLAYDOCARR_JELLYFIN_URL, PLAYDOCARR_JELLYFIN_API_KEY   older names, still read for Jellyfin
  PLAYDOCARR_DATA_DIR          where the database lives (default ./data)
  PLAYDOCARR_PROFILES_DIR      directory of device profile JSON files (default ./profiles)
  PLAYDOCARR_LIBRARY_ROOTS     colon-separated library directories the probe API and file analysis may read
  PLAYDOCARR_PATH_MAP          server_prefix=local_prefix;... — where media-server paths live on this machine
  PLAYDOCARR_ANALYSE           "off" stops serve from reading files for file analysis (default on)
  PLAYDOCARR_FIX               "off" stops serve from running fixes (default on; nothing is written until the
                        lossless consent is given and a library is set to side by side)
  PLAYDOCARR_HDR10PLUS_FIX     "off" stops serve from running the HDR10+ to HDR10 fix: a copy without the
                        HDR10+ dynamic metadata, picture unchanged (default on; the profile 7 fix
                        does not depend on it)
  PLAYDOCARR_REMUX_FIX         "off" stops serve from running the remux to MKV: every stream copied bit for bit
                        into a Matroska file beside the original, for a device that plays the streams
                        but not the file type (default on)
  PLAYDOCARR_AUDIO_FIX         "off" stops serve from adding a compatible audio track: every stream copied bit
                        for bit into a Matroska file beside the original, plus one E-AC-3 track made
                        from its DTS or TrueHD track and set as the default; only in a library you
                        approve for it, which covers every film in it (default on; no library is
                        approved until you approve it)
  PLAYDOCARR_SRT_FIX           "on" lets serve write an SRT subtitle file beside a film whose styled (ASS/SSA)
                        subtitles the device shows only by converting the video; the styling is lost,
                        so per film you approve (default off)
  PLAYDOCARR_FORECAST          "on" lets serve ask Jellyfin's dry run in the work window how files would play on
                        a player whose app sent its device report, "off" forbids it; either one fixes
                        the switch in Settings (default: not set, Settings decides, and it starts off)
  PLAYDOCARR_FORECAST_EVERY    least time between two such questions (default 5s, minimum 1s)
  PLAYDOCARR_ALLOW_UNTESTED_SERVER   "on" lets fixes run against a media-server version this release was not
                        tested with (default off: such a server gets reports only; Settings names the
                        tested versions)
  PLAYDOCARR_SCRATCH_DIR       where file analysis and fixes keep temporary files (default <data dir>/scratch;
                        never inside a library root)
  PLAYDOCARR_FFMPEG            ffmpeg executable for file analysis (default: ffmpeg on PATH)
  PLAYDOCARR_FFPROBE           ffprobe executable that reads files and verifies copies (default: ffprobe on
                        PATH)
  PLAYDOCARR_DOVI_TOOL         dovi_tool executable for file analysis (default: dovi_tool on PATH)
  PLAYDOCARR_MKVMERGE          mkvmerge executable for fixes (default: mkvmerge on PATH)
  PLAYDOCARR_MKVPROPEDIT       mkvpropedit executable for fixes (default: mkvpropedit on PATH)
  PLAYDOCARR_HDR10PLUS_TOOL    hdr10plus_tool executable for the HDR10+ fix (default: hdr10plus_tool on PATH;
                        optional — without it only that fix is off)
  PLAYDOCARR_API_TOKEN         owner token for the API and the page's sign-in. Optional: beyond loopback
                        without it (and without an owner account), the page offers the first
                        visit to make the owner account for an hour after the start, and serve
                        prints a one-time setup code to its log. The client commands send it (a
                        named token works too); playdocarr mcp sends it to /mcp, which takes only an
                        agent token
  PLAYDOCARR_ACCOUNT_SETUP     "on" opens that first-visit set-up at this start even though an owner
                        account or token exists: the way back in after a forgotten password.
                        Remove it once the account is made
  PLAYDOCARR_TELEGRAM_TOKEN    Telegram bot token for notifications (one saved in Settings wins)
  PLAYDOCARR_SERVER            server the client commands talk to (default http://127.0.0.1:8787)
  TZ                    time zone the fix hours and breaks are read in, e.g. Europe/Paris (default:
                        the system's zone; UTC in the container image). The zone data is built in
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve()
	case "profiles":
		err = clientCmd("GET", "/profiles", nil, os.Args[2:], printProfiles)
	case "report":
		err = report(os.Args[2:])
	case "analyse":
		err = analyse(os.Args[2:])
	case "analyses":
		err = clientCmd("GET", "/analyses", nil, os.Args[2:], func(b []byte) error { return printAnalyses(os.Stdout, b) })
	case "fix":
		err = fixCmd(os.Args[2:])
	case "fixes":
		err = fixesCmd(os.Args[2:], os.Stdout)
	case "journal":
		err = journalCmd(os.Args[2:])
	case "purge":
		err = purgeCmd(os.Args[2:], os.Stdout)
	case "originals":
		err = originalsCmd(os.Args[2:], os.Stdout)
	case "seeding":
		err = seedingCmd(os.Args[2:], os.Stdout)
	case "subtitle":
		err = subtitleCmd(os.Args[2:], os.Stdout)
	case "players":
		err = playersCmd(os.Args[2:], os.Stdout)
	case "device", "devices":
		err = deviceCmd(os.Args[2:], os.Stdout)
	case "plan", "plans":
		err = planCmd(os.Args[2:], os.Stdout)
	case "decision", "decisions":
		err = decisionCmd(os.Args[2:], os.Stdout)
	case "forecast":
		err = forecastCmd(os.Args[2:], os.Stdout)
	case "probe":
		err = probe(os.Args[2:])
	case "settings":
		err = settingsCmd(os.Args[2:])
	case "token":
		err = tokenCmd(os.Args[2:], os.Stdout)
	case "audit":
		err = auditCmd(os.Args[2:], os.Stdout)
	case "diagnostics":
		err = diagnosticsCmd(os.Args[2:], os.Stdout)
	case "share":
		err = shareCmd(os.Args[2:], os.Stdout)
	case "mcp":
		clientLabel = "mcp"
		err = mcpMain()
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "playdocarr:", err)
		os.Exit(1)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadProfiles(dir string) ([]diagnose.Profile, error) {
	paths, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	var out []diagnose.Profile
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var pr diagnose.Profile
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields() // a misspelt field must not silently mean "not supported"
		if err := dec.Decode(&pr); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if err := pr.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, pr)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no device profiles found in %s", dir)
	}
	return out, nil
}

// mediaEnv reads the media-server connection from the environment. The
// PLAYDOCARR_JELLYFIN_* names are the older spelling and still work for Jellyfin.
func mediaEnv(getenv func(string) string) (kind, url, token string) {
	kind = strings.ToLower(strings.TrimSpace(getenv("PLAYDOCARR_MEDIA_SERVER")))
	url, token = getenv("PLAYDOCARR_MEDIA_URL"), getenv("PLAYDOCARR_MEDIA_TOKEN")
	if kind == "" {
		kind = server.DefaultKind
	}
	if kind == "jellyfin" {
		if url == "" {
			url = getenv("PLAYDOCARR_JELLYFIN_URL")
		}
		if token == "" {
			token = getenv("PLAYDOCARR_JELLYFIN_API_KEY")
		}
	}
	return kind, url, token
}

// adapters is every media server this build can connect to.
var adapters = mediaserver.Registry{jellyfin.Adapter, emby.Adapter, plex.Adapter}

// connect proves an address and key with one read before they are used.
func connect(ctx context.Context, kind, u, key string) (server.Library, string, error) {
	s, info, err := adapters.Connect(ctx, kind, u, key)
	if err != nil {
		return nil, "", err
	}
	return s, strings.TrimSpace(info.String()), nil
}

// startWarnings are the lines serve logs at start about how it was set up.
// Neither stops it: a short owner token keeps working, and an unknown TZ
// leaves the fix hours on UTC (Go's own fallback), which the log then says.
func startWarnings(getenv func(string) string) []string {
	var out []string
	if server.ShortOwnerToken(getenv("PLAYDOCARR_API_TOKEN")) {
		out = append(out, server.ShortOwnerTokenWarning)
	}
	if tz := strings.TrimPrefix(getenv("TZ"), ":"); tz != "" && !strings.HasPrefix(tz, "/") {
		if _, err := time.LoadLocation(tz); err != nil {
			out = append(out, fmt.Sprintf("TZ=%q is not a time zone this build knows; the fix hours are read in UTC", tz))
		}
	}
	return out
}

func loopback(addr string) bool {
	return strings.HasPrefix(addr, "127.0.0.1:") || strings.HasPrefix(addr, "localhost:") || strings.HasPrefix(addr, "[::1]:")
}

func serve() error {
	if l := setMemoryLimit(); l != "" {
		fmt.Fprintln(os.Stderr, "playdocarr: "+l)
	}
	profiles, err := loadProfiles(env("PLAYDOCARR_PROFILES_DIR", "profiles"))
	if err != nil {
		return err
	}
	addr, token := env("PLAYDOCARR_LISTEN", "127.0.0.1:8787"), os.Getenv("PLAYDOCARR_API_TOKEN")
	var openSetup bool
	switch v := os.Getenv("PLAYDOCARR_ACCOUNT_SETUP"); v {
	case "on":
		openSetup = true
	case "", "off":
	default:
		return fmt.Errorf("PLAYDOCARR_ACCOUNT_SETUP=%s: must be on or off", v)
	}
	// Beyond loopback every request needs a credential: PLAYDOCARR_API_TOKEN, a named
	// token, or the session a person opened with the owner account or the
	// one-time setup code.
	media := &server.Media{}
	cfg := server.Config{Profiles: profiles, Token: token, LoginRequired: !loopback(addr), OpenSetup: openSetup, Version: version, Media: media,
		Connect: connect, Adapters: adapters}
	dataDir := env("PLAYDOCARR_DATA_DIR", "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(dataDir, "dpd.db"))
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer db.Close()
	if from, to := db.Schema(); from != to {
		fmt.Fprintf(os.Stderr, "playdocarr: database upgraded from schema %d to %d\n", from, to)
		if bk := db.BeforeUpgrade(); bk != "" {
			fmt.Fprintf(os.Stderr, "playdocarr: the database as it was before the upgrade is kept at %s\n", bk)
		}
	}
	cfg.Reports = server.SQLReports{DB: db}
	cfg.Observed = db
	cfg.Settings = db
	cfg.Prefs = db
	cfg.Players = db
	cfg.Devices = db
	cfg.Captures = db
	cfg.Forecasts = db
	cfg.SubtitlePicks = db
	cfg.Tokens = db
	cfg.Accounts = db
	cfg.Audit = db
	if cfg.ForecastEnv, cfg.ForecastGap, err = server.ForecastEnv(os.Getenv); err != nil {
		return err
	}
	if cfg.AllowUntestedServer, err = server.AllowUntestedServerEnv(os.Getenv); err != nil {
		return err
	}
	// A connection saved in Settings wins over the environment: the environment
	// is how a fresh install starts, the web page is how it is kept up to date.
	var saved [3]string
	for i, k := range []string{server.SettingMediaKind, server.SettingMediaURL, server.SettingMediaKey} {
		if saved[i], err = db.Setting(k); err != nil {
			return fmt.Errorf("database: %w", err)
		}
	}
	sKind, su, sk := saved[0], saved[1], saved[2]
	if sKind == "" {
		sKind = server.DefaultKind // saved before Emby and Plex existed
	}
	eKind, u, k := mediaEnv(os.Getenv)
	if _, ok := adapters.Lookup(eKind); !ok {
		return fmt.Errorf("PLAYDOCARR_MEDIA_SERVER=%s: must be one of %s", eKind, strings.Join(adapters.Kinds(), ", "))
	}
	if a, ok := adapters.Lookup(sKind); ok && su != "" && sk != "" {
		media.Set(a.New(su, sk), sKind, su, sk, server.SourceSaved)
	} else if a, _ := adapters.Lookup(eKind); u != "" && k != "" {
		media.Set(a.New(u, k), eKind, strings.TrimRight(u, "/"), k, server.SourceEnvironment)
	} else {
		if u != "" {
			media.Set(nil, eKind, strings.TrimRight(u, "/"), "", server.SourceNone) // the page pre-fills the address
		}
		fmt.Fprintln(os.Stderr, "playdocarr: no media server configured — add it in the web page (Settings), or set PLAYDOCARR_MEDIA_SERVER, PLAYDOCARR_MEDIA_URL and PLAYDOCARR_MEDIA_TOKEN")
	}
	if r := os.Getenv("PLAYDOCARR_LIBRARY_ROOTS"); r != "" {
		cfg.LibraryRoots = strings.Split(r, ":")
	}
	pathMap, err := libpath.ParsePathMap(os.Getenv(libpath.EnvPathMap))
	if err != nil {
		return err
	}
	toolSet := tools.Locate(os.Getenv)
	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, "playdocarr: "+f+"\n", a...) }
	cfg.Logf = logf
	for _, w := range startWarnings(os.Getenv) {
		logf("warning: %s", w)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	notifier, err := server.NewNotifier(server.NotifierConfig{
		Store: db, Audit: db, EnvTelegramToken: os.Getenv(server.EnvTelegramToken), Logf: logf,
	})
	if err != nil {
		return fmt.Errorf("notifications: %w", err)
	}
	notifier.Start(ctx)
	defer notifier.Stop()
	cfg.Notifier = notifier
	// One file at a time across analysis and fixes (spec §2.10).
	disk := &lane.Lane{}
	scratch := env(analysis.EnvScratchDir, filepath.Join(dataDir, "scratch"))
	cfg.ScratchDir = scratch
	hdr10PlusOn, err := fixqueue.HDR10PlusEnv(os.Getenv)
	if err != nil {
		return err
	}
	remuxOn, err := fixqueue.RemuxEnv(os.Getenv)
	if err != nil {
		return err
	}
	audioOn, err := fixqueue.AudioEnv(os.Getenv)
	if err != nil {
		return err
	}
	srtOn, err := fixqueue.SRTEnv(os.Getenv)
	if err != nil {
		return err
	}
	// The added track needs ffmpeg's eac3 encoder; asked once at start, and
	// only while the fix is on (an ffmpeg that cannot list its encoders has
	// none for this purpose).
	audioEncoder := false
	if audioOn && toolSet.FFmpegPath != "" {
		if audioEncoder, err = toolSet.HasEncoder(ctx, "eac3"); err != nil {
			logf("warning: the ffmpeg encoder list could not be read: %v", err)
			audioEncoder = false
		}
	}
	// An HDR10+, remux or added-track file is read only while its fix can
	// run, also for analyses queued before a restart that switched it off.
	var hdr10PlusReader analysis.HDR10PlusReader
	if hdr10PlusOn && toolSet.HDR10PlusToolPath != "" {
		hdr10PlusReader = toolSet.HDR10PlusDigest
	}
	var remuxProbe analysis.RemuxReader
	if remuxOn {
		remuxProbe = remuxReader(toolSet)
	}
	var audioProbe analysis.AudioReader
	if audioOn && audioEncoder {
		audioProbe = audioReader(toolSet)
	}
	var subtitleProbe analysis.SubtitleReader
	if srtOn {
		subtitleProbe = subtitleReader(toolSet)
	}
	analyser := analysis.New(analysis.Config{
		Store: db, Analyse: toolSet.AnalyseDV, AnalyseHDR10Plus: hdr10PlusReader, AnalyseRemux: remuxProbe,
		AnalyseAudio: audioProbe, AnalyseSubtitle: subtitleProbe, Playing: media.NowPlaying,
		PathMap: pathMap, Roots: cfg.LibraryRoots, Scratch: scratch,
		Disabled: os.Getenv(analysis.EnvAnalyse) == "off", ToolsReady: toolSet.Ready(), Logf: logf,
		OnFinish: notifier.AnalysisFinished, Lane: disk,
	})
	cfg.Analysis = analyser
	// The fix worker reads the work and placement settings through the API
	// server, which is built below; it asks only once Run has started.
	var api *server.Server
	var planSvc *plans.Service // built just below; the worker only finishes fixes once Run has started
	fixer := fixqueue.New(fixqueue.Config{
		Store: db, Journal: db, // every placement is journaled before it is made
		Run: func(ctx context.Context, j fix.Job) (fix.Result, error) {
			return fix.Run(ctx, toolSet, j)
		},
		Playing: media.NowPlaying, Locate: analyser.Locate, Roots: cfg.LibraryRoots, Scratch: scratch,
		Work: func() (work.Settings, error) {
			ws, _, err := api.WorkSettings()
			return ws, err
		},
		Placement: func(root string) (placement.Settings, error) {
			ps, _, err := api.PlacementSettings(root)
			return ps, err
		},
		// Keep-both is decided by this run's probe of the root (or one run
		// now), never by a filesystem name or a stored guess.
		Probe: func(root string) (fsops.Capabilities, error) { return api.RootCapabilities(root) },
		// Still seeding? Radarr/Sonarr import history and qBittorrent first,
		// the link count last; nothing asked when no qBittorrent is connected.
		Seeding: func(ctx context.Context, f seeding.File) seeding.Answer { return api.SeedingOf(ctx, f) },
		// After a fix, a later replace and an undo: the Radarr or Sonarr that
		// manages the file rescans it when its switch is on; a mismatch is told.
		Rescan:   func(ctx context.Context, a fixqueue.RescanAsk) *fixqueue.ArrRescan { return api.RescanAfter(ctx, a) },
		OnRescan: notifier.ArrRescanWarning,
		// Copies waiting for seeding to end, and waits that ended: one
		// batched notice, never one per film; only behind the open replace gate.
		OnSeedingNotice: notifier.SeedingNotice,
		Lane:            disk, ToolsReady: toolSet.FixReady(), Disabled: os.Getenv(fixqueue.EnvFix) == "off",
		HDR10PlusOn: hdr10PlusOn, HDR10PlusToolReady: toolSet.HDR10PlusToolPath != "",
		RemuxOn: remuxOn,
		AudioOn: audioOn, AudioEncoderReady: audioEncoder,
		SRTOn: srtOn,
		Logf:  logf, OnFinish: func(r fixqueue.Record) {
			notifier.FixFinished(r)
			planSvc.FixFinished(r) // a published canary or a failed fix opens a decision
		},
		// The automatic purge by consent: kept, audited and told by the API
		// server; a conflict opens a decision and holds every later run.
		OnAutoPurge: func(run fixqueue.PurgeRun) {
			api.AutoPurgeFinished(run)
			planSvc.AutoPurgeStopped(run)
		},
		AutoPurgeHold: func() string { return planSvc.AutoPurgeHold() },
		// A conflict journaled without its decision (a crash between the two
		// writes) gets it at start and before every automatic run.
		PurgeConflictsJournaled: func(cs []fixqueue.JournaledConflict) error { return planSvc.PurgeConflictsJournaled(cs) },
		// A library's purge consent acts only as far as the accepted consent
		// card, or a consent from before it, goes.
		PurgeConsent:    func(ps placement.Settings) fixqueue.PurgeConsent { return api.PurgeConsent(ps) },
		OriginalsPaused: func(ps placement.Settings) bool { return api.OriginalsPaused(ps) },
		// A fix without room above the free-space floor waits for it.
		Disk: fix.DiskOf,
		// An open "something was wrong" keeps the originals of its kind on
		// its device, read again at the exchange and at each purge unlink.
		ProblemOpen: func(recs []fixqueue.Record) (map[string]bool, error) { return planSvc.OpenWrong(recs) },
		// A replace's held original goes only once every kind its fix
		// applied is confirmed on the plan's device and its bound app.
		KindsConfirmed: func(rec fixqueue.Record) (bool, string) { return planSvc.KindsConfirmed(rec) },
		// "This copy was seen playing" is only the server's recorded direct
		// sighting of the copy, never an answer alone.
		CopySeenDirect: func(recs []fixqueue.Record) (map[string]bool, error) { return planSvc.CopiesSeenDirect(recs) },
		// The device an open complaint about a copy names, in the purge list.
		FixDevice: func(rec fixqueue.Record) string { return planSvc.DeviceOf(rec) },
		DeviceName: func(id string) string {
			d, err := db.Device(id)
			if err != nil {
				return ""
			}
			return d.Name
		},
		// Every attempt asks the media server's version again: one upgraded
		// to an untested version while fixes wait holds the queue.
		VersionGate: func(ctx context.Context) error { return api.FixGate(ctx) },
	})
	cfg.Fixes = fixer
	// Plans and decisions: the server finds a plan's files by the same rule
	// as its fix queue; the fix worker runs what is approved.
	planSvc = plans.New(plans.Config{
		Store: db, Fixes: fixer, Logf: logf, Audit: db,
		OnOpen: notifier.DecisionOpened, // each new decision is announced once, with its link
		// A decision answered anywhere revokes its Telegram buttons.
		OnResolve: notifier.DecisionResolved,
		Build: func(ctx context.Context, q plans.BuildRequest) (plans.Built, error) {
			return api.PlanCandidates(ctx, q)
		},
		Work: func() (work.Settings, error) {
			ws, _, err := api.WorkSettings()
			return ws, err
		},
		// A device's memory of a kind of fix counts for the apps bound to it.
		BoundClients: func(deviceID string) ([]string, error) { return api.BoundClients(deviceID) },
		Hears:        func(deviceID string) (func(string) bool, error) { return api.TestHears(deviceID) },
		YesStands:    func(deviceID string, largest int64) bool { return api.YesStands(deviceID, largest) },
		BindSeen:     func(deviceID, playerID string) error { return api.BindSeenPlayer(deviceID, playerID) },
		// A problem's advice names the player app's own setting first.
		PlayerSettings: func(deviceID string) diagnose.PlayerSettings { return api.PlayerSettings(deviceID) },
		// A test's question opens once the media server lists its copy;
		// a first sighting and the reminder day ask again, once each.
		ScanGated: true,
		OnAsk:     notifier.DecisionAsked,
		// No approval while the media server runs an untested version.
		ApproveGate:       func() error { return api.FixGate(context.Background()) },
		ReplacesOriginals: placement.ReplaceGateOpen,
	})
	cfg.Plans = planSvc
	cfg.Journal = db
	cfg.PurgeRuns = db
	cfg.Tools = toolSet.Available(context.Background())
	cfg.Installation = installSettings(os.Getenv, filepath.Join(dataDir, "scratch"))
	cfg.SecretValues = secretValues(os.Getenv, cfg.Installation)
	if st := analyser.Status(); !st.On {
		for _, o := range st.Off {
			logf("file analysis off: %s", o.Reason)
		}
	}
	api = server.New(cfg) // before anything asks the fix worker for its status
	// Telegram presses reach the plans only now: an approval enqueues fixes,
	// and the fix worker's placement check reads through api. A press that
	// arrives earlier gets the bot's "could not apply this now" answer, the
	// update is asked for again, and its button stays usable.
	notifier.UsePlans(planSvc)
	notifier.UseUndoOff(api.UndoOff) // with PLAYDOCARR_FIX=off no Undo or Hide button, as on the page
	// Test copies the media server lists ask their question; due reminders go out.
	go api.WatchTests(context.Background(), time.Minute)
	if os.Getenv("PLAYDOCARR_WATCH_PLAYBACK") != "off" {
		// Each pass also tells the server what plays now: what it saw of a
		// test copy on its plan's device is recorded for the person's answer
		// and prompts the question once. It never passes a test.
		go server.Watch(context.Background(), media, db, 30*time.Second, logf, api.PlaybackSeen)
	}
	// Once after the upgrade to server-held devices: the players confirmed as
	// the user's with a profile become named devices.
	if n, err := api.SeedDevices(); err != nil {
		return fmt.Errorf("devices: %w", err)
	} else if n > 0 {
		logf("made %d named devices from the players confirmed as yours", n)
	}
	// Probe every library root in the background: clean probe leftovers of
	// an earlier crash, then store what each root's filesystem performs.
	go api.ProbeRoots(logf)
	// Look for an app's device report while the user holds a capture window
	// open; with none open the media server is asked nothing.
	go api.RunCaptures(ctx, logf)
	// Ask the media server's dry run about the newest report's files; idles
	// while forecasts are off in Settings.
	go api.RunForecasts(ctx, logf)
	// Finish the placements an earlier run left unfinished (a crash or a
	// power cut mid-publish), in the background like the probes; the fix
	// worker waits for it before it takes new work.
	go fixer.Replay()
	mode := "report-only"
	if st := fixer.Status(); !st.On {
		for _, o := range st.Off {
			logf("fixes off: %s", o.Reason)
		}
	} else {
		mode = "fixes on"
		for _, o := range st.RemediesOff {
			logf("fix %s off: %s", o.Remedy, o.Reason)
		}
	}
	go func() {
		if err := analyser.Run(context.Background()); err != nil {
			logf("file analysis stopped: %v", err)
		}
	}()
	// The purge runs by itself on a library whose person gave the consent
	// (Settings → originals), and on any library for an original a person
	// asked to delete that could not go at once (fixqueue autopurge.go);
	// nothing else is removed unless a person starts a run.
	go fixer.RunAutoPurge(ctx)
	// Copies that wait for seeding to end before they replace their originals;
	// returns at once while the replace gate is shut.
	go fixer.RunLaterReplace(ctx)
	// Files replaced on a pool's disk that the pool was not seen to serve yet;
	// returns at once while the replace gate is shut.
	go fixer.RunPoolVisible(ctx)
	// After a yes to "replace the files": report, reading and test films by itself.
	go api.RunAnswer(ctx)
	fixerDone := make(chan struct{})
	go func() {
		defer close(fixerDone)
		if err := fixer.Run(ctx); err != nil {
			logf("fixes stopped: %v", err)
		}
	}()
	fmt.Fprintf(os.Stderr, "playdocarr %s: %s, listening on http://%s, %s\n", version, mode, addr, words.Count(len(profiles), "device profile", ""))
	// No owner credential yet and reachable beyond loopback: for an hour the
	// first visit makes the owner account on the page; the code printed here
	// signs in once instead.
	if code, until, ok, err := api.IssueSetupCode(); err != nil {
		return fmt.Errorf("setup code: %w", err)
	} else if ok {
		fmt.Fprintf(os.Stderr, "playdocarr: set-up open until %s — open the web page to make the owner account "+
			"(or sign in once with the setup code %s); restart the service to open it again.\n", until.Local().Format("15:04 MST"), code)
		if openSetup {
			fmt.Fprintf(os.Stderr, "playdocarr: PLAYDOCARR_ACCOUNT_SETUP=on opened the set-up; remove it once the account is made.\n")
		}
	}
	s := &http.Server{Addr: addr, Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- s.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	// SIGINT or SIGTERM: stop taking requests, then the notifier and the bot
	// stop through the deferred calls.
	logf("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	err = s.Shutdown(sctx)
	// The fix worker stops its attempt and records it as queued again (or
	// failed, at the stop limit); the database must stay open until that
	// record is saved (deferred Close). An attempt not stopped in time is
	// found running at the next start and counts as a crash.
	// The deadline stays inside a container runtime's usual 10 s grace.
	select {
	case <-fixerDone:
	case <-sctx.Done():
		logf("fixes: the worker did not stop in time; the next start counts its attempt as interrupted (%d of them fail the fix)", fixqueue.MaxCrashes)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// clientLabel names this client to the server (X-DPD-Client); it only labels
// a lossy approval, it is not a security boundary.
var clientLabel = "cli"

func call(method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, strings.TrimRight(env("PLAYDOCARR_SERVER", "http://127.0.0.1:8787"), "/")+"/api/v1"+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-DPD-Client", clientLabel)
	if t := os.Getenv("PLAYDOCARR_API_TOKEN"); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		var e struct{ Message string }
		json.Unmarshal(b, &e)
		return nil, fmt.Errorf("server answered %d: %s", resp.StatusCode, e.Message)
	}
	return b, nil
}

func clientCmd(method, path string, body any, args []string, human func([]byte) error) error {
	fs := flag.NewFlagSet("playdocarr", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := call(method, path, body)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = os.Stdout.Write(b)
		return err
	}
	return human(b)
}

func printProfiles(b []byte) error {
	var r struct{ Profiles []diagnose.Profile }
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	for _, p := range r.Profiles {
		v := "tested on one device"
		if p.Verified {
			v = "verified " + p.CheckedOn
		}
		fmt.Printf("%s\n    %s — tier %d, %s; source: %s\n", p.ID, p.Name, p.Tier, v, p.Source)
	}
	return nil
}

// report is `playdocarr report`: for a catalogue profile, for a named device (its id
// or name), or with neither for the default device.
func report(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	profile := fs.String("profile", "", "device profile id")
	device := fs.String("device", "", "a named device, by id or name (see: playdocarr device list)")
	asJSON := fs.Bool("json", false, "print the API answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("usage: playdocarr report [--profile ID | --device ID|NAME] [--json]")
	}
	body := map[string]string{}
	switch {
	case *profile != "" && *device != "":
		return errors.New("give --profile or --device, not both")
	case *profile != "":
		body["profile_id"] = *profile
	case *device != "":
		d, err := findDevice(*device)
		if err != nil {
			return err
		}
		body["device_id"] = d.ID
	}
	b, err := call("POST", "/reports", body)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err = os.Stdout.Write(b)
		return err
	}
	return printReport(os.Stdout, b)
}

// routeWords is one route the server chose (diagnose.Choose), as the CLI
// prints it: its class, then what it does in the server's words.
func routeWords(r diagnose.Route) string {
	if r.Words == "" {
		return r.Class
	}
	return r.Class + " — " + r.Words
}

func printReport(w io.Writer, b []byte) error {
	// The report as GET /reports/{id} serves it: each row with the server's
	// choice for the file (absent from a report printed from older JSON).
	var r struct {
		server.Report
		Results []struct {
			diagnose.Result
			Choice *diagnose.Choice `json:"choice"`
		} `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if r.DeviceName != "" {
		fmt.Fprintf(w, "report %s: %d files for %s (%s)", r.ID, r.Summary.Files, r.DeviceName, r.Profile.Name)
	} else {
		fmt.Fprintf(w, "report %s: %d files for %s", r.ID, r.Summary.Files, r.Profile.Name)
	}
	if !r.Profile.Verified {
		fmt.Fprint(w, "  [unverified profile — a forecast]")
	}
	fmt.Fprintln(w)
	for _, v := range []diagnose.Verdict{diagnose.NoDirectPlay, diagnose.Unknown, diagnose.Degraded, diagnose.DirectPlay} {
		fmt.Fprintf(w, "  %-28s %4d  %6.1f GB\n", v, r.Summary.ByVerdict[string(v)], float64(r.Summary.Bytes[string(v)])/1e9)
	}
	for _, x := range r.Results {
		if x.Verdict == diagnose.DirectPlay {
			continue
		}
		fmt.Fprintf(w, "\n%s  [%s]\n", x.File.Title, x.Verdict)
		for _, f := range x.Findings {
			fmt.Fprintf(w, "  - %s (%s)\n", f.Reason, f.Remedy)
			printSubtitleChoices(w, x.File.SourceID, r.ID, f)
		}
		if words := x.Evidence.Words(); words != "" {
			fmt.Fprintf(w, "  evidence: %s\n", words)
		}
		if c := x.Choice; c != nil {
			fmt.Fprintf(w, "  recommended: %s\n", routeWords(c.Recommended))
			if c.Alternative != nil {
				fmt.Fprintf(w, "  alternative: %s\n", routeWords(*c.Alternative))
			}
			if len(c.Also) > 0 {
				fmt.Fprintf(w, "  also stops direct play: %s\n", strings.Join(c.Also, ", "))
			}
		}
	}
	if n := r.Summary.ByRemedy[diagnose.RemedyNeedsCheck]; n > 0 {
		fmt.Fprintf(w, "\n%s for file analysis: playdocarr analyse --report %s\n", words.Count(n, "file waits", "files wait"), r.ID)
	}
	return nil
}

// probe is a client of the server like every other command: without DIR it
// prints the stored probe of every library root, with DIR (a configured
// root) it asks the server to probe that root now.
func probe(args []string) error {
	var dir string
	var rest []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") || dir != "" {
			rest = append(rest, a)
		} else {
			dir = a
		}
	}
	if dir == "" {
		return clientCmd("GET", "/filesystem-probes", nil, rest, func(b []byte) error { return printProbes(os.Stdout, b) })
	}
	return clientCmd("POST", "/filesystem-probes", map[string]string{"dir": dir}, rest, func(b []byte) error {
		return printProbes(os.Stdout, []byte(`{"probes":[`+string(b)+`]}`))
	})
}

// printProbes prints GET /filesystem-probes (or one POST answer wrapped in
// the same shape).
func printProbes(w io.Writer, b []byte) error {
	var r struct {
		Probes []struct {
			ID, Root string
			Probe    *struct {
				ProbedAt     time.Time          `json:"probed_at"`
				Capabilities fsops.Capabilities `json:"capabilities"`
				Error        string
			}
			Allowed []struct {
				Preset  string
				Allowed bool
				Reason  string
			} `json:"allowed_presets"`
			Strongest string `json:"strongest_policy"`
		}
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if len(r.Probes) == 0 {
		fmt.Fprintln(w, "no library folders are set (PLAYDOCARR_LIBRARY_ROOTS)")
	}
	yn := func(ok bool, e string) string {
		if ok {
			return "yes"
		}
		if e == "" {
			return "no"
		}
		return "no  (" + e + ")"
	}
	for _, p := range r.Probes {
		fmt.Fprintf(w, "%s  %s\n", p.ID, p.Root)
		switch {
		case p.Probe == nil:
			fmt.Fprintln(w, "  not probed yet: playdocarr probe "+p.Root)
		case p.Probe.Error != "":
			fmt.Fprintf(w, "  probe at %s could not run: %s\n", p.Probe.ProbedAt.Local().Format("2006-01-02 15:04"), p.Probe.Error)
		default:
			c := p.Probe.Capabilities
			fs := c.FSType
			if fs == "" {
				fs = "unknown"
			}
			fmt.Fprintf(w, "  probed %s; filesystem %s (shown only, never decides)\n", p.Probe.ProbedAt.Local().Format("2006-01-02 15:04"), fs)
			fmt.Fprintf(w, "    move without replace: %s\n    link without replace: %s\n    atomic exchange:      %s\n    exchange into .dpd/:  %s\n",
				yn(c.MoveNoReplace, c.MoveError), yn(c.LinkNoReplace, c.LinkError), yn(c.Exchange, c.ExchangeError), yn(c.ExchangeDpd, c.ExchangeDpdError))
			if c.LeftoverWarning != "" {
				fmt.Fprintln(w, "    warning: "+c.LeftoverWarning)
			}
			if c.Member != nil {
				printMemberProbe(w, c.Member)
			}
		}
		for _, a := range p.Allowed {
			if a.Allowed {
				fmt.Fprintf(w, "  %-22s allowed\n", a.Preset)
			} else {
				fmt.Fprintf(w, "  %-22s not allowed: %s\n", a.Preset, a.Reason)
			}
		}
	}
	return nil
}

// printMemberProbe prints what the probe found out about replacing files on
// the disks of a mergerfs pool.
func printMemberProbe(w io.Writer, m *fsops.MemberProbe) {
	or := func(s string) string {
		if s == "" {
			return "unknown"
		}
		return s
	}
	if m.Qualified {
		fmt.Fprintln(w, "    replace via member disk: possible")
	} else {
		fmt.Fprintf(w, "    replace via member disk: no  (%s)\n", m.Reason)
	}
	if m.MountPoint == "" {
		return
	}
	p := m.Pool
	fmt.Fprintf(w, "      mergerfs %s at %s; cache.files=%s cache.writeback=%s cache.attr=%d cache.entry=%d inodecalc=%s\n",
		or(p.Version), m.MountPoint, or(p.CacheFiles), or(p.CacheWriteback), p.CacheAttr, p.CacheEntry, or(p.InodeCalc))
	for _, b := range m.Branches {
		res := "ok"
		if !b.Qualified {
			res = "no  (" + b.Reason + ")"
		}
		fmt.Fprintf(w, "      %s (%s, %s): %s\n", b.Path, b.Mode, or(b.FSType), res)
		if b.LeftoverWarning != "" {
			fmt.Fprintln(w, "        warning: "+b.LeftoverWarning)
		}
	}
}

// installSettings lists every environment setting `serve` reads, with the
// value in force, for the read-only part of the Settings page. Secrets carry
// only whether they are set. Keep in step with docs/product-spec.md §3.
func installSettings(getenv func(string) string, scratchDefault string) []server.InstallSetting {
	rows := []struct {
		env, def, about string
		secret          bool
	}{
		{"PLAYDOCARR_LISTEN", "127.0.0.1:8787", "Address of the web page and API. Anything but loopback needs a sign-in for every request.", false},
		{"PLAYDOCARR_API_TOKEN", "", "Owner token for the API and the page's sign-in.", true},
		{"PLAYDOCARR_ACCOUNT_SETUP", "off", "'on' opens the first-visit set-up at this start even though an owner account or token exists: the way back in after a forgotten password. Remove it once the account is made.", false},
		{"PLAYDOCARR_DATA_DIR", "data", "Database, saved settings and scratch. Holds the media-server key unencrypted — protect it.", false},
		{"PLAYDOCARR_PROFILES_DIR", "profiles", "Curated device profiles (JSON).", false},
		{"PLAYDOCARR_MEDIA_SERVER", "jellyfin", "Kind of media server (jellyfin, emby, plex) used when none is saved in Settings.", false},
		{"PLAYDOCARR_MEDIA_URL", "", "Media-server address used when none is saved in Settings.", false},
		{"PLAYDOCARR_MEDIA_TOKEN", "", "Media-server API key or token used when none is saved in Settings.", true},
		{"PLAYDOCARR_JELLYFIN_URL", "", "Older name of PLAYDOCARR_MEDIA_URL, read for Jellyfin only.", false},
		{"PLAYDOCARR_JELLYFIN_API_KEY", "", "Older name of PLAYDOCARR_MEDIA_TOKEN, read for Jellyfin only.", true},
		{"PLAYDOCARR_WATCH_PLAYBACK", "on", "Record how files are actually delivered to each device; also tells the idle rule when someone watches, and notes what a test copy did on its device (it asks you once, never answers a test).", false},
		{"PLAYDOCARR_LIBRARY_ROOTS", "", "The only directories the service may read, separated by ':'. Empty = file analysis is off.", false},
		{"PLAYDOCARR_PATH_MAP", "", "server_prefix=local_prefix;… when the media server sees files under other paths.", false},
		{"PLAYDOCARR_ANALYSE", "on", "File analysis (read-only). 'off' turns it off.", false},
		{"PLAYDOCARR_FIX", "on", "Fixes (a verified copy next to the original, or in its place where the owner chose replace; never in a report-only library; after the lossless consent). 'off' turns them off.", false},
		{server.EnvForecast, "as set in Settings", "Ask Jellyfin's dry run, in the work window, how files would play on a player whose app sent its device report. 'on' or 'off' here fixes it; when not set, the switch in Settings decides, and it starts off.", false},
		{server.EnvForecastEvery, server.DefaultForecastEvery.String(), "Least time between two such questions (minimum 1s).", false},
		{server.EnvAllowUntestedServer, "off", "'on' lets fixes run against a media-server version this release was not tested with. Off by default: such a server gets reports, analysis and forecasts, but no fix, because a version the fixes were not checked against may list, group or scan a copy differently.", false},
		{"PLAYDOCARR_SCRATCH_DIR", scratchDefault, "Temporary files of the analysis and of fixes.", false},
		{"PLAYDOCARR_FFMPEG", "ffmpeg on PATH", "The ffmpeg program.", false},
		{tools.EnvFFprobe, "ffprobe on PATH", "The ffprobe program: reads files and verifies every copy.", false},
		{"PLAYDOCARR_DOVI_TOOL", "dovi_tool on PATH", "The dovi_tool program.", false},
		{"PLAYDOCARR_MKVMERGE", "mkvmerge on PATH", "The mkvmerge program (fixes only).", false},
		{"PLAYDOCARR_MKVPROPEDIT", "mkvpropedit on PATH", "The mkvpropedit program (fixes only).", false},
		{fixqueue.EnvHDR10PlusFix, "on", "The HDR10+ to HDR10 fix (a copy without the HDR10+ metadata, picture unchanged). 'off' turns it off.", false},
		{tools.EnvHDR10PlusTool, "hdr10plus_tool on PATH", "The hdr10plus_tool program (the HDR10+ to HDR10 fix only).", false},
		{fixqueue.EnvRemuxFix, "on", "The remux to MKV (every stream copied bit for bit into a Matroska file beside the original). 'off' turns it off.", false},
		{fixqueue.EnvAudioFix, "on", "The added compatible audio track (every stream copied bit for bit beside the original, plus one E-AC-3 track made from its DTS or TrueHD track, set as the default). Only in a library you approve for it, which covers every film in it; no library is approved until you approve it. 'off' turns it off.", false},
		{fixqueue.EnvSRTFix, "off", "SRT subtitles beside the film (an SRT file made from the ASS/SSA track a device shows only by converting the video; the film is not touched, the styling is lost). Per film you approve. Off by default (it loses the styling; owner decision 2026-12-15); 'on' turns it on.", false},
		{server.EnvTelegramToken, "", "Telegram bot token for notifications, used when none is saved in Settings.", true},
		{"TZ", "the system's zone (UTC in the image)", "Time zone the fix hours and breaks are read in (e.g. Europe/Paris).", false},
	}
	out := make([]server.InstallSetting, 0, len(rows))
	for _, r := range rows {
		v := getenv(r.env)
		s := server.InstallSetting{Env: r.env, Default: r.def, IsSet: v != "", Secret: r.secret, About: r.about}
		switch {
		case r.secret:
		case v != "":
			s.Value = v
		default:
			s.Value = r.def
		}
		out = append(out, s)
	}
	return out
}

// secretValues are the values of the secret settings that are set: the
// diagnostics document redacts them from free text, never shows them.
func secretValues(getenv func(string) string, inst []server.InstallSetting) []string {
	var out []string
	for _, s := range inst {
		if v := getenv(s.Env); s.Secret && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// remuxReader is the remux file analysis: ffprobe reads the container and the
// streams, and the remux fix's own source rule (fix.RemuxRefusal) answers, so
// the analysis never accepts what the fix refuses. nil without ffprobe, which
// refuses remux analyses with the reason.
func remuxReader(ts *tools.Set) analysis.RemuxReader {
	if ts == nil || ts.FFprobePath == "" {
		return nil
	}
	return func(ctx context.Context, mediaPath string) (string, error) {
		p, err := ts.ProbeFile(ctx, mediaPath)
		if err != nil {
			return "", err
		}
		return fix.RemuxRefusal(p), nil
	}
}

// audioReader is the audio file analysis: ffprobe reads the container and the
// streams, and the added-track fix's own source rule (fix.AudioRefusal)
// answers, so the analysis never accepts what the fix refuses. nil without
// ffprobe, which refuses audio analyses with the reason. It is wired only
// while the added track is on and ffmpeg has the eac3 encoder.
func audioReader(ts *tools.Set) analysis.AudioReader {
	if ts == nil || ts.FFprobePath == "" {
		return nil
	}
	return func(ctx context.Context, mediaPath string) (string, error) {
		p, err := ts.ProbeFile(ctx, mediaPath)
		if err != nil {
			return "", err
		}
		return fix.AudioRefusal(p), nil
	}
}

// subtitleReader is the subtitle file analysis: ffprobe reads the container
// and the streams, and the SRT sidecar fix's own source rule (fix.SRTRefusal)
// answers, so the analysis never accepts what the fix refuses. nil without
// ffprobe, which refuses subtitle analyses with the reason. It is wired only
// while the SRT sidecar is on.
func subtitleReader(ts *tools.Set) analysis.SubtitleReader {
	if ts == nil || ts.FFprobePath == "" {
		return nil
	}
	return func(ctx context.Context, mediaPath string, track *diagnose.SubtitleTrack) (string, error) {
		p, err := ts.ProbeFile(ctx, mediaPath)
		if err != nil {
			return "", err
		}
		return fix.SRTRefusal(p, track), nil
	}
}
