package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ── Settings: env vars you can change on /settings ────────────────────────────
//
// The env vars stay the defaults. A value changed on the page is stored in
// settings.json next to the log (keyed by its env var) and wins over the env
// var from then on, also after a restart. Setting it back to the env value
// drops it from the file. Only things that are safe to change while running
// are here; URLs, keys and on/off switches for whole parts stay env-only.
//
// A save swaps in a new Config (see conf()) and wakes the loops that sleep on
// a setting (settingsChanged), so a new interval or stop time counts at once.

type setting struct {
	Key, Label, Help string
	Part             string                          // cleanup | plex | qbit | prowlarr | general
	Kind             string                          // number | text | list | times | bool
	Unit             string                          // shown after the box
	Row, Lead        string                          // fields sharing a Row sit on one line; Lead goes before the box ("or")
	get              func(c *Config) string          // the value as the page shows it
	set              func(c *Config, v string) error // parses and sets; error = not saved
	env              func(v string) string           // the page's value as the env var spells it (nil: the same)
}

// envValue is v as it would be written in the env (LOG_LEVEL=debug, not
// true; a switch as ON or OFF).
func (s setting) envValue(v string) string {
	switch {
	case s.env != nil:
		return s.env(v)
	case s.Kind == "bool" && v == "true":
		return "ON"
	case s.Kind == "bool" && v == "false":
		return "OFF"
	}
	return v
}

var (
	settingsMu       sync.Mutex // guards the file, settingsDefaults and settingsOver
	settingsPath     string
	settingsDefaults = map[string]string{} // env value of each setting, as get() shows it
	settingsOver     = map[string]string{} // saved on the page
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
	{Key: "CLEANUP_TIME", Label: "Check the rules daily at", Help: "Then the days-left posters follow. Run now on the Cleanup page checks at once.",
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
	{Key: "CLEANUP_DELETE", Label: "Delete when due", Help: "Off: shadow mode, nothing is deleted. At most 10 a run, oldest first.",
		Part: "cleanup", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.CleanupDelete) },
		set: func(c *Config, v string) error {
			if v == "true" && c.RadarrURL == "" {
				return fmt.Errorf("needs RADARR_URL: movies are deleted through Radarr")
			}
			c.CleanupDelete = v == "true"
			return nil
		}},
	{Key: "CLEANUP_OVERLAYS", Label: "Days-left posters", Help: "Writes N DAYS LEFT on the Plex poster of everything queued. Off, or once it leaves: the original poster is back.",
		Part: "cleanup", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.CleanupOverlays) },
		set: func(c *Config, v string) error { c.CleanupOverlays = v == "true"; return nil }},
	daysSetting("CLEANUP_MOVIE_AGE_DAYS", "Movies qualify after", "On the server this long, watched or not.",
		func(c *Config) *int { return &c.CleanupRules.MovieAgeDays }),
	daysSetting("CLEANUP_MOVIE_DELAY_DAYS", "Wait before deleting movies", "Counted from the day they qualify.",
		func(c *Config) *int { return &c.CleanupRules.MovieDelay }),
	daysSetting("CLEANUP_WATCHED_DAYS", "Watched seasons qualify after", "Counted from the last watch.",
		func(c *Config) *int { return &c.CleanupRules.WatchedDays }),
	daysSetting("CLEANUP_UNWATCHED_DAYS", "Unwatched seasons qualify", "After their last episode came.",
		func(c *Config) *int { return &c.CleanupRules.UnwatchedDays }),
	daysSetting("CLEANUP_SEASON_DELAY_DAYS", "Wait before deleting seasons", "Counted from the day they qualify.",
		func(c *Config) *int { return &c.CleanupRules.SeasonDelay }),
	textSetting("cleanup", "CLEANUP_OWNER", "Shared account (Plex)", "The Plex account the shared user watches on.",
		func(c *Config) *string { return &c.CleanupRules.Owner }),
	textSetting("cleanup", "CLEANUP_SHARED_USER", "Shared user", "Requests in Seerr, watches on the owner's account. Empty: no such rule.",
		func(c *Config) *string { return &c.CleanupRules.SharedUser }),
	textSetting("cleanup", "CLEANUP_ALWAYS_USER", "Always cleaned up", "Their requests are cleaned up on schedule, watched or not. Empty: no such rule.",
		func(c *Config) *string { return &c.CleanupRules.AlwaysUser }),

	// Plex
	{Key: "PLEX_STOP_TIMES", Label: "Stop streams at", Help: "Comma-separated, e.g. 23:00, 01:30.",
		Part: "plex", Kind: "times",
		get: func(c *Config) string { return fmtTimes(c.PlexStopTimes) },
		set: func(c *Config, v string) error {
			ts, err := parseTimes(v)
			if err == nil {
				c.PlexStopTimes = ts
			}
			return err
		}},
	{Key: "PLEX_STOP_USERS", Label: "Stop streams of", Help: "Plex users, comma-separated.",
		Part: "plex", Kind: "list",
		get: func(c *Config) string { return strings.Join(c.PlexStopUsers, ", ") },
		set: func(c *Config, v string) error {
			c.PlexStopUsers = splitList(v)
			if len(c.PlexStopUsers) == 0 {
				return fmt.Errorf("at least one user")
			}
			return nil
		}},
	{Key: "PLEX_STOP_MESSAGE", Label: "Stop message", Help: "What the player shows when a stream is stopped.",
		Part: "plex", Kind: "text",
		get: func(c *Config) string { return c.PlexStopMsg },
		set: func(c *Config, v string) error {
			if c.PlexStopMsg = strings.TrimSpace(v); c.PlexStopMsg == "" {
				return fmt.Errorf("can't be empty")
			}
			return nil
		}},
	{Key: "PLEX_TRANSCODE_NOTIFY", Label: "Transcode alerts", Help: "A ntfy message when a stream transcodes video.",
		Part: "plex", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.PlexTranscodeNotify) },
		set: func(c *Config, v string) error { c.PlexTranscodeNotify = v == "true"; return nil }},

	// qBittorrent
	{Key: "QBIT_INTERVAL_HOURS", Label: "Check torrents every", Part: "qbit", Kind: "number", Unit: "hours",
		get: func(c *Config) string { return hours(c.QbitInterval) },
		set: func(c *Config, v string) error {
			f, err := parseNum(v, 0, false)
			c.QbitInterval = time.Duration(f * float64(time.Hour))
			return err
		}},
	inRow(numSetting("qbit", "QBIT_MAX_SEED_DAYS", "Untagged: seed days", "", "days", false,
		func(c *Config) *float64 { return &c.QbitMaxSeedDays }), "Untagged", ""),
	inRow(numSetting("qbit", "QBIT_MAX_RATIO", "Untagged: ratio", "", "ratio", false,
		func(c *Config) *float64 { return &c.QbitMaxRatio }), "Untagged", "or"),
	inRow(textSetting("qbit", "QBIT_LONG_TAG", "Long: tag", "", func(c *Config) *string { return &c.QbitLongTag }), "Long", ""),
	inRow(numSetting("qbit", "QBIT_LONG_SEED_DAYS", "Long: seed days", "", "days", true,
		func(c *Config) *float64 { return &c.QbitLongDays }), "Long", ""),
	inRow(numSetting("qbit", "QBIT_LONG_RATIO", "Long: ratio", "", "ratio", true,
		func(c *Config) *float64 { return &c.QbitLongRatio }), "Long", "or"),
	inRow(textSetting("qbit", "QBIT_SHORT_TAG", "Short: tag", "", func(c *Config) *string { return &c.QbitShortTag }), "Short", ""),
	inRow(numSetting("qbit", "QBIT_SHORT_SEED_HOURS", "Short: seed hours", "", "hours", true,
		func(c *Config) *float64 { return &c.QbitShortHours }), "Short", ""),
	inRow(numSetting("qbit", "QBIT_SHORT_RATIO", "Short: ratio", "", "ratio", true,
		func(c *Config) *float64 { return &c.QbitShortRatio }), "Short", "or"),

	// Prowlarr
	{Key: "PROWLARR_DEFAULT_INDEXERS", Label: "Indexers always on", Help: "Comma-separated. The others are switched on only while a search runs.",
		Part: "prowlarr", Kind: "list",
		get: func(c *Config) string { return strings.Join(c.DefaultIndexerNames, ", ") },
		set: func(c *Config, v string) error {
			c.DefaultIndexerNames = splitList(v)
			if len(c.DefaultIndexerNames) == 0 {
				return fmt.Errorf("at least one indexer")
			}
			return nil
		}},
	{Key: "PROWLARR_ENABLE_DURATION_MINUTES", Label: "Keep all indexers on for", Help: "After a search starts.",
		Part: "prowlarr", Kind: "number", Unit: "minutes",
		get: func(c *Config) string { return fmtNum(c.EnableDuration.Minutes()) },
		set: func(c *Config, v string) error {
			f, err := parseNum(v, 0, false)
			if err == nil {
				c.EnableDuration = time.Duration(f * float64(time.Minute))
			}
			return err
		}},

	// General
	{Key: "LOG_LEVEL", Label: "Debug logging", Help: "Log every step, not just what happened.",
		Part: "general", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.Debug) },
		set: func(c *Config, v string) error { c.Debug = v == "true"; return nil },
		env: func(v string) string {
			if v == "true" {
				return "debug"
			}
			return "info"
		}},
}

// settingShown says whether a setting means something here: its part is set
// up, and for transcode alerts, ntfy is too.
func settingShown(c *Config, s setting) bool {
	if s.Key == "PLEX_TRANSCODE_NOTIFY" && c.NtfyURL == "" {
		return false
	}
	switch s.Part {
	case "cleanup":
		return cleanupOn
	case "plex":
		return c.PlexURL != "" && c.PlexToken != ""
	case "qbit":
		return c.QbitURL != ""
	}
	return true
}

// ── Load / save ───────────────────────────────────────────────────────────────

// setupSettings remembers the env values and applies settings.json over them.
func setupSettings() {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	c := *conf()
	for _, s := range settingsList {
		settingsDefaults[s.Key] = s.get(&c)
	}
	if logFilePath == "" {
		return
	}
	settingsPath = filepath.Join(filepath.Dir(logFilePath), "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		return
	}
	var saved map[string]string
	if err := json.Unmarshal(raw, &saved); err != nil {
		logError("Settings: ERROR reading %s — %v (using the env vars)", settingsPath, err)
		return
	}
	var used, same []string
	for _, s := range settingsList {
		v, ok := saved[s.Key]
		if !ok {
			continue
		}
		if err := s.set(&c, v); err != nil {
			logError("Settings: %s %q in %s — %v, using the env var", s.Key, v, settingsPath, err)
			s.set(&c, settingsDefaults[s.Key])
			continue
		}
		v = s.get(&c)
		if v == settingsDefaults[s.Key] {
			// the env says the same now (compose changed to match): not an
			// override any more, so it leaves the file
			same = append(same, s.Key)
			continue
		}
		settingsOver[s.Key] = v
		used = append(used, fmt.Sprintf("%s %s (env %s)", s.Key, s.envValue(v), s.envValue(settingsDefaults[s.Key])))
	}
	setConf(c)
	if len(same) > 0 {
		if err := writeSettingsFile(settingsOver); err != nil {
			logError("Settings: ERROR saving %s — %v", settingsPath, err)
		} else {
			sort.Strings(same)
			logInfo("Settings: %s the same as the env now — dropped from %s", strings.Join(same, ", "), filepath.Base(settingsPath))
		}
	}
	if len(used) > 0 {
		sort.Strings(used)
		logInfo("Settings: %d changed on the settings page, over the env — %s", len(used), strings.Join(used, " | "))
	}
}

func writeSettingsFile(over map[string]string) error {
	if len(over) == 0 {
		// nothing differs from the env: no file at all
		if err := os.Remove(settingsPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	raw, _ := json.MarshalIndent(over, "", "  ")
	tmp := settingsPath + ".tmp"
	err := os.WriteFile(tmp, raw, 0644)
	if err == nil {
		err = os.Rename(tmp, settingsPath)
	}
	return err
}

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
	over := map[string]string{}
	for k, v := range settingsOver {
		over[k] = v
	}
	for _, s := range settingsList {
		if v := s.get(&c); v == settingsDefaults[s.Key] {
			delete(over, s.Key)
		} else if settingShown(&old, s) {
			over[s.Key] = v
		}
	}
	if settingsPath != "" {
		if err := writeSettingsFile(over); err != nil {
			errs[""] = "couldn't save: " + err.Error()
			return errs, nil
		}
	}
	settingsOver = over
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
