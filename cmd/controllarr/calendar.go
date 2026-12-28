package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"image"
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
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(iconPNG)
}

//go:embed assets/favicon.png
var faviconPNG []byte

func handleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	// cached: pages swapped in place put the same icon link back each time
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(faviconPNG)
}

func handleManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write([]byte(`{"name":"Controllarr","short_name":"Controllarr","start_url":"/calendar","scope":"/","display":"standalone","background_color":"#14161c","theme_color":"#14161c","icons":[{"src":"/apple-touch-icon.png?v=6","sizes":"1024x1024","type":"image/png","purpose":"any"}]}`))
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
	EpID      int    // Sonarr episode id (tv only)
	TmdbID    int    // the show's, for asking Seerr (tv only)
	Link      string // browser-facing Sonarr/Radarr URL for this title
}

func buildCalendar(start, end time.Time) ([]calEntry, []string) {
	loc := time.Local

	var entries []calEntry
	var warnings []string

	if conf().SonarrURL != "" {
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
				if conf().SonarrPublicURL != "" && e.Series.TitleSlug != "" {
					link = conf().SonarrPublicURL + "/series/" + e.Series.TitleSlug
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
					EpID:      e.ID,
					TmdbID:    e.Series.TmdbID,
					Link:      link,
				})
			}
		}
	}

	if conf().RadarrURL != "" {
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
				if conf().RadarrPublicURL != "" && m.TitleSlug != "" {
					link = conf().RadarrPublicURL + "/movie/" + m.TitleSlug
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
	t0 := time.Now()
	entries, warnings := buildCalendar(start, end)
	logCalendarDebug("Calendar: fetched %s from %s on in %d ms%s", plural(len(entries), "item"),
		start.Format("2 Jan"), time.Since(t0).Milliseconds(), calWarnSuffix(warnings))
	e := calCacheEntry{entries: entries, warnings: warnings, at: time.Now()}
	calCache[key] = e
	go prewarmPosters(entries)
	go prewarmCards(entries)
	return e.entries, e.warnings, e.at
}

func calWarnSuffix(w []string) string {
	if len(w) == 0 {
		return ""
	}
	return " — " + strings.Join(w, "; ")
}

// ── Poster proxy ──────────────────────────────────────────────────────────────
//
// Sonarr/Radarr artwork needs the API key, so the browser can't fetch it
// directly. This fetches it with the key attached, and scales it here to the
// exact size it is shown at: browsers (Chrome on Windows above all) shrink a
// big poster to a small one softly. One size per screen density, in the img's
// srcset. Kept in memory (posters rarely change).

const (
	calPosterW, calPosterH = 110, 166 // .pw in the page's styles
	calPosterSharpen       = .6
)

// calPosterDensities are the screen scalings there is a size for, in percent
// (125, 150 and 175 are Windows' own).
var calPosterDensities = []int{100, 125, 150, 175, 200, 300}

// calPosterSrcset is the srcset for a poster link.
func calPosterSrcset(link string) string {
	var out []string
	for _, d := range calPosterDensities {
		out = append(out, fmt.Sprintf("%s&d=%d %gx", link, d, float64(d)/100))
	}
	return strings.Join(out, ", ")
}

const posterTTL = 24 * time.Hour

// Neutral card shown when a poster can't be fetched, so the grid stays tidy.
const posterPlaceholder = `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="180">` +
	`<rect width="120" height="180" fill="#22272e"/>` +
	`<path d="M60 72a15 15 0 100 30 15 15 0 000-30zM30 138c0-16 13-26 30-26s30 10 30 26z" fill="#3a414b"/></svg>`

type posterEntry struct {
	sizes map[int][]byte // density in percent → JPEG
	at    time.Time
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
		baseURL, apiKey = conf().SonarrURL, conf().SonarrAPIKey
	case "movie":
		baseURL, apiKey = conf().RadarrURL, conf().RadarrAPIKey
	}
	if baseURL == "" {
		return posterEntry{}, false
	}
	// their own 500 px high copy covers every size here and is quick to scale
	body, err := fetchArrCover(baseURL, apiKey, id, "poster-500.jpg")
	if err != nil {
		if body, err = fetchArrCover(baseURL, apiKey, id, "poster.jpg"); err != nil {
			return posterEntry{}, false
		}
	}
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return posterEntry{}, false
	}
	e := posterEntry{sizes: map[int][]byte{}, at: time.Now()}
	for _, d := range calPosterDensities {
		if e.sizes[d], err = scalePoster(img, (calPosterW*d+50)/100, (calPosterH*d+50)/100, calPosterSharpen); err != nil {
			return posterEntry{}, false
		}
	}
	return e, true
}

func fetchArrCover(baseURL, apiKey, id, file string) ([]byte, error) {
	req, err := http.NewRequest("GET", baseURL+"/api/v3/mediacover/"+id+"/"+file, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", apiKey)
	return fetchBytes(req)
}

func cachedPoster(src, id string) (posterEntry, bool) {
	key := src + "/" + id
	// a page asks while the prewarm is at it: fetched and scaled once
	mu, _ := posterLocks.LoadOrStore("calendar|"+key, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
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
		d, _ := strconv.Atoi(r.URL.Query().Get("d"))
		body := e.sizes[d]
		if body == nil {
			body = e.sizes[200]
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Write([]byte(posterPlaceholder))
}

// ── HTTP handler ──────────────────────────────────────────────────────────────

// TitleHead and TitleLast split the title before its last word, so the
// downloaded tick can be glued to that word and never wrap onto a line alone.
func (v calItemView) TitleHead() string {
	if i := strings.LastIndexByte(strings.TrimSpace(v.Title), ' '); i >= 0 {
		return strings.TrimSpace(v.Title)[:i+1]
	}
	return ""
}

func (v calItemView) TitleLast() string {
	t := strings.TrimSpace(v.Title)
	return t[strings.LastIndexByte(t, ' ')+1:]
}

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
	PosterSet    template.Srcset
	Card         string // what the details card asks for: "movie=12", "eps=34,35"
	Link         string
	HasFile      bool
}

// collapseItems merges same-series TV episodes that land on one day into a single
// tile with an episode range. The two ends of the range keep their own colour, so
// a season that starts and ends the same day still reads as green opener → red
// finale from one poster. Episodes needn't be adjacent: another show airing in
// between still folds into the series' first tile of the day.
func collapseItems(items []calItemView) []calItemView {
	out := make([]calItemView, 0, len(items))
	seen := map[string]int{} // series title → index in out
	for _, it := range items {
		it.CodeKind = it.BadgeKind
		if i, ok := seen[it.Title]; ok && it.Source == "tv" {
			p := &out[i]
			if p.Count == 0 {
				p.Count = 1
			}
			p.Count++
			if id, ok := strings.CutPrefix(it.Card, "eps="); ok && p.Card != "" {
				p.Card += "," + id
			}
			p.CodeLast = it.Code
			p.CodeLastKind = it.BadgeKind
			p.HasFile = p.HasFile && it.HasFile
			switch {
			case p.BadgeKind == "":
				p.Badge, p.BadgeKind = it.Badge, it.BadgeKind
			case it.BadgeKind == "finale" && p.BadgeKind != "finale":
				p.Badge2, p.BadgeKind2 = it.Badge, it.BadgeKind
			}
			p.EpTitle = "" // the range says it; one episode's title would be wrong
			continue
		}
		if it.Source == "tv" {
			seen[it.Title] = len(out)
		}
		out = append(out, it)
	}
	return out
}

type calCell struct {
	DayNum      int
	Weekday     string
	WeekdayFull string
	Month       string
	MonStart    bool // the first day shown, or of a month: the phone list may name the month
	ListPill    bool // first day the phone list shows in a new month: pill in its header
	Today       bool
	Past        bool
	OtherMonth  bool // leading/trailing day from an adjacent month
	HasTV       bool // lets the Shows/Movies filter hide days that only carry the other kind
	HasMovie    bool
	Items       []calItemView
	Reminders   *reminderDay // reminder emails that go out, or went out, this day
	Deletions   *deletionDay // what Cleanup deletes, or deleted, this day
	IconTV      bool         // an icon about shows, for the filter
	IconMovie   bool
}

// calWeek is one grid row. Before marks the rolling view's past weeks: only the
// phone list shows them (folded away until you scroll up); the desktop grid hides them.
type calWeek struct {
	Before bool
	Days   []calCell
	Months []calMonthName // desktop grid: named above the week
}

type calMonthName struct {
	Col        int // over this day of the week, from 1
	Name       string
	OtherMonth bool
}

type calView struct {
	MonthLabel string
	HasPrev    bool
	HasNext    bool
	PrevHref   string
	NextHref   string
	Weeks      []calWeek
	Warnings   []string
	Nothing    bool
	Empty      bool
	Rolling    bool // default view anchored to the current week — mobile hides earlier days
}

const (
	calDefaultWeeks = 8 // the default view: current week + this many weeks forward
	calWeeksBack    = 4 // …plus this many past weeks, which only the phone list shows
	calMonthsBack   = 1 // how far the header arrows may step back from the current month
	calMonthsFwd    = 4 // …and forward
)

func handleCalendar(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/calendar" {
		http.NotFound(w, r)
		return
	}

	// No ?m= is the default rolling view anchored to the current week; ?m=N
	// browses the whole calendar month N months away (?m=0 is this month, the
	// first step back from the rolling view).
	offset, rolling := 0, true
	if v, err := strconv.Atoi(r.URL.Query().Get("m")); err == nil {
		offset, rolling = v, false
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
	beforeWeeks := 0
	if rolling {
		beforeWeeks = calWeeksBack
		gridStart = weekStart(now, loc).AddDate(0, 0, -beforeWeeks*7)
		gridEnd = weekStart(now, loc).AddDate(0, 0, calDefaultWeeks*7)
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
		HasPrev:    offset > -calMonthsBack,
		HasNext:    offset < calMonthsFwd,
		PrevHref:   fmt.Sprintf("/calendar?m=%d", offset-1),
		NextHref:   fmt.Sprintf("/calendar?m=%d", offset+1),
		Empty:      true,
		Rolling:    rolling,
	}
	if rolling { // ‹ opens this whole month, › the next one
		view.PrevHref = "/calendar?m=0"
		view.HasPrev = true
	} else if offset == -1 { // › from last month: back to the rolling view
		view.NextHref = "/calendar"
	}

	if conf().SonarrURL == "" && conf().RadarrURL == "" {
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
		poster, posterSet := "", template.Srcset("")
		if e.PosterID > 0 {
			poster = fmt.Sprintf("/calendar/poster?src=%s&id=%d", e.Source, e.PosterID)
			posterSet = template.Srcset(calPosterSrcset(poster))
		}
		card := ""
		if e.Source == "movie" && e.PosterID > 0 {
			card = fmt.Sprintf("movie=%d", e.PosterID)
		} else if e.EpID > 0 {
			card = fmt.Sprintf("eps=%d", e.EpID)
		}
		byDay[key] = append(byDay[key], calItemView{
			Source:    e.Source,
			Title:     e.Title,
			Code:      e.Code,
			EpTitle:   e.EpTitle,
			Badge:     e.Badge,
			BadgeKind: e.BadgeKind,
			PosterURL: poster,
			PosterSet: posterSet,
			Card:      card,
			Link:      e.Link,
			HasFile:   e.HasFile,
		})
	}

	var reminders map[string]*reminderDay
	var deletions map[string]*deletionDay
	if conf().CalendarReminders {
		reminders = remindersByDay(now)
	}
	if conf().CalendarCleanup {
		deletions = deletionsByDay(now)
	}
	prevShown := time.Month(0) // month of the last day the phone list shows
	for wk := 0; wk < nWeeks; wk++ {
		week := make([]calCell, 0, 7)
		for d := 0; d < 7; d++ {
			day := gridStart.AddDate(0, 0, wk*7+d)
			items := collapseItems(byDay[day.Format("2006-01-02")])
			rem, del := reminders[day.Format("2006-01-02")], deletions[day.Format("2006-01-02")]
			hasIcon := rem != nil || del != nil
			if len(items) > 0 || hasIcon {
				view.Empty = false
			}
			var hasTV, hasMovie bool
			for _, it := range items {
				hasTV = hasTV || it.Source == "tv"
				hasMovie = hasMovie || it.Source == "movie"
			}
			week = append(week, calCell{
				DayNum:      day.Day(),
				Weekday:     day.Format("Mon"),
				WeekdayFull: day.Format("Monday"),
				Month:       day.Format("January"),
				MonStart:    wk == beforeWeeks && d == 0 || day.Day() == 1,
				Today:       day.Equal(today),
				Past:        day.Before(today),
				OtherMonth:  !rolling && day.Month() != viewMonth.Month(),
				HasTV:       hasTV,
				HasMovie:    hasMovie,
				Items:       items,
				Reminders:   rem,
				Deletions:   del,
				IconTV:      rem != nil && rem.TV || del != nil && del.TV,
				IconMovie:   rem != nil && rem.Movie || del != nil && del.Movie,
			})
			// The phone list shows today and days with items or an icon; the first of
			// those in a new month gets a pill.
			c := &week[len(week)-1]
			if c.Today || len(items) > 0 || hasIcon {
				// (the first one too when it's in an earlier month than today)
				c.ListPill = prevShown != 0 && day.Month() != prevShown || prevShown == 0 && day.Month() != now.Month()
				prevShown = day.Month()
			}
		}
		var months []calMonthName
		for d, c := range week {
			if c.MonStart {
				months = append(months, calMonthName{d + 1, c.Month, c.OtherMonth})
			}
		}
		view.Weeks = append(view.Weeks, calWeek{Before: wk < beforeWeeks, Days: week, Months: months})
	}

	renderCalendar(w, view)
}

func renderCalendar(w http.ResponseWriter, view calView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := calTmpl.Execute(w, view); err != nil && !clientGone(err) {
		logError("Calendar: ERROR rendering page — %v", err)
	}
}

// ── Calendar service health ───────────────────────────────────────────────────
//
// The calendar pulls Sonarr/Radarr on demand, so there is no persistent
// connection — but a fetch that keeps failing still needs to be surfaced. Each
// live fetch (and the startup probe) reports its result through calReport,
// which logs the OK→FAIL transition, kicks a retry loop, and logs recovery on
// the way back. The retry loop is what actually alerts (via ntfy), and only
// once the failure survives a retry — see alertAfterFailures.

var (
	calStateMu      sync.Mutex
	calServiceOK    = map[string]bool{"Sonarr": true, "Radarr": true}
	calReconnecting = map[string]bool{}
	calAlerted      = map[string]bool{}
)

func calReport(service string, err error) {
	calStateMu.Lock()
	defer calStateMu.Unlock()
	if err != nil {
		if calServiceOK[service] {
			calServiceOK[service] = false
			logArrStatus("%s: failed — %s: %v", service, calServiceURL(service), err)
		}
		if !calReconnecting[service] {
			calReconnecting[service] = true
			go startCalendarReconnect(service)
		}
		return
	}
	if !calServiceOK[service] {
		calServiceOK[service] = true
		logArrStatus("%s: connected — %s", service, calServiceURL(service))
		if calAlerted[service] {
			calAlerted[service] = false
			notifyRecovered(fmt.Sprintf("%s: connected — %s", service, calServiceURL(service)))
		}
	}
}

func calServiceURL(service string) string {
	if service == "Radarr" {
		return conf().RadarrURL
	}
	return conf().SonarrURL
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
	failCount := 1 // the failure that triggered this loop
	for attempt := 0; ; attempt++ {
		wait := reconnectDelay(attempt)
		logArrDebug("%s: retrying in %s...", service, formatDuration(wait))
		time.Sleep(wait)
		if err := probeCalendarService(service); err != nil {
			failCount++
			logArrStatus("%s: retry failed — %v", service, err)
			if failCount >= alertAfterFailures {
				calStateMu.Lock()
				alreadyAlerted := calAlerted[service]
				calAlerted[service] = true
				calStateMu.Unlock()
				if !alreadyAlerted {
					notifyError(fmt.Sprintf("%s: failed — %s: %v", service, calServiceURL(service), err))
				}
			}
			continue
		}
		calStateMu.Lock()
		wasDown := !calServiceOK[service]
		alerted := calAlerted[service]
		calServiceOK[service] = true
		calAlerted[service] = false
		calReconnecting[service] = false
		calStateMu.Unlock()
		logArrStatus("%s: connected — %s", service, calServiceURL(service))
		if wasDown && alerted {
			notifyRecovered(fmt.Sprintf("%s: connected — %s", service, calServiceURL(service)))
		}
		return
	}
}

// logCalendarStartup probes each configured service at boot (with silent
// startupProbe retries); a failure that survives them is routed through calReport, which alerts and starts the retry loop.
func logCalendarStartup() {
	if conf().SonarrURL == "" && conf().RadarrURL == "" {
		return
	}
	go func() {
		if conf().SonarrURL != "" {
			if err := startupProbe(func() error { return probeCalendarService("Sonarr") }); err != nil {
				calReport("Sonarr", err)
			} else {
				logArrStatus("Sonarr: connected — %s", conf().SonarrURL)
			}
		}
		if conf().RadarrURL != "" {
			if err := startupProbe(func() error { return probeCalendarService("Radarr") }); err != nil {
				calReport("Radarr", err)
			} else {
				logArrStatus("Radarr: connected — %s", conf().RadarrURL)
			}
		}
	}()
}

var calTmpl = template.Must(template.New("cal").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#14161c">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="black">
<meta name="apple-mobile-web-app-title" content="Calendar">
<link rel="manifest" href="/manifest.webmanifest">
<link rel="apple-touch-icon" sizes="1024x1024" href="/apple-touch-icon.png?v=6">
<meta http-equiv="refresh" content="1800">
<title>Calendar</title>
<link rel="icon" type="image/png" sizes="256x256" href="/favicon.png?v=2">
` + faviconLink("/calendar") + `
<script>try { var f = localStorage.getItem('calFilter'); if (f === 'tv' || f === 'movie') document.documentElement.dataset.f = f; } catch (e) {}
// phone: past days stay folded away until you scroll up, so the list opens at
// today from the first paint instead of jumping there after it
if (!location.hash && matchMedia('(max-width: 760px)').matches) document.documentElement.classList.add('fold');</script>
` + pageNav + fontPreload + `<style>` + fontCSS + `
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
  --radius:    10px;
  --wide:      2000px;
  --shadow:    0 1px 2px rgba(0,0,0,.3), 0 8px 24px -12px rgba(0,0,0,.55);
}
* { box-sizing: border-box; }
html { -webkit-text-size-adjust: 100%; }
body {
  margin: 0; padding: 0 1.25rem calc(4rem + env(safe-area-inset-bottom));
  background: var(--bg);
  color: var(--text);
  font: 15px/1.55 "Inter", ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
main { max-width: var(--wide); margin: 0 auto; }

.topbar {
  margin: 0 -1.25rem 1.25rem; padding: 1.1rem 0 .9rem;
  background: rgba(20, 22, 28, .6);
  backdrop-filter: blur(18px) saturate(140%);
  -webkit-backdrop-filter: blur(18px) saturate(140%);
  border-bottom: 1px solid var(--line-soft);
}
.bar {
  display: flex; align-items: center; gap: .85rem;
  max-width: calc(var(--wide) + 2.5rem); margin: 0 auto; padding: 0 1.25rem;
}
.titles { display: flex; flex-direction: column; gap: .12rem; margin-right: auto; position: relative; }
.subs { display: flex; gap: .8rem; }
/* Phone only: the whole title block steps to the next page, rotating
   Calendar → History → Logs (desktop shows both other pages as links). */
.swap { display: none; }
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
/* back to today, on a month opened with the arrows */
.nav .now { font-size: .8rem; font-weight: 600; letter-spacing: .01em; text-decoration: none; color: var(--text); transition: color .12s ease; }
.nav a.now:hover { color: var(--today); }

.filter { display: flex; gap: 1.1rem; margin-right: 1rem; }
.filter button {
  position: relative; font: inherit; font-size: .8rem; font-weight: 600; letter-spacing: .01em;
  color: var(--text-faint); background: none; border: 0; padding: .35rem 0; cursor: pointer;
  transition: color .15s ease; -webkit-tap-highlight-color: transparent;
}
.filter button::after {
  content: ""; position: absolute; left: 0; right: 0; bottom: 0; height: 2px; border-radius: 2px;
  background: var(--today); transform: scaleX(0); transition: transform .2s ease;
}
.filter button:hover { color: var(--text-dim); }
html:not([data-f]) .filter [data-f="all"],
html[data-f="tv"] .filter [data-f="tv"],
html[data-f="movie"] .filter [data-f="movie"] { color: var(--text); }
html:not([data-f]) .filter [data-f="all"]::after,
html[data-f="tv"] .filter [data-f="tv"]::after,
html[data-f="movie"] .filter [data-f="movie"]::after { transform: scaleX(1); }

.cycle { display: none; }

/* Shows/Movies filter: the grid keeps every day, only the other kind's posters go. */
html[data-f="tv"] .item.movie, html[data-f="movie"] .item.tv { display: none; }

.warn {
  background: linear-gradient(180deg, rgba(245,183,61,.12), rgba(245,183,61,.06));
  border: 1px solid rgba(245,183,61,.28); color: #f3cd82;
  padding: .7rem .9rem; border-radius: 10px; font-size: .85rem; margin-bottom: 1.5rem;
}
.warn div + div { margin-top: .3rem; }
.empty {
  color: var(--text-faint); padding: 3.5rem 1rem; text-align: center;
  border: 1px dashed var(--line); border-radius: var(--radius); font-size: .9rem;
}

.cal-grid { display: flex; flex-direction: column; gap: 8px; }
/* minmax(0, …): a long heading must not widen its own column */
.week { display: grid; grid-template-columns: repeat(7, minmax(0, 1fr)); gap: 8px; align-items: stretch; }
.week.before { display: none; } /* rolling view's past weeks: phone list only */

.cell {
  position: relative; display: flex; flex-direction: column;
  background: var(--surface); border: 1px solid var(--line-soft);
  border-radius: 10px; min-height: 140px; padding: .5rem .45rem .6rem;
}
.cell.past { background: var(--bg-2); }
.cell.past .poster { opacity: .7; }
.cell.other-month .daynum { opacity: .45; }
.cell.other-month .poster { opacity: .82; }
/* Today: one even, faint blue tint and a single border; the solid day pill
   does the rest. */
.cell.today {
  border-color: rgba(var(--today-rgb), .5);
  background: linear-gradient(rgba(var(--today-rgb), .05), rgba(var(--today-rgb), .05)), var(--surface);
}

.daynum {
  display: flex; align-items: baseline; gap: .35rem;
  font-size: .74rem; font-weight: 700; color: var(--text-faint);
  font-variant-numeric: tabular-nums; margin-bottom: .5rem;
}
.daynum .dnum { display: flex; align-items: baseline; gap: .3rem; border-radius: 999px; }
.daynum .mon {
  font-size: .63rem; font-weight: 700; text-transform: uppercase; letter-spacing: .06em;
  color: var(--text-dim); display: none;
}
.daynum .mon { white-space: nowrap; }
/* a month's name, above the week over the first day shown of it */
.months { grid-column: 1 / -1; display: grid; grid-template-columns: subgrid; font-size: .88rem; font-weight: 700; line-height: 1.25rem; }
.months span { grid-row: 1; padding-left: .1rem; white-space: nowrap; }
.months .other-month { opacity: .45; }
.week + .week > .months { margin-top: .6rem; }
.week.before + .week > .months { margin-top: 0; }
@media (min-width: 761px) {
  .daynum { container-type: inline-size; box-sizing: content-box; height: 1.2rem; } /* today's pill makes no day taller */
  /* a narrow column: the icons move closer together, then the weekday makes room for them */
  @container (max-width: 8.2rem) {
    .rems:has(.rem + .rem) { margin-right: -.15rem; }
    .rem:has(+ .rem), .rem + .rem { padding-left: .15rem; padding-right: .15rem; }
  }
  @container (max-width: 6.9rem) { .dnum:has(~ .rems .rem + .rem) .wd { display: none; } }
  @container (max-width: 6.2rem) { .dnum:has(~ .rems) .wd { display: none; } }
  @container (max-width: 5rem) {
    .cell.today .dnum:has(~ .rems .rem + .rem) { padding-left: .3rem !important; padding-right: .3rem !important; }
    .rem:has(+ .rem), .rem + .rem { padding-left: .07rem; padding-right: .07rem; }
  }
}
.daynum .wf { display: none; }
.daynum .wd {
  font-size: .63rem; font-weight: 700; text-transform: uppercase; letter-spacing: .06em;
  color: var(--text-dim);
}
.cell.today .daynum { color: var(--today); }
.cell.today .daynum .dnum {
  color: #04222e; background: var(--today);
  padding: .04rem .5rem; font-weight: 800;
}
.cell.today .daynum .dnum .wd { color: inherit; }

.items { display: flex; flex-wrap: wrap; gap: .6rem .45rem; }
.item {
  position: relative; display: block; width: 110px;
  text-decoration: none; color: inherit;
}
a.item { cursor: pointer; }
.pw {
  position: relative; display: block; width: 110px; height: 166px;
  border-radius: 10px; overflow: hidden; background: var(--surface-2);
  box-shadow: 0 2px 10px rgba(0,0,0,.5), inset 0 0 0 1px rgba(255,255,255,.05);
  transition: transform .15s ease;
}
.poster { display: block; width: 100%; height: 100%; object-fit: cover; }
.item.done .poster { opacity: .5; }
.cell.today .item.done .poster { opacity: .82; }
.cap { display: block; width: 110px; margin-top: .4rem; line-height: 1.25; }
.cap-t {
  display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
  font-size: .72rem; font-weight: 600; color: var(--text);
}
/* the downloaded tick follows the title's last word, glued to it; a title
   too long for its lines with it is shortened (…) by the script, never the tick */
.nw { white-space: nowrap; }
.tick { display: inline-block; width: 1em; height: 1em; margin-left: .25em; vertical-align: -.15em; color: var(--done); }
.cap-c {
  display: block; margin-top: .12rem;
  font-size: .66rem; font-weight: 700; color: var(--ep-mid);
  font-variant-numeric: tabular-nums; letter-spacing: .02em;
}
.cap-c .premiere { color: var(--ep-pre); }
.cap-c .finale { color: var(--ep-fin); }
.cap-c .rdash { color: var(--text-faint); margin: 0 .1em; }
.cap-s, .cap-b { display: none; }
@media (min-width: 761px) {
  /* the title has the whole column, not just the poster's width */
  .items { container-type: inline-size; }
  .item, .cap { width: 100%; }
  .cap-t { -webkit-line-clamp: 3; overflow-wrap: break-word; }
  /* a big screen: the text goes beside the poster, in full, with the episode's name */
  @container (min-width: 12rem) {
    .item { display: flex; gap: .65rem; }
    .pw { flex: none; }
    .cap { flex: 1; width: auto; min-width: 0; margin-top: .1rem; }
    .cap-t { display: block; overflow: visible; font-size: .8rem; }
    .cap-c { margin-top: .25rem; font-size: .72rem; }
    .cap-s { display: -webkit-box; -webkit-line-clamp: 4; -webkit-box-orient: vertical; overflow: hidden; overflow-wrap: break-word;
      margin-top: .25rem; font-size: .72rem; line-height: 1.35; color: var(--text-dim); }
  }
}
a.item:hover { z-index: 40; }
a.item:hover .pw { transform: translateY(-3px) scale(1.04); }
a.item:hover .cap-t { color: #fff; }

@media (max-width: 760px) {
  .sub + .sub { display: none; }
  .swap { display: block; position: absolute; inset: -.4rem -.6rem; -webkit-tap-highlight-color: transparent; }
  body { padding: 0 .9rem calc(4rem + env(safe-area-inset-bottom)); }
  /* the header scrolls away like on the other pages; only the day headings stick */
  .topbar { margin: 0 -.9rem .5rem; padding: calc(.7rem + env(safe-area-inset-top)) 0 .7rem; }
  .bar { padding: 0 .9rem; gap: .6rem; }
  /* Phone: no month arrows or tab row — one button cycles All → Movies → Shows,
     with dots showing where in the cycle it is. */
  .nav .arrow, .nav .now, .nav .filter { display: none; }
  .cycle {
    display: flex; flex-direction: column; align-items: center; justify-content: center; gap: .3rem;
    min-width: 4.6rem; height: 44px; padding: 0 .2rem;
    font: inherit; font-size: .88rem; font-weight: 650; line-height: 1;
    color: var(--text); background: none; border: 0; cursor: pointer;
    -webkit-tap-highlight-color: transparent; transition: opacity .12s ease;
  }
  .cycle:active { opacity: .6; }
  .cycle .cl { display: none; }
  html:not([data-f]) .cycle .cl-all, html[data-f="movie"] .cycle .cl-movie, html[data-f="tv"] .cycle .cl-tv { display: block; }
  .cycle .dots { display: flex; gap: 4px; }
  .cycle .dots i { width: 5px; height: 5px; border-radius: 50%; background: var(--line); transition: background .15s ease; }
  html:not([data-f]) .cycle .dots i:nth-child(1),
  html[data-f="movie"] .cycle .dots i:nth-child(2),
  html[data-f="tv"] .cycle .dots i:nth-child(3) { background: var(--today); }
  /* Each day is one block that ends exactly where the next begins (spacing lives
     inside .items, not as margin), so the next header pushes the sticky one up. */
  .cal-grid { display: block; }
  .week { display: block; }
  .cell { display: none; }
  .cell.has-items, .cell.has-rem, .cell.today {
    display: block; background: none; border: none; border-radius: 0;
    min-height: 0; padding: 0; margin: 0; box-shadow: none;
  }
  .cell.past .poster { opacity: 1; }
  .week.before { display: block; }
  html.fold .week.before, html.fold .cell.past { display: none; }
  .daynum {
    position: sticky; top: env(safe-area-inset-top, 0px); z-index: 20;
    justify-content: flex-start; align-items: baseline; gap: .5rem;
    margin: 0 -.9rem; padding: .55rem .9rem .45rem;
    background: var(--bg);
    font-size: 1rem; font-weight: 650; color: var(--text);
  }
  .daynum .dnum { gap: .4rem; align-items: baseline; }
  .months { display: none; } /* the list names it next to the date */
  .daynum .mon.at-start { display: inline; font-size: .8rem; color: var(--text-faint); font-weight: 600; }
  .daynum:has(.pill-l), .daynum:has(.pill-l) .dnum { align-items: center; }
  .daynum .mon.pill-l {
    display: inline; margin-left: .2rem; padding: .22rem .75rem; border-radius: 999px; line-height: 1.2;
    background: rgba(var(--today-rgb), .16); color: var(--today); font-size: .95rem; font-weight: 650; text-transform: none; letter-spacing: 0;
  }
  .daynum .ws { display: none; }
  .daynum .wf { display: inline; }
  .daynum .wd { font-size: 1rem; font-weight: 650; color: var(--text); text-transform: none; letter-spacing: 0; }
  /* Filtered: drop days with nothing of the chosen kind; today always stays. */
  html[data-f="tv"] .cell:not(.has-tv):not(.rem-tv):not(.today),
  html[data-f="movie"] .cell:not(.has-movie):not(.rem-movie):not(.today) { display: none; }
  html[data-f="tv"] .cell:not(.has-tv) .items,
  html[data-f="movie"] .cell:not(.has-movie) .items { display: none; }
  .cell.today.empty::after,
  html[data-f="tv"] .cell.today:not(.has-tv)::after,
  html[data-f="movie"] .cell.today:not(.has-movie)::after {
    content: "Nothing scheduled today"; display: block; padding: .3rem 0 1.1rem;
    font-size: .9rem; color: var(--text-faint);
  }
  .cell.today .daynum { color: var(--text); }
  .cell.today .daynum .dnum { background: none; padding: 0; color: var(--text); }
  .cell.today .daynum .wd { color: var(--text); }
  .cell.today .daynum .mon { color: var(--text-faint); }
  .cell.today .daynum::after {
    content: "Today"; order: 3; margin-left: auto; align-self: center;
    font-size: .62rem; font-weight: 800; letter-spacing: .06em; text-transform: uppercase;
    color: #04222e; background: var(--today); padding: .12rem .5rem; border-radius: 999px;
  }
  .cell.other-month .daynum { opacity: 1; color: var(--text-dim); }
  .items { padding: .6rem 0 1.1rem; }
  .daynum { scroll-margin-top: env(safe-area-inset-top, 0px); }
  .items { flex-direction: column; gap: .9rem; }
  .item {
    display: flex; align-items: center; gap: .9rem; width: 100%; line-height: 1.45;
    background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px;
    padding: .55rem .9rem .55rem .55rem; -webkit-tap-highlight-color: transparent;
    transition: background .12s ease;
  }
  a.item:active { background: var(--surface-2); }
  .pw {
    width: 78px; height: 117px; flex-shrink: 0; border-radius: 10px;
  }
  a.item:hover .pw { transform: none; }
  .cap { width: auto; margin-top: 0; flex: 1; min-width: 0; }
  .cap-t { font-size: .92rem; }
  .cap-c { font-size: .8rem; margin-top: .15rem; }
    .cap-s { display: block; font-size: .8rem; color: var(--text-dim); margin-top: .1rem; }
  .cap-b { display: inline-block; margin-top: .3rem;
    font-size: .68rem; font-weight: 800; text-transform: uppercase; letter-spacing: .04em;
    padding: .12rem .5rem; border-radius: 10px; }
  .cap-b.premiere { color: var(--ep-pre); background: rgba(95,211,154,.15); }
  .cap-b.finale   { color: var(--ep-fin); background: rgba(240,138,138,.16); }
  .item.done .cap-t { color: var(--text-dim); }
  .item.done .poster { opacity: .6; }
  .cap-c { font-size: .88rem; }
}

` + cardCSS + reminderCSS + `
@media (prefers-reduced-motion: reduce) {
  * { transition: none !important; }
}
@media (max-width: 760px) {
  html { font-size: 17px; }
  body { font-size: 16px; }
}
` + tabbarCSS + `</style>
</head>
<body>
<aside class="side rail navonly">` + railHead("/calendar") + `</aside>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/calendar">Calendar</a>{{if .MonthLabel}}<span class="mlabel">{{.MonthLabel}}</span>{{end}}</h1>
<div class="subs"><a class="sub" href="/history">History</a><a class="sub" href="/logs">Logs</a><a class="sub" href="/cleanup">Cleanup</a><a class="sub" href="/settings">Settings</a></div>
<a class="swap" href="/history" aria-hidden="true" tabindex="-1"></a>
</div>
<span class="nav">
<button type="button" class="cycle" aria-label="Change filter"><span class="cl cl-all">All</span><span class="cl cl-movie">Movies</span><span class="cl cl-tv">Shows</span><span class="dots"><i></i><i></i><i></i></span></button>
<span class="filter" role="group" aria-label="Show">
<button type="button" data-f="all">All</button>
<button type="button" data-f="movie">Movies</button>
<button type="button" data-f="tv">Shows</button>
</span>
{{if .HasPrev}}<a class="arrow" href="{{.PrevHref}}" aria-label="Previous month" rel="nofollow">‹</a>{{else}}<span class="arrow" aria-hidden="true">‹</span>{{end}}
{{if not .Rolling}}<a class="now" href="/calendar">Today</a>
{{end}}{{if .HasNext}}<a class="arrow" href="{{.NextHref}}" aria-label="Next month" rel="nofollow">›</a>{{else}}<span class="arrow" aria-hidden="true">›</span>{{end}}
</span>
</div></div>
<main>
{{if .Warnings}}<div class="warn">{{range .Warnings}}<div>⚠ {{.}}</div>{{end}}</div>{{end}}
{{if .Nothing}}
<div class="empty">No Sonarr or Radarr configured.</div>
{{else if .Empty}}
<div class="empty">Nothing scheduled {{if .MonthLabel}}in {{.MonthLabel}}{{else}}in the coming weeks{{end}}.</div>
{{else}}
<div class="cal-grid{{if .Rolling}} rolling{{end}}">
{{range .Weeks}}<div class="week{{if .Before}} before{{end}}">
{{if .Months}}<div class="months">{{range .Months}}<span{{if .OtherMonth}} class="other-month"{{end}} style="grid-column: {{.Col}}">{{.Name}}</span>{{end}}</div>{{end}}
{{range .Days}}<div class="cell{{if .Items}} has-items{{else}} empty{{end}}{{if .HasTV}} has-tv{{end}}{{if .HasMovie}} has-movie{{end}}{{if or .Reminders .Deletions}} has-rem{{end}}{{if .IconTV}} rem-tv{{end}}{{if .IconMovie}} rem-movie{{end}}{{if .Today}} today{{end}}{{if .Past}} past{{end}}{{if .OtherMonth}} other-month{{end}}">
<span class="daynum"><span class="dnum"><span class="wd"><span class="ws">{{.Weekday}}</span><span class="wf">{{.WeekdayFull}}</span></span><span class="n">{{.DayNum}}</span></span><span class="mon{{if .MonStart}} at-start{{end}}{{if .ListPill}} pill-l{{end}}">{{.Month}}</span>{{if or .Reminders .Deletions}}<span class="rems">{{with .Deletions}}` + deletionHTML + `{{end}}{{with .Reminders}}` + reminderHTML + `{{end}}</span>{{end}}</span>
{{if .Items}}<div class="items">
{{range .Items}}<a class="item {{.Source}}{{if .HasFile}} done{{end}}"{{if .Card}} data-card="{{.Card}}"{{else}} title="{{.Title}}{{if .Code}} {{.Code}}{{if .CodeLast}}–{{.CodeLast}}{{end}}{{end}}{{if .EpTitle}} · {{.EpTitle}}{{end}}{{if .Badge}} · {{.Badge}}{{end}}{{if .Badge2}} · {{.Badge2}}{{end}}"{{end}}{{if .Link}} href="{{.Link}}" target="_blank" rel="noopener noreferrer"{{end}}>
<span class="pw">{{if .PosterURL}}<img class="poster" src="{{.PosterURL}}" srcset="{{.PosterSet}}" alt="{{.Title}}" loading="lazy">{{else}}<span class="poster"></span>{{end}}</span>
<span class="cap"><span class="cap-t">{{if .HasFile}}<span class="th">{{.TitleHead}}</span><span class="nw"><span class="tl">{{.TitleLast}}</span><svg class="tick" viewBox="0 0 16 16" role="img" aria-label="Downloaded"><path d="M3.5 8.4l2.9 2.9 6.1-6.3" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"/></svg></span>{{else}}{{.Title}}{{end}}</span>{{if .Code}}<span class="cap-c"><span class="{{.CodeKind}}">{{.Code}}</span>{{if .CodeLast}}<span class="rdash">–</span><span class="{{.CodeLastKind}}">{{.CodeLast}}</span>{{end}}</span>{{end}}{{if .EpTitle}}<span class="cap-s">{{.EpTitle}}</span>{{end}}{{if .Badge}}<span class="cap-b {{.BadgeKind}}">{{.Badge}}</span>{{end}}{{if .Badge2}}<span class="cap-b {{.BadgeKind2}}">{{.Badge2}}</span>{{end}}</span>
</a>{{end}}
</div>{{end}}
</div>{{end}}
</div>{{end}}
</div>
{{end}}
</main>
<script>
// a downloaded item's title that runs past its lines with its tick: drop words
// from the end (…) until it fits, then letters if the last word is too wide,
// so the tick always shows
(function () {
  function fit() {
    document.querySelectorAll('.cap-t .tick').forEach(function (tick) {
      var c = tick.closest('.cap-t'), th = c.querySelector('.th'), tl = c.querySelector('.tl');
      if (!c.dataset.full) c.dataset.full = (th.textContent + tl.textContent).trim();
      var words = c.dataset.full.split(/\s+/);
      th.textContent = words.slice(0, -1).join(' ') + (words.length > 1 ? ' ' : '');
      tl.textContent = words[words.length - 1];
      while (c.scrollHeight > c.clientHeight + 1 && words.length > 1) {
        words.pop();
        th.textContent = words.slice(0, -1).join(' ') + (words.length > 1 ? ' ' : '');
        tl.textContent = words[words.length - 1].replace(/[,:;.\-–]+$/, '') + '…';
      }
      // a last word wider than the line would push the tick out sideways: trim letters
      var w = tl.textContent.replace(/…$/, '');
      while (c.scrollWidth > c.clientWidth && w.length > 1) {
        w = w.slice(0, -1);
        tl.textContent = w.replace(/[,:;.\-–]+$/, '') + '…';
      }
    });
  }
  fit();
  if (document.fonts) document.fonts.ready.then(fit);
  var t; window.addEventListener('resize', function () { clearTimeout(t); t = setTimeout(fit, 150); });
})();
(function () {
  var root = document.documentElement;
  function setFilter(f) {
    if (f === 'all') delete root.dataset.f; else root.dataset.f = f;
    try { localStorage.setItem('calFilter', f); } catch (e) {}
  }
  document.querySelectorAll('.filter button').forEach(function (b) {
    b.addEventListener('click', function () { setFilter(b.dataset.f); });
  });
  var next = { all: 'movie', movie: 'tv', tv: 'all' };
  var cyc = document.querySelector('.cycle');
  if (cyc) cyc.addEventListener('click', function () { setFilter(next[root.dataset.f || 'all']); });
  if (!root.classList.contains('fold')) return;
  // Opens at today: the past days (the rolling view's past weeks, earlier days
  // of this month) are folded away, and come back the first time you scroll up
  // from the top, with today held where it was on screen.
  var grid = document.querySelector('.cal-grid');
  var c = grid && grid.querySelector('.cell.today, .cell.has-items:not(.past)');
  if (!c) { root.classList.remove('fold'); return; } // nothing upcoming here: show it all
  if (!grid.querySelector('.cell.past.has-items, .cell.past.has-rem')) { root.classList.remove('fold'); return; }
  var y0 = 0;
  function unfold() {
    var top = c.getBoundingClientRect().top;
    root.classList.remove('fold');
    window.scrollBy(0, c.getBoundingClientRect().top - top);
    window.removeEventListener('touchstart', down); window.removeEventListener('touchmove', move);
    window.removeEventListener('wheel', wheel);
  }
  function down(e) { y0 = e.touches[0].clientY; }
  function move(e) { if (window.scrollY <= 0 && e.touches[0].clientY > y0 + 6) unfold(); }
  function wheel(e) { if (window.scrollY <= 0 && e.deltaY < 0) unfold(); }
  window.addEventListener('touchstart', down, { passive: true });
  window.addEventListener('touchmove', move, { passive: true });
  window.addEventListener('wheel', wheel, { passive: true });
})();
</script>
` + cardJS + tabbarHTML("/calendar") + `</body>
</html>`))
