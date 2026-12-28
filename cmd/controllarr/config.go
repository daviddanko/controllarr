package main

import (
	"bytes"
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
	PlexTracks          bool // remember audio and subtitle choices (tracks.go)

	NtfyURL        string
	NotifyMovies   bool // Radarr upgrades
	NotifyEpisodes bool // Sonarr upgrades
	NotifyQueued   bool // Cleanup put something in a collection
	NotifyDeleted  bool // Cleanup deleted something
	NotifyErrors   bool // logged errors, and connections that came back

	// Sonarr / Radarr — calendar page
	SonarrURL       string
	SonarrAPIKey    string
	SonarrPublicURL string // browser-facing URL for calendar click-through (defaults to SonarrURL)
	RadarrURL       string
	RadarrAPIKey    string
	RadarrPublicURL string // browser-facing URL for calendar click-through (defaults to RadarrURL)

	CalendarReminders bool // the envelope on days reminder emails go out
	CalendarCleanup   bool // the bin on days Cleanup deletes something

	// Cleanup
	SeerrURL             string
	SeerrAPIKey          string
	CleanupTime          timeOfDay // the rules run once a day at this time
	CleanupDelete        bool      // off: shadow mode, nothing is deleted
	CleanupOverlays      bool      // "N DAYS LEFT" on the Plex posters of queued items
	CleanupNewSeasonsFor []string  // Seerr users whose shows get new seasons by themselves; empty: off
	CleanupRules         cleanupRuleSettings

	SeerrEpisodeEmails   []string // Seerr users emailed when a new episode of a show they requested arrives; empty: off
	SeerrReminderEmails  []string // Seerr users emailed weekly about what they requested and haven't started; empty: off
	SeerrTranscodeEmails []string // Seerr users emailed when their stream starts or stops transcoding video; empty: off

	Debug bool

	// Links as settings.json has them. The fields above are what this run
	// started with; a link changed on /settings lands here and in the file,
	// and counts after a restart.
	Links configLinks
}

type configLinks struct {
	Sonarr, SonarrPublic, Radarr, RadarrPublic, Prowlarr, Seerr, Plex, Qbit, Ntfy string
}

// startLinks are the links this run started with, for "restart to apply".
var startLinks configLinks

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
		settingsProblem("Settings: %v", err)
	}
	var c Config
	if err := f.apply(&c); err != nil {
		// each bad value goes back to its default; the file is left as it
		// is so the value can be fixed there
		if errs, ok := err.(settingErrs); ok {
			for _, e := range errs {
				f = f.withDefault(e.Key)
				settingsProblem("Settings: %s in %s — %s. Using the default until it's fixed", e.Key, settingsPath, e.Msg)
			}
		}
		rewrite = false
		c = Config{}
		if err := f.apply(&c); err != nil {
			settingsProblem("Settings: %v — using all the defaults", err)
			c = Config{}
			defaultSettingsFile().apply(&c)
		}
	}
	if c.ProwlarrURL != "" && len(c.DefaultIndexerNames) == 0 {
		settingsProblem("Settings: prowlarr.url is set but prowlarr.indexers_always_on is empty — Prowlarr off")
		partOff(&c, "prowlarr")
	}
	// written back tidied and in full, so a new setting shows up in the file
	// (a part switched off for a missing key keeps its link there)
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
	for _, need := range []struct{ url, key, part, name, env string }{
		{c.ProwlarrURL, c.ProwlarrAPIKey, "prowlarr", "Prowlarr", "PROWLARR_API_KEY"},
		{c.SonarrURL, c.SonarrAPIKey, "sonarr", "Sonarr", "SONARR_API_KEY"},
		{c.RadarrURL, c.RadarrAPIKey, "radarr", "Radarr", "RADARR_API_KEY"},
		{c.SeerrURL, c.SeerrAPIKey, "seerr", "Seerr", "SEERR_API_KEY"},
		{c.PlexURL, c.PlexToken, "plex", "Plex", "PLEX_TOKEN"},
	} {
		if need.url != "" && need.key == "" {
			settingsProblem("Settings: %s.url is set but %s isn't in the env — %s off", need.part, need.env, need.name)
			partOff(&c, need.part)
		}
	}

	startLinks = c.Links
	return c
}

// partOff switches a part off for this run by clearing its link (the
// file keeps it: see Config.Links).
func partOff(c *Config, part string) {
	switch part {
	case "prowlarr":
		c.ProwlarrURL = ""
	case "sonarr":
		c.SonarrURL, c.SonarrPublicURL = "", ""
	case "radarr":
		c.RadarrURL, c.RadarrPublicURL = "", ""
	case "seerr":
		c.SeerrURL = ""
	case "plex":
		c.PlexURL = ""
	}
}
