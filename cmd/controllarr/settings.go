package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ── Settings you can change on /settings ──────────────────────────────────────
//
// The ones safe to change while running. A save writes all of settings.json
// (settings_file.go) back, swaps in a new Config (see conf()) and wakes the
// loops that sleep on a setting (settingsChanged), so a new time counts at
// once. A link is saved but counts after a restart; secrets stay in the env.
// Key is the setting's name in settings.json.

type setting struct {
	Key, Label, Help string
	Part             string                          // cleanup | plex | qbit | prowlarr | general
	Kind             string                          // number | text | list | times | bool
	Unit             string                          // shown after the box
	Row, Lead        string                          // fields sharing a Row sit on one line; Lead goes before the box ("or")
	get              func(c *Config) string          // the value as the page shows it
	set              func(c *Config, v string) error // parses and sets; error = not saved
	note             func(c *Config) string          // a line under the box that depends on the state (nil: none)
}

var (
	settingsMu       sync.Mutex // guards the file and settingsDefaults
	settingsPath     string
	settingsDefaults = map[string]string{} // each setting's default, as get() shows it
	settingsBumpMu   sync.Mutex
	settingsBump     = make(chan struct{})
)

// settingsChanged is closed when settings are saved; take a fresh one after.
func settingsChanged() <-chan struct{} {
	settingsBumpMu.Lock()
	defer settingsBumpMu.Unlock()
	return settingsBump
}

func bumpSettings() {
	settingsBumpMu.Lock()
	close(settingsBump)
	settingsBump = make(chan struct{})
	settingsBumpMu.Unlock()
}

// ── Parsers ───────────────────────────────────────────────────────────────────

func fmtNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func parseNum(v string, min float64, allowUnlimited bool) (float64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(strings.ReplaceAll(v, ",", ".")), 64)
	switch {
	case err != nil:
		return 0, fmt.Errorf("not a number")
	case allowUnlimited && f == -1:
		return f, nil
	case f < min || (min == 0 && f <= 0):
		if allowUnlimited {
			return 0, fmt.Errorf("must be above 0, or -1 for no limit")
		}
		return 0, fmt.Errorf("must be above 0")
	}
	return f, nil
}

func parseDays(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("whole days, 0 or more")
	}
	return n, nil
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseTimes(v string) ([]timeOfDay, error) {
	var out []timeOfDay
	for _, t := range splitList(v) {
		h, m, ok := strings.Cut(t, ":")
		hh, err1 := strconv.Atoi(h)
		mm, err2 := strconv.Atoi(m)
		if !ok || err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
			return nil, fmt.Errorf("%q isn't a time like 23:00", t)
		}
		out = append(out, timeOfDay{hh, mm})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one time")
	}
	return out, nil
}

func fmtTimes(ts []timeOfDay) string {
	var s []string
	for _, t := range ts {
		s = append(s, fmt.Sprintf("%02d:%02d", t.hour, t.min))
	}
	return strings.Join(s, ", ")
}

func hours(d time.Duration) string { return fmtNum(d.Hours()) }

// ── The settings ──────────────────────────────────────────────────────────────

func daysSetting(key, label, help string, field func(c *Config) *int) setting {
	return setting{Key: key, Label: label, Help: help, Part: "cleanup", Kind: "number", Unit: "days",
		get: func(c *Config) string { return strconv.Itoa(*field(c)) },
		set: func(c *Config, v string) error {
			n, err := parseDays(v)
			*field(c) = n
			return err
		}}
}

func textSetting(part, key, label, help string, field func(c *Config) *string) setting {
	return setting{Key: key, Label: label, Help: help, Part: part, Kind: "text",
		get: func(c *Config) string { return *field(c) },
		set: func(c *Config, v string) error { *field(c) = strings.TrimSpace(v); return nil }}
}

// linkSetting is a link in the Connections card. It's saved to the file and
// counts after a restart (the running part keeps its link till then). env is
// the API key it needs, shown as there or missing.
func linkSetting(key, label, help, env string, field func(l *configLinks) *string) setting {
	return setting{Key: key, Label: label, Help: help, Part: "links", Kind: "link",
		get: func(c *Config) string { return *field(&c.Links) },
		set: func(c *Config, v string) error {
			v = trimURL(v)
			if v != "" && !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
				return fmt.Errorf("a link starts with http:// or https://")
			}
			*field(&c.Links) = v
			return nil
		},
		note: func(c *Config) string {
			v := *field(&c.Links)
			var n []string
			if v != *field(&startLinks) {
				n = append(n, "Saved — restart controllarr to use it.")
			}
			if env != "" && v != "" {
				if os.Getenv(env) != "" {
					n = append(n, env+" ✓")
				} else {
					n = append(n, env+" is missing in the env, so this part stays off.")
				}
			}
			return strings.Join(n, " ")
		}}
}

// inRow puts s on one line with the other fields of that row.
func inRow(s setting, row, lead string) setting { s.Row, s.Lead = row, lead; return s }

func numSetting(part, key, label, help, unit string, unlimited bool, field func(c *Config) *float64) setting {
	return setting{Key: key, Label: label, Help: help, Part: part, Kind: "number", Unit: unit,
		get: func(c *Config) string { return fmtNum(*field(c)) },
		set: func(c *Config, v string) error {
			f, err := parseNum(v, 0, unlimited)
			if err == nil {
				*field(c) = f
			}
			return err
		}}
}

var settingsList = []setting{
	// Cleanup
	{Key: "cleanup.time", Label: "Check the rules daily at", Help: "Then the days-left posters follow. Run now on the Cleanup page checks at once.",
		Part: "cleanup", Kind: "times",
		get: func(c *Config) string { return fmtTimes([]timeOfDay{c.CleanupTime}) },
		set: func(c *Config, v string) error {
			ts, err := parseTimes(v)
			if err == nil && len(ts) != 1 {
				err = fmt.Errorf("one time, like 01:00")
			}
			if err == nil {
				c.CleanupTime = ts[0]
			}
			return err
		}},
	{Key: "cleanup.delete", Label: "Delete when due", Help: "Off: shadow mode, nothing is deleted. At most 10 a run, oldest first.",
		Part: "cleanup", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.CleanupDelete) },
		set: func(c *Config, v string) error {
			if v == "true" && c.RadarrURL == "" {
				return fmt.Errorf("needs radarr.url in settings.json: movies are deleted through Radarr")
			}
			c.CleanupDelete = v == "true"
			return nil
		}},
	{Key: "cleanup.days_left_posters", Label: "Days-left posters", Help: "Writes N DAYS LEFT on the Plex poster of everything queued. Off, or once it leaves: the original poster is back.",
		Part: "cleanup", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.CleanupOverlays) },
		set: func(c *Config, v string) error { c.CleanupOverlays = v == "true"; return nil }},
	daysSetting("cleanup.movie_age_days", "Movies qualify after", "On the server this long, watched or not.",
		func(c *Config) *int { return &c.CleanupRules.MovieAgeDays }),
	daysSetting("cleanup.movie_delay_days", "Wait before deleting movies", "Counted from the day they qualify.",
		func(c *Config) *int { return &c.CleanupRules.MovieDelay }),
	daysSetting("cleanup.season_age_days", "Seasons qualify after", "Counted from the last watch, or from the last episode if nobody watched.",
		func(c *Config) *int { return &c.CleanupRules.SeasonAgeDays }),
	daysSetting("cleanup.season_delay_days", "Wait before deleting seasons", "Counted from the day they qualify.",
		func(c *Config) *int { return &c.CleanupRules.SeasonDelay }),
	textSetting("cleanup", "cleanup.owner", "Shared account (Plex)", "The Plex account the shared user watches on.",
		func(c *Config) *string { return &c.CleanupRules.Owner }),
	textSetting("cleanup", "cleanup.shared_user", "Shared user", "Requests in Seerr, watches on the owner's account. Empty: no such rule.",
		func(c *Config) *string { return &c.CleanupRules.SharedUser }),
	textSetting("cleanup", "cleanup.always_user", "Always cleaned up", "Their requests are cleaned up on schedule, watched or not. Empty: no such rule.",
		func(c *Config) *string { return &c.CleanupRules.AlwaysUser }),
	{Key: "cleanup.new_seasons_for", Label: "New seasons by themselves for",
		Help: "Seerr users, comma-separated. Shows they requested download new seasons on their own; anyone else's wait until they request the next one. Empty: off, Sonarr is left as it is.",
		Part: "cleanup", Kind: "list",
		get: func(c *Config) string { return strings.Join(c.CleanupNewSeasonsFor, ", ") },
		set: func(c *Config, v string) error { c.CleanupNewSeasonsFor = splitList(v); return nil }},
	{Key: "seerr.episode_emails", Label: "New-episode emails for",
		Help: "When Sonarr adds an episode of a show they requested, they get Seerr's \"available\" email for it, sent with Seerr's email settings (Seerr's own email still covers a requested season's first episodes). Nobody: off.",
		Part: "cleanup", Kind: "seerrusers",
		get: func(c *Config) string { return strings.Join(c.SeerrEpisodeEmails, ", ") },
		set: func(c *Config, v string) error { c.SeerrEpisodeEmails = splitList(v); return nil }},

	// Plex
	{Key: "plex.stop_times", Label: "Stop streams at", Help: "Comma-separated, e.g. 23:00, 01:30. Empty: never.",
		Part: "plex", Kind: "times",
		get: func(c *Config) string { return fmtTimes(c.PlexStopTimes) },
		set: func(c *Config, v string) error {
			if len(splitList(v)) == 0 {
				c.PlexStopTimes = nil
				return nil
			}
			ts, err := parseTimes(v)
			if err == nil {
				c.PlexStopTimes = ts
			}
			return err
		}},
	{Key: "plex.stop_users", Label: "Stop streams of", Help: "Plex users, comma-separated. Empty: nobody.",
		Part: "plex", Kind: "list",
		get: func(c *Config) string { return strings.Join(c.PlexStopUsers, ", ") },
		set: func(c *Config, v string) error { c.PlexStopUsers = splitList(v); return nil }},
	{Key: "plex.stop_message", Label: "Stop message", Help: "What the player shows when a stream is stopped.",
		Part: "plex", Kind: "text",
		get: func(c *Config) string { return c.PlexStopMsg },
		set: func(c *Config, v string) error {
			if c.PlexStopMsg = strings.TrimSpace(v); c.PlexStopMsg == "" {
				return fmt.Errorf("can't be empty")
			}
			return nil
		}},
	{Key: "plex.transcode_alerts", Label: "Transcode alerts", Help: "A ntfy message when a stream transcodes video.",
		Part: "plex", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.PlexTranscodeNotify) },
		set: func(c *Config, v string) error { c.PlexTranscodeNotify = v == "true"; return nil }},

	// qBittorrent
	{Key: "qbittorrent.interval_hours", Label: "Check torrents every", Part: "qbit", Kind: "number", Unit: "hours",
		get: func(c *Config) string { return hours(c.QbitInterval) },
		set: func(c *Config, v string) error {
			f, err := parseNum(v, 0, false)
			c.QbitInterval = time.Duration(f * float64(time.Hour))
			return err
		}},
	inRow(numSetting("qbit", "qbittorrent.untagged.seed_days", "Untagged: seed days", "", "days", false,
		func(c *Config) *float64 { return &c.QbitMaxSeedDays }), "Untagged", ""),
	inRow(numSetting("qbit", "qbittorrent.untagged.ratio", "Untagged: ratio", "", "ratio", false,
		func(c *Config) *float64 { return &c.QbitMaxRatio }), "Untagged", "or"),
	inRow(textSetting("qbit", "qbittorrent.long.tag", "Long: tag", "", func(c *Config) *string { return &c.QbitLongTag }), "Long", ""),
	inRow(numSetting("qbit", "qbittorrent.long.seed_days", "Long: seed days", "", "days", true,
		func(c *Config) *float64 { return &c.QbitLongDays }), "Long", ""),
	inRow(numSetting("qbit", "qbittorrent.long.ratio", "Long: ratio", "", "ratio", true,
		func(c *Config) *float64 { return &c.QbitLongRatio }), "Long", "or"),
	inRow(textSetting("qbit", "qbittorrent.short.tag", "Short: tag", "", func(c *Config) *string { return &c.QbitShortTag }), "Short", ""),
	inRow(numSetting("qbit", "qbittorrent.short.seed_hours", "Short: seed hours", "", "hours", true,
		func(c *Config) *float64 { return &c.QbitShortHours }), "Short", ""),
	inRow(numSetting("qbit", "qbittorrent.short.ratio", "Short: ratio", "", "ratio", true,
		func(c *Config) *float64 { return &c.QbitShortRatio }), "Short", "or"),

	// Prowlarr
	{Key: "prowlarr.indexers_always_on", Label: "Indexers always on", Help: "Comma-separated. The others are switched on only while a search runs.",
		Part: "prowlarr", Kind: "list",
		get: func(c *Config) string { return strings.Join(c.DefaultIndexerNames, ", ") },
		set: func(c *Config, v string) error {
			c.DefaultIndexerNames = splitList(v)
			if len(c.DefaultIndexerNames) == 0 {
				return fmt.Errorf("at least one indexer")
			}
			return nil
		}},
	{Key: "prowlarr.all_on_minutes", Label: "Keep all indexers on for", Help: "After a search starts.",
		Part: "prowlarr", Kind: "number", Unit: "minutes",
		get: func(c *Config) string { return fmtNum(c.EnableDuration.Minutes()) },
		set: func(c *Config, v string) error {
			f, err := parseNum(v, 0, false)
			if err == nil {
				c.EnableDuration = time.Duration(f * float64(time.Minute))
			}
			return err
		}},

	// Connections
	linkSetting("sonarr.url", "Sonarr", "e.g. http://sonarr:8989", "SONARR_API_KEY", func(l *configLinks) *string { return &l.Sonarr }),
	linkSetting("sonarr.public_url", "Sonarr in the browser", "For the calendar's links, if not the one above.", "", func(l *configLinks) *string { return &l.SonarrPublic }),
	linkSetting("radarr.url", "Radarr", "e.g. http://radarr:7878", "RADARR_API_KEY", func(l *configLinks) *string { return &l.Radarr }),
	linkSetting("radarr.public_url", "Radarr in the browser", "For the calendar's links, if not the one above.", "", func(l *configLinks) *string { return &l.RadarrPublic }),
	linkSetting("prowlarr.url", "Prowlarr", "e.g. http://prowlarr:9696", "PROWLARR_API_KEY", func(l *configLinks) *string { return &l.Prowlarr }),
	linkSetting("seerr.url", "Seerr", "Turns on Cleanup (with Plex and Sonarr).", "SEERR_API_KEY", func(l *configLinks) *string { return &l.Seerr }),
	linkSetting("plex.url", "Plex", "e.g. http://plex:32400", "PLEX_TOKEN", func(l *configLinks) *string { return &l.Plex }),
	linkSetting("qbittorrent.url", "qBittorrent", "e.g. http://qbittorrent:8080", "", func(l *configLinks) *string { return &l.Qbit }),
	linkSetting("ntfy.url", "ntfy", "The full topic link, e.g. https://ntfy.example.com/media", "", func(l *configLinks) *string { return &l.Ntfy }),
	linkSetting("cleanup.maintainerr_url", "Maintainerr", "Only while moving over: compare with its collections and take its dates.", "", func(l *configLinks) *string { return &l.Maintainerr }),

	// General
	{Key: "debug", Label: "Debug logging", Help: "Log every step, not just what happened.",
		Part: "general", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.Debug) },
		set: func(c *Config, v string) error { c.Debug = v == "true"; return nil }},
}

// settingShown says whether a setting means something here: its part is set
// up, and for transcode alerts, ntfy is too.
func settingShown(c *Config, s setting) bool {
	if s.Key == "plex.transcode_alerts" && c.NtfyURL == "" {
		return false
	}
	if s.Key == "seerr.episode_emails" { // needs Seerr and Sonarr, not the rest of Cleanup
		return c.SeerrURL != "" && c.SonarrURL != ""
	}
	switch s.Part {
	case "cleanup":
		return cleanupOn
	case "plex":
		return c.PlexURL != "" && c.PlexToken != ""
	case "qbit":
		return c.QbitURL != ""
	case "prowlarr":
		return c.ProwlarrURL != ""
	case "links":
		return true
	}
	return true
}

// ── Load / save ───────────────────────────────────────────────────────────────

// saveSettings applies the page's values. All or nothing: any bad value and
// nothing changes. Returns the errors by key, and the keys that changed.
func saveSettings(form func(key string) (string, bool)) (map[string]string, []string) {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	old := *conf()
	c := old
	errs := map[string]string{}
	var changed []string
	for _, s := range settingsList {
		if !settingShown(&old, s) {
			continue
		}
		v, ok := form(s.Key)
		if !ok {
			continue
		}
		if err := s.set(&c, v); err != nil {
			errs[s.Key] = err.Error()
			continue
		}
		if s.get(&c) != s.get(&old) {
			changed = append(changed, s.Key)
		}
	}
	if len(errs) > 0 || len(changed) == 0 {
		return errs, nil
	}
	if err := writeSettingsFile(settingsFromConfig(&c)); err != nil {
		errs[""] = "couldn't save: " + err.Error()
		return errs, nil
	}
	setConf(c)

	var parts []string
	for _, s := range settingsList {
		for _, k := range changed {
			if k == s.Key {
				parts = append(parts, fmt.Sprintf("%s %s → %s", s.Key, s.get(&old), s.get(&c)))
			}
		}
	}
	logInfo("Settings: changed on the settings page — %s", strings.Join(parts, " | "))
	if c.CleanupRules != old.CleanupRules {
		cleanupRulesChanged(c.CleanupRules)
	}
	bumpSettings()
	return nil, changed
}
