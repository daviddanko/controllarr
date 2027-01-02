package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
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
// email itself looks again when it's sent. Once it's out the envelope stays on
// its day with what was in the email, a tick after who got it (kept in
// reminders-sent.json).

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
	sentReminders   []comingReminder // At: when it went out
	sentRemindPath  string
)

func setupSentReminders() {
	path := filepath.Join("config", "reminders-sent.json")
	if logFilePath != "" {
		path = filepath.Join(filepath.Dir(logFilePath), "reminders-sent.json")
	}
	var list []comingReminder
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &list); err != nil {
			logError("Calendar: ERROR reading %s — %v (starting it afresh)", path, err)
			list = nil
		}
	} else if !os.IsNotExist(err) {
		logError("Calendar: ERROR reading %s — %v", path, err)
	}
	comingMu.Lock()
	sentReminders, sentRemindPath = list, path
	comingMu.Unlock()
}

// keepSentReminder remembers an email that went out, for the calendar.
func keepSentReminder(user string, titles []remindTitle, at time.Time) {
	var add []comingReminder
	for _, t := range titles {
		add = append(add, comingReminder{At: at, User: user, Title: t})
	}
	addReminderCodes(add)
	comingMu.Lock()
	defer comingMu.Unlock()
	kept := slices.DeleteFunc(slices.Clone(sentReminders), func(c comingReminder) bool { return at.Sub(c.At) > epSentKeepFor })
	sentReminders = append(kept, add...)
	if sentRemindPath == "" {
		return
	}
	raw, _ := json.MarshalIndent(sentReminders, "", "  ")
	tmp := sentRemindPath + ".tmp"
	err := os.WriteFile(tmp, raw, 0644)
	if err == nil {
		err = os.Rename(tmp, sentRemindPath)
	}
	if err != nil {
		logError("Calendar: ERROR writing %s — %v", sentRemindPath, err)
	}
}

func startReminderForecast() {
	for {
		changed := settingsChanged()
		var list []comingReminder
		var err error
		if remindersOn(conf()) && conf().CalendarReminders {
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
		for _, t := range nextOfEach(titles) {
			out = append(out, comingReminder{At: t.At, User: u.name(), Title: t})
		}
	}
	addReminderCodes(out)
	return out, nil
}

// nextOfEach leaves out what comes after a movie's or show's next reminder:
// the last one can be days after a weekly one.
func nextOfEach(titles []remindTitle) []remindTitle {
	return slices.DeleteFunc(slices.Clone(titles), func(t remindTitle) bool {
		return slices.ContainsFunc(titles, func(o remindTitle) bool {
			return o.TV == t.TV && o.Tmdb == t.Tmdb && o.At.Before(t.At)
		})
	})
}

// reminderDay is what one day's envelope tells.
type reminderDay struct {
	When      string // "Thu 31 Dec, 12:00"
	TV, Movie bool   // for the Shows/Movies filter
	Rows      []reminderRow
}

type reminderRow struct {
	TV     bool
	Name   string
	What   string // "Season 2", "S03E05–E06"; nothing for a movie
	Codes  []reminderCode
	Users  []reminderUser
	Poster string // as on /history: saved, so it's there after a cleanup too
}

// PosterSet is the poster at the size of the card (.rm-p).
func (r reminderRow) PosterSet() template.Srcset { return posterSet(r.Poster, 44) }

type reminderUser struct {
	Name string
	Sent bool
}

// AllDone: every reminder of that day went out, none is still to come.
func (d *reminderDay) AllDone() bool {
	return !slices.ContainsFunc(d.Rows, func(r reminderRow) bool { return len(r.UserNames(false)) > 0 })
}

// UserNames are those whose email went out, or those whose is still to come:
// a line each on the card.
func (r reminderRow) UserNames(sent bool) (names []string) {
	for _, u := range r.Users {
		if u.Sent == sent {
			names = append(names, u.Name)
		}
	}
	return names
}

func reminderPoster(t remindTitle) string {
	if t.TV {
		return posterURL(playRecord{Type: "episode", RatingKey: t.Key, Show: t.Name})
	}
	r := playRecord{Type: "movie", RatingKey: t.Key, Title: t.Name}
	if t.Year > 0 {
		r.Media = fmt.Sprintf("%s (%d)", t.Name, t.Year)
	}
	return posterURL(r)
}

// remindersByDay are the reminders sent and still to come, by day ("2006-01-02").
func remindersByDay(now time.Time) map[string]*reminderDay {
	comingMu.Lock()
	coming, sent := comingReminders, sentReminders
	comingMu.Unlock()
	return groupReminders(coming, sent, now)
}

func groupReminders(coming, sent []comingReminder, now time.Time) map[string]*reminderDay {
	days := map[string]*reminderDay{}
	add := func(c comingReminder, sent bool) {
		at := c.At.In(now.Location())
		key := at.Format("2006-01-02")
		d := days[key]
		if d == nil {
			d = &reminderDay{When: at.Format("Mon 2 Jan, 15:04")}
			days[key] = d
		}
		user := reminderUser{c.User, sent}
		row := reminderRow{TV: c.Title.TV, Name: c.Title.Name, Users: []reminderUser{user}, Poster: reminderPoster(c.Title)}
		if row.TV {
			row.What, row.Codes = c.Title.What, c.Codes
			d.TV = true
		} else {
			d.Movie = true
		}
		i := slices.IndexFunc(d.Rows, func(r reminderRow) bool { return r.TV == row.TV && r.Name == row.Name && r.What == row.What })
		if i >= 0 {
			d.Rows[i].Users = append(d.Rows[i].Users, user)
		} else {
			d.Rows = append(d.Rows, row)
		}
	}
	for _, c := range sent {
		add(c, true)
	}
	for _, c := range coming {
		if c.At.After(now) { // or else it's sent, and not looked up again yet
			add(c, false)
		}
	}
	for _, d := range days {
		slices.SortStableFunc(d.Rows, func(a, b reminderRow) int { return strings.Compare(a.Name, b.Name) })
	}
	return days
}

// reminderHTML sits in the day's heading, filled in once all of it is sent; the
// template is what the card shows.
const reminderHTML = `<button type="button" class="rem{{if .TV}} r-tv{{end}}{{if .Movie}} r-movie{{end}}" aria-label="Reminder, {{.When}}{{if .AllDone}}, sent{{end}}"><svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="5" width="18" height="14" rx="2.5"{{if .AllDone}} fill="currentColor"{{end}}/><path{{if .AllDone}} stroke="var(--bg-2)"{{end}} d="M3.5 7.5l6.8 4.8a3 3 0 0 0 3.4 0l6.8-4.8"/></svg><template><div class="rm-l">{{range .Rows}}<div class="{{if .TV}}tv{{else}}movie{{end}}"><span class="rm-p">{{if .Poster}}<img src="{{.Poster}}" srcset="{{.PosterSet}}" alt="">{{end}}</span><div><b>{{.Name}}</b>
<div class="rm-w">{{if .TV}}{{range $i, $c := .Codes}}{{if $i}}, {{end}}<span class="rm-c"><span class="{{.FirstKind}}">{{.First}}</span>{{if .Last}}<span class="rdash">–</span><span class="{{.LastKind}}">{{.Last}}</span>{{end}}</span>{{end}}{{else}}Movie{{end}}</div>
{{with .UserNames true}}<div class="rm-u rm-d"><span>{{range $i, $n := .}}{{if $i}}, {{end}}<span class="nw">{{$n}}</span>{{end}}</span><span class="rm-sent">SENT</span></div>{{end}}{{with .UserNames false}}<div class="rm-u rm-d"><span>{{range $i, $n := .}}{{if $i}}, {{end}}<span class="nw">{{$n}}</span>{{end}}</span></div>{{end}}</div></div>{{end}}</div></template></button>`

const reminderCSS = `
/* a day reminder emails go out or Cleanup deletes: a dim envelope or bin at the end of its heading */
.rems { display: flex; flex: none; align-self: center; margin: -.4rem -.3rem -.4rem auto; }
.rem {
  display: block; flex: none; padding: .4rem .3rem;
  background: none; border: 0; border-radius: 8px; color: var(--text-dim); opacity: .6; cursor: pointer;
  -webkit-tap-highlight-color: transparent; transition: opacity .15s ease;
}
.rem:hover, .rem:focus-visible { opacity: 1; }
.rem svg { display: block; }
/* invisible, not gone: Today's pill next to it on phones keeps its place */
html[data-f="tv"] .cell:not(.rem-tv) .rem, html[data-f="movie"] .cell:not(.rem-movie) .rem { visibility: hidden; }
/* one of two: the other takes its place */
html[data-f="tv"] .cell.rem-tv .rem:not(.r-tv), html[data-f="movie"] .cell.rem-movie .rem:not(.r-movie) { display: none; }
html[data-f="tv"] .rm-l .movie, html[data-f="movie"] .rm-l .tv { display: none; }
.rm-l > div { display: flex; align-items: center; gap: .75rem; }
.rm-l > div + div { margin-top: .6rem; }
.rm-p { flex: none; width: 44px; height: 66px; border-radius: 6px; overflow: hidden; background: var(--surface-2); }
.rm-p img { display: block; width: 100%; height: 100%; object-fit: cover; }
.rm-l b { font-weight: 600; }
.rm-w { font-size: .66rem; font-weight: 700; letter-spacing: .02em; font-variant-numeric: tabular-nums; color: var(--text-faint); }
.rm-c { white-space: nowrap; color: var(--ep-mid); }
.rm-l .premiere { color: var(--ep-pre); }
.rm-l .finale { color: var(--ep-fin); }
.rm-l .rdash { color: var(--text-faint); margin: 0 .1em; }
.rm-u { color: var(--text-dim); }
/* size or names on the left, DELETED or SENT at the right edge */
.rm-l > div > div { flex: 1; min-width: 0; }
.rm-d { display: flex; align-items: baseline; justify-content: space-between; gap: 1rem; }
.rm-del, .rm-sent { flex: none; font-size: .85em; font-weight: 700; letter-spacing: .03em; color: #ff6b6b; }
.rm-sent { color: var(--done); }
#mcard:has(.rm-l) { width: max-content; max-width: min(23rem, calc(100vw - 1rem)); padding: .7rem 1rem .7rem .7rem; }
@media (max-width: 760px) {
  .rems { margin: -.6rem -.6rem -.6rem auto; }
  .rem { padding: .7rem .5rem; }
  .rem svg { width: 17px; height: 17px; }
  .cell.today .daynum:has(.rem)::after { margin-left: .3rem; }
}
`
