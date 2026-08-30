package main

import (
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed assets/icon.png
var iconPNG []byte

func handleIcon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(iconPNG)
}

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

func dateOnly(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

// weekStart returns midnight on the Monday of t's week.
func weekStart(t time.Time, loc *time.Location) time.Time {
	d := dateOnly(t, loc)
	wd := int(d.Weekday()) // Sunday = 0
	if wd == 0 {
		wd = 7
	}
	return d.AddDate(0, 0, -(wd - 1))
}

// ── Building the merged calendar ──────────────────────────────────────────────

type calEntry struct {
	When      time.Time
	DateOnly  bool
	Source    string // "tv" | "movie"
	Title     string // series or movie name
	Code      string // "2x01" (tv only)
	EpTitle   string // episode title (tv only)
	Badge     string // "Season premiere", "Series finale"
	BadgeKind string // "premiere" | "finale"
	HasFile   bool
	PosterID  int    // Sonarr series id / Radarr movie id, for the poster proxy
	Link      string // browser-facing Sonarr/Radarr URL for this title
}

func buildCalendar(start, end time.Time) ([]calEntry, []string) {
	loc := time.Local

	var entries []calEntry
	var warnings []string

	if cfg.SonarrURL != "" {
		eps, err := fetchSonarrCalendar(start, end)
		calReport("Sonarr", err)
		if err != nil {
			warnings = append(warnings, "Sonarr: "+err.Error())
		} else {
			for _, e := range eps {
				t, ok := parseArrTime(e.AirDateUtc)
				if !ok {
					continue
				}
				badge, kind := sonarrBadge(e)
				link := ""
				if cfg.SonarrPublicURL != "" && e.Series.TitleSlug != "" {
					link = cfg.SonarrPublicURL + "/series/" + e.Series.TitleSlug
				}
				entries = append(entries, calEntry{
					When:      t.In(loc),
					Source:    "tv",
					Title:     e.Series.Title,
					Code:      fmt.Sprintf("%dx%02d", e.SeasonNumber, e.EpisodeNumber),
					EpTitle:   e.Title,
					Badge:     badge,
					BadgeKind: kind,
					HasFile:   e.HasFile,
					PosterID:  e.Series.ID,
					Link:      link,
				})
			}
		}
	}

	if cfg.RadarrURL != "" {
		movies, err := fetchRadarrCalendar(start, end)
		calReport("Radarr", err)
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
				link := ""
				if cfg.RadarrPublicURL != "" && m.TitleSlug != "" {
					link = cfg.RadarrPublicURL + "/movie/" + m.TitleSlug
				}
				entries = append(entries, calEntry{
					When:     d,
					DateOnly: true,
					Source:   "movie",
					Title:    title,
					HasFile:  m.HasFile,
					PosterID: m.ID,
					Link:     link,
				})
			}
		}
	}

	sort.SliceStable(entries, func(i, j int) bool { return entries[i].When.Before(entries[j].When) })
	return entries, warnings
}

// ── Cache ─────────────────────────────────────────────────────────────────────

const calTTL = 5 * time.Minute

type calCacheEntry struct {
	entries  []calEntry
	warnings []string
	at       time.Time
}

var (
	calMu    sync.Mutex
	calCache = map[string]calCacheEntry{} // keyed by grid start date; one entry per visible month
)

// getCalendar returns the merged calendar for [start, end), cached per range for
// calTTL. The cache holds one small entry per navigable month; stale entries are
// swept on write so it can't grow without bound as real time advances.
func getCalendar(start, end time.Time, noCache bool) ([]calEntry, []string, time.Time) {
	key := start.Format("2006-01-02")
	calMu.Lock()
	defer calMu.Unlock()
	if e, ok := calCache[key]; ok && !noCache && time.Since(e.at) < calTTL {
		return e.entries, e.warnings, e.at
	}
	for k, e := range calCache {
		if time.Since(e.at) > calTTL {
			delete(calCache, k)
		}
	}
	entries, warnings := buildCalendar(start, end)
	e := calCacheEntry{entries: entries, warnings: warnings, at: time.Now()}
	calCache[key] = e
	go prewarmPosters(entries)
	return e.entries, e.warnings, e.at
}

// ── Poster proxy ──────────────────────────────────────────────────────────────
//
// Sonarr/Radarr artwork needs the API key, so the browser can't fetch it
// directly. This proxies /api/v3/mediacover/{id}/poster.jpg with the key
// attached and caches the bytes in memory (posters rarely change).

const posterTTL = 24 * time.Hour

// Neutral card shown when a poster can't be fetched, so the grid stays tidy.
const posterPlaceholder = `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="180">` +
	`<rect width="120" height="180" fill="#22272e"/>` +
	`<path d="M60 72a15 15 0 100 30 15 15 0 000-30zM30 138c0-16 13-26 30-26s30 10 30 26z" fill="#3a414b"/></svg>`

type posterEntry struct {
	body []byte
	ct   string
	at   time.Time
}

var (
	posterMu    sync.Mutex
	posterCache = map[string]posterEntry{}
)

func isAllDigits(s string) bool {
	if s == "" || len(s) > 9 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func fetchPoster(src, id string) (posterEntry, bool) {
	var baseURL, apiKey string
	switch src {
	case "tv":
		baseURL, apiKey = cfg.SonarrURL, cfg.SonarrAPIKey
	case "movie":
		baseURL, apiKey = cfg.RadarrURL, cfg.RadarrAPIKey
	}
	if baseURL == "" {
		return posterEntry{}, false
	}
	resp, err := arrRequest(baseURL, apiKey, "/api/v3/mediacover/"+id+"/poster.jpg")
	if err != nil {
		return posterEntry{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return posterEntry{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		return posterEntry{}, false
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/jpeg"
	}
	return posterEntry{body: body, ct: ct, at: time.Now()}, true
}

func cachedPoster(src, id string) (posterEntry, bool) {
	key := src + "/" + id
	posterMu.Lock()
	e, ok := posterCache[key]
	posterMu.Unlock()
	if ok && time.Since(e.at) < posterTTL {
		return e, true
	}
	e, ok = fetchPoster(src, id)
	if !ok {
		return posterEntry{}, false
	}
	posterMu.Lock()
	posterCache[key] = e
	posterMu.Unlock()
	return e, true
}

func prewarmPosters(entries []calEntry) {
	for _, e := range entries {
		if e.PosterID > 0 {
			cachedPoster(e.Source, strconv.Itoa(e.PosterID))
		}
	}
}

func handleCalendarPoster(w http.ResponseWriter, r *http.Request) {
	src := r.URL.Query().Get("src")
	id := r.URL.Query().Get("id")
	if (src != "tv" && src != "movie") || !isAllDigits(id) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if e, ok := cachedPoster(src, id); ok {
		w.Header().Set("Content-Type", e.ct)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(e.body)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Write([]byte(posterPlaceholder))
}

// ── HTTP handler ──────────────────────────────────────────────────────────────

type calItemView struct {
	Source       string
	Title        string
	Code         string
	CodeKind     string // badge kind of the range's first episode (colours the code)
	CodeLast     string // range end when several same-series episodes on one day are merged
	CodeLastKind string // badge kind of the range's last episode
	Count        int    // merged episode count (0 or 1 = single episode)
	EpTitle      string
	Badge        string
	BadgeKind    string
	Badge2       string // second badge when a merged range both opens and closes a season
	BadgeKind2   string
	PosterURL    string
	Link         string
	HasFile      bool
}

// collapseItems merges same-series TV episodes that land on one day into a single
// tile with an episode range. The two ends of the range keep their own colour, so
// a season that starts and ends the same day still reads as green opener → red
// finale from one poster.
func collapseItems(items []calItemView) []calItemView {
	out := make([]calItemView, 0, len(items))
	for _, it := range items {
		it.CodeKind = it.BadgeKind
		n := len(out)
		if n > 0 && it.Source == "tv" && out[n-1].Source == "tv" && out[n-1].Title == it.Title {
			p := &out[n-1]
			if p.Count == 0 {
				p.Count = 1
			}
			p.Count++
			p.CodeLast = it.Code
			p.CodeLastKind = it.BadgeKind
			p.HasFile = p.HasFile && it.HasFile
			switch {
			case p.BadgeKind == "":
				p.Badge, p.BadgeKind = it.Badge, it.BadgeKind
			case it.BadgeKind == "finale" && p.BadgeKind != "finale":
				p.Badge2, p.BadgeKind2 = it.Badge, it.BadgeKind
			}
			p.EpTitle = fmt.Sprintf("%d episodes", p.Count)
			continue
		}
		out = append(out, it)
	}
	return out
}

type calCell struct {
	DayNum     int
	Weekday    string
	Month      string
	MonStart   bool // first day of a calendar month — desktop grid shows the month name here
	Today      bool
	Past       bool
	OtherMonth bool // leading/trailing day from an adjacent month
	Blank      bool // pad cell outside the current month block — rendered with no rectangle
	Items      []calItemView
}

// calMonthBlock is one calendar month's worth of week rows in the rolling
// view. Each block starts a new "<Month Year>" heading; the first and last
// week rows are padded with Blank cells so day 1 lands in its real weekday
// column and the block never bleeds into an adjacent month's row.
type calMonthBlock struct {
	Label string
	Weeks [][]calCell
}

type calView struct {
	MonthLabel string
	PrevOffset int
	NextOffset int
	HasPrev    bool
	HasNext    bool
	Weekdays   []string
	Weeks      [][]calCell     // month-picker view (single month, offset != 0)
	Blocks     []calMonthBlock // rolling view (offset == 0), split per calendar month
	Warnings   []string
	Nothing    bool
	Empty      bool
	Rolling    bool // default view anchored to the current week — mobile hides earlier days
}

const (
	calDefaultWeeks = 8 // the default view: current week + this many weeks forward
	calMonthsBack   = 2 // how far the header arrows may step back from the current month
	calMonthsFwd    = 4 // …and forward
)

// buildRollingBlocks lays out [gridStart, gridEnd) as a sequence of
// per-month blocks. A week row never spans two months: the row containing a
// month boundary is padded with Blank cells on the side that belongs to the
// other month, and the new month starts its own week row (padded from
// Monday up to day 1 if day 1 isn't a Monday).
func buildRollingBlocks(gridStart, gridEnd time.Time, loc *time.Location, today time.Time, byDay map[string][]calItemView) []calMonthBlock {
	var blocks []calMonthBlock
	cur := gridStart
	for cur.Before(gridEnd) {
		monthStart := time.Date(cur.Year(), cur.Month(), 1, 0, 0, 0, 0, loc)
		monthEnd := monthStart.AddDate(0, 1, 0)
		block := calMonthBlock{Label: monthStart.Format("January 2006")}
		for cur.Before(monthEnd) && cur.Before(gridEnd) {
			wkStart := weekStart(cur, loc)
			week := make([]calCell, 0, 7)
			for d := 0; d < 7; d++ {
				day := wkStart.AddDate(0, 0, d)
				if day.Before(monthStart) || !day.Before(monthEnd) {
					week = append(week, calCell{Blank: true})
					continue
				}
				week = append(week, calCell{
					DayNum:   day.Day(),
					Weekday:  day.Format("Mon"),
					Month:    day.Format("Jan"),
					MonStart: day.Day() == 1,
					Today:    day.Equal(today),
					Past:     day.Before(today),
					Items:    collapseItems(byDay[day.Format("2006-01-02")]),
				})
			}
			block.Weeks = append(block.Weeks, week)
			cur = wkStart.AddDate(0, 0, 7)
		}
		blocks = append(blocks, block)
	}
	return blocks
}

func handleCalendar(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/calendar" {
		http.NotFound(w, r)
		return
	}

	// offset == 0 (no ?m=) is the default rolling view anchored to the current
	// week; a non-zero offset browses that many whole calendar months away.
	offset := 0
	if v, err := strconv.Atoi(r.URL.Query().Get("m")); err == nil {
		offset = v
	}
	if offset < -calMonthsBack {
		offset = -calMonthsBack
	}
	if offset > calMonthsFwd {
		offset = calMonthsFwd
	}

	loc := time.Local
	now := time.Now().In(loc)

	var gridStart, gridEnd, viewMonth time.Time
	var monthLabel string
	if offset == 0 {
		gridStart = weekStart(now, loc)
		gridEnd = gridStart.AddDate(0, 0, calDefaultWeeks*7)
	} else {
		viewMonth = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, offset, 0)
		gridStart = weekStart(viewMonth, loc)
		monthEnd := viewMonth.AddDate(0, 1, 0) // first day of the following month
		gridEnd = weekStart(monthEnd.AddDate(0, 0, -1), loc).AddDate(0, 0, 7)
		monthLabel = viewMonth.Format("January 2006")
	}
	nWeeks := int(gridEnd.Sub(gridStart).Hours()) / 24 / 7

	view := calView{
		MonthLabel: monthLabel,
		PrevOffset: offset - 1,
		NextOffset: offset + 1,
		HasPrev:    offset > -calMonthsBack,
		HasNext:    offset < calMonthsFwd,
		Weekdays:   []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"},
		Empty:      true,
		Rolling:    offset == 0,
	}

	if cfg.SonarrURL == "" && cfg.RadarrURL == "" {
		view.Nothing = true
		renderCalendar(w, view)
		return
	}

	entries, warnings, _ := getCalendar(gridStart, gridEnd, r.URL.Query().Get("nocache") != "")
	view.Warnings = warnings

	today := dateOnly(now, loc)

	byDay := map[string][]calItemView{}
	for _, e := range entries {
		key := dateOnly(e.When, loc).Format("2006-01-02")
		poster := ""
		if e.PosterID > 0 {
			poster = fmt.Sprintf("/calendar/poster?src=%s&id=%d", e.Source, e.PosterID)
		}
		byDay[key] = append(byDay[key], calItemView{
			Source:    e.Source,
			Title:     e.Title,
			Code:      e.Code,
			EpTitle:   e.EpTitle,
			Badge:     e.Badge,
			BadgeKind: e.BadgeKind,
			PosterURL: poster,
			Link:      e.Link,
			HasFile:   e.HasFile,
		})
	}

	if offset == 0 {
		view.Blocks = buildRollingBlocks(gridStart, gridEnd, loc, today, byDay)
		for _, b := range view.Blocks {
			for _, wk := range b.Weeks {
				for _, c := range wk {
					if len(c.Items) > 0 {
						view.Empty = false
					}
				}
			}
		}
	} else {
		for wk := 0; wk < nWeeks; wk++ {
			week := make([]calCell, 0, 7)
			for d := 0; d < 7; d++ {
				day := gridStart.AddDate(0, 0, wk*7+d)
				items := collapseItems(byDay[day.Format("2006-01-02")])
				if len(items) > 0 {
					view.Empty = false
				}
				week = append(week, calCell{
					DayNum:     day.Day(),
					Weekday:    day.Format("Mon"),
					Month:      day.Format("Jan"),
					MonStart:   wk == 0 && d == 0 || day.Day() == 1,
					Today:      day.Equal(today),
					Past:       day.Before(today),
					OtherMonth: day.Month() != viewMonth.Month(),
					Items:      items,
				})
			}
			view.Weeks = append(view.Weeks, week)
		}
	}

	renderCalendar(w, view)
}

func renderCalendar(w http.ResponseWriter, view calView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := calTmpl.Execute(w, view); err != nil {
		logError("calendar: ERROR rendering page: %v", err)
	}
}

// ── Calendar service health ───────────────────────────────────────────────────
//
// The calendar pulls Sonarr/Radarr on demand, so there is no persistent
// connection — but a fetch that keeps failing still needs to be surfaced. Each
// live fetch (and the startup probe) reports its result through calReport, which
// alerts once on the OK→FAIL transition (logError → ntfy), kicks a retry loop,
// and logs recovery on the way back.

var (
	calStateMu      sync.Mutex
	calServiceOK    = map[string]bool{"Sonarr": true, "Radarr": true}
	calReconnecting = map[string]bool{}
)

func calReport(service string, err error) {
	calStateMu.Lock()
	defer calStateMu.Unlock()
	if err != nil {
		if calServiceOK[service] {
			calServiceOK[service] = false
			logError("calendar: %s FAILED — %v", service, err)
		}
		if !calReconnecting[service] {
			calReconnecting[service] = true
			go startCalendarReconnect(service)
		}
		return
	}
	if !calServiceOK[service] {
		calServiceOK[service] = true
		logCalendar("calendar: %s connection restored", service)
	}
}

func probeCalendarService(service string) error {
	now := time.Now()
	switch service {
	case "Sonarr":
		_, err := fetchSonarrCalendar(now, now.Add(24*time.Hour))
		return err
	case "Radarr":
		_, err := fetchRadarrCalendar(now, now.Add(24*time.Hour))
		return err
	}
	return nil
}

func startCalendarReconnect(service string) {
	for attempt := 0; ; attempt++ {
		wait := reconnectDelay(attempt)
		logCalendar("calendar: %s retrying in %s...", service, formatDuration(wait))
		time.Sleep(wait)
		if err := probeCalendarService(service); err != nil {
			logCalendar("calendar: %s retry failed — %v", service, err)
			continue
		}
		calStateMu.Lock()
		calServiceOK[service] = true
		calReconnecting[service] = false
		calStateMu.Unlock()
		logCalendar("calendar: %s connection restored", service)
		return
	}
}

// logCalendarStartup probes each configured service once at boot; failures are
// routed through calReport, which alerts and starts the retry loop.
func logCalendarStartup() {
	if cfg.SonarrURL == "" && cfg.RadarrURL == "" {
		return
	}
	go func() {
		var ok []string
		if cfg.SonarrURL != "" {
			if err := probeCalendarService("Sonarr"); err != nil {
				calReport("Sonarr", err)
			} else {
				ok = append(ok, "Sonarr → "+cfg.SonarrURL)
			}
		}
		if cfg.RadarrURL != "" {
			if err := probeCalendarService("Radarr"); err != nil {
				calReport("Radarr", err)
			} else {
				ok = append(ok, "Radarr → "+cfg.RadarrURL)
			}
		}
		if len(ok) > 0 {
			logCalendar("calendar: OK — %s", strings.Join(ok, ", "))
		}
	}()
}

var calTmpl = template.Must(template.New("cal").Parse(`{{define "calcell"}}{{if .Blank}}<div class="cell blank"></div>{{else}}<div class="cell{{if .Items}} has-items{{else}} empty{{end}}{{if .Today}} today{{end}}{{if .Past}} past{{end}}{{if .OtherMonth}} other-month{{end}}">
<span class="daynum"><span class="n">{{.DayNum}}</span><span class="mon{{if .MonStart}} at-start{{end}}">{{.Month}}</span></span>
{{if .Items}}<div class="items">
{{range .Items}}<a class="item {{.Source}}{{if .HasFile}} done{{end}}" title="{{.Title}}{{if .Code}} {{.Code}}{{if .CodeLast}}–{{.CodeLast}}{{end}}{{end}}{{if .EpTitle}} · {{.EpTitle}}{{end}}{{if .Badge}} · {{.Badge}}{{end}}{{if .Badge2}} · {{.Badge2}}{{end}}"{{if .Link}} href="{{.Link}}" target="_blank" rel="noopener noreferrer"{{end}}>
<span class="pw">{{if .PosterURL}}<img class="poster" src="{{.PosterURL}}" alt="{{.Title}}" loading="lazy">{{else}}<span class="poster"></span>{{end}}{{if .HasFile}}<span class="check"></span>{{end}}</span>
<span class="cap"><span class="cap-t">{{.Title}}</span>{{if .Code}}<span class="cap-c"><span class="{{.CodeKind}}">{{.Code}}</span>{{if .CodeLast}}<span class="rdash">–</span><span class="{{.CodeLastKind}}">{{.CodeLast}}</span>{{end}}{{if gt .Count 1}}<span class="epn">{{.Count}} episodes</span>{{end}}</span>{{end}}{{if .EpTitle}}<span class="cap-s">{{.EpTitle}}</span>{{end}}{{if .Badge}}<span class="cap-b {{.BadgeKind}}">{{.Badge}}</span>{{end}}{{if .Badge2}}<span class="cap-b {{.BadgeKind2}}">{{.Badge2}}</span>{{end}}</span>
</a>{{end}}
</div>{{end}}
</div>{{end}}{{end}}<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="1800">
<title>Calendar</title>
<link rel="icon" type="image/png" href="/icon.png">
<style>
:root {
  color-scheme: dark;
  --bg:        #14161c;
  --bg-2:      #181b22;
  --surface:   #1c1f27;
  --surface-2: #262a35;
  --line:      #333742;
  --line-soft: #262a35;
  --text:      #e8eaef;
  --text-dim:  #9aa1af;
  --text-faint:#6b7280;
  --tv:        #35d0e0;
  --movie:     #f5b73d;
  --done:      #43d492;
  --today:     #1ea7e0;
  --today-rgb: 30, 167, 224;
  --ep-mid:    #6ea8ff;
  --ep-pre:    #5fd39a;
  --ep-fin:    #f08a8a;
  --radius:    16px;
  --shadow:    0 1px 2px rgba(0,0,0,.3), 0 8px 24px -12px rgba(0,0,0,.55);
}
* { box-sizing: border-box; }
html { -webkit-text-size-adjust: 100%; }
body {
  margin: 0; padding: 0 1.25rem 4rem;
  background: var(--bg);
  color: var(--text);
  font: 15px/1.55 ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
main { max-width: 1200px; margin: 0 auto; }

.topbar {
  margin: 0 -1.25rem 1.25rem; padding: 1.1rem 0 .9rem;
  background: rgba(20, 22, 28, .6);
  backdrop-filter: blur(18px) saturate(140%);
  -webkit-backdrop-filter: blur(18px) saturate(140%);
  border-bottom: 1px solid var(--line-soft);
}
.bar {
  display: flex; align-items: center; gap: .85rem;
  max-width: 1200px; margin: 0 auto; padding: 0 1.25rem;
}
.titles { display: flex; flex-direction: column; gap: .12rem; margin-right: auto; }
h1 {
  margin: 0; font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em;
  color: var(--text);
}
h1 a { color: inherit; text-decoration: none; }
h1 a:hover { color: var(--text-dim); }
h1 .mlabel { color: var(--text-dim); font-weight: 550; margin-left: .5rem; }
.sub {
  font-size: .72rem; font-weight: 600; letter-spacing: .02em;
  color: var(--text-faint); text-decoration: none; width: max-content;
  transition: color .12s ease;
}
.sub:hover { color: var(--today); }

.nav { display: flex; gap: .55rem; flex-shrink: 0; align-items: center; }
.nav .arrow {
  display: flex; align-items: center; justify-content: center;
  font-size: 1.4rem; line-height: 1; text-decoration: none; padding: 0 .1rem;
  color: var(--text-faint); transition: color .12s ease;
}
.nav a.arrow:hover { color: var(--today); }
.nav span.arrow { opacity: .28; cursor: default; }

.warn {
  background: linear-gradient(180deg, rgba(245,183,61,.12), rgba(245,183,61,.06));
  border: 1px solid rgba(245,183,61,.28); color: #f3cd82;
  padding: .7rem .9rem; border-radius: 12px; font-size: .85rem; margin-bottom: 1.5rem;
}
.warn div + div { margin-top: .3rem; }
.empty {
  color: var(--text-faint); padding: 3.5rem 1rem; text-align: center;
  border: 1px dashed var(--line); border-radius: var(--radius); font-size: .9rem;
}

.cal-head {
  display: grid; grid-template-columns: repeat(7, 1fr); gap: 8px;
  margin-bottom: 8px; padding: 0 4px;
}
.cal-head span {
  font-size: .66rem; font-weight: 700; text-transform: uppercase; letter-spacing: .09em;
  color: var(--text-faint);
}
.cal-grid { display: flex; flex-direction: column; gap: 8px; }
.week { display: grid; grid-template-columns: repeat(7, 1fr); gap: 8px; align-items: stretch; }
.month-break {
  margin: 1.4rem 0 .6rem; font-size: .95rem; font-weight: 700; color: var(--text);
}
.cal-grid > .month-break:first-child { margin-top: 0; }
.cell.blank { background: none; border: none; box-shadow: none; min-height: 0; }

.cell {
  position: relative; display: flex; flex-direction: column;
  background: var(--surface); border: 1px solid var(--line-soft);
  border-radius: 12px; min-height: 140px; padding: .5rem .45rem .6rem;
}
.cell.past { background: var(--bg-2); }
.cell.past .poster { opacity: .7; }
.cell.other-month .daynum { opacity: .45; }
.cell.other-month .poster { opacity: .82; }
.cell.today {
  border-color: rgba(var(--today-rgb), .55);
  background: linear-gradient(180deg, rgba(var(--today-rgb), .10), transparent 60%), var(--surface);
  box-shadow: 0 0 0 1px rgba(var(--today-rgb), .28), 0 8px 24px -12px rgba(var(--today-rgb), .4);
}

.daynum {
  display: flex; align-items: baseline; gap: .35rem;
  font-size: .74rem; font-weight: 700; color: var(--text-faint);
  font-variant-numeric: tabular-nums; margin-bottom: .5rem;
}
.daynum .mon {
  font-size: .63rem; font-weight: 700; text-transform: uppercase; letter-spacing: .06em;
  color: var(--text-dim); display: none;
}
.daynum .mon.at-start { display: inline; }
.cell.today .daynum { color: var(--today); }
.cell.today .daynum .n {
  color: #04222e; background: var(--today); border-radius: 999px;
  padding: .04rem .42rem; font-weight: 800;
}

.items { display: flex; flex-wrap: wrap; gap: .6rem .45rem; }
.item {
  position: relative; display: block; width: 110px;
  text-decoration: none; color: inherit;
}
a.item { cursor: pointer; }
.pw {
  position: relative; display: block; width: 110px; height: 166px;
  border-radius: 8px; overflow: hidden; background: var(--surface-2);
  box-shadow: 0 2px 10px rgba(0,0,0,.5), inset 0 0 0 1px rgba(255,255,255,.05);
  transition: transform .15s ease;
}
.poster { display: block; width: 100%; height: 100%; object-fit: cover; }
.check {
  position: absolute; right: 4px; bottom: 4px;
  width: 4px; height: 4px; border-radius: 50%;
  background: var(--done); box-shadow: 0 0 0 1.5px rgba(0,0,0,.3);
}
.item.done .poster { opacity: .5; }
.cell.today .item.done .poster { opacity: .82; }
.cap { display: block; width: 110px; margin-top: .4rem; line-height: 1.25; }
.cap-t {
  display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
  font-size: .72rem; font-weight: 600; color: var(--text);
}
.cap-c {
  display: block; margin-top: .12rem;
  font-size: .66rem; font-weight: 700; color: var(--ep-mid);
  font-variant-numeric: tabular-nums; letter-spacing: .02em;
}
.cap-c .premiere { color: var(--ep-pre); }
.cap-c .finale { color: var(--ep-fin); }
.cap-c .rdash { color: var(--text-faint); margin: 0 .1em; }
.cap-c .epn {
  display: block; margin-top: .12rem;
  color: var(--text-faint); font-weight: 600;
}
.cap-s, .cap-b { display: none; }
a.item:hover { z-index: 40; }
a.item:hover .pw { transform: translateY(-3px) scale(1.04); }
a.item:hover .cap-t { color: #fff; }

@media (max-width: 760px) {
  body { padding: 0 .9rem 4rem; }
  .topbar { margin: 0 -.9rem 1.25rem; padding: 1rem 0 .85rem; }
  .bar { padding: 0 .9rem; gap: .6rem; }
  .cal-head { display: none; }
  .cal-grid { gap: 0; }
  .week { display: block; }
  .cell { display: none; }
  .cell.has-items {
    display: block; background: none; border: none; border-radius: 0;
    min-height: 0; padding: 1rem 0; border-bottom: 1px solid var(--line-soft);
  }
  .cell.today { box-shadow: none; }
  .cell.today.has-items {
    background: linear-gradient(180deg, rgba(var(--today-rgb), .09), transparent 45%);
    border: 1px solid rgba(var(--today-rgb), .3); border-radius: 12px; padding: 1rem .85rem;
  }
  .cell.past .poster { opacity: 1; }
  .cal-grid.rolling .cell.past.has-items { display: none; }
  .daynum { font-size: .82rem; color: var(--text-dim); margin-bottom: .7rem; }
  .daynum .mon { display: inline; font-size: .78rem; }
  .cell.today .daynum { color: var(--today); }
  .items { flex-direction: column; gap: .9rem; }
  .item { display: flex; align-items: center; gap: 1rem; width: 100%; line-height: 1.45; }
  .pw {
    width: 78px; height: 117px; flex-shrink: 0; border-radius: 7px;
  }
  a.item:hover .pw { transform: none; }
  .cap { width: auto; margin-top: 0; flex: 1; min-width: 0; }
  .cap-t { font-size: .92rem; }
  .cap-c { font-size: .8rem; margin-top: .15rem; }
  .cap-c .epn { display: none; }
  .cap-s { display: block; font-size: .8rem; color: var(--text-dim); margin-top: .1rem; }
  .cap-b { display: inline-block; margin-top: .3rem;
    font-size: .6rem; font-weight: 800; text-transform: uppercase; letter-spacing: .04em;
    padding: .1rem .4rem; border-radius: 5px; }
  .cap-b.premiere { color: var(--ep-pre); background: rgba(95,211,154,.15); }
  .cap-b.finale   { color: var(--ep-fin); background: rgba(240,138,138,.16); }
  .item.done .cap-t { color: var(--text-dim); }
}

@media (prefers-reduced-motion: reduce) {
  * { transition: none !important; }
}
</style>
</head>
<body>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/calendar">Calendar</a>{{if .MonthLabel}}<span class="mlabel">{{.MonthLabel}}</span>{{end}}</h1>
<a class="sub" href="/logs">Logs</a>
</div>
<span class="nav">
{{if .HasPrev}}<a class="arrow" href="/calendar?m={{.PrevOffset}}" aria-label="Previous month" rel="nofollow">‹</a>{{else}}<span class="arrow" aria-hidden="true">‹</span>{{end}}
{{if .HasNext}}<a class="arrow" href="/calendar?m={{.NextOffset}}" aria-label="Next month" rel="nofollow">›</a>{{else}}<span class="arrow" aria-hidden="true">›</span>{{end}}
</span>
</div></div>
<main>
{{if .Warnings}}<div class="warn">{{range .Warnings}}<div>⚠ {{.}}</div>{{end}}</div>{{end}}
{{if .Nothing}}
<div class="empty">No Sonarr or Radarr configured.</div>
{{else if .Empty}}
<div class="empty">Nothing scheduled {{if .MonthLabel}}in {{.MonthLabel}}{{else}}in the coming weeks{{end}}.</div>
{{else}}
<div class="cal-head">{{range .Weekdays}}<span>{{.}}</span>{{end}}</div>
<div class="cal-grid{{if .Rolling}} rolling{{end}}">
{{if .Rolling}}
{{range .Blocks}}<h2 class="month-break">{{.Label}}</h2>
{{range .Weeks}}<div class="week">
{{range .}}{{template "calcell" .}}{{end}}
</div>{{end}}
{{end}}
{{else}}
{{range .Weeks}}<div class="week">
{{range .}}{{template "calcell" .}}{{end}}
</div>{{end}}
{{end}}
</div>
{{end}}
</main>
</body>
</html>`))
