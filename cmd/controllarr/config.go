package main

import (
	"log"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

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
	QbitLongTag     string
	QbitLongDays    float64
	QbitLongRatio   float64
	QbitShortTag    string
	QbitShortHours  float64
	QbitShortRatio  float64

	PlexURL       string
	PlexToken     string
	PlexStopTimes []timeOfDay
	PlexStopUsers []string
	PlexStopMsg   string

	PlexTranscodeNotify bool
	PlexHistory         bool

	NtfyURL string

	// Sonarr / Radarr — calendar page
	SonarrURL       string
	SonarrAPIKey    string
	SonarrPublicURL string // browser-facing URL for calendar click-through (defaults to SonarrURL)
	RadarrURL       string
	RadarrAPIKey    string
	RadarrPublicURL string // browser-facing URL for calendar click-through (defaults to RadarrURL)

	// Cleanup (Maintainerr-style collections)
	SeerrURL        string
	SeerrAPIKey     string
	MaintainerrURL  string    // moving over: comparison, and Maintainerr's dates win
	CleanupTime     timeOfDay // the rules run once a day at this time
	CleanupDelete   bool      // off: shadow mode, nothing is deleted
	CleanupOverlays bool      // "N DAYS LEFT" on the Plex posters of queued items
	CleanupRules    cleanupRuleSettings

	Debug bool
}

type timeOfDay struct {
	hour, min int
}

// The live config. Settings saved on /settings swap in a changed copy, so
// readers always see one whole version: read it with conf(), never keep the
// pointer across a long wait.
var cfgPtr atomic.Pointer[Config]

func conf() *Config {
	if c := cfgPtr.Load(); c != nil {
		return c
	}
	return &Config{}
}

func setConf(c Config) { cfgPtr.Store(&c) }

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

	enableFor := 5 * time.Minute
	if v := os.Getenv("PROWLARR_ENABLE_DURATION_MINUTES"); v != "" {
		m, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(v), ",", "."), 64)
		if err != nil || m <= 0 {
			log.Fatalf("Invalid PROWLARR_ENABLE_DURATION_MINUTES: %v", v)
		}
		enableFor = time.Duration(m * float64(time.Minute))
	}

	c := Config{
		ProwlarrURL:         prowlarrURL,
		ProwlarrAPIKey:      apiKey,
		DefaultIndexerNames: defaultNames,
		EnableDuration:      enableFor,
		PlexStopMsg:         getEnvOrDefault("PLEX_STOP_MESSAGE", "Session stopped by an automatic task. Resume playback if you're not asleep."),
		Debug:               strings.EqualFold(os.Getenv("LOG_LEVEL"), "debug"),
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
	c.PlexTranscodeNotify = envSwitch("PLEX_TRANSCODE_NOTIFY", true)
	c.PlexHistory = envSwitch("PLEX_HISTORY", true)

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

		// Long-tagged torrents: a seed-time limit in days; -1 means unlimited.
		c.QbitLongTag = strings.TrimSpace(getEnvOrDefault("QBIT_LONG_TAG", "long"))
		longDays := getEnvOrDefault("QBIT_LONG_SEED_DAYS", "90")
		c.QbitLongDays, err = strconv.ParseFloat(longDays, 64)
		if err != nil || (c.QbitLongDays <= 0 && c.QbitLongDays != -1) {
			log.Fatalf("Invalid QBIT_LONG_SEED_DAYS: %v", longDays)
		}
		longRatio := getEnvOrDefault("QBIT_LONG_RATIO", "-1")
		c.QbitLongRatio, err = strconv.ParseFloat(longRatio, 64)
		if err != nil || (c.QbitLongRatio <= 0 && c.QbitLongRatio != -1) {
			log.Fatalf("Invalid QBIT_LONG_RATIO: %v", longRatio)
		}

		// Short-tagged torrents: a seed-time limit in hours; -1 means unlimited.
		c.QbitShortTag = strings.TrimSpace(getEnvOrDefault("QBIT_SHORT_TAG", "short"))
		shortHours := getEnvOrDefault("QBIT_SHORT_SEED_HOURS", "60")
		c.QbitShortHours, err = strconv.ParseFloat(shortHours, 64)
		if err != nil || (c.QbitShortHours <= 0 && c.QbitShortHours != -1) {
			log.Fatalf("Invalid QBIT_SHORT_SEED_HOURS: %v", shortHours)
		}
		shortRatio := getEnvOrDefault("QBIT_SHORT_RATIO", "-1")
		c.QbitShortRatio, err = strconv.ParseFloat(shortRatio, 64)
		if err != nil || (c.QbitShortRatio <= 0 && c.QbitShortRatio != -1) {
			log.Fatalf("Invalid QBIT_SHORT_RATIO: %v", shortRatio)
		}
	}

	// Sonarr / Radarr — calendar page (optional)
	c.SonarrURL = strings.TrimRight(os.Getenv("SONARR_URL"), "/")
	c.SonarrAPIKey = os.Getenv("SONARR_API_KEY")
	if c.SonarrURL != "" && c.SonarrAPIKey == "" {
		log.Fatal("SONARR_URL is set but SONARR_API_KEY is missing")
	}
	c.SonarrPublicURL = strings.TrimRight(os.Getenv("SONARR_PUBLIC_URL"), "/")
	if c.SonarrPublicURL == "" {
		c.SonarrPublicURL = c.SonarrURL
	}

	c.RadarrURL = strings.TrimRight(os.Getenv("RADARR_URL"), "/")
	c.RadarrAPIKey = os.Getenv("RADARR_API_KEY")
	if c.RadarrURL != "" && c.RadarrAPIKey == "" {
		log.Fatal("RADARR_URL is set but RADARR_API_KEY is missing")
	}
	c.RadarrPublicURL = strings.TrimRight(os.Getenv("RADARR_PUBLIC_URL"), "/")
	if c.RadarrPublicURL == "" {
		c.RadarrPublicURL = c.RadarrURL
	}

	// Cleanup (optional: on when SEERR_URL is set)
	c.SeerrURL = strings.TrimRight(os.Getenv("SEERR_URL"), "/")
	c.SeerrAPIKey = os.Getenv("SEERR_API_KEY")
	if c.SeerrURL != "" && c.SeerrAPIKey == "" {
		log.Fatal("SEERR_URL is set but SEERR_API_KEY is missing")
	}
	c.MaintainerrURL = strings.TrimRight(os.Getenv("MAINTAINERR_URL"), "/")
	c.CleanupRules = cleanupRuleSettings{
		Owner:         strings.TrimSpace(os.Getenv("CLEANUP_OWNER")),
		SharedUser:    strings.TrimSpace(os.Getenv("CLEANUP_SHARED_USER")),
		AlwaysUser:    strings.TrimSpace(os.Getenv("CLEANUP_ALWAYS_USER")),
		MovieAgeDays:  envDays("CLEANUP_MOVIE_AGE_DAYS", 30),
		MovieDelay:    envDays("CLEANUP_MOVIE_DELAY_DAYS", 30),
		WatchedDays:   envDays("CLEANUP_WATCHED_DAYS", 15),
		UnwatchedDays: envDays("CLEANUP_UNWATCHED_DAYS", 20),
		SeasonDelay:   envDays("CLEANUP_SEASON_DELAY_DAYS", 15),
	}
	c.CleanupDelete = envSwitch("CLEANUP_DELETE", false)
	c.CleanupOverlays = envSwitch("CLEANUP_OVERLAYS", true)
	at := getEnvOrDefault("CLEANUP_TIME", "01:00")
	if ts, err := parseTimes(at); err != nil || len(ts) != 1 {
		log.Fatalf("Invalid CLEANUP_TIME: %q (expected one time like 01:00)", at)
	} else {
		c.CleanupTime = ts[0]
	}

	return c
}

// envSwitch reads an on/off env var: ON or OFF (true/false, yes/no and 1/0
// work too, in any case). Unset or empty: def.
func envSwitch(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	on, ok := parseSwitch(v)
	if !ok {
		log.Fatalf("Invalid %s: %q (expected ON or OFF)", key, v)
	}
	return on
}

func parseSwitch(v string) (on, ok bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "true", "yes", "1":
		return true, true
	case "off", "false", "no", "0":
		return false, true
	}
	return false, false
}

func envDays(key string, def int) int {
	raw := getEnvOrDefault(key, strconv.Itoa(def))
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		log.Fatalf("Invalid %s: %v (whole days)", key, raw)
	}
	return n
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
