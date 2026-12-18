package main

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testSettingsEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldCfg, oldPath, oldLog := *conf(), settingsPath, logFilePath
	oldDef, oldOver := settingsDefaults, settingsOver
	t.Cleanup(func() {
		setConf(oldCfg)
		settingsPath, logFilePath, settingsDefaults, settingsOver = oldPath, oldLog, oldDef, oldOver
	})
	logFilePath = filepath.Join(dir, "controllarr.log")
	settingsDefaults, settingsOver = map[string]string{}, map[string]string{}
	setConf(Config{
		DefaultIndexerNames: []string{"a", "b"}, EnableDuration: 300 * time.Second,
		PlexURL: "http://plex", PlexToken: "x", PlexStopTimes: []timeOfDay{{23, 0}}, PlexStopUsers: []string{"kid"},
		PlexStopMsg: "bye", CleanupInterval: 6 * time.Hour,
		CleanupRules: cleanupRuleSettings{MovieAgeDays: 30, MovieDelay: 30, WatchedDays: 15, UnwatchedDays: 20, SeasonDelay: 15},
	})
	return dir
}

func TestSettingsSaveAndReload(t *testing.T) {
	dir := testSettingsEnv(t)
	setupSettings()

	form := url.Values{"PLEX_STOP_TIMES": {"23:30, 1:05"}, "PROWLARR_ENABLE_DURATION_MINUTES": {"5"}, "LOG_LEVEL": {"false", "true"}}
	errs, changed := saveSettings(func(k string) (string, bool) {
		v, ok := form[k]
		if !ok {
			return "", false
		}
		return v[len(v)-1], true
	})
	if len(errs) > 0 || len(changed) != 2 {
		t.Fatalf("errs %v changed %v", errs, changed)
	}
	if got := fmtTimes(conf().PlexStopTimes); got != "23:30, 01:05" || !conf().Debug {
		t.Fatalf("not applied: %s debug=%v", got, conf().Debug)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	var saved map[string]string
	json.Unmarshal(raw, &saved)
	if len(saved) != 2 || saved["PLEX_STOP_TIMES"] != "23:30, 01:05" || saved["LOG_LEVEL"] != "true" {
		t.Fatalf("file: %s", raw)
	}

	// a bad value: nothing changes
	errs, _ = saveSettings(func(k string) (string, bool) {
		if k == "PLEX_STOP_TIMES" {
			return "25:00", true
		}
		if k == "LOG_LEVEL" {
			return "false", true
		}
		return "", false
	})
	if errs["PLEX_STOP_TIMES"] == "" || !conf().Debug {
		t.Fatalf("bad value went through: %v debug=%v", errs, conf().Debug)
	}

	// back to the env value: dropped from the file
	saveSettings(func(k string) (string, bool) {
		if k == "LOG_LEVEL" {
			return "false", true
		}
		return "", false
	})
	raw, _ = os.ReadFile(filepath.Join(dir, "settings.json"))
	saved = nil
	json.Unmarshal(raw, &saved)
	if _, ok := saved["LOG_LEVEL"]; ok || len(saved) != 1 {
		t.Fatalf("env value kept in the file: %s", raw)
	}

	// a restart: env config again, file applied over it
	c := *conf()
	c.PlexStopTimes = []timeOfDay{{23, 0}}
	setConf(c)
	settingsDefaults, settingsOver = map[string]string{}, map[string]string{}
	setupSettings()
	if got := fmtTimes(conf().PlexStopTimes); got != "23:30, 01:05" {
		t.Fatalf("not reloaded: %s", got)
	}
	// compose changed to the saved value: no longer an override, so it
	// leaves the file at start
	c = *conf()
	c.PlexStopTimes = []timeOfDay{{23, 30}, {1, 5}}
	setConf(c)
	settingsDefaults, settingsOver = map[string]string{}, map[string]string{}
	setupSettings()
	raw, _ = os.ReadFile(filepath.Join(dir, "settings.json"))
	saved = nil
	json.Unmarshal(raw, &saved)
	if len(saved) != 0 || len(settingsOver) != 0 {
		t.Fatalf("value the env now matches kept: file %s, over %v", raw, settingsOver)
	}
}

func TestSettingsPageRenders(t *testing.T) {
	testSettingsEnv(t)
	setupSettings()
	rec := httptest.NewRecorder()
	handleSettings(rec, httptest.NewRequest("GET", "/settings", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "</html>") || !strings.Contains(body, `id="PLEX_STOP_TIMES"`) {
		t.Fatalf("status %d\n%s", rec.Code, body)
	}
	if strings.Contains(body, "QBIT_INTERVAL_HOURS") {
		t.Fatal("qBittorrent settings shown without QBIT_URL")
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/settings", strings.NewReader("PLEX_STOP_TIMES=25:00"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handleSettings(rec, req)
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "isn&#39;t a time") {
		t.Fatalf("bad time: status %d", rec.Code)
	}
}

func TestCleanupPagesRender(t *testing.T) {
	testSettingsEnv(t)
	now := time.Now()
	oldOn, oldCols, oldLast, oldState := cleanupOn, cleanupCols, cleanupLast, cleanupState
	t.Cleanup(func() { cleanupOn, cleanupCols, cleanupLast, cleanupState = oldOn, oldCols, oldLast, oldState })
	cleanupOn = true
	cleanupCols = testCols()
	movie := &cleanupItem{Key: "1", Kind: "movie", Title: "Dune", Year: 2021, Size: 5 << 30, Facts: itemFacts{AddDate: now.Add(-40 * 24 * time.Hour)}}
	season := &cleanupItem{Key: "3", Kind: "season", Title: "The Wire", ShowKey: "2", Season: 1,
		Facts: itemFacts{Episodes: 10, SonarrSeries: true, SonarrStatus: "ended", SonarrSeasonListed: true}}
	run := &cleanupRun{At: now, Snap: &cleanupSnapshot{Movies: []*cleanupItem{movie}, Seasons: []*cleanupItem{season}},
		Evals: map[string]map[string]evalResult{}}
	for _, c := range cleanupCols {
		run.Evals[c.ID] = map[string]evalResult{}
		for _, it := range run.Snap.items(c) {
			run.Evals[c.ID][it.Key] = evalCollection(c, &it.Facts, now)
		}
	}
	cleanupLast = run
	cleanupState = cleanupStateFile{Collections: map[string]map[string]*cleanupEntry{
		"movies": {"1": {Added: now, Title: "Dune (2021)"}}, "ended": {}, "continuing": {}}, Excluded: map[string]*cleanupExclusion{}}

	for _, q := range []string{"", "?c=movies", "?c=ended", "?c=kept", "?c=test", "?c=test&key=1", "?c=test&key=2&q=wire", "?c=test&key=99"} {
		rec := httptest.NewRecorder()
		handleCleanup(rec, httptest.NewRequest("GET", "/cleanup"+q, nil))
		body := rec.Body.String()
		if rec.Code != 200 || !strings.HasSuffix(strings.TrimSpace(body), "</html>") {
			t.Fatalf("%s: status %d, cut short", q, rec.Code)
		}
		switch q {
		case "?c=test&key=1":
			if !strings.Contains(body, "In Movies · leaves") || !strings.Contains(body, `tcard hit`) {
				t.Fatalf("movie test result missing:\n%s", body)
			}
		case "?c=test&key=2&q=wire":
			if !strings.Contains(body, "Season 1") || !strings.Contains(body, "Qualifies for Ended shows · joins on the next run") {
				t.Fatalf("show test result missing:\n%s", body)
			}
		case "":
			if strings.Contains(body, "Shadow mode") || strings.Contains(body, "Kept: 0") || strings.Contains(body, "<span>Open</span>") {
				t.Fatal("overview still shows shadow mode / Kept: 0 / Open")
			}
		}
	}
}

func TestLogLevelDriftUsesEnvSpelling(t *testing.T) {
	for _, s := range settingsList {
		if s.Key != "LOG_LEVEL" {
			continue
		}
		if got := s.envValue("true"); got != "debug" {
			t.Errorf("on: got LOG_LEVEL=%s, want debug", got)
		}
		if got := s.envValue("false"); got != "info" {
			t.Errorf("off: got LOG_LEVEL=%s, want info", got)
		}
		return
	}
	t.Fatal("no LOG_LEVEL setting")
}

func TestComposeEnvLine(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"CLEANUP_DELETE", "true"}:        "CLEANUP_DELETE: true",
		{"QBIT_MAX_RATIO", "-1"}:          "QBIT_MAX_RATIO: -1",
		{"PLEX_STOP_TIMES", "23:00"}:      `PLEX_STOP_TIMES: "23:00"`,
		{"PLEX_STOP_USERS", "a, b"}:       `PLEX_STOP_USERS: "a, b"`,
		{"CLEANUP_SHARED_USER", ""}:       `CLEANUP_SHARED_USER: ""`,
		{"PLEX_STOP_MESSAGE", `Say "hi"`}: `PLEX_STOP_MESSAGE: "Say \"hi\""`,
	} {
		if got := composeEnvLine(in[0], in[1]); got != want {
			t.Errorf("%v: got %s, want %s", in, got, want)
		}
	}
}
