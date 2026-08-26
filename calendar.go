package main

import (
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"sync"
	"time"
)

// ── Arr API helper ────────────────────────────────────────────────────────────

func arrRequest(baseURL, apiKey, path string) (*http.Response, error) {
	req, err := http.NewRequest("GET", baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", apiKey)
	req.Header.Set("Accept", "application/json")
	return http.DefaultClient.Do(req)
}

func parseArrTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// parseArrDate keeps only the calendar date (Radarr digital-release dates are
// effectively date-only; converting a midnight-UTC timestamp to a local zone
// would drift them onto the wrong day).
func parseArrDate(s string) (time.Time, bool) {
	if len(s) >= 10 {
		if d, err := time.ParseInLocation("2006-01-02", s[:10], time.Local); err == nil {
			return d, true
		}
	}
	return time.Time{}, false
}

// ── Building the merged calendar ──────────────────────────────────────────────

type calEntry struct {
	When     time.Time
	DateOnly bool
	Source   string // "tv" | "movie"
	Title    string
	Sub      string
	HasFile  bool
}

func buildCalendar() ([]calEntry, []string) {
	loc := time.Local
	now := time.Now().In(loc)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	end := start.AddDate(0, 0, cfg.CalendarDays)

	var entries []calEntry
	var warnings []string

	if cfg.SonarrURL != "" {
		eps, err := fetchSonarrCalendar(start, end)
		if err != nil {
			warnings = append(warnings, "Sonarr: "+err.Error())
		} else {
			for _, e := range eps {
				t, ok := parseArrTime(e.AirDateUtc)
				if !ok {
					continue
				}
				code := fmt.Sprintf("S%02dE%02d", e.SeasonNumber, e.EpisodeNumber)
				sub := code
				if e.Title != "" {
					sub = code + " · " + e.Title
				}
				entries = append(entries, calEntry{
					When:    t.In(loc),
					Source:  "tv",
					Title:   e.Series.Title,
					Sub:     sub,
					HasFile: e.HasFile,
				})
			}
		}
	}

	if cfg.RadarrURL != "" {
		movies, err := fetchRadarrCalendar(start, end)
		if err != nil {
			warnings = append(warnings, "Radarr: "+err.Error())
		} else {
			for _, m := range movies {
				if m.DigitalRelease == "" {
					continue
				}
				d, ok := parseArrDate(m.DigitalRelease)
				if !ok || d.Before(start) || !d.Before(end) {
					continue
				}
				title := m.Title
				if m.Year > 0 {
					title = fmt.Sprintf("%s (%d)", m.Title, m.Year)
				}
				entries = append(entries, calEntry{
					When:     d,
					DateOnly: true,
					Source:   "movie",
					Title:    title,
					Sub:      "Digital release",
					HasFile:  m.HasFile,
				})
			}
		}
	}

	sort.SliceStable(entries, func(i, j int) bool { return entries[i].When.Before(entries[j].When) })
	return entries, warnings
}

// ── Cache ─────────────────────────────────────────────────────────────────────

const calTTL = 5 * time.Minute

var (
	calMu       sync.Mutex
	calEntries  []calEntry
	calWarnings []string
	calAt       time.Time
)

func getCalendar(noCache bool) ([]calEntry, []string, time.Time) {
	calMu.Lock()
	defer calMu.Unlock()
	if !noCache && !calAt.IsZero() && time.Since(calAt) < calTTL {
		return calEntries, calWarnings, calAt
	}
	calEntries, calWarnings = buildCalendar()
	calAt = time.Now()
	return calEntries, calWarnings, calAt
}

// ── HTTP handler ──────────────────────────────────────────────────────────────

type calItemView struct {
	Source  string
	Title   string
	Sub     string
	Time    string
	HasFile bool
}

type calDayView struct {
	Label string
	Items []calItemView
}

type calView struct {
	Window   int
	Updated  string
	Warnings []string
	Nothing  bool
	Days     []calDayView
}

func dayLabel(d, today time.Time) string {
	switch {
	case d.Equal(today):
		return "Today"
	case d.Equal(today.AddDate(0, 0, 1)):
		return "Tomorrow"
	default:
		return d.Format("Mon 2 Jan")
	}
}

func handleCalendar(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/calendar" {
		http.NotFound(w, r)
		return
	}

	view := calView{Window: cfg.CalendarDays, Updated: time.Now().Format("Mon 2 Jan 15:04")}

	if cfg.SonarrURL == "" && cfg.RadarrURL == "" {
		view.Nothing = true
		renderCalendar(w, view)
		return
	}

	entries, warnings, at := getCalendar(r.URL.Query().Get("nocache") != "")
	view.Warnings = warnings
	view.Updated = at.Format("Mon 2 Jan 15:04")

	loc := time.Local
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)

	var curKey string
	for _, e := range entries {
		day := time.Date(e.When.Year(), e.When.Month(), e.When.Day(), 0, 0, 0, 0, loc)
		key := day.Format("2006-01-02")
		if key != curKey {
			view.Days = append(view.Days, calDayView{Label: dayLabel(day, today)})
			curKey = key
		}
		tl := ""
		if !e.DateOnly {
			tl = e.When.Format("15:04")
		}
		d := &view.Days[len(view.Days)-1]
		d.Items = append(d.Items, calItemView{
			Source:  e.Source,
			Title:   e.Title,
			Sub:     e.Sub,
			Time:    tl,
			HasFile: e.HasFile,
		})
	}

	renderCalendar(w, view)
}

func renderCalendar(w http.ResponseWriter, view calView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := calTmpl.Execute(w, view); err != nil {
		logError("calendar: ERROR rendering page: %v", err)
	}
}

// logCalendarStartup logs the calendar config and does a one-shot probe of each
// configured service. Pull-on-demand, so there is no reconnect loop.
func logCalendarStartup() {
	if cfg.SonarrURL != "" {
		logSonarr("Sonarr: calendar enabled → %s", cfg.SonarrURL)
	}
	if cfg.RadarrURL != "" {
		logRadarr("Radarr: calendar enabled → %s", cfg.RadarrURL)
	}
	if cfg.SonarrURL == "" && cfg.RadarrURL == "" {
		return
	}
	go func() {
		now := time.Now()
		if cfg.SonarrURL != "" {
			if _, err := fetchSonarrCalendar(now, now.Add(24*time.Hour)); err != nil {
				logSonarr("Sonarr: calendar probe failed — %v", err)
			} else {
				logSonarr("Sonarr: calendar OK")
			}
		}
		if cfg.RadarrURL != "" {
			if _, err := fetchRadarrCalendar(now, now.Add(24*time.Hour)); err != nil {
				logRadarr("Radarr: calendar probe failed — %v", err)
			} else {
				logRadarr("Radarr: calendar OK")
			}
		}
	}()
}

var calTmpl = template.Must(template.New("cal").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="1800">
<title>controllarr · calendar</title>
<style>
:root { color-scheme: dark; }
* { box-sizing: border-box; }
body {
  margin: 0; padding: 2rem 1rem 4rem;
  background: #14171c; color: #d7dbe0;
  font: 15px/1.5 -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
}
main { max-width: 640px; margin: 0 auto; }
h1 { font-size: 1.1rem; font-weight: 600; margin: 0 0 .25rem; color: #f0f2f4; }
.meta { color: #6b7280; font-size: .8rem; margin-bottom: 1.75rem; }
.warn {
  background: #3a2e12; border: 1px solid #5c4718; color: #e8c874;
  padding: .6rem .8rem; border-radius: 6px; font-size: .85rem; margin-bottom: 1.5rem;
}
.warn div + div { margin-top: .25rem; }
.day { margin-bottom: 1.5rem; }
.day-label {
  font-size: .75rem; font-weight: 600; text-transform: uppercase; letter-spacing: .05em;
  color: #8b93a0; margin-bottom: .5rem; padding-bottom: .3rem; border-bottom: 1px solid #262b32;
}
.item { display: flex; align-items: baseline; gap: .7rem; padding: .4rem 0; }
.item.done { opacity: .45; }
.dot { flex: none; width: 8px; height: 8px; border-radius: 50%; transform: translateY(-1px); }
.dot.tv { background: #3ad1e0; }
.dot.movie { background: #f0b429; }
.itembody { flex: 1; min-width: 0; }
.title { color: #eef0f2; }
.sub { color: #7c8492; font-size: .82rem; }
.time { flex: none; color: #6b7280; font-size: .8rem; font-variant-numeric: tabular-nums; }
.tick { flex: none; color: #4ea36b; }
.empty { color: #6b7280; padding: 2rem 0; text-align: center; }
footer { margin-top: 2.5rem; color: #4b5563; font-size: .75rem; }
footer .dot { display: inline-block; margin: 0 .35rem 0 1.2rem; }
footer .dot:first-child { margin-left: 0; }
</style>
</head>
<body>
<main>
<h1>Upcoming</h1>
<div class="meta">Next {{.Window}} days · updated {{.Updated}}</div>
{{if .Warnings}}<div class="warn">{{range .Warnings}}<div>⚠ {{.}}</div>{{end}}</div>{{end}}
{{if .Nothing}}
<div class="empty">No Sonarr or Radarr configured.</div>
{{else if not .Days}}
<div class="empty">Nothing scheduled in the next {{.Window}} days.</div>
{{else}}
{{range .Days}}
<div class="day">
<div class="day-label">{{.Label}}</div>
{{range .Items}}
<div class="item{{if .HasFile}} done{{end}}">
<span class="dot {{.Source}}"></span>
<span class="itembody"><span class="title">{{.Title}}</span> <span class="sub">{{.Sub}}</span></span>
{{if .Time}}<span class="time">{{.Time}}</span>{{end}}
{{if .HasFile}}<span class="tick">✓</span>{{end}}
</div>
{{end}}
</div>
{{end}}
{{end}}
<footer>
<span class="dot tv"></span>TV episode
<span class="dot movie"></span>Movie digital release
</footer>
</main>
</body>
</html>`))
