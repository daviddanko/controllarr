package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// ── settings.json: everything but the secrets ─────────────────────────────────
//
// The links, names and rules live in /config/settings.json. On the
// first start controllarr writes it with the defaults: the links and names
// empty (a part with no link is off), everything else as it's best used. The
// env keeps only TZ and the secrets (API keys, the Plex token).
//
// Edit the file and restart, or change the live settings on /settings, which
// writes the file back. A value the file leaves out takes its default, and
// the file is written again in full, so new settings show up in it.

type settingsFile struct {
	Calendar calendarSettings `json:"calendar"`
	Sonarr   linkPublic       `json:"sonarr"`
	Radarr   linkPublic       `json:"radarr"`
	Prowlarr prowlarrSettings `json:"prowlarr"`
	Seerr    seerrSettings    `json:"seerr"`
	Plex     plexSettings     `json:"plex"`
	Cleanup  cleanupSettings  `json:"cleanup"`
	Qbit     qbitSettings     `json:"qbittorrent"`
	Ntfy     ntfySettings     `json:"ntfy"`
	Debug    bool             `json:"debug"`
}

type calendarSettings struct {
	ReminderIcons bool `json:"reminder_icons"`
	CleanupIcons  bool `json:"cleanup_icons"`
}

// ntfySettings: the link, and which messages go out. Transcode alerts have
// their switch under plex, where it was before the others came.
type ntfySettings struct {
	URL             string `json:"url"`
	MovieUpgrades   bool   `json:"movie_upgrades"`
	EpisodeUpgrades bool   `json:"episode_upgrades"`
	CleanupQueued   bool   `json:"cleanup_queued"`
	CleanupDeleted  bool   `json:"cleanup_deleted"`
	Errors          bool   `json:"errors"`
}

type seerrSettings struct {
	URL             string   `json:"url"`
	EpisodeEmails   []string `json:"episode_emails"`   // Seerr users told about each new episode of what they requested
	ReminderEmails  []string `json:"reminder_emails"`  // Seerr users reminded weekly of what they requested and haven't started
	TranscodeEmails []string `json:"transcode_emails"` // Seerr users told when their stream starts or stops transcoding video
}

type linkPublic struct {
	URL       string `json:"url"`
	PublicURL string `json:"public_url"` // the browser's link, if not url
}

type prowlarrSettings struct {
	URL              string   `json:"url"`
	IndexersAlwaysOn []string `json:"indexers_always_on"`
	AllOnMinutes     float64  `json:"all_on_minutes"`
}

type plexSettings struct {
	URL             string   `json:"url"`
	StopTimes       []string `json:"stop_times"`
	StopUsers       []string `json:"stop_users"`
	StopMessage     string   `json:"stop_message"`
	TranscodeAlerts bool     `json:"transcode_alerts"`
	History         bool     `json:"history"`
	RememberTracks  bool     `json:"remember_tracks"`
}

type cleanupSettings struct {
	Time            string   `json:"time"`
	Delete          bool     `json:"delete"`
	DaysLeftPosters bool     `json:"days_left_posters"`
	MovieAgeDays    int      `json:"movie_age_days"`
	MovieDelayDays  int      `json:"movie_delay_days"`
	SeasonAgeDays   int      `json:"season_age_days"`
	SeasonDelayDays int      `json:"season_delay_days"`
	Owner           string   `json:"owner"`
	SharedUser      string   `json:"shared_user"`
	AlwaysUser      string   `json:"always_user"`
	NewSeasonsFor   []string `json:"new_seasons_for"`
}

type qbitSettings struct {
	URL           string  `json:"url"`
	IntervalHours float64 `json:"interval_hours"`
	Untagged      struct {
		SeedDays float64 `json:"seed_days"`
		Ratio    float64 `json:"ratio"`
	} `json:"untagged"`
	Long struct {
		Tag      string  `json:"tag"`
		SeedDays float64 `json:"seed_days"`
		Ratio    float64 `json:"ratio"`
	} `json:"long"`
	Short struct {
		Tag       string  `json:"tag"`
		SeedHours float64 `json:"seed_hours"`
		Ratio     float64 `json:"ratio"`
	} `json:"short"`
}

func defaultSettingsFile() settingsFile {
	f := settingsFile{}
	f.Calendar = calendarSettings{ReminderIcons: true, CleanupIcons: true}
	f.Prowlarr = prowlarrSettings{IndexersAlwaysOn: []string{}, AllOnMinutes: 5}
	f.Seerr.EpisodeEmails, f.Seerr.ReminderEmails, f.Seerr.TranscodeEmails = []string{}, []string{}, []string{}
	f.Plex = plexSettings{
		StopTimes:       []string{"00:00", "01:00"},
		StopUsers:       []string{},
		StopMessage:     "Session stopped by an automatic task. Resume playback if you're not asleep.",
		TranscodeAlerts: true,
		History:         true,
	}
	f.Cleanup = cleanupSettings{Time: "01:00", Delete: true, DaysLeftPosters: true,
		MovieAgeDays: 30, MovieDelayDays: 30, SeasonAgeDays: 15, SeasonDelayDays: 15}
	f.Ntfy = ntfySettings{MovieUpgrades: true, EpisodeUpgrades: true, Errors: true}
	f.Qbit.IntervalHours = 4
	f.Qbit.Untagged.SeedDays, f.Qbit.Untagged.Ratio = 30, 1.5
	f.Qbit.Long.Tag, f.Qbit.Long.SeedDays, f.Qbit.Long.Ratio = "long", 90, -1
	f.Qbit.Short.Tag, f.Qbit.Short.SeedHours, f.Qbit.Short.Ratio = "short", 60, 1
	return f
}

// settingsProblems are what was wrong with the settings at start. Logged (and
// sent to ntfy) once the config is in place: controllarr starts anyway, with
// the part off or the value at its default.
var settingsProblems []string

func settingsProblem(format string, args ...any) {
	settingsProblems = append(settingsProblems, fmt.Sprintf(format, args...))
}

// logSettingsProblems logs them; call it after setConf.
func logSettingsProblems() {
	for _, p := range settingsProblems {
		logError("%s", p)
	}
	settingsProblems = nil
}

func trimURL(u string) string { return strings.TrimRight(strings.TrimSpace(u), "/") }

func cleanList(l []string) []string { return splitList(strings.Join(l, ",")) }

// settingErrs are the file's bad values, each named as it's spelt there.
type settingErrs []settingErr

type settingErr struct{ Key, Msg string }

func (e settingErrs) Error() string {
	var s []string
	for _, x := range e {
		s = append(s, x.Key+": "+x.Msg)
	}
	return strings.Join(s, "; ")
}

// apply checks the file's values and puts them in c. The error is a
// settingErrs.
func (f settingsFile) apply(c *Config) error {
	var errs settingErrs
	bad := func(key string, err error) {
		if err != nil {
			errs = append(errs, settingErr{key, err.Error()})
		}
	}
	positive := func(key string, v float64) {
		if v <= 0 {
			bad(key, errors.New("must be above 0"))
		}
	}
	limit := func(key string, v float64) {
		if v <= 0 && v != -1 {
			bad(key, errors.New("must be above 0, or -1 for no limit"))
		}
	}

	c.CalendarReminders, c.CalendarCleanup = f.Calendar.ReminderIcons, f.Calendar.CleanupIcons
	c.SonarrURL, c.SonarrPublicURL = trimURL(f.Sonarr.URL), trimURL(f.Sonarr.PublicURL)
	if c.SonarrPublicURL == "" {
		c.SonarrPublicURL = c.SonarrURL
	}
	c.RadarrURL, c.RadarrPublicURL = trimURL(f.Radarr.URL), trimURL(f.Radarr.PublicURL)
	if c.RadarrPublicURL == "" {
		c.RadarrPublicURL = c.RadarrURL
	}

	c.ProwlarrURL = trimURL(f.Prowlarr.URL)
	c.DefaultIndexerNames = cleanList(f.Prowlarr.IndexersAlwaysOn)
	positive("prowlarr.all_on_minutes", f.Prowlarr.AllOnMinutes)
	c.EnableDuration = time.Duration(f.Prowlarr.AllOnMinutes * float64(time.Minute))

	c.SeerrURL = trimURL(f.Seerr.URL)
	c.SeerrEpisodeEmails = cleanList(f.Seerr.EpisodeEmails)
	c.SeerrReminderEmails = cleanList(f.Seerr.ReminderEmails)
	c.SeerrTranscodeEmails = cleanList(f.Seerr.TranscodeEmails)

	c.PlexURL = trimURL(f.Plex.URL)
	c.PlexStopTimes = nil
	if ts := cleanList(f.Plex.StopTimes); len(ts) > 0 {
		var err error
		c.PlexStopTimes, err = parseTimes(strings.Join(ts, ","))
		bad("plex.stop_times", err)
	}
	c.PlexStopUsers = cleanList(f.Plex.StopUsers)
	c.PlexStopMsg = strings.TrimSpace(f.Plex.StopMessage)
	if c.PlexStopMsg == "" {
		bad("plex.stop_message", errors.New("can't be empty"))
	}
	c.PlexTranscodeNotify, c.PlexHistory = f.Plex.TranscodeAlerts, f.Plex.History
	c.PlexTracks = f.Plex.RememberTracks

	if ts, err := parseTimes(f.Cleanup.Time); err != nil {
		bad("cleanup.time", err)
	} else if len(ts) != 1 {
		bad("cleanup.time", errors.New("one time, like 01:00"))
	} else {
		c.CleanupTime = ts[0]
	}
	c.CleanupDelete, c.CleanupOverlays = f.Cleanup.Delete, f.Cleanup.DaysLeftPosters
	for key, n := range map[string]int{"cleanup.movie_age_days": f.Cleanup.MovieAgeDays, "cleanup.movie_delay_days": f.Cleanup.MovieDelayDays,
		"cleanup.season_age_days": f.Cleanup.SeasonAgeDays, "cleanup.season_delay_days": f.Cleanup.SeasonDelayDays} {
		if n < 0 {
			bad(key, errors.New("whole days, 0 or more"))
		}
	}
	c.CleanupRules = cleanupRuleSettings{
		Owner:         strings.TrimSpace(f.Cleanup.Owner),
		SharedUser:    strings.TrimSpace(f.Cleanup.SharedUser),
		AlwaysUser:    strings.TrimSpace(f.Cleanup.AlwaysUser),
		MovieAgeDays:  f.Cleanup.MovieAgeDays,
		MovieDelay:    f.Cleanup.MovieDelayDays,
		SeasonAgeDays: f.Cleanup.SeasonAgeDays,
		SeasonDelay:   f.Cleanup.SeasonDelayDays,
	}
	c.CleanupNewSeasonsFor = splitList(strings.Join(f.Cleanup.NewSeasonsFor, ","))

	q := f.Qbit
	c.QbitURL = trimURL(q.URL)
	positive("qbittorrent.interval_hours", q.IntervalHours)
	positive("qbittorrent.untagged.seed_days", q.Untagged.SeedDays)
	positive("qbittorrent.untagged.ratio", q.Untagged.Ratio)
	limit("qbittorrent.long.seed_days", q.Long.SeedDays)
	limit("qbittorrent.long.ratio", q.Long.Ratio)
	limit("qbittorrent.short.seed_hours", q.Short.SeedHours)
	limit("qbittorrent.short.ratio", q.Short.Ratio)
	c.QbitInterval = time.Duration(q.IntervalHours * float64(time.Hour))
	c.QbitMaxSeedDays, c.QbitMaxRatio = q.Untagged.SeedDays, q.Untagged.Ratio
	c.QbitLongTag, c.QbitLongDays, c.QbitLongRatio = strings.TrimSpace(q.Long.Tag), q.Long.SeedDays, q.Long.Ratio
	c.QbitShortTag, c.QbitShortHours, c.QbitShortRatio = strings.TrimSpace(q.Short.Tag), q.Short.SeedHours, q.Short.Ratio

	c.NtfyURL = trimURL(f.Ntfy.URL)
	c.NotifyMovies, c.NotifyEpisodes = f.Ntfy.MovieUpgrades, f.Ntfy.EpisodeUpgrades
	c.NotifyQueued, c.NotifyDeleted, c.NotifyErrors = f.Ntfy.CleanupQueued, f.Ntfy.CleanupDeleted, f.Ntfy.Errors
	c.Debug = f.Debug
	c.Links = configLinks{
		Sonarr: c.SonarrURL, SonarrPublic: trimURL(f.Sonarr.PublicURL),
		Radarr: c.RadarrURL, RadarrPublic: trimURL(f.Radarr.PublicURL),
		Prowlarr: c.ProwlarrURL, Seerr: c.SeerrURL, Plex: c.PlexURL, Qbit: c.QbitURL, Ntfy: c.NtfyURL,
	}

	if len(errs) > 0 {
		return errs
	}
	return nil
}

// withDefault is f with the setting at key (e.g. "qbittorrent.long.ratio")
// put back to its default.
func (f settingsFile) withDefault(key string) settingsFile {
	var cur, def map[string]any
	json.Unmarshal(encodeSettings(f), &cur)
	json.Unmarshal(encodeSettings(defaultSettingsFile()), &def)
	path := strings.Split(key, ".")
	c, d := cur, def
	for _, p := range path[:len(path)-1] {
		cn, ok1 := c[p].(map[string]any)
		dn, ok2 := d[p].(map[string]any)
		if !ok1 || !ok2 {
			return f
		}
		c, d = cn, dn
	}
	c[path[len(path)-1]] = d[path[len(path)-1]]
	raw, _ := json.Marshal(cur)
	var out settingsFile
	if json.Unmarshal(raw, &out) != nil {
		return f
	}
	return out
}

// settingsFromConfig is c as settings.json spells it, links from c.Links.
func settingsFromConfig(c *Config) settingsFile {
	f := settingsFile{}
	l := c.Links
	f.Calendar = calendarSettings{c.CalendarReminders, c.CalendarCleanup}
	f.Sonarr = linkPublic{l.Sonarr, l.SonarrPublic}
	f.Radarr = linkPublic{l.Radarr, l.RadarrPublic}
	f.Prowlarr = prowlarrSettings{l.Prowlarr, append([]string{}, c.DefaultIndexerNames...), c.EnableDuration.Minutes()}
	f.Seerr = seerrSettings{l.Seerr, append([]string{}, c.SeerrEpisodeEmails...), append([]string{}, c.SeerrReminderEmails...), append([]string{}, c.SeerrTranscodeEmails...)}
	times := []string{}
	for _, t := range c.PlexStopTimes {
		times = append(times, fmt.Sprintf("%02d:%02d", t.hour, t.min))
	}
	f.Plex = plexSettings{l.Plex, times, append([]string{}, c.PlexStopUsers...), c.PlexStopMsg, c.PlexTranscodeNotify, c.PlexHistory, c.PlexTracks}
	r := c.CleanupRules
	f.Cleanup = cleanupSettings{fmtTimes([]timeOfDay{c.CleanupTime}), c.CleanupDelete, c.CleanupOverlays,
		r.MovieAgeDays, r.MovieDelay, r.SeasonAgeDays, r.SeasonDelay, r.Owner, r.SharedUser, r.AlwaysUser, append([]string{}, c.CleanupNewSeasonsFor...)}
	f.Qbit.URL, f.Qbit.IntervalHours = l.Qbit, c.QbitInterval.Hours()
	f.Qbit.Untagged.SeedDays, f.Qbit.Untagged.Ratio = c.QbitMaxSeedDays, c.QbitMaxRatio
	f.Qbit.Long.Tag, f.Qbit.Long.SeedDays, f.Qbit.Long.Ratio = c.QbitLongTag, c.QbitLongDays, c.QbitLongRatio
	f.Qbit.Short.Tag, f.Qbit.Short.SeedHours, f.Qbit.Short.Ratio = c.QbitShortTag, c.QbitShortHours, c.QbitShortRatio
	f.Ntfy = ntfySettings{l.Ntfy, c.NotifyMovies, c.NotifyEpisodes, c.NotifyQueued, c.NotifyDeleted, c.NotifyErrors}
	f.Debug = c.Debug
	return f
}

func encodeSettings(f settingsFile) []byte {
	raw, _ := json.MarshalIndent(f, "", "  ")
	return append(raw, '\n')
}

// writeSettingsFile writes f in full. No file (nothing at /config): nothing.
func writeSettingsFile(f settingsFile) error {
	if settingsPath == "" {
		return nil
	}
	tmp := settingsPath + ".tmp"
	err := os.WriteFile(tmp, encodeSettings(f), 0644)
	if err == nil {
		err = os.Rename(tmp, settingsPath)
	}
	return err
}

// readSettingsFile reads settings.json over the defaults. A missing file is
// written with the defaults. A key the file has but controllarr doesn't know
// (misspelt, or from an older version) is reported and the file is left as it
// is, so nothing in it is lost; the rest still counts. rewrite: the caller
// may write the file back in full (loadConfig does, tidied).
func readSettingsFile() (settingsFile, []byte, bool, error) {
	f := defaultSettingsFile()
	if settingsPath == "" {
		return f, nil, false, nil
	}
	raw, err := os.ReadFile(settingsPath)
	if os.IsNotExist(err) {
		if err := writeSettingsFile(f); err != nil {
			return f, nil, false, fmt.Errorf("couldn't write %s — %v. Using the defaults", settingsPath, err)
		}
		logInfo("Settings: wrote %s with the defaults — fill in the links and names, then restart", settingsPath)
		return f, encodeSettings(f), true, nil
	}
	if err != nil {
		return f, nil, false, err
	}
	strict := json.NewDecoder(bytes.NewReader(dropRetired(raw)))
	strict.DisallowUnknownFields()
	probe := defaultSettingsFile()
	if err := strict.Decode(&probe); err == nil {
		return probe, raw, true, nil
	} else if !strings.Contains(err.Error(), "unknown field") {
		return f, nil, false, fmt.Errorf("%s isn't valid JSON — %v. Using the defaults until it's fixed; the file is left as it is", settingsPath, err)
	} else {
		settingsProblem("Settings: %s has %s, which controllarr doesn't know (misspelt?). The rest counts; the file is left as it is.",
			settingsPath, strings.TrimPrefix(err.Error(), "json: "))
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return defaultSettingsFile(), nil, false, fmt.Errorf("%s isn't valid JSON — %v. Using the defaults until it's fixed; the file is left as it is", settingsPath, err)
	}
	return f, raw, false, nil
}

// retiredSettings are keys older versions wrote that do nothing now. They
// aren't reported as unknown, and the tidied file loadConfig writes leaves
// them out.
var retiredSettings = [][2]string{{"cleanup", "maintainerr_url"}}

// dropRetired is raw without the retired keys (raw as it is if it isn't a
// JSON object, so the strict decode still reports the real problem).
func dropRetired(raw []byte) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	changed := false
	for _, k := range retiredSettings {
		var part map[string]json.RawMessage
		if json.Unmarshal(m[k[0]], &part) != nil {
			continue
		}
		if _, ok := part[k[1]]; ok {
			delete(part, k[1])
			m[k[0]], _ = json.Marshal(part)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	out, _ := json.Marshal(m)
	return out
}
