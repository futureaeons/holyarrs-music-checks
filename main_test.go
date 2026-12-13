package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/futureaeons/holyarrs-music-checks/audit"
	"github.com/futureaeons/holyarrs-music-checks/audit/state"
	"github.com/futureaeons/holyarrs-music-checks/gate"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs"
	"github.com/futureaeons/holyarrs-music-checks/holyarrs/holyarrstest"
	"github.com/futureaeons/holyarrs-music-checks/musiccheck"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfigDefaults(t *testing.T) {
	c, err := loadConfig(env(map[string]string{
		"HOLYARRS_PLUGIN_DATA":    "/data",
		"HOLYARRS_PLUGIN_FOLDERS": `{"test_music":"/t","music":"/m"}`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.roots, []root{{"music", "/m"}, {"test_music", "/t"}}) {
		t.Fatalf("roots %v", c.roots)
	}
	if c.level != musiccheck.LevelAll || c.perHour != 30 || c.hours != (audit.Window{Start: 1, End: 7}) || !c.alerts || c.trustTags || len(c.warnings) != 0 {
		t.Fatalf("%+v", c)
	}
	if o := c.engine(nil); o.AcoustID != nil {
		t.Fatal("identity on without a key")
	}
}

func TestConfigSettings(t *testing.T) {
	c, err := loadConfig(env(map[string]string{
		"HOLYARRS_PLUGIN_DATA":                      "/data",
		"HOLYARRS_PLUGIN_FOLDER_MUSIC":              "/m",
		"HOLYARRS_PLUGIN_SETTING_ACOUSTID_APP_KEY":  " app ",
		"HOLYARRS_PLUGIN_SETTING_ACOUSTID_USER_KEY": "user",
		"HOLYARRS_PLUGIN_SETTING_CHECKS":            "Files and track lengths",
		"HOLYARRS_PLUGIN_SETTING_SWEEP_PER_HOUR":    "0",
		"HOLYARRS_PLUGIN_SETTING_SWEEP_HOURS":       "22-06",
		"HOLYARRS_PLUGIN_SETTING_ALERTS":            "false",
		"HOLYARRS_PLUGIN_SETTING_TRUST_TAGS":        "true",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.appKey != "app" || c.level != musiccheck.LevelShape || c.perHour != 0 || c.hours != (audit.Window{Start: 22, End: 6}) || c.alerts || !c.trustTags {
		t.Fatalf("%+v", c)
	}
	if c.engine(nil).AcoustID != nil {
		t.Fatal("AcoustID on below the all level")
	}
	c.level = musiccheck.LevelAll
	if a := c.engine(nil).AcoustID; a == nil || a.AppKey != "app" || a.UserKey != "user" {
		t.Fatalf("%+v", a)
	}
}

func TestConfigBadSettingsFallBack(t *testing.T) {
	c, err := loadConfig(env(map[string]string{
		"HOLYARRS_PLUGIN_DATA":                   "/data",
		"HOLYARRS_PLUGIN_FOLDER_MUSIC":           "/m",
		"HOLYARRS_PLUGIN_SETTING_CHECKS":         "everything",
		"HOLYARRS_PLUGIN_SETTING_SWEEP_PER_HOUR": "lots",
		"HOLYARRS_PLUGIN_SETTING_SWEEP_HOURS":    "night",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.level != musiccheck.LevelAll || c.perHour != 30 || c.hours != (audit.Window{Start: 1, End: 7}) || len(c.warnings) != 3 {
		t.Fatalf("%+v", c)
	}
}

func TestConfigNeedsDataAndAFolder(t *testing.T) {
	if _, err := loadConfig(env(map[string]string{"HOLYARRS_PLUGIN_FOLDER_MUSIC": "/m"})); err == nil {
		t.Fatal("no data folder accepted")
	}
	if _, err := loadConfig(env(map[string]string{"HOLYARRS_PLUGIN_DATA": "/d"})); err == nil {
		t.Fatal("no music folder accepted")
	}
}

func TestStartLineHasNoKeys(t *testing.T) {
	const app, user = "APP-0123456789abcdef", "USER-fedcba9876543210"
	c, err := loadConfig(env(map[string]string{
		"HOLYARRS_PLUGIN_DATA": "/d", "HOLYARRS_PLUGIN_FOLDER_MUSIC": "/m",
		"HOLYARRS_PLUGIN_SETTING_ACOUSTID_APP_KEY": app, "HOLYARRS_PLUGIN_SETTING_ACOUSTID_USER_KEY": user,
		"HOLYARRS_PLUGIN_SETTING_CHECKS": "nonsense " + app,
	}))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	c.startLine(slog.New(slog.NewTextHandler(&b, nil)))
	out := b.String()
	if !strings.Contains(out, "app key 20 characters, user key 21 characters") {
		t.Fatalf("%s", out)
	}
	// Even a key pasted into the wrong field (checks) never shows.
	if strings.Contains(out, user) || strings.Contains(out, app) || !strings.Contains(out, "checks is not one of its choices") {
		t.Fatalf("key in the start line:\n%s", out)
	}
}

// The manifest and the code must agree on every setting key and choice.
func TestManifestMatchesTheCode(t *testing.T) {
	b, err := os.ReadFile("holyarrs-plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Version  string `json:"version"`
		Settings []struct {
			Key     string   `json:"key"`
			Type    string   `json:"type"`
			Default string   `json:"default"`
			Options []string `json:"options"`
		} `json:"settings"`
		Access struct {
			Folders []struct {
				Name string `json:"name"`
			} `json:"folders"`
			Actions []string `json:"actions"`
			Events  []string `json:"events"`
			Hosts   []string `json:"hosts"`
		} `json:"access"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != version {
		t.Fatalf("manifest version %s, code %s", m.Version, version)
	}
	var keys []string
	for _, s := range m.Settings {
		keys = append(keys, s.Key)
		if s.Key == setGate {
			var opts []string
			for k := range gateModes {
				opts = append(opts, k)
			}
			slices.Sort(opts)
			got := slices.Clone(s.Options)
			slices.Sort(got)
			if !slices.Equal(opts, got) || gateModes[s.Default] != gate.ModeAct {
				t.Fatalf("import_check options %v, code %v", s.Options, opts)
			}
		}
		if s.Key == setChecks {
			var opts []string
			for k := range checksLevel {
				opts = append(opts, k)
			}
			slices.Sort(opts)
			got := slices.Clone(s.Options)
			slices.Sort(got)
			if !slices.Equal(opts, got) || checksLevel[s.Default] != musiccheck.LevelAll {
				t.Fatalf("checks options %v, code %v", s.Options, opts)
			}
		}
	}
	slices.Sort(keys)
	want := []string{setAlerts, setAppKey, setUserKey, setChecks, setHours, setPerHour, setTrustTags, setGate, setMBURL}
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Fatalf("manifest keys %v, code %v", keys, want)
	}
	var dl []string
	for _, f := range m.Access.Folders {
		if strings.Contains(f.Name, "downloads") {
			dl = append(dl, f.Name)
		}
	}
	if len(dl) != len(downloadFolders) {
		t.Fatalf("download folders in the manifest %v, code %v", dl, downloadFolders)
	}
	for _, n := range dl {
		if !downloadFolders[n] {
			t.Fatalf("manifest folder %s is not a download folder in the code", n)
		}
	}
	if !slices.Contains(m.Access.Actions, "sources.import-check") || !slices.Contains(m.Access.Actions, "downloads.read") {
		t.Fatalf("actions %v lack the import check or downloads.read", m.Access.Actions)
	}
	if !slices.Equal(m.Access.Events, []string{"library.import", "library.upgraded", "library.adopted"}) {
		t.Fatalf("events %v", m.Access.Events)
	}
}

// The real run() end to end: folders and settings from the environment, the
// fake HolyArrs, golden files on disk, recorded events on stdin. It checks
// both albums, sends the daily summary with the fail, puts up the widget and
// page, stops cleanly on cancel, and a second start resumes from the saved
// state without checking or messaging again.
func TestRunEndToEnd(t *testing.T) {
	music := t.TempDir()
	copyGolden := func(src, dst string) {
		b, err := os.ReadFile(filepath.Join("testdata", "golden", src))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(music, dst)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyGolden("clean.flac", "Lab Lanterns/2025 - Small Hours/01 - Morning Bell.flac")
	copyGolden("clean.flac", "Lab Lanterns/2025 - Small Hours/02 - Copper Wire.flac")
	copyGolden("clean.flac", "Lab Lanterns/2025 - Small Hours/03 - Small Hours.flac")
	copyGolden("clean.flac", "Lab Lanterns/2021 - First Light/01 - Dawn.flac")
	copyGolden("trunc50.flac", "Lab Lanterns/2021 - First Light/02 - Noon.flac")

	f := holyarrstest.New(t, filepath.Join("holyarrs", "testdata", "api"))
	data := t.TempDir()
	e := map[string]string{
		"HOLYARRS_PLUGIN_DATA":                   data,
		"HOLYARRS_PLUGIN_TARGET":                 f.URL,
		"HOLYARRS_PLUGIN_TOKEN":                  holyarrstest.Token,
		"HOLYARRS_PLUGIN_FOLDERS":                `{"music":"` + music + `"}`,
		"HOLYARRS_PLUGIN_SETTING_SWEEP_PER_HOUR": "0",
		"HOLYARRS_PLUGIN_SETTING_CHECKS":         "Files only", // golden clips are 8 s; shape has its own tests
	}
	events, err := os.ReadFile(filepath.Join("holyarrs", "testdata", "events", "adopted.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	var lmu sync.Mutex
	log := slog.New(slog.NewTextHandler(lockedWriter{&lmu, &logs}, nil))

	start := func(stdin []byte) (context.CancelFunc, chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- run(ctx, log, env(e), bytes.NewReader(stdin)) }()
		return cancel, done
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				lmu.Lock()
				defer lmu.Unlock()
				t.Fatalf("waited for %s; log:\n%s", what, logs.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	readState := func() state.Data {
		var d state.Data
		b, err := os.ReadFile(filepath.Join(data, state.FileName))
		if err == nil {
			_ = json.Unmarshal(b, &d)
		}
		return d
	}
	const notify = "POST /api/v1/plugin-hooks/notify"
	testSettle, testBatch = 20*time.Millisecond, time.Hour
	defer func() { testSettle, testBatch = 0, 0 }()
	// Recording on: every stdin line lands in events.jsonl unchanged.
	if err := os.WriteFile(filepath.Join(data, recordMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cancel, done := start(events)
	wait("two verdicts", func() bool { return len(readState().Albums) == 2 })
	wait("the widget", func() bool { return f.Calls("PUT /api/v1/plugin-hooks/home-widget") > 0 })
	d := readState()
	// An adopt's fail is not messaged on its own (0.12.0): with the sweep
	// off, the daily summary goes out at once and carries it.
	if d.Albums[9001].Result != "pass" || d.Albums[9002].Result != "fail" || d.Albums[9002].Tell {
		t.Fatalf("%+v", d.Albums)
	}
	if !strings.Contains(d.Albums[9002].Why, "02 - Noon.flac") {
		t.Fatalf("why %q", d.Albums[9002].Why)
	}
	if f.Calls("PUT /api/v1/plugin-hooks/pages") != 1 {
		t.Fatal("page not added")
	}
	wait("the summary", func() bool { return f.Calls(notify) == 1 && !readState().Summary.IsZero() })
	var msg map[string]string
	_ = json.Unmarshal(f.Body(notify), &msg)
	if msg["subject"] != "Daily checks: 2 albums checked, 1 failed" || !strings.Contains(msg["text"], "Noon.flac") {
		t.Fatalf("%v", msg)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("stop: %v", err)
	}
	if rec, err := os.ReadFile(filepath.Join(data, recordFile)); err != nil || !bytes.Equal(rec, events) {
		t.Fatalf("recorded %q, sent %q (%v)", rec, events, err)
	}
	_ = os.Remove(filepath.Join(data, recordMarker)) // the second start records nothing
	if readState().Stage == "running" {
		t.Fatal("clean stop not recorded")
	}

	// Second start, same events again (HolyArrs replays from its cursor):
	// nothing is checked or messaged twice.
	before := readState().Albums
	testBatch = time.Millisecond
	cancel, done = start(events)
	wait("the widget again", func() bool { return f.Calls("PUT /api/v1/plugin-hooks/home-widget") > 1 })
	time.Sleep(300 * time.Millisecond)
	after := readState()
	for id, a := range after.Albums {
		if a.Checks != before[id].Checks {
			t.Fatalf("album %d checked again: %d -> %d", id, before[id].Checks, a.Checks)
		}
	}
	if rec, _ := os.ReadFile(filepath.Join(data, recordFile)); !bytes.Equal(rec, events) {
		t.Fatal("recorded with the marker gone")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.Calls(notify) != 1 {
		t.Fatalf("sent %d", f.Calls(notify))
	}
	lmu.Lock()
	defer lmu.Unlock()
	out := logs.String()
	if strings.Contains(out, holyarrstest.Token) || !strings.Contains(out, "music-checks starting") || !strings.Contains(out, "stopped cleanly") {
		t.Fatalf("log:\n%s", out)
	}
}

func TestRunWithoutTarget(t *testing.T) {
	err := run(context.Background(), slog.New(slog.DiscardHandler), env(map[string]string{
		"HOLYARRS_PLUGIN_DATA": t.TempDir(), "HOLYARRS_PLUGIN_FOLDER_MUSIC": "/m"}), strings.NewReader(""))
	if !errors.Is(err, holyarrs.ErrNoTarget) {
		t.Fatal(err)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestConfigMusicBrainzServer(t *testing.T) {
	base := map[string]string{"HOLYARRS_PLUGIN_DATA": "/d", "HOLYARRS_PLUGIN_FOLDER_MUSIC": "/m"}
	with := func(v string) config {
		m := map[string]string{}
		for k, x := range base {
			m[k] = x
		}
		m["HOLYARRS_PLUGIN_SETTING_MUSICBRAINZ_URL"] = v
		c, err := loadConfig(env(m))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := with(""); c.mbURL != "" || len(c.warnings) != 0 {
		t.Fatalf("default is the official server: %+v", c)
	}
	for in, want := range map[string]string{
		"mb.example.lan":               "https://mb.example.lan/ws/2",
		" https://mb.example.lan/ ":    "https://mb.example.lan/ws/2",
		"http://mb.lan:5000":           "http://mb.lan:5000/ws/2",
		"https://mb.example.lan/ws/2/": "https://mb.example.lan/ws/2",
		"https://proxy.lan/mb/ws/2":    "https://proxy.lan/mb/ws/2",
	} {
		if c := with(in); c.mbURL != want || len(c.warnings) != 0 {
			t.Errorf("%q -> %q (%v), want %q", in, c.mbURL, c.warnings, want)
		}
	}
	for _, bad := range []string{"203.0.113.4:5011", "http://[::1]:5000", "ftp://x.lan", "https://u:pw@mb.lan", "https://mb.lan/?k=SECRETKEY", "https://"} {
		c := with(bad)
		if c.mbURL != "" || len(c.warnings) != 1 || !strings.Contains(c.warnings[0], "musicbrainz.org") {
			t.Errorf("%q accepted or no warning: %+v", bad, c)
		}
		if strings.Contains(c.warnings[0], "SECRETKEY") || strings.Contains(c.warnings[0], "pw@") {
			t.Errorf("warning repeats the value: %q", c.warnings[0])
		}
	}
	var b bytes.Buffer
	with("mb.example.lan").startLine(slog.New(slog.NewTextHandler(&b, nil)))
	if !strings.Contains(b.String(), "musicbrainz=mb.example.lan") {
		t.Fatalf("start line: %s", b.String())
	}
}
