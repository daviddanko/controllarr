package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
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

// loadConfig reads settings.json (see settings_file.go) and takes the
// secrets from the env. A bad value stops the start, naming it.
func loadConfig() Config {
	if logFilePath != "" {
		settingsPath = filepath.Join(filepath.Dir(logFilePath), "settings.json")
	}
	f, raw, rewrite, err := readSettingsFile()
	if err != nil {
		log.Fatalf("Settings: %v", err)
	}
	var c Config
	if err := f.apply(&c); err != nil {
		log.Fatalf("Settings: %s — %v", settingsPath, err)
	}
	// written back tidied and in full, so a new setting shows up in the file
	if tidy := encodeSettings(settingsFromConfig(&c)); rewrite && !bytes.Equal(tidy, raw) {
		if err := writeSettingsFile(settingsFromConfig(&c)); err != nil {
			logError("Settings: ERROR writing %s — %v", settingsPath, err)
		}
	}

	c.ProwlarrAPIKey = os.Getenv("PROWLARR_API_KEY")
	c.SonarrAPIKey = os.Getenv("SONARR_API_KEY")
	c.RadarrAPIKey = os.Getenv("RADARR_API_KEY")
	c.SeerrAPIKey = os.Getenv("SEERR_API_KEY")
	c.PlexToken = os.Getenv("PLEX_TOKEN")
	c.QbitAPIKey = os.Getenv("QBIT_API_KEY")
	for _, need := range []struct{ url, key, part, env string }{
		{c.ProwlarrURL, c.ProwlarrAPIKey, "prowlarr", "PROWLARR_API_KEY"},
		{c.SonarrURL, c.SonarrAPIKey, "sonarr", "SONARR_API_KEY"},
		{c.RadarrURL, c.RadarrAPIKey, "radarr", "RADARR_API_KEY"},
		{c.SeerrURL, c.SeerrAPIKey, "seerr", "SEERR_API_KEY"},
		{c.PlexURL, c.PlexToken, "plex", "PLEX_TOKEN"},
	} {
		if need.url != "" && need.key == "" {
			log.Fatalf("Settings: %s.url is set but %s isn't in the env", need.part, need.env)
		}
	}

	// the defaults, for the page's "Default: … Use it"
	var dc Config
	defaultSettingsFile().apply(&dc)
	settingsMu.Lock()
	for _, s := range settingsList {
		settingsDefaults[s.Key] = s.get(&dc)
	}
	settingsMu.Unlock()
	return c
}
