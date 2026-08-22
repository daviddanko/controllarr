package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const triggerPort = "5678"

var version = "dev"

// ANSI colors
const (
	colorReset  = "\033[0m"
	colorBlue   = "\033[38;5;39m"  // general
	colorOrange = "\033[38;5;208m" // Prowlarr
	colorGold   = "\033[93m"       // Plex
	colorRed    = "\033[38;5;196m" // errors
	colorGreen  = "\033[38;5;42m"  // qBittorrent
	colorPurple = "\033[38;5;135m" // Radarr
	colorCyan   = "\033[38;5;51m"  // Sonarr
)

func logInfo(format string, args ...interface{}) {
	log.Printf(colorBlue+format+colorReset, args...)
}

func logProwlarr(format string, args ...interface{}) {
	log.Printf(colorOrange+format+colorReset, args...)
}

func logPlex(format string, args ...interface{}) {
	log.Printf(colorGold+format+colorReset, args...)
}

func logQbit(format string, args ...interface{}) {
	log.Printf(colorGreen+format+colorReset, args...)
}

func logQbitDebug(format string, args ...interface{}) {
	if cfg.Debug {
		log.Printf(colorGreen+format+colorReset, args...)
	}
}

func logPlexDebug(format string, args ...interface{}) {
	if cfg.Debug {
		log.Printf(colorGold+format+colorReset, args...)
	}
}

func logError(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	log.Print(colorRed + msg + colorReset)
	notifyError(msg)
}

func notifyError(msg string) {
	if cfg.NtfyURL == "" {
		return
	}
	go func() {
		if err := sendNtfy("controllarr error", msg); err != nil {
			log.Printf(colorRed+"ntfy: ERROR sending error notification: %v"+colorReset, err)
		}
	}()
}

func logRadarr(format string, args ...interface{}) {
	log.Printf(colorPurple+format+colorReset, args...)
}

func logSonarr(format string, args ...interface{}) {
	log.Printf(colorCyan+format+colorReset, args...)
}

// ── File logging ──────────────────────────────────────────────────────────────

type plainWriter struct{ w io.Writer }

func (pw plainWriter) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p))
	i := 0
	for i < len(p) {
		if p[i] == '\033' && i+1 < len(p) && p[i+1] == '[' {
			i += 2
			for i < len(p) && p[i] != 'm' {
				i++
			}
			i++ // skip 'm'
		} else {
			out = append(out, p[i])
			i++
		}
	}
	pw.w.Write(out)
	return len(p), nil
}

func setupFileLogging(dir string) {
	if _, err := os.Stat(dir); err != nil {
		return
	}
	path := dir + "/controllarr.log"
	trimOldLogLines(path, 30)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		log.Printf("WARNING: could not open log file: %v", err)
		return
	}
	log.SetOutput(io.MultiWriter(os.Stdout, plainWriter{f}))
	go func() {
		for {
			now := time.Now()
			next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 1, 0, now.Location())
			time.Sleep(time.Until(next))
			f.Close()
			trimOldLogLines(path, 30)
			if newF, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
				f = newF
				log.SetOutput(io.MultiWriter(os.Stdout, plainWriter{f}))
			}
		}
	}()
}

func trimOldLogLines(path string, days int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	kept := lines[:0]
	for _, line := range lines {
		if len(line) < 10 {
			kept = append(kept, line)
			continue
		}
		t, err := time.Parse("2006/01/02", line[:10])
		if err != nil || !t.Before(cutoff) {
			kept = append(kept, line)
		}
	}
	if len(kept) == len(lines) {
		return
	}
	os.WriteFile(path, []byte(strings.Join(kept, "\n")+"\n"), 0644)
}

// ── Duration formatting ───────────────────────────────────────────────────────

func formatDuration(d time.Duration) string {
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 && m == 0 && s == 0 {
		return fmt.Sprintf("%dh", h)
	}
	if h > 0 && m > 0 && s == 0 {
		return fmt.Sprintf("%dh%dm", h, m)
	}
	if h == 0 && m > 0 && s == 0 {
		return fmt.Sprintf("%dm", m)
	}
	if h == 0 && m == 0 {
		return fmt.Sprintf("%ds", s)
	}
	return d.String()
}

func withRetry(name string, logFn func(string, ...interface{}), fn func() error) {
	withRetryBackoff(name, logFn, []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second}, fn)
}

func withRetryBackoff(name string, logFn func(string, ...interface{}), backoff []time.Duration, fn func() error) {
	if err := fn(); err == nil {
		return
	}
	for i, wait := range backoff {
		if i < len(backoff)-1 {
			logFn("%s: retrying in %s...", name, formatDuration(wait))
		}
		time.Sleep(wait)
		if err := fn(); err == nil {
			logFn("%s: succeeded on retry %d", name, i+1)
			return
		} else if i == len(backoff)-1 {
			logFn("%s: gave up after %d retries: %v", name, len(backoff), err)
		}
	}
}

type Config struct {
	ProwlarrURL         string
	ProwlarrAPIKey      string
	DefaultIndexerNames []string
	EnableDuration      time.Duration

	// qBittorrent
	QbitURL         string
	QbitAPIKey      string
	QbitInterval    time.Duration
	QbitMaxSeedDays float64
	QbitMaxRatio    float64

	PlexURL       string
	PlexToken     string
	PlexStopTimes []timeOfDay
	PlexStopUsers []string
	PlexStopMsg   string

	NtfyURL string

	Debug bool
}

type RadarrWebhookPayload struct {
	EventType string `json:"eventType"`
	IsUpgrade bool   `json:"isUpgrade"`
	Movie     struct {
		Title string `json:"title"`
		Year  int    `json:"year"`
	} `json:"movie"`
	MovieFile struct {
		Quality   string           `json:"quality"`
		Languages []RadarrLanguage `json:"languages"`
	} `json:"movieFile"`
	DeletedFiles []struct {
		Quality   string           `json:"quality"`
		Languages []RadarrLanguage `json:"languages"`
	} `json:"deletedFiles"`
}

type RadarrLanguage struct {
	Name string `json:"name"`
}

type SonarrWebhookPayload struct {
	EventType string `json:"eventType"`
	IsUpgrade bool   `json:"isUpgrade"`
	Series    struct {
		Title string `json:"title"`
	} `json:"series"`
	Episodes []struct {
		SeasonNumber  int `json:"seasonNumber"`
		EpisodeNumber int `json:"episodeNumber"`
	} `json:"episodes"`
	EpisodeFile struct {
		Quality   string           `json:"quality"`
		Languages []RadarrLanguage `json:"languages"`
	} `json:"episodeFile"`
	DeletedFiles []struct {
		Quality   string           `json:"quality"`
		Languages []RadarrLanguage `json:"languages"`
	} `json:"deletedFiles"`
}

type timeOfDay struct {
	hour, min int
}

type IndexerResponse struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Enable bool   `json:"enable"`
}

type PlexSessions struct {
	MediaContainer struct {
		Metadata []PlexSession `json:"Metadata"`
		Size     int           `json:"size"`
	} `json:"MediaContainer"`
}

type PlexSession struct {
	SessionKey string `json:"sessionKey"`
	User       struct {
		Title string `json:"title"`
	} `json:"User"`
	Player struct {
		MachineIdentifier string `json:"machineIdentifier"`
	} `json:"Player"`
	Session struct {
		ID string `json:"id"`
	} `json:"Session"`
}

var (
	cfg        Config
	mu         sync.Mutex
	timer      *time.Timer
	active     bool
	prowlarrOK bool
)

func loadConfig() Config {
	prowlarrURL := mustEnv("PROWLARR_URL")
	prowlarrURL = strings.TrimRight(prowlarrURL, "/")
	apiKey := mustEnv("PROWLARR_API_KEY")

	defaultNamesRaw := mustEnv("PROWLARR_DEFAULT_INDEXERS")
	var defaultNames []string
	for _, part := range strings.Split(defaultNamesRaw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			defaultNames = append(defaultNames, part)
		}
	}
	if len(defaultNames) == 0 {
		log.Fatal("PROWLARR_DEFAULT_INDEXERS must contain at least one name")
	}

	durationSecs := getEnvOrDefault("PROWLARR_ENABLE_DURATION_SECONDS", "300")
	secs, err := strconv.Atoi(durationSecs)
	if err != nil || secs <= 0 {
		log.Fatalf("Invalid PROWLARR_ENABLE_DURATION_SECONDS: %v", durationSecs)
	}

	c := Config{
		ProwlarrURL:         prowlarrURL,
		ProwlarrAPIKey:      apiKey,
		DefaultIndexerNames: defaultNames,
		EnableDuration:      time.Duration(secs) * time.Second,
		PlexStopMsg:         "Session stopped by an automatic task. Resume playback if you're not asleep.",
		Debug:               os.Getenv("DEBUG") == "true",
	}

	c.PlexURL = strings.TrimRight(os.Getenv("PLEX_URL"), "/")
	c.PlexToken = os.Getenv("PLEX_TOKEN")

	if c.PlexURL != "" && c.PlexToken != "" {
		timesRaw := os.Getenv("PLEX_STOP_TIMES")
		if timesRaw == "" {
			log.Fatal("PLEX_URL and PLEX_TOKEN are set but PLEX_STOP_TIMES is missing (e.g. '23:00')")
		}
		for _, t := range strings.Split(timesRaw, ",") {
			t = strings.TrimSpace(t)
			parts := strings.SplitN(t, ":", 2)
			if len(parts) != 2 {
				log.Fatalf("Invalid time in PLEX_STOP_TIMES: %q (expected HH:MM)", t)
			}
			h, err1 := strconv.Atoi(parts[0])
			m, err2 := strconv.Atoi(parts[1])
			if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
				log.Fatalf("Invalid time in PLEX_STOP_TIMES: %q", t)
			}
			c.PlexStopTimes = append(c.PlexStopTimes, timeOfDay{h, m})
		}

		usersRaw := os.Getenv("PLEX_STOP_USERS")
		if usersRaw == "" {
			log.Fatal("PLEX_URL and PLEX_TOKEN are set but PLEX_STOP_USERS is missing (comma-separated usernames)")
		}
		for _, u := range strings.Split(usersRaw, ",") {
			u = strings.TrimSpace(u)
			if u != "" {
				c.PlexStopUsers = append(c.PlexStopUsers, u)
			}
		}
	}

	c.NtfyURL = strings.TrimRight(os.Getenv("NTFY_URL"), "/")

	// qBittorrent config — optional
	c.QbitURL = strings.TrimRight(os.Getenv("QBIT_URL"), "/")
	c.QbitAPIKey = os.Getenv("QBIT_API_KEY")

	if c.QbitURL != "" {
		intervalHours := getEnvOrDefault("QBIT_INTERVAL_HOURS", "4")
		h, err := strconv.ParseFloat(intervalHours, 64)
		if err != nil || h <= 0 {
			log.Fatalf("Invalid QBIT_INTERVAL_HOURS: %v", intervalHours)
		}
		c.QbitInterval = time.Duration(h * float64(time.Hour))

		maxDays := getEnvOrDefault("QBIT_MAX_SEED_DAYS", "30")
		c.QbitMaxSeedDays, err = strconv.ParseFloat(maxDays, 64)
		if err != nil || c.QbitMaxSeedDays <= 0 {
			log.Fatalf("Invalid QBIT_MAX_SEED_DAYS: %v", maxDays)
		}

		maxRatio := getEnvOrDefault("QBIT_MAX_RATIO", "1.5")
		c.QbitMaxRatio, err = strconv.ParseFloat(maxRatio, 64)
		if err != nil || c.QbitMaxRatio <= 0 {
			log.Fatalf("Invalid QBIT_MAX_RATIO: %v", maxRatio)
		}
	}

	return c
}

func mustEnv(key string) string {
	val := os.Getenv(key)
	if val == "" {
		log.Fatalf("Required environment variable %s is not set", key)
	}
	return val
}

func getEnvOrDefault(key, def string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return def
}

// ── Prowlarr ──────────────────────────────────────────────────────────────────

func prowlarrRequest(method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(method, cfg.ProwlarrURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", cfg.ProwlarrAPIKey)
	req.Header.Set("Content-Type", "application/json")
	return http.DefaultClient.Do(req)
}

func getIndexers() ([]IndexerResponse, error) {
	resp, err := prowlarrRequest("GET", "/api/v1/indexer", nil)
	if err != nil {
		return nil, fmt.Errorf("fetch indexers: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Prowlarr returned status %d", resp.StatusCode)
	}
	var indexers []IndexerResponse
	if err := json.NewDecoder(resp.Body).Decode(&indexers); err != nil {
		return nil, fmt.Errorf("decode indexers: %w", err)
	}
	return indexers, nil
}

func setIndexerEnabled(id int, enable bool) error {
	resp, err := prowlarrRequest("GET", fmt.Sprintf("/api/v1/indexer/%d", id), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET indexer %d: status %d", id, resp.StatusCode)
	}
	var raw map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return err
	}
	raw["enable"] = enable
	data, _ := json.Marshal(raw)

	putResp, err := prowlarrRequest("PUT", fmt.Sprintf("/api/v1/indexer/%d", id), strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK && putResp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("PUT indexer %d: status %d", id, putResp.StatusCode)
	}
	return nil
}

func isDefault(name string) bool {
	for _, d := range cfg.DefaultIndexerNames {
		if strings.EqualFold(d, name) {
			return true
		}
	}
	return false
}

func joinOrNone(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}

func enableAllIndexers() error {
	indexers, err := getIndexers()
	if err != nil {
		logError("Prowlarr: ERROR fetching indexers: %v", err)
		return err
	}

	type result struct {
		name   string
		status string // "enabled", "skipped", "error"
	}

	ch := make(chan result, len(indexers))

	for _, idx := range indexers {
		if idx.Enable {
			ch <- result{idx.Name, "skipped"}
			continue
		}
		go func() {
			warn := time.AfterFunc(20*time.Second, func() {
				logProwlarr("Prowlarr: still waiting for %s...", idx.Name)
			})
			err := setIndexerEnabled(idx.ID, true)
			warn.Stop()
			if err != nil {
				logError("Prowlarr: ERROR enabling %s: %v", idx.Name, err)
				ch <- result{idx.Name, "error"}
			} else {
				ch <- result{idx.Name, "enabled"}
			}
		}()
	}

	var enabled, alreadyOn, errored []string
	for range indexers {
		r := <-ch
		switch r.status {
		case "enabled":
			enabled = append(enabled, r.name)
		case "skipped":
			alreadyOn = append(alreadyOn, r.name)
		case "error":
			errored = append(errored, r.name)
		}
	}

	summary := fmt.Sprintf("Enabled: %s", joinOrNone(enabled))
	if len(alreadyOn) > 0 {
		summary += fmt.Sprintf(" | Skipped (already on): %s", strings.Join(alreadyOn, ", "))
	}
	if len(errored) > 0 {
		summary += fmt.Sprintf(" | FAILED: %s", strings.Join(errored, ", "))
	}
	logProwlarr(summary)
	return nil
}

func restoreDefaultIndexersOnce() error {
	logProwlarr("Prowlarr: restoring default indexers...")
	indexers, err := getIndexers()
	if err != nil {
		return fmt.Errorf("fetch indexers: %w", err)
	}
	for _, name := range cfg.DefaultIndexerNames {
		found := false
		for _, idx := range indexers {
			if strings.EqualFold(idx.Name, name) {
				found = true
				break
			}
		}
		if !found {
			logProwlarr("Prowlarr: WARNING default indexer %q not found", name)
		}
	}
	type result struct {
		name   string
		status string // "disabled", "kept", "error"
	}

	ch := make(chan result, len(indexers))

	for _, idx := range indexers {
		shouldEnable := isDefault(idx.Name)
		if idx.Enable && !shouldEnable {
			go func() {
				warn := time.AfterFunc(20*time.Second, func() {
					logProwlarr("Prowlarr: still waiting for %s...", idx.Name)
				})
				err := setIndexerEnabled(idx.ID, false)
				warn.Stop()
				if err != nil {
					logError("Prowlarr: ERROR disabling %s: %v", idx.Name, err)
					ch <- result{idx.Name, "error"}
				} else {
					ch <- result{idx.Name, "disabled"}
				}
			}()
		} else if shouldEnable {
			ch <- result{idx.Name, "kept"}
		} else {
			ch <- result{idx.Name, "skip"}
		}
	}

	var disabled, keptOn, errored []string
	for range indexers {
		r := <-ch
		switch r.status {
		case "disabled":
			disabled = append(disabled, r.name)
		case "kept":
			keptOn = append(keptOn, r.name)
		case "error":
			errored = append(errored, r.name)
			// "skip": already disabled and not a default — nothing to do
		}
	}

	summary := fmt.Sprintf("Disabled: %s", joinOrNone(disabled))
	if len(keptOn) > 0 {
		summary += fmt.Sprintf(" | Kept enabled: %s", strings.Join(keptOn, ", "))
	}
	if len(errored) > 0 {
		summary += fmt.Sprintf(" | FAILED: %s", strings.Join(errored, ", "))
	}
	logProwlarr(summary)
	if len(errored) > 0 {
		return fmt.Errorf("failed to disable: %s", strings.Join(errored, ", "))
	}
	return nil
}

func prowlarrSyncApps() {
	body := strings.NewReader(`{"name":"ApplicationIndexerSync"}`)
	req, err := http.NewRequest("POST", cfg.ProwlarrURL+"/api/v1/command", body)
	if err != nil {
		logError("Prowlarr: ERROR building sync request: %v", err)
		return
	}
	req.Header.Set("X-Api-Key", cfg.ProwlarrAPIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		logError("Prowlarr: ERROR syncing apps: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		logError("Prowlarr: ERROR syncing apps: status %d", resp.StatusCode)
		return
	}
	logProwlarr("Prowlarr: apps synced")
}

func triggerEnable() {
	mu.Lock()
	defer mu.Unlock()
	if active {
		timer.Reset(cfg.EnableDuration)
		logProwlarr("Prowlarr: already active — timer reset to %s", cfg.EnableDuration)
		return
	}
	if !prowlarrOK {
		logProwlarr("Prowlarr: not connected — skipping indexer enable")
		return
	}
	logProwlarr("Prowlarr: triggered — enabling all indexers...")
	var enableErr error
	withRetry("Prowlarr: enable", logProwlarr, func() error {
		enableErr = enableAllIndexers()
		return enableErr
	})
	if enableErr != nil {
		return
	}
	prowlarrSyncApps()
	active = true
	logProwlarr("Prowlarr: done — restoring defaults in %s", cfg.EnableDuration)
	timer = time.AfterFunc(cfg.EnableDuration, func() {
		mu.Lock()
		defer mu.Unlock()
		withRetry("Prowlarr: restore", logProwlarr, func() error {
			return restoreDefaultIndexersOnce()
		})
		active = false
	})
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, "OK")
}

func handleEnableProwlarr(w http.ResponseWriter, r *http.Request) {
	go triggerEnable()
	fmt.Fprint(w, "OK")
}

func sendNtfy(title, message string) error {
	req, err := http.NewRequest("POST", cfg.NtfyURL, strings.NewReader(message))
	if err != nil {
		return err
	}
	req.Header.Set("Title", title)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func describeMovieFile(quality string, languages []RadarrLanguage) string {
	var langs []string
	for _, l := range languages {
		if l.Name != "" {
			langs = append(langs, l.Name)
		}
	}
	if len(langs) == 0 {
		return quality
	}
	return fmt.Sprintf("%s [%s]", quality, strings.Join(langs, ", "))
}

func handleRadarrWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var payload RadarrWebhookPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !payload.IsUpgrade {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	newDesc := describeMovieFile(payload.MovieFile.Quality, payload.MovieFile.Languages)
	msg := fmt.Sprintf("%s (%d): %s", payload.Movie.Title, payload.Movie.Year, newDesc)
	if len(payload.DeletedFiles) > 0 {
		oldDesc := describeMovieFile(payload.DeletedFiles[0].Quality, payload.DeletedFiles[0].Languages)
		msg = fmt.Sprintf("%s (%d): %s → %s", payload.Movie.Title, payload.Movie.Year, oldDesc, newDesc)
	}

	logRadarr("Radarr: upgrade detected — %s", msg)
	if cfg.NtfyURL == "" {
		logError("Radarr: NTFY_URL not set — skipping notification")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := sendNtfy("Movie upgraded", msg); err != nil {
		logError("Radarr: ERROR sending ntfy notification: %v", err)
		http.Error(w, "notification failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func describeEpisodes(payload SonarrWebhookPayload) string {
	if len(payload.Episodes) == 0 {
		return ""
	}
	season := payload.Episodes[0].SeasonNumber
	first := payload.Episodes[0].EpisodeNumber
	last := payload.Episodes[len(payload.Episodes)-1].EpisodeNumber
	if first == last {
		return fmt.Sprintf("S%02dE%02d", season, first)
	}
	return fmt.Sprintf("S%02dE%02d-E%02d", season, first, last)
}

func handleSonarrWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var payload SonarrWebhookPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !payload.IsUpgrade {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	newDesc := describeMovieFile(payload.EpisodeFile.Quality, payload.EpisodeFile.Languages)
	msg := fmt.Sprintf("%s %s: %s", payload.Series.Title, describeEpisodes(payload), newDesc)
	if len(payload.DeletedFiles) > 0 {
		oldDesc := describeMovieFile(payload.DeletedFiles[0].Quality, payload.DeletedFiles[0].Languages)
		msg = fmt.Sprintf("%s %s: %s → %s", payload.Series.Title, describeEpisodes(payload), oldDesc, newDesc)
	}

	logSonarr("Sonarr: upgrade detected — %s", msg)
	if cfg.NtfyURL == "" {
		logError("Sonarr: NTFY_URL not set — skipping notification")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := sendNtfy("Episode upgraded", msg); err != nil {
		logError("Sonarr: ERROR sending ntfy notification: %v", err)
		http.Error(w, "notification failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ── Plex ──────────────────────────────────────────────────────────────────────

func plexRequest(method, path string) (*http.Response, error) {
	req, err := http.NewRequest(method, cfg.PlexURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Plex-Token", cfg.PlexToken)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	req.Header.Set("X-Plex-Product", "controllarr")
	req.Header.Set("Accept", "application/json")
	return http.DefaultClient.Do(req)
}

func getPlexSessions() ([]PlexSession, error) {
	resp, err := plexRequest("GET", "/status/sessions")
	if err != nil {
		return nil, fmt.Errorf("fetch sessions: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Plex returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read sessions response: %w", err)
	}
	var sessions PlexSessions
	if err := json.Unmarshal(body, &sessions); err != nil {
		logError("Plex: ERROR decoding sessions: %v", err)
		return nil, fmt.Errorf("decode sessions: %w", err)
	}
	return sessions.MediaContainer.Metadata, nil
}

func stopPlexSession(sessionKey, reason string) error {
	path := fmt.Sprintf("/status/sessions/terminate?sessionId=%s&reason=%s&X-Plex-Token=%s",
		url.QueryEscape(sessionKey), url.QueryEscape(reason), url.QueryEscape(cfg.PlexToken))
	resp, err := plexRequest("GET", path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("terminate failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func shouldStopUser(username string) bool {
	for _, u := range cfg.PlexStopUsers {
		if strings.EqualFold(u, username) {
			return true
		}
	}
	return false
}

func stopPlexSessions() {
	sessions, err := getPlexSessions()
	if err != nil {
		logError("Plex: ERROR fetching sessions: %v", err)
		return
	}
	if len(sessions) == 0 {
		return
	}
	var stopped, skipped, errored []string
	for _, s := range sessions {
		if !shouldStopUser(s.User.Title) {
			skipped = append(skipped, s.User.Title)
			continue
		}
		var stopErr error
		withRetryBackoff(fmt.Sprintf("Plex: stop session for %s", s.User.Title), logPlex,
			[]time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second},
			func() error {
				stopErr = stopPlexSession(s.Session.ID, cfg.PlexStopMsg)
				return stopErr
			})
		if stopErr != nil {
			errored = append(errored, s.User.Title)
			logError("Plex: ERROR stopping session for %s (sessionKey=%s sessionId=%q player=%s): %v",
				s.User.Title, s.SessionKey, s.Session.ID, s.Player.MachineIdentifier, stopErr)
		} else {
			stopped = append(stopped, s.User.Title)
		}
	}
	summary := fmt.Sprintf("Plex: stopped: %s", joinOrNone(stopped))
	if len(skipped) > 0 {
		summary += fmt.Sprintf(" | skipped: %s", strings.Join(skipped, ", "))
	}
	if len(errored) > 0 {
		summary += fmt.Sprintf(" | FAILED: %s", strings.Join(errored, ", "))
	}
	logPlex(summary)
}

func startPlexScheduler() {
	for {
		next := nextStopTime()
		logPlexDebug("Plex: next session stop at %s (in %s)", next.Format("15:04"), time.Until(next).Round(time.Second))
		time.Sleep(time.Until(next))
		logPlex("Plex: stop time reached — stopping sessions for: %s", strings.Join(cfg.PlexStopUsers, ", "))
		stopPlexSessions()
		time.Sleep(61 * time.Second)
	}
}

func nextStopTime() time.Time {
	now := time.Now()
	var earliest time.Time
	for _, t := range cfg.PlexStopTimes {
		candidate := time.Date(now.Year(), now.Month(), now.Day(), t.hour, t.min, 0, 0, now.Location())
		if !candidate.After(now) {
			candidate = candidate.Add(24 * time.Hour)
		}
		if earliest.IsZero() || candidate.Before(earliest) {
			earliest = candidate
		}
	}
	return earliest
}

// ── qBittorrent ───────────────────────────────────────────────────────────────

type QbitTorrent struct {
	Hash           string  `json:"hash"`
	Name           string  `json:"name"`
	Ratio          float64 `json:"ratio"`
	SeedingTime    int64   `json:"seeding_time"` // seconds
	MaxRatio       float64 `json:"max_ratio"`
	MaxSeedingTime int64   `json:"max_seeding_time"` // minutes
	State          string  `json:"state"`
	Tracker        string  `json:"tracker"`
}

type QbitTrackerEntry struct {
	Message string `json:"msg"`
}

func qbitRequest(path string) ([]byte, error) {
	req, err := http.NewRequest("GET", cfg.QbitURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.QbitAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("qBittorrent rejected API key (status %d)", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func qbitDelete(hash string) error {
	data := url.Values{}
	data.Set("hashes", hash)
	data.Set("deleteFiles", "true")

	req, err := http.NewRequest("POST", cfg.QbitURL+"/api/v2/torrents/delete", strings.NewReader(data.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+cfg.QbitAPIKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("delete returned status %d", resp.StatusCode)
	}
	return nil
}

func qbitApplyLimits(torrents []QbitTorrent) (int, error) {
	wantSeedMins := int64(cfg.QbitMaxSeedDays * 24 * 60)
	wantRatio := cfg.QbitMaxRatio

	var toTag []string
	var taggedNames []string
	for _, t := range torrents {
		if t.MaxRatio != wantRatio || t.MaxSeedingTime != wantSeedMins {
			toTag = append(toTag, t.Hash)
			taggedNames = append(taggedNames, t.Name)
		}
	}
	if len(toTag) == 0 {
		return 0, nil
	}

	// Send in batches of 100 to avoid request size limits
	const batchSize = 100
	for i := 0; i < len(toTag); i += batchSize {
		end := i + batchSize
		if end > len(toTag) {
			end = len(toTag)
		}
		data := url.Values{}
		data.Set("hashes", strings.Join(toTag[i:end], "|"))
		data.Set("ratioLimit", fmt.Sprintf("%.2f", wantRatio))
		data.Set("seedingTimeLimit", fmt.Sprintf("%d", wantSeedMins))
		data.Set("inactiveSeedingTimeLimit", "-2")
		data.Set("shareLimitAction", "RemoveWithContent")

		req, err := http.NewRequest("POST", cfg.QbitURL+"/api/v2/torrents/setShareLimits", strings.NewReader(data.Encode()))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", "Bearer "+cfg.QbitAPIKey)
		req.Header.Set("Referer", cfg.QbitURL)

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("setShareLimits returned status %d body=%s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		}
	}

	logQbit("qBit: tagged %d torrent(s): %s", len(taggedNames), strings.Join(taggedNames, ", "))
	return len(taggedNames), nil
}

func qbitTrackerMessages(hash string) []string {
	body, err := qbitRequest("/api/v2/torrents/trackers?hash=" + hash)
	if err != nil {
		return nil
	}
	var entries []QbitTrackerEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil
	}
	var msgs []string
	for _, e := range entries {
		if e.Message != "" {
			msgs = append(msgs, e.Message)
		}
	}
	return msgs
}

func isUnregistered(msgs []string) bool {
	for _, m := range msgs {
		lower := strings.ToLower(m)
		if strings.Contains(lower, "unregistered") ||
			strings.Contains(lower, "not registered") ||
			strings.Contains(lower, "torrent not found") ||
			strings.Contains(lower, "torrent is not found") ||
			strings.Contains(lower, "unknown torrent") {
			return true
		}
	}
	return false
}

func runQbitCleanupOnce() error {
	logQbitDebug("qBit: starting maintenance")

	body, err := qbitRequest("/api/v2/torrents/info")
	if err != nil {
		return fmt.Errorf("fetch torrents: %w", err)
	}

	var torrents []QbitTorrent
	if err := json.Unmarshal(body, &torrents); err != nil {
		return fmt.Errorf("decode torrents: %w", err)
	}

	tagged, err := qbitApplyLimits(torrents)
	if err != nil {
		logError("qBit: ERROR applying limits: %v", err)
	}

	var removed []string
	var errored []string

	for _, t := range torrents {
		seedDays := float64(t.SeedingTime) / 86400.0
		ratioHit := t.Ratio >= cfg.QbitMaxRatio
		seedTimeHit := seedDays >= cfg.QbitMaxSeedDays
		unregistered := isUnregistered(qbitTrackerMessages(t.Hash))

		if !unregistered && !ratioHit && !seedTimeHit {
			continue
		}

		var reasons []string
		if unregistered {
			reasons = append(reasons, "unregistered")
		}
		if ratioHit {
			reasons = append(reasons, fmt.Sprintf("ratio %.2f >= %.2f", t.Ratio, cfg.QbitMaxRatio))
		}
		if seedTimeHit {
			reasons = append(reasons, fmt.Sprintf("seed time %.1fd >= %.0fd", seedDays, cfg.QbitMaxSeedDays))
		}

		if err := qbitDelete(t.Hash); err != nil {
			logError("qBit: ERROR removing %q: %v", t.Name, err)
			errored = append(errored, t.Name)
		} else {
			logQbit("qBit: removed %q (%s)", t.Name, strings.Join(reasons, ", "))
			removed = append(removed, t.Name)
		}
	}

	if tagged == 0 && len(removed) == 0 && len(errored) == 0 {
		logQbitDebug("qBit: nothing to tag or remove")
		return nil
	}
	summary := fmt.Sprintf("qBit: done — tagged: %d | removed: %d", tagged, len(removed))
	if len(errored) > 0 {
		summary += fmt.Sprintf(" | FAILED: %s", strings.Join(errored, ", "))
	}
	logQbit(summary)
	return nil
}

func startQbitScheduler() {
	for {
		withRetry("qBit", logQbit, func() error {
			return runQbitCleanupOnce()
		})
		next := time.Now().Add(cfg.QbitInterval)
		logQbitDebug("qBit: next run at %s (in %s)", next.Format("15:04"), formatDuration(cfg.QbitInterval))
		time.Sleep(cfg.QbitInterval)
	}
}

// ── Reconnect ─────────────────────────────────────────────────────────────────

var reconnectBackoff = []time.Duration{
	30 * time.Second,
	1 * time.Minute,
	2 * time.Minute,
	5 * time.Minute,
	10 * time.Minute,
	30 * time.Minute,
	60 * time.Minute,
}

func reconnectDelay(attempt int) time.Duration {
	if attempt < len(reconnectBackoff) {
		return reconnectBackoff[attempt]
	}
	return reconnectBackoff[len(reconnectBackoff)-1]
}

func startProwlarrReconnect() {
	for attempt := 0; ; attempt++ {
		wait := reconnectDelay(attempt)
		logProwlarr("Prowlarr: retrying in %s...", formatDuration(wait))
		time.Sleep(wait)
		if indexers, err := getIndexers(); err != nil {
			logProwlarr("Prowlarr: retry failed — %v", err)
		} else {
			prowlarrOK = true
			logProwlarr("Prowlarr: connected — found %d indexer(s) | default: %s | window: %s",
				len(indexers), strings.Join(cfg.DefaultIndexerNames, ", "), formatDuration(cfg.EnableDuration))
			return
		}
	}
}

func startPlexReconnect() {
	for attempt := 0; ; attempt++ {
		wait := reconnectDelay(attempt)
		logPlex("Plex: retrying in %s...", formatDuration(wait))
		time.Sleep(wait)
		if sessions, err := getPlexSessions(); err != nil {
			logPlex("Plex: retry failed — %v", err)
		} else {
			logPlex("Plex: connected — %d active session(s) | users: %s | schedule: %s",
				len(sessions),
				strings.Join(cfg.PlexStopUsers, ", "),
				func() string {
					var ts []string
					for _, t := range cfg.PlexStopTimes {
						ts = append(ts, fmt.Sprintf("%02d:%02d", t.hour, t.min))
					}
					return strings.Join(ts, ", ")
				}())
			go startPlexScheduler()
			return
		}
	}
}

func startQbitReconnect() {
	for attempt := 0; ; attempt++ {
		wait := reconnectDelay(attempt)
		logQbit("qBit: retrying in %s...", formatDuration(wait))
		time.Sleep(wait)
		if body, err := qbitRequest("/api/v2/torrents/info"); err != nil {
			logQbit("qBit: retry failed — %v", err)
		} else {
			var torrents []QbitTorrent
			json.Unmarshal(body, &torrents)
			logQbit("qBit: connected — %d torrent(s) | cleanup interval: %s | max seed time: %.0fd | max ratio: %.1f",
				len(torrents), formatDuration(cfg.QbitInterval), cfg.QbitMaxSeedDays, cfg.QbitMaxRatio)
			go startQbitScheduler()
			return
		}
	}
}

// ── Main ──────────────────────────────────────────────────────────────────────

func main() {
	if tz := os.Getenv("TZ"); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			time.Local = loc
		}
	}
	log.SetFlags(log.Ldate | log.Ltime)
	setupFileLogging("/logs")
	http.DefaultClient.Timeout = 30 * time.Second
	logInfo("Starting controllarr %s...", version)

	cfg = loadConfig()

	// ── Prowlarr connection check ─────────────────────────────────────────────
	logProwlarr("Prowlarr: connecting to %s...", cfg.ProwlarrURL)
	if indexers, err := getIndexers(); err != nil {
		logProwlarr("Prowlarr: connection FAILED — %v", err)
		go startProwlarrReconnect()
	} else {
		prowlarrOK = true
		logProwlarr("Prowlarr: OK — found %d indexer(s) | default: %s | window: %s",
			len(indexers), strings.Join(cfg.DefaultIndexerNames, ", "), formatDuration(cfg.EnableDuration))
	}

	// ── Plex connection check ─────────────────────────────────────────────────
	if cfg.PlexURL != "" && cfg.PlexToken != "" {
		logPlex("Plex: connecting to %s...", cfg.PlexURL)
		sessions, err := getPlexSessions()
		if err != nil {
			logPlex("Plex: connection FAILED — %v", err)
			go startPlexReconnect()
		} else {
			logPlex("Plex: OK — %d active session(s) | users: %s | schedule: %s",
				len(sessions),
				strings.Join(cfg.PlexStopUsers, ", "),
				func() string {
					var ts []string
					for _, t := range cfg.PlexStopTimes {
						ts = append(ts, fmt.Sprintf("%02d:%02d", t.hour, t.min))
					}
					return strings.Join(ts, ", ")
				}())
			go startPlexScheduler()
		}
	}

	// ── qBittorrent connection check ──────────────────────────────────────────
	if cfg.QbitURL != "" {
		logQbit("qBit: connecting to %s...", cfg.QbitURL)
		if body, err := qbitRequest("/api/v2/torrents/info"); err != nil {
			logQbit("qBit: connection FAILED — %v", err)
			go startQbitReconnect()
		} else {
			var torrents []QbitTorrent
			json.Unmarshal(body, &torrents)
			logQbit("qBit: OK — %d torrent(s) | cleanup interval: %s | max seed time: %.0fd | max ratio: %.1f",
				len(torrents), formatDuration(cfg.QbitInterval), cfg.QbitMaxSeedDays, cfg.QbitMaxRatio)
			go startQbitScheduler()
		}

	}

	if cfg.NtfyURL != "" {
		logRadarr("Radarr: ntfy notifications enabled → %s", cfg.NtfyURL)
		logSonarr("Sonarr: ntfy notifications enabled → %s", cfg.NtfyURL)
	} else {
		logRadarr("Radarr: NTFY_URL not set — upgrade notifications disabled")
		logSonarr("Sonarr: NTFY_URL not set — upgrade notifications disabled")
	}

	http.HandleFunc("/health", handleHealth)
	http.HandleFunc("/enable-prowlarr", handleEnableProwlarr)
	http.HandleFunc("/radarr-webhook", handleRadarrWebhook)
	http.HandleFunc("/sonarr-webhook", handleSonarrWebhook)

	logInfo("Listening on port %s", triggerPort)
	if err := http.ListenAndServe(":"+triggerPort, nil); err != nil {
		log.Fatalf("HTTP server error: %v", err)
	}
}
