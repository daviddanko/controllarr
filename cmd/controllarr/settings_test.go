package main

import (
	"encoding/json"
	"net/http"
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
	oldCfg, oldPath, oldLog, oldDef := *conf(), settingsPath, logFilePath, settingsDefaults
	t.Cleanup(func() {
		setConf(oldCfg)
		settingsPath, logFilePath, settingsDefaults = oldPath, oldLog, oldDef
	})
	logFilePath = filepath.Join(dir, "controllarr.log")
	settingsPath = filepath.Join(dir, "settings.json")
	settingsDefaults = map[string]string{}
	var c Config
	defaultSettingsFile().apply(&c)
	c.DefaultIndexerNames, c.EnableDuration = []string{"a", "b"}, 300*time.Second
	c.PlexURL, c.PlexToken, c.PlexStopTimes, c.PlexStopUsers, c.PlexStopMsg = "http://plex", "x", []timeOfDay{{23, 0}}, []string{"kid"}, "bye"
	c.Links.Plex = "http://plex"
	setConf(c)
	startLinks = c.Links
	return dir
}

func readSaved(t *testing.T, dir string) settingsFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f settingsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	return f
}

func TestSettingsFileFirstStartAndReload(t *testing.T) {
	dir := testSettingsEnv(t)
	t.Setenv("PLEX_TOKEN", "")

	// first start: no file, so one is written with the defaults
	c := loadConfig()
	f := readSaved(t, dir)
	if f.Cleanup.Time != "01:00" || !f.Cleanup.Delete || f.Qbit.Short.Ratio != 1 || f.Plex.URL != "" || len(f.Plex.StopUsers) != 0 {
		t.Fatalf("defaults not written: %+v", f)
	}
	if c.PlexURL != "" || c.ProwlarrURL != "" || fmtTimes(c.PlexStopTimes) != "00:00, 01:00" {
		t.Fatalf("defaults not applied: %+v", c)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	for _, want := range []string{`"sonarr": {`, `"url": ""`, `"indexers_always_on": []`, `"stop_users": []`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("placeholder %s missing:\n%s", want, raw)
		}
	}

	// a hand-edited file that leaves things out: the rest keeps its default,
	// and the file is written back in full
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"radarr": {"url": "http://radarr:7878/"}, "cleanup": {"season_age_days": 20}}`), 0644)
	t.Setenv("RADARR_API_KEY", "k")
	c = loadConfig()
	if c.RadarrURL != "http://radarr:7878" || c.RadarrPublicURL != c.RadarrURL || c.CleanupRules.SeasonAgeDays != 20 || c.CleanupRules.MovieAgeDays != 30 || c.RadarrAPIKey != "k" {
		t.Fatalf("file not applied over the defaults: %+v", c)
	}
	if f = readSaved(t, dir); f.Cleanup.MovieAgeDays != 30 || f.Radarr.URL != "http://radarr:7878" || f.Qbit.Long.Tag != "long" {
		t.Fatalf("file not filled in: %+v", f)
	}

	// an unknown key: reported, the rest counts, the file stays as it is
	odd := []byte(`{"cleanup": {"season_age_days": 9, "unwatched_days": 3}}`)
	os.WriteFile(filepath.Join(dir, "settings.json"), odd, 0644)
	if c = loadConfig(); c.CleanupRules.SeasonAgeDays != 9 {
		t.Fatalf("known value lost next to an unknown one: %+v", c.CleanupRules)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "settings.json")); string(raw) != string(odd) {
		t.Fatalf("file with an unknown key rewritten:\n%s", raw)
	}

	// a retired key (from an older version): not reported, and tidied away
	settingsProblems = nil
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"cleanup": {"season_age_days": 8, "maintainerr_url": ""}}`), 0644)
	if c = loadConfig(); c.CleanupRules.SeasonAgeDays != 8 || len(settingsProblems) > 0 {
		t.Fatalf("retired key: age %d, problems %v", c.CleanupRules.SeasonAgeDays, settingsProblems)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "settings.json")); strings.Contains(string(raw), "maintainerr") {
		t.Fatalf("retired key left in the file:\n%s", raw)
	}

	// a bad value is an error naming it
	bad := defaultSettingsFile()
	bad.Plex.StopTimes = []string{"25:00"}
	bad.Qbit.Long.Ratio = 0
	var cc Config
	if err := bad.apply(&cc); err == nil || !strings.Contains(err.Error(), "plex.stop_times") || !strings.Contains(err.Error(), "qbittorrent.long.ratio") {
		t.Fatalf("bad values: %v", err)
	}
}

func TestSettingsProblemsDontStopTheStart(t *testing.T) {
	dir := testSettingsEnv(t)
	t.Cleanup(func() { settingsProblems = nil })
	t.Setenv("PLEX_TOKEN", "")
	t.Setenv("PROWLARR_API_KEY", "k")
	file := []byte(`{"plex": {"url": "http://plex:32400"}, "prowlarr": {"url": "http://prowlarr:9696"}, "qbittorrent": {"long": {"ratio": 0}}, "cleanup": {"time": "25:00"}}`)
	os.WriteFile(filepath.Join(dir, "settings.json"), file, 0644)

	c := loadConfig()
	if c.PlexURL != "" || c.ProwlarrURL != "" {
		t.Fatalf("parts without a key / indexers still on: plex %q prowlarr %q", c.PlexURL, c.ProwlarrURL)
	}
	if c.QbitLongRatio != -1 || fmtTimes([]timeOfDay{c.CleanupTime}) != "01:00" {
		t.Fatalf("bad values not at their defaults: ratio %v time %v", c.QbitLongRatio, c.CleanupTime)
	}
	all := strings.Join(settingsProblems, "\n")
	for _, want := range []string{"PLEX_TOKEN", "indexers_always_on", "qbittorrent.long.ratio", "cleanup.time"} {
		if !strings.Contains(all, want) {
			t.Fatalf("no problem logged for %s:\n%s", want, all)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "settings.json")); string(raw) != string(file) {
		t.Fatalf("file with bad values rewritten:\n%s", raw)
	}

	// a save on the page keeps the links of the parts that are off
	setConf(c)
	if errs, _ := saveSettings(func(k string) (string, bool) { return "true", k == "debug" }); len(errs) > 0 {
		t.Fatal(errs)
	}
	if f := readSaved(t, dir); f.Plex.URL != "http://plex:32400" || f.Prowlarr.URL != "http://prowlarr:9696" {
		t.Fatalf("links of parts that are off lost: %+v %+v", f.Plex, f.Prowlarr)
	}
}

func TestSettingsSaveWritesTheFile(t *testing.T) {
	dir := testSettingsEnv(t)
	form := url.Values{"plex.stop_times": {"23:30, 1:05"}, "prowlarr.all_on_minutes": {"5"}, "debug": {"false", "true"}}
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
	f := readSaved(t, dir)
	if strings.Join(f.Plex.StopTimes, ",") != "23:30,01:05" || !f.Debug || f.Plex.URL != "http://plex" || f.Plex.StopUsers[0] != "kid" {
		t.Fatalf("file: %+v", f)
	}
	var back Config
	if err := f.apply(&back); err != nil || fmtTimes(back.PlexStopTimes) != "23:30, 01:05" {
		t.Fatalf("file doesn't read back: %v %+v", err, back)
	}

	// a bad value: nothing changes
	errs, _ = saveSettings(func(k string) (string, bool) {
		switch k {
		case "plex.stop_times":
			return "25:00", true
		case "debug":
			return "false", true
		}
		return "", false
	})
	if errs["plex.stop_times"] == "" || !conf().Debug {
		t.Fatalf("bad value went through: %v debug=%v", errs, conf().Debug)
	}
}

func TestSettingsPageRenders(t *testing.T) {
	testSettingsEnv(t)
	rec := httptest.NewRecorder()
	handleSettings(rec, httptest.NewRequest("GET", "/settings", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "</html>") || !strings.Contains(body, `id="plex.stop_times"`) {
		t.Fatalf("status %d\n%s", rec.Code, body)
	}
	if strings.Contains(body, "qbittorrent.interval_hours") {
		t.Fatal("qBittorrent settings shown without QBIT_URL")
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/settings", strings.NewReader("plex.stop_times=25:00"))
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
		"movies": {"1": {Added: now, Title: "Dune (2021)"}}, "tv": {}}, Excluded: map[string]*cleanupExclusion{}}

	for _, q := range []string{"", "?c=movies", "?c=tv", "?c=kept", "?c=test", "?c=test&key=1", "?c=test&key=2&q=wire", "?c=test&key=99"} {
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
			if strings.Contains(body, "delete-show") {
				t.Fatal("a movie got Delete show")
			}
		case "?c=test&key=2&q=wire":
			if !strings.Contains(body, "Season 1") || !strings.Contains(body, "Qualifies for TV shows · joins on the next run") {
				t.Fatalf("show test result missing:\n%s", body)
			}
			if !strings.Contains(body, `action="/cleanup/delete-show"`) || !strings.Contains(body, ">Delete show</button>") {
				t.Fatal("show heading has no Delete show")
			}
		case "":
			if err := cssBalanced(body); err != "" {
				t.Fatal(err)
			}
			if strings.Contains(body, "Shadow mode") || strings.Contains(body, "Kept: 0") || strings.Contains(body, "<span>Open</span>") {
				t.Fatal("overview still shows shadow mode / Kept: 0 / Open")
			}
		}
	}
}

func TestLinkSavedForTheRestart(t *testing.T) {
	dir := testSettingsEnv(t)
	t.Setenv("SONARR_API_KEY", "")
	errs, changed := saveSettings(func(k string) (string, bool) {
		switch k {
		case "sonarr.url":
			return "http://sonarr:8989/", true
		case "plex.url":
			return "plex:32400", true
		}
		return "", false
	})
	if errs["plex.url"] == "" || len(changed) != 0 {
		t.Fatalf("a link without http:// saved: %v %v", errs, changed)
	}
	errs, changed = saveSettings(func(k string) (string, bool) { return "http://sonarr:8989/", k == "sonarr.url" })
	if len(errs) > 0 || len(changed) != 1 {
		t.Fatalf("errs %v changed %v", errs, changed)
	}
	if conf().SonarrURL != "" || conf().Links.Sonarr != "http://sonarr:8989" {
		t.Fatalf("running link changed, or saved one wrong: %q %q", conf().SonarrURL, conf().Links.Sonarr)
	}
	if f := readSaved(t, dir); f.Sonarr.URL != "http://sonarr:8989" || f.Plex.URL != "http://plex" {
		t.Fatalf("file: %+v %+v", f.Sonarr, f.Plex)
	}
	rec := httptest.NewRecorder()
	handleSettings(rec, httptest.NewRequest("GET", "/settings", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "Restart to use it") || !strings.Contains(body, "SONARR_API_KEY missing") || !strings.Contains(body, `id="plex.url"`) {
		t.Fatal("Connections card without its notes")
	}
}

// cssBalanced finds a stray or missing brace in a page's <style>: the browser
// would quietly drop the rules after it.
func cssBalanced(page string) string {
	a := strings.Index(page, "<style>")
	b := strings.Index(page, "</style>")
	if a < 0 || b < a {
		return ""
	}
	css := page[a:b]
	for {
		i := strings.Index(css, "/*")
		if i < 0 {
			break
		}
		j := strings.Index(css[i:], "*/")
		if j < 0 {
			return "unclosed comment in <style>"
		}
		css = css[:i] + css[i+j+2:]
	}
	depth := 0
	for i, c := range css {
		switch c {
		case '{':
			depth++
		case '}':
			if depth--; depth < 0 {
				return "stray } in <style> before: " + strings.SplitN(css[i+1:], "\n", 3)[1]
			}
		}
	}
	if depth != 0 {
		return "unclosed { in <style>"
	}
	return ""
}

func TestNotificationSettings(t *testing.T) {
	dir := testSettingsEnv(t)
	got := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got <- r.Header.Get("Title") }))
	defer srv.Close()

	// a file from before these settings: upgrades and errors stay on, Cleanup off
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"ntfy": {"url": "`+srv.URL+`"}}`), 0644)
	c := loadConfig()
	if !c.NotifyMovies || !c.NotifyEpisodes || !c.NotifyErrors || c.NotifyQueued || c.NotifyDeleted {
		t.Fatalf("defaults: %+v", c)
	}
	c.RadarrURL = "http://radarr"
	setConf(c)

	rec := httptest.NewRecorder()
	handleSettings(rec, httptest.NewRequest("GET", "/settings", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `id="notify"`) || !strings.Contains(body, `id="ntfy.movie_upgrades"`) || strings.Contains(body, `id="ntfy.episode_upgrades"`) {
		t.Fatal("Notifications card: want movie upgrades, and no episode upgrades without Sonarr")
	}

	upgrade := func() {
		rec := httptest.NewRecorder()
		handleRadarrWebhook(rec, httptest.NewRequest("POST", "/radarr-webhook",
			strings.NewReader(`{"eventType":"Download","isUpgrade":true,"movie":{"title":"Dune","year":2021}}`)))
		if rec.Code != 204 {
			t.Fatalf("webhook: %d", rec.Code)
		}
	}
	upgrade()
	if title := <-got; title != "Movie upgraded" {
		t.Fatalf("sent %q", title)
	}
	if errs, changed := saveSettings(func(k string) (string, bool) { return "false", k == "ntfy.movie_upgrades" }); len(errs) > 0 || len(changed) != 1 {
		t.Fatalf("errs %v changed %v", errs, changed)
	}
	if f := readSaved(t, dir); f.Ntfy.MovieUpgrades || !f.Ntfy.Errors || f.Ntfy.URL != srv.URL {
		t.Fatalf("file: %+v", f.Ntfy)
	}
	upgrade()
	if len(got) != 0 {
		t.Fatal("sent with movie upgrades off")
	}
}
