// Music Checks: a HolyArrs plugin that checks music after it is imported
// (step 1, v1.0: the checks only read; the findings page's buttons act in
// HolyArrs only when the owner presses one).
//
// Each album HolyArrs imports, upgrades or finds in a Library folder is
// checked once its files settle: every file decodes end to end, the track
// count and lengths match the pressing HolyArrs picked, and, with AcoustID
// keys, the audio matches the expected recordings. A slow sweep checks the
// rest of the library at night. Findings go out through HolyArrs' own
// channels only: Plugin messages, the Home widget and a findings page.
//
// HolyArrs stops a plugin with a SIGKILL of its process group, so all
// state is saved crash-safe in the data folder after every change and a
// killed check is resumed on the next start.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit"
	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/gate"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
	"github.com/futureaeons/holyarrs-music-checks/report"
	"github.com/futureaeons/holyarrs-music-checks/sched"
)

// version is the plugin's version; holyarrs-plugin.json says the same.
const version = "0.18.2"

const userAgent = "holyarrs-music-checks/" + version + " ( https://github.com/futureaeons/holyarrs-music-checks )"

// Setting keys, as in holyarrs-plugin.json.
const (
	setAppKey    = "acoustid_app_key"
	setUserKey   = "acoustid_user_key"
	setChecks    = "checks"
	setPerHour   = "sweep_per_hour"
	setHours     = "sweep_hours"
	setAlerts    = "alerts"
	setTrustTags = "trust_tags"
	setGate      = "import_check"
	setMBURL     = "musicbrainz_url"
)

// gateModes maps the "import_check" select to the gate's modes.
var gateModes = map[string]gate.Mode{
	"Check and act":             gate.ModeAct,
	"Check only, always import": gate.ModeCheckOnly,
	"Off":                       gate.ModeOff,
}

// downloadFolders are the folder grants that hold downloads (the import
// check reads them), not music Library folders.
var downloadFolders = map[string]bool{"downloads": true, "more_downloads": true, "other_downloads": true}

// checksLevel maps the "checks" select to the engine's levels.
var checksLevel = map[string]musiccheck.Level{
	"Files only":                  musiccheck.LevelIntegrity,
	"Files and track lengths":     musiccheck.LevelShape,
	"Files, lengths and AcoustID": musiccheck.LevelAll,
}

// Test hooks: zero in the plugin (the audit and report defaults apply).
var testSettle, testBatch time.Duration

// config is everything read from the environment at start.
type config struct {
	data      string
	roots     []root
	level     musiccheck.Level
	appKey    string
	userKey   string
	trustTags bool
	mbURL     string // "" = musicbrainz.org; else a normalized base URL (mirror or caching proxy)
	perHour   int
	hours     audit.Window
	alerts    bool
	gate      gate.Mode
	downloads []root   // granted download folders (import check)
	warnings  []string // settings that were not understood (defaults used)
}

type root struct{ name, path string }

// loadConfig reads HOLYARRS_PLUGIN_DATA, the folder grants and the settings.
// A setting it can't read falls back to its default with a warning, so a
// typo never stops the plugin. Warnings never repeat the value: a key
// pasted into the wrong field must not reach the log.
func loadConfig(getenv func(string) string) (config, error) {
	c := config{data: getenv("HOLYARRS_PLUGIN_DATA"), level: musiccheck.LevelAll, perHour: audit.DefaultSweepPerHour,
		hours: audit.Window{Start: 1, End: 7}, alerts: true, gate: gate.ModeAct}
	if c.data == "" {
		return c, errors.New("HOLYARRS_PLUGIN_DATA is not set: run the plugin from HolyArrs")
	}
	set := func(k string) string {
		return strings.TrimSpace(getenv("HOLYARRS_PLUGIN_SETTING_" + strings.ToUpper(k)))
	}

	if raw := getenv("HOLYARRS_PLUGIN_FOLDERS"); raw != "" {
		var m map[string]string
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return c, fmt.Errorf("HOLYARRS_PLUGIN_FOLDERS: %w", err)
		}
		for name, p := range m {
			switch {
			case p == "":
			case downloadFolders[name]:
				c.downloads = append(c.downloads, root{name, p})
			default:
				c.roots = append(c.roots, root{name, p})
			}
		}
		sort.Slice(c.downloads, func(i, j int) bool { return c.downloads[i].name < c.downloads[j].name })
	} else if p := getenv("HOLYARRS_PLUGIN_FOLDER_MUSIC"); p != "" {
		c.roots = append(c.roots, root{"music", p})
	}
	// "music" first, then the others by name: Locate keeps the root where
	// most tracks are found, and a tie goes to the earlier one.
	sort.Slice(c.roots, func(i, j int) bool {
		if (c.roots[i].name == "music") != (c.roots[j].name == "music") {
			return c.roots[i].name == "music"
		}
		return c.roots[i].name < c.roots[j].name
	})
	if len(c.roots) == 0 {
		return c, errors.New("no music folder granted: pick your music Library folder on the plugin's page")
	}

	c.appKey, c.userKey = set(setAppKey), set(setUserKey)
	if v := set(setChecks); v != "" {
		if l, ok := checksLevel[v]; ok {
			c.level = l
		} else {
			c.warnings = append(c.warnings, "checks is not one of its choices; checking everything")
		}
	}
	if v := set(setPerHour); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 {
			c.warnings = append(c.warnings, fmt.Sprintf("sweep_per_hour is not a number of 0 or more; using %d", c.perHour))
		} else {
			c.perHour = min(int(f), 3600)
		}
	}
	if v := set(setHours); v != "" {
		w, err := audit.ParseWindow(v)
		if err != nil {
			c.warnings = append(c.warnings, fmt.Sprintf("sweep_hours is not start-end hours like 01-07; using %v", c.hours))
		} else {
			c.hours = w
		}
	}
	if v := set(setGate); v != "" {
		if m, ok := gateModes[v]; ok {
			c.gate = m
		} else {
			c.warnings = append(c.warnings, "import_check is not one of its choices; checking and acting")
		}
	}
	if v := set(setMBURL); v != "" {
		if u, err := musiccheck.NormalizeMBURL(v); err != nil {
			c.warnings = append(c.warnings, "musicbrainz_url is not usable ("+err.Error()+"); using musicbrainz.org")
		} else {
			c.mbURL = u
		}
	}
	c.alerts = boolSetting(set(setAlerts), true)
	c.trustTags = boolSetting(set(setTrustTags), false)
	return c, nil
}

func boolSetting(v string, def bool) bool {
	switch strings.ToLower(v) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	}
	return def
}

// startLine is the first log line: what the plugin will do. It names key
// lengths only, never the keys.
func (c config) startLine(log *slog.Logger) {
	names := make([]string, len(c.roots))
	for i, r := range c.roots {
		names[i] = r.name + "=" + r.path
	}
	identity := "off (no AcoustID application key)"
	switch {
	case c.level != musiccheck.LevelAll:
		identity = "off (checks setting)"
	case c.appKey != "":
		identity = fmt.Sprintf("on (app key %d characters, user key %d characters)", len(c.appKey), len(c.userKey))
	}
	sweep := "off"
	if c.perHour > 0 {
		sweep = fmt.Sprintf("%d albums an hour, %v", c.perHour, c.hours)
	}
	imports := "off"
	switch {
	case c.gate == gate.ModeOff:
	case len(c.downloads) == 0:
		imports = "on, but no download folder is granted: every import goes through unchecked"
	default:
		dl := make([]string, len(c.downloads))
		for i, r := range c.downloads {
			dl[i] = r.name + "=" + r.path
		}
		imports = "check and act"
		if c.gate == gate.ModeCheckOnly {
			imports = "check only, always import"
		}
		imports += " (" + strings.Join(dl, ", ") + ")"
	}
	log.Info("music-checks starting", "version", version, "folders", strings.Join(names, ", "), "checks", string(c.level),
		"identity", identity, "sweep", sweep, "messages", c.alerts, "imports", imports, "musicbrainz", musiccheck.MBHostLabel(c.mbURL))
	for _, w := range c.warnings {
		log.Warn("setting not understood", "what", w)
	}
}

// engine builds the engine options; AcoustID only with an application key
// and the "all" level.
func (c config) engine(cache *musiccheck.Cache) musiccheck.Options {
	o := musiccheck.Options{Level: c.level}
	o.Identity.TrustTags = c.trustTags
	if c.level == musiccheck.LevelAll && c.appKey != "" {
		o.AcoustID = &musiccheck.AcoustID{AppKey: c.appKey, UserKey: c.userKey, UserAgent: userAgent, Cache: cache}
	}
	return o
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	// HolyArrs stops plugins with SIGKILL; a SIGTERM (or Ctrl+C when run by
	// hand) is a clean stop: finish nothing new, save, exit.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log, os.Getenv, os.Stdin); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, getenv func(string) string, stdin io.Reader) error {
	cfg, err := loadConfig(getenv)
	if err != nil {
		return err
	}
	cfg.startLine(log)

	t, k := getenv("HOLYARRS_PLUGIN_TARGET"), getenv("HOLYARRS_PLUGIN_TOKEN")
	if t == "" || k == "" {
		return holyarrs.ErrNoTarget
	}
	c := holyarrs.New(t, k)
	st, err := state.Open(cfg.data, time.Now())
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	defer st.Close()
	switch {
	case st.GaveUp != nil:
		log.Warn("a check kept being stopped part way; gave up on it", "album_id", st.GaveUp.AlbumID, "artist_id", st.GaveUp.ArtistID)
	case st.Requeued != nil:
		log.Info("the last run was stopped during a check; it goes first", "album_id", st.Requeued.AlbumID, "artist_id", st.Requeued.ArtistID)
	}
	cache, err := musiccheck.OpenCache(filepath.Join(cfg.data, "cache"), 0)
	if err != nil {
		return fmt.Errorf("cache: %w", err)
	}

	roots := make([]audit.Root, len(cfg.roots))
	for i, r := range cfg.roots {
		roots[i] = audit.Root{Name: r.name, FS: os.DirFS(r.path)}
	}
	dlRoots := make([]gate.Root, len(cfg.downloads))
	for i, r := range cfg.downloads {
		dlRoots[i] = gate.Root{Name: r.name, FS: os.DirFS(r.path)}
	}
	// One engine: an import check (HolyArrs waits 10 minutes for it) stops
	// a library check, which runs again afterwards.
	engine := &sched.Lock{}
	// The page's Re-check calls into the auditor, and the auditor tells
	// the reporter about each verdict: build both, then link them.
	var a *audit.Auditor
	rep := report.New(report.Config{Store: st, Client: c, Alerts: cfg.alerts, Widget: true, Page: true,
		SweepOn: cfg.perHour > 0, InSweepWindow: cfg.hours.Contains, Batch: testBatch, Log: log.With("part", "report"),
		Recheck: func(id int64, afterRescan bool) (bool, error) {
			if afterRescan {
				return a.RecheckAfterRescan(id)
			}
			return a.Recheck(id)
		}})
	// Library checks also compare recording tags (0.18.0); MusicBrainz says
	// whether a different id was merged. The import check doesn't.
	auditOpts := cfg.engine(cache)
	auditOpts.RecordingTags = true
	auditOpts.MusicBrainz = &musiccheck.MusicBrainz{BaseURL: cfg.mbURL, UserAgent: userAgent, Cache: cache}
	a = audit.New(st, c, audit.Config{Settle: testSettle, SweepPerHour: cfg.perHour, SweepHours: cfg.hours, Roots: roots,
		Options: auditOpts, Engine: engine, OnVerdict: func(audit.Finding) { rep.Changed() },
		TagPass: true, OnTags: func(int64) { rep.Changed() },
		Record: newRecorder(cfg.data, log).record, Log: log.With("part", "audit")})
	g := gate.New(st, c, gate.Config{Mode: cfg.gate, Roots: dlRoots, Options: cfg.engine(cache), Engine: engine, Lookup: true,
		OnAnswer: func(state.GateRecord) { rep.Changed() }, Log: log.With("part", "gate")})

	go func() {
		if err := a.Intake(stdin); err != nil {
			log.Error("events: reading stdin failed", "err", err)
		}
		// EOF is a hint that a stop is coming, not a promise of time: the
		// worker carries on and every step is already saved.
	}()
	go func() { _ = rep.Run(ctx) }()
	go func() {
		if err := g.Run(ctx); err != nil && !errors.Is(err, holyarrs.ErrRevoked) {
			log.Error("import checks stopped", "err", err)
		}
	}()
	if _, err := a.RecheckOutdated(); err != nil {
		log.Warn("could not queue re-checks of outdated fails", "err", err)
	}
	err = a.Run(ctx)
	if errors.Is(err, holyarrs.ErrRevoked) {
		return errors.New("HolyArrs no longer accepts this plugin's token; it gives a new one when it starts the plugin again")
	}
	if err != nil {
		return err
	}
	log.Info("stopped cleanly")
	return nil
}
