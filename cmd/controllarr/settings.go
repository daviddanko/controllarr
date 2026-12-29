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
	Part             string                          // calendar | cleanup | seerr | plex | qbit | prowlarr | notify | links | general
	Kind             string                          // number | text | times | bool | link | pick
	Pick             string                          // pick: whose list, see settings_choices.go
	One              bool                            // pick: a single name, not several
	Unit             string                          // shown after the box
	Row, Lead        string                          // fields sharing a Row sit on one line; Lead goes before the box ("or")
	get              func(c *Config) string          // the value as the page shows it
	set              func(c *Config, v string) error // parses and sets; error = not saved
	note             func(c *Config) string          // a line under the box that depends on the state (nil: none)
}

var (
	settingsMu     sync.Mutex // guards the file
	settingsPath   string
	settingsBumpMu sync.Mutex
	settingsBump   = make(chan struct{})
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
		return 0, fmt.Errorf("must be a number")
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
		return 0, fmt.Errorf("must be a whole number, 0 or more")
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
			return nil, fmt.Errorf("%q isn't a valid time, use e.g. 23:00", t)
		}
		out = append(out, timeOfDay{hh, mm})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("enter at least one time")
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
				return fmt.Errorf("must start with http:// or https://")
			}
			*field(&c.Links) = v
			return nil
		},
		note: func(c *Config) string {
			v := *field(&c.Links)
			var n []string
			if v != *field(&startLinks) {
				n = append(n, "Restart to apply.")
			}
			if env != "" && v != "" {
				if os.Getenv(env) != "" {
					n = append(n, env+" ✓")
				} else {
					n = append(n, env+" is missing, so this connection is off.")
				}
			}
			return strings.Join(n, " ")
		}}
}

// notifySetting is one kind of ntfy message, on or off.
func notifySetting(key, label, help string, field func(c *Config) *bool) setting {
	return switchSetting("notify", key, label, help, field)
}

func switchSetting(part, key, label, help string, field func(c *Config) *bool) setting {
	return setting{Key: key, Label: label, Help: help, Part: part, Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(*field(c)) },
		set: func(c *Config, v string) error { *field(c) = v == "true"; return nil }}
}

// pickOne makes a text setting a picker of a single name.
func pickOne(s setting, list string) setting { s.Kind, s.Pick, s.One = "pick", list, true; return s }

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
	// Calendar
	switchSetting("calendar", "calendar.reminder_icons", "Reminder icons", "Show an envelope on days when weekly reminders are emailed.",
		func(c *Config) *bool { return &c.CalendarReminders }),
	switchSetting("calendar", "calendar.cleanup_icons", "Cleanup icons", "Show a bin on days when Cleanup deletes something.",
		func(c *Config) *bool { return &c.CalendarCleanup }),

	// Cleanup
	{Key: "cleanup.delete", Label: "Delete when due", Help: "Up to 10 items per run. When off, nothing is deleted (shadow mode).",
		Part: "cleanup", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.CleanupDelete) },
		set: func(c *Config, v string) error {
			if v == "true" && c.RadarrURL == "" {
				return fmt.Errorf("connect Radarr first: movies are deleted through it")
			}
			c.CleanupDelete = v == "true"
			return nil
		}},
	{Key: "cleanup.time", Label: "Daily check time", Help: "When the rules are checked. Days-left posters update right after.",
		Part: "cleanup", Kind: "times",
		get: func(c *Config) string { return fmtTimes([]timeOfDay{c.CleanupTime}) },
		set: func(c *Config, v string) error {
			ts, err := parseTimes(v)
			if err == nil && len(ts) != 1 {
				err = fmt.Errorf("enter a single time, e.g. 01:00")
			}
			if err == nil {
				c.CleanupTime = ts[0]
			}
			return err
		}},
	{Key: "cleanup.days_left_posters", Label: "Days-left posters", Help: "Show N DAYS LEFT on the Plex posters of queued items.",
		Part: "cleanup", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.CleanupOverlays) },
		set: func(c *Config, v string) error { c.CleanupOverlays = v == "true"; return nil }},
	daysSetting("cleanup.movie_age_days", "Movies qualify after", "Counted from when they were added, watched or not.",
		func(c *Config) *int { return &c.CleanupRules.MovieAgeDays }),
	daysSetting("cleanup.movie_delay_days", "Delete movies after", "Counted from when they qualify.",
		func(c *Config) *int { return &c.CleanupRules.MovieDelay }),
	daysSetting("cleanup.season_age_days", "Seasons qualify after", "Counted from the last watch, or from the last episode added if never watched.",
		func(c *Config) *int { return &c.CleanupRules.SeasonAgeDays }),
	daysSetting("cleanup.season_delay_days", "Delete seasons after", "Counted from when they qualify.",
		func(c *Config) *int { return &c.CleanupRules.SeasonDelay }),
	pickOne(textSetting("cleanup", "cleanup.owner", "Shared Plex account", "The account the shared user watches on.",
		func(c *Config) *string { return &c.CleanupRules.Owner }), "plex-users"),
	pickOne(textSetting("cleanup", "cleanup.shared_user", "Shared user", "The Seerr user who watches on the shared account.",
		func(c *Config) *string { return &c.CleanupRules.SharedUser }), "seerr-users"),

	// Seerr
	{Key: "cleanup.new_seasons_for", Label: "Automatic new seasons",
		Help: "New seasons of shows these users requested are requested for them in Seerr. Shows nobody requested count as the first user's. Everyone else requests each new season. If empty, Sonarr's own new-season settings are left alone.",
		Part: "seerr", Kind: "pick", Pick: "seerr-users",
		get: func(c *Config) string { return strings.Join(c.CleanupNewSeasonsFor, ", ") },
		set: func(c *Config, v string) error { c.CleanupNewSeasonsFor = splitList(v); return nil }},
	{Key: "seerr.episode_emails", Label: "New episode emails",
		Help: "Email these users when a show they requested gets new episodes.",
		Part: "seerr", Kind: "pick", Pick: "seerr-users",
		get: func(c *Config) string { return strings.Join(c.SeerrEpisodeEmails, ", ") },
		set: func(c *Config, v string) error { c.SeerrEpisodeEmails = splitList(v); return nil }},
	{Key: "seerr.reminder_emails", Label: "Weekly reminder emails",
		Help: "Email these users about titles they requested or are interested in but haven't started: a week after download, then weekly.",
		Part: "seerr", Kind: "pick", Pick: "seerr-users",
		get: func(c *Config) string { return strings.Join(c.SeerrReminderEmails, ", ") },
		set: func(c *Config, v string) error { c.SeerrReminderEmails = splitList(v); return nil }},
	{Key: "seerr.transcode_emails", Label: "Transcode emails",
		Help: "Email these users when their stream starts or stops transcoding video.",
		Part: "seerr", Kind: "pick", Pick: "seerr-users",
		get: func(c *Config) string { return strings.Join(c.SeerrTranscodeEmails, ", ") },
		set: func(c *Config, v string) error { c.SeerrTranscodeEmails = splitList(v); return nil }},

	// Plex
	{Key: "plex.stop_times", Label: "Stop times", Help: "When streams are stopped, comma-separated, e.g. 23:00, 01:30. Leave empty to turn off.",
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
	{Key: "plex.stop_users", Label: "Users to stop", Help: "Whose streams are stopped. Leave empty to turn off.",
		Part: "plex", Kind: "pick", Pick: "plex-accounts",
		get: func(c *Config) string { return strings.Join(c.PlexStopUsers, ", ") },
		set: func(c *Config, v string) error { c.PlexStopUsers = splitList(v); return nil }},
	{Key: "plex.stop_message", Label: "Stop message", Help: "Shown on the player when a stream is stopped.",
		Part: "plex", Kind: "text",
		get: func(c *Config) string { return c.PlexStopMsg },
		set: func(c *Config, v string) error {
			if c.PlexStopMsg = strings.TrimSpace(v); c.PlexStopMsg == "" {
				return fmt.Errorf("can't be empty")
			}
			return nil
		}},

	{Key: "plex.remember_tracks", Label: "Remember audio and subtitle choices",
		Help: "A track changed in one episode is also used for the show's later episodes, per Plex user. Turn off Plex-Auto-Languages first.",
		Part: "plex", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.PlexTracks) },
		set: func(c *Config, v string) error { c.PlexTracks = v == "true"; return nil }},

	// qBittorrent
	{Key: "qbittorrent.interval_hours", Label: "Check torrents every", Part: "qbit", Kind: "number", Unit: "hours",
		get: func(c *Config) string { return hours(c.QbitInterval) },
		set: func(c *Config, v string) error {
			f, err := parseNum(v, 0, false)
			c.QbitInterval = time.Duration(f * float64(time.Hour))
			return err
		}},
	inRow(numSetting("qbit", "qbittorrent.untagged.seed_days", "Normal: seed days", "", "days", false,
		func(c *Config) *float64 { return &c.QbitMaxSeedDays }), "Untagged", ""),
	inRow(numSetting("qbit", "qbittorrent.untagged.ratio", "Normal: ratio", "", "ratio", false,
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
	{Key: "prowlarr.indexers_always_on", Label: "Always-on indexers", Help: "All others turn on only for searches.",
		Part: "prowlarr", Kind: "pick", Pick: "indexers",
		get: func(c *Config) string { return strings.Join(c.DefaultIndexerNames, ", ") },
		set: func(c *Config, v string) error {
			c.DefaultIndexerNames = splitList(v)
			if len(c.DefaultIndexerNames) == 0 {
				return fmt.Errorf("choose at least one indexer")
			}
			return nil
		}},
	{Key: "prowlarr.all_on_minutes", Label: "Turn extra indexers off after", Help: "Counted from when a search starts.",
		Part: "prowlarr", Kind: "number", Unit: "minutes",
		get: func(c *Config) string { return fmtNum(c.EnableDuration.Minutes()) },
		set: func(c *Config, v string) error {
			f, err := parseNum(v, 0, false)
			if err == nil {
				c.EnableDuration = time.Duration(f * float64(time.Minute))
			}
			return err
		}},

	// Notifications
	notifySetting("ntfy.movie_upgrades", "Movie upgrades", "When Radarr replaces a movie with a better file.",
		func(c *Config) *bool { return &c.NotifyMovies }),
	notifySetting("ntfy.episode_upgrades", "Episode upgrades", "When Sonarr replaces an episode with a better file.",
		func(c *Config) *bool { return &c.NotifyEpisodes }),
	notifySetting("plex.transcode_alerts", "Transcodes", "When a stream starts or stops transcoding video.",
		func(c *Config) *bool { return &c.PlexTranscodeNotify }),
	notifySetting("ntfy.cleanup_queued", "Added to Cleanup", "What each daily check added, and when it will be deleted.",
		func(c *Config) *bool { return &c.NotifyQueued }),
	notifySetting("ntfy.cleanup_deleted", "Deleted by Cleanup", "What was deleted, and how much space it freed.",
		func(c *Config) *bool { return &c.NotifyDeleted }),
	notifySetting("ntfy.errors", "Errors", "When something fails, and when a lost connection is restored.",
		func(c *Config) *bool { return &c.NotifyErrors }),

	// Connections
	linkSetting("sonarr.url", "Sonarr", "e.g. http://sonarr:8989", "SONARR_API_KEY", func(l *configLinks) *string { return &l.Sonarr }),
	linkSetting("sonarr.public_url", "Sonarr browser link", "Used for calendar links, if different.", "", func(l *configLinks) *string { return &l.SonarrPublic }),
	linkSetting("radarr.url", "Radarr", "e.g. http://radarr:7878", "RADARR_API_KEY", func(l *configLinks) *string { return &l.Radarr }),
	linkSetting("radarr.public_url", "Radarr browser link", "Used for calendar links, if different.", "", func(l *configLinks) *string { return &l.RadarrPublic }),
	linkSetting("prowlarr.url", "Prowlarr", "e.g. http://prowlarr:9696", "PROWLARR_API_KEY", func(l *configLinks) *string { return &l.Prowlarr }),
	linkSetting("seerr.url", "Seerr", "Needed for Cleanup, along with Plex and Sonarr.", "SEERR_API_KEY", func(l *configLinks) *string { return &l.Seerr }),
	linkSetting("plex.url", "Plex", "e.g. http://plex:32400", "PLEX_TOKEN", func(l *configLinks) *string { return &l.Plex }),
	linkSetting("qbittorrent.url", "qBittorrent", "e.g. http://qbittorrent:8080", "", func(l *configLinks) *string { return &l.Qbit }),
	linkSetting("ntfy.url", "ntfy", "The full topic link, e.g. https://ntfy.example.com/media", "", func(l *configLinks) *string { return &l.Ntfy }),

	// General
	{Key: "debug", Label: "Debug logging", Help: "Log every step, not just the results.",
		Part: "general", Kind: "bool",
		get: func(c *Config) string { return strconv.FormatBool(c.Debug) },
		set: func(c *Config, v string) error { c.Debug = v == "true"; return nil }},
}

// settingShown says whether a setting means something here: its part is set
// up, and for a notification, both ntfy and the part it's about are.
func settingShown(c *Config, s setting) bool {
	if s.Part == "notify" {
		if c.NtfyURL == "" {
			return false
		}
		switch s.Key {
		case "ntfy.movie_upgrades":
			return c.RadarrURL != ""
		case "ntfy.episode_upgrades":
			return c.SonarrURL != ""
		case "plex.transcode_alerts":
			return c.PlexURL != "" && c.PlexToken != ""
		case "ntfy.cleanup_queued", "ntfy.cleanup_deleted":
			return cleanupOn
		}
		return true
	}
	switch s.Part {
	case "calendar":
		if s.Key == "calendar.reminder_icons" {
			return c.SeerrURL != "" && c.PlexURL != "" && c.PlexToken != ""
		}
		return cleanupOn
	case "cleanup":
		return cleanupOn
	case "seerr": // reminders and transcodes: Seerr and Plex; new-episode emails: Seerr and Sonarr
		if s.Key == "cleanup.new_seasons_for" { // done by Cleanup's daily check
			return cleanupOn
		}
		if s.Key == "seerr.reminder_emails" || s.Key == "seerr.transcode_emails" {
			return c.SeerrURL != "" && c.PlexURL != "" && c.PlexToken != ""
		}
		return c.SeerrURL != "" && c.SonarrURL != ""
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
