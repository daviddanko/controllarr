package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ── Weekly reminders on the calendar ──────────────────────────────────────────
//
// A small envelope on the day a reminder email goes out; pointing at it (or
// tapping it) says which titles and for whom. Each title has its next reminder
// only, not the weekly ones after it. What users haven't started takes a Plex
// read per title, so it's looked up every hour rather than for each page; the
// email itself looks again when it's sent.

const forecastEvery = time.Hour

// comingReminder is one user's next reminder about one title.
type comingReminder struct {
	At    time.Time
	User  string
	Title remindTitle
	Codes []reminderCode // Title.What the calendar's way (shows only)
}

// reminderCode is "3x05", "3x05–3x06" or "Season 2", each end with the colour
// it has on the calendar.
type reminderCode struct {
	First, FirstKind string // kind: "premiere", "finale" or ""
	Last, LastKind   string
}

var epCodeRe = regexp.MustCompile(`^S(\d+)E(\d+)(?:–E(\d+))?$`)

// reminderCodes turns "S03E05–E06, Season 4" into the calendar's codes.
// finales are the show's, by season and episode.
func reminderCodes(what string, finales map[[2]int]string) []reminderCode {
	var out []reminderCode
	for _, part := range strings.Split(what, ", ") {
		m := epCodeRe.FindStringSubmatch(part)
		if m == nil {
			out = append(out, reminderCode{First: part})
			continue
		}
		season, _ := strconv.Atoi(m[1])
		code := func(episode string) (string, string) {
			n, _ := strconv.Atoi(episode)
			_, kind := sonarrBadge(sonarrCalEpisode{SeasonNumber: season, EpisodeNumber: n, FinaleType: finales[[2]int{season, n}]})
			return fmt.Sprintf("%dx%02d", season, n), kind
		}
		var c reminderCode
		c.First, c.FirstKind = code(m[2])
		if m[3] != "" {
			c.Last, c.LastKind = code(m[3])
		}
		out = append(out, c)
	}
	return out
}

// addReminderCodes fills in Codes. Which episodes are finales only Sonarr
// knows; without it they just aren't red.
func addReminderCodes(list []comingReminder) {
	var series []sonarrSeries
	if conf().SonarrURL != "" && slices.ContainsFunc(list, func(c comingReminder) bool { return c.Title.TV }) {
		var err error
		if series, err = sonarrAllSeries(); err != nil {
			logCalendarDebug("Calendar: no finales for the reminders — %v", err)
		}
	}
	finales := map[int]map[[2]int]string{} // by TMDB id
	for i := range list {
		t := list[i].Title
		if !t.TV {
			continue
		}
		if finales[t.Tmdb] == nil {
			f := map[[2]int]string{}
			finales[t.Tmdb] = f
			if n := slices.IndexFunc(series, func(s sonarrSeries) bool { return t.Tmdb != 0 && s.TmdbID == t.Tmdb }); n >= 0 {
				var eps []sonarrCalEpisode
				if err := arrGet(conf().SonarrURL, conf().SonarrAPIKey, fmt.Sprintf("/api/v3/episode?seriesId=%d", series[n].ID), &eps); err != nil {
					logCalendarDebug("Calendar: no finales for %s — %v", t.Name, err)
				}
				for _, e := range eps {
					f[[2]int{e.SeasonNumber, e.EpisodeNumber}] = e.FinaleType
				}
			}
		}
		list[i].Codes = reminderCodes(t.What, finales[t.Tmdb])
	}
}

var (
	comingMu        sync.Mutex
	comingReminders []comingReminder
)

func startReminderForecast() {
	for {
		changed := settingsChanged()
		var list []comingReminder
		var err error
		if remindersOn(conf()) {
			list, err = forecastReminders(time.Now())
		}
		if err != nil { // what was known stays; the emails report what's wrong
			logSeerrDebug("Seerr email: coming reminders not updated — %v", err)
		} else {
			comingMu.Lock()
			comingReminders = list
			comingMu.Unlock()
		}
		select {
		case <-time.After(forecastEvery):
		case <-changed:
		}
	}
}

func forecastReminders(now time.Time) ([]comingReminder, error) {
	mailer, err := seerrMailer()
	if err != nil || mailer == nil { // email is off in Seerr: none go out
		return nil, err
	}
	requests, err := seerrFullRequests("")
	if err != nil {
		return nil, err
	}
	accounts, _, err := plexUserNames()
	if err != nil {
		return nil, err
	}
	lib, err := readRemindLibrary()
	if err != nil {
		return nil, err
	}
	plex := &trackKeeper{plexTV: "https://plex.tv"}
	var out []comingReminder
	seen := map[string]bool{}
	for _, n := range conf().SeerrReminderEmails {
		if seen[strings.ToLower(n)] {
			continue
		}
		seen[strings.ToLower(n)] = true
		// 8 days: something downloaded this afternoon is due at midday after the week
		u, titles, _, err := userReminders(n, requests, accounts, lib, plex, now, now.AddDate(0, 0, 8))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		for _, t := range titles {
			out = append(out, comingReminder{At: reminderNext(t.Added, now), User: u.name(), Title: t})
		}
	}
	addReminderCodes(out)
	return out, nil
}

// reminderDay is what one day's envelope tells.
type reminderDay struct {
	When      string // "Thu 31 Dec, 12:00"
	TV, Movie bool   // for the Shows/Movies filter
	Rows      []reminderRow
}

type reminderRow struct {
	TV    bool
	Name  string
	What  string // "Season 2", "S03E05–E06"; nothing for a movie
	Codes []reminderCode
	Users string
}

// remindersByDay are the reminders still to come, by day ("2006-01-02").
func remindersByDay(now time.Time) map[string]*reminderDay {
	comingMu.Lock()
	list := comingReminders
	comingMu.Unlock()
	return groupReminders(list, now)
}

func groupReminders(list []comingReminder, now time.Time) map[string]*reminderDay {
	days := map[string]*reminderDay{}
	for _, c := range list {
		if !c.At.After(now) {
			continue // sent, and not looked up again yet
		}
		key := c.At.Format("2006-01-02")
		d := days[key]
		if d == nil {
			d = &reminderDay{When: c.At.Format("Mon 2 Jan, 15:04")}
			days[key] = d
		}
		row := reminderRow{TV: c.Title.TV, Name: c.Title.Name, Users: c.User}
		if row.TV {
			row.What, row.Codes = c.Title.What, c.Codes
			d.TV = true
		} else {
			d.Movie = true
		}
		i := slices.IndexFunc(d.Rows, func(r reminderRow) bool { return r.TV == row.TV && r.Name == row.Name && r.What == row.What })
		if i >= 0 {
			d.Rows[i].Users += ", " + c.User
		} else {
			d.Rows = append(d.Rows, row)
		}
	}
	for _, d := range days {
		slices.SortStableFunc(d.Rows, func(a, b reminderRow) int { return strings.Compare(a.Name, b.Name) })
	}
	return days
}

// reminderHTML sits in the day's heading; the template is what the card shows.
const reminderHTML = `<button type="button" class="rem" aria-label="Reminder, {{.When}}"><svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="5" width="18" height="14" rx="2.5"/><path d="M3.5 7.5l6.8 4.8a3 3 0 0 0 3.4 0l6.8-4.8"/></svg><template><div class="mc-t">Reminder</div><div class="mc-m">{{.When}}</div>
<div class="rm-l">{{range .Rows}}<div class="{{if .TV}}tv{{else}}movie{{end}}"><b>{{.Name}}</b>{{range $i, $c := .Codes}}{{if $i}},{{end}} <span class="rm-c"><span class="{{.FirstKind}}">{{.First}}</span>{{if .Last}}<span class="rdash">–</span><span class="{{.LastKind}}">{{.Last}}</span>{{end}}</span>{{end}}<small>{{.Users}}</small></div>{{end}}</div></template></button>`

const reminderCSS = `
/* a day reminder emails go out: a dim envelope at the end of its heading */
.rem {
  display: block; flex: none; align-self: center; margin: -.4rem -.3rem -.4rem auto; padding: .4rem;
  background: none; border: 0; border-radius: 8px; color: #818cf8; opacity: .6; cursor: pointer;
  -webkit-tap-highlight-color: transparent; transition: opacity .15s ease;
}
.rem:hover, .rem:focus-visible { opacity: 1; }
.rem svg { display: block; }
/* invisible, not gone: Today's pill next to it on phones keeps its place */
html[data-f="tv"] .cell:not(.rem-tv) .rem, html[data-f="movie"] .cell:not(.rem-movie) .rem { visibility: hidden; }
html[data-f="tv"] .rm-l .movie, html[data-f="movie"] .rm-l .tv { display: none; }
.rm-l { margin-top: .55rem; }
.rm-l > div + div { margin-top: .4rem; }
.rm-l b { font-weight: 600; }
.rm-l .rm-c { white-space: nowrap; color: var(--ep-mid); font-size: .66rem; font-weight: 700; font-variant-numeric: tabular-nums; letter-spacing: .02em; }
.rm-l .premiere { color: var(--ep-pre); }
.rm-l .finale { color: var(--ep-fin); }
.rm-l .rdash { color: var(--text-faint); margin: 0 .1em; }
.rm-l small { display: block; font-size: inherit; color: var(--text-dim); }
#mcard:has(.rm-l) { width: 17rem; }
@media (max-width: 760px) {
  .rem { margin: -.6rem -.6rem -.6rem auto; padding: .7rem .6rem; }
  .rem svg { width: 17px; height: 17px; }
  .cell.today .daynum:has(.rem)::after { margin-left: .3rem; }
}
`
