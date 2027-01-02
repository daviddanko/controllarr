package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/controllarr/controllarr/cmd/controllarr/taste"
)

// ── Details card ──────────────────────────────────────────────────────────────
//
// Pointing at a title in the calendar (or tapping it) opens a card with its
// details. A movie's come from Radarr: the movie itself, which carries the IMDb
// and Rotten Tomatoes scores and the file's media info, and its credits. A
// show's come from Sonarr; it knows no cast and no Rotten Tomatoes score, so
// those are Seerr's, when Seerr is set up.

type radarrRating struct {
	Value float64 `json:"value"`
	Votes int     `json:"votes"`
}

// arrFile is a movie or episode file, which Radarr and Sonarr describe alike.
type arrFile struct {
	DateAdded string           `json:"dateAdded"`
	Languages []RadarrLanguage `json:"languages"`
	Quality   struct {
		Quality struct {
			Name string `json:"name"`
		} `json:"quality"`
	} `json:"quality"`
	MediaInfo struct {
		AudioLanguages string `json:"audioLanguages"` // "eng/cze"
		Subtitles      string `json:"subtitles"`
	} `json:"mediaInfo"`
}

type radarrMovie struct {
	ImdbID    string   `json:"imdbId"`
	TmdbID    int      `json:"tmdbId"`
	Title     string   `json:"title"`
	Year      int      `json:"year"`
	Overview  string   `json:"overview"`
	Runtime   int      `json:"runtime"` // minutes
	Genres    []string `json:"genres"`
	TitleSlug string   `json:"titleSlug"`
	Ratings   struct {
		Imdb           radarrRating `json:"imdb"`
		RottenTomatoes radarrRating `json:"rottenTomatoes"`
	} `json:"ratings"`
	Images    []arrImage `json:"images"`
	MovieFile *arrFile   `json:"movieFile"`
}

type arrImage struct {
	CoverType string `json:"coverType"`
	RemoteURL string `json:"remoteUrl"`
}

type radarrCredit struct {
	PersonName string `json:"personName"`
	Job        string `json:"job"`
	Order      int    `json:"order"`
	Type       string `json:"type"` // "cast" | "crew"
}

const (
	cardTTL    = time.Minute    // short, so a finished download shows up soon
	creditsTTL = 24 * time.Hour // director and cast hardly ever change
	cardActors = 5
)

type cachedMovie struct {
	movie     radarrMovie
	at        time.Time
	credits   []radarrCredit
	creditsAt time.Time
}

var (
	cardMu    sync.Mutex
	cardCache = map[string]cachedMovie{} // by Radarr movie id
)

func arrGet(baseURL, apiKey, path string, out any) error {
	resp, err := arrRequest(baseURL, apiKey, path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// getMovie returns a movie and its credits, asking Radarr only for what is
// missing or too old. When Radarr doesn't answer, an older copy will do; a card
// without its credits is still worth showing.
func getMovie(id string) (radarrMovie, []radarrCredit, error) {
	cardMu.Lock()
	c, had := cardCache[id]
	cardMu.Unlock()

	var wg sync.WaitGroup
	var movieErr error
	if !had || time.Since(c.at) > cardTTL {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var m radarrMovie
			if movieErr = arrGet(conf().RadarrURL, conf().RadarrAPIKey, "/api/v3/movie/"+id, &m); movieErr == nil {
				c.movie, c.at = m, time.Now()
			}
		}()
	}
	if c.creditsAt.IsZero() || time.Since(c.creditsAt) > creditsTTL {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var cr []radarrCredit
			if err := arrGet(conf().RadarrURL, conf().RadarrAPIKey, "/api/v3/credit?movieId="+id, &cr); err != nil {
				logCalendarDebug("Calendar: no credits for movie %s — %v", id, err)
				return
			}
			c.credits, c.creditsAt = cr, time.Now()
		}()
	}
	wg.Wait()
	if movieErr != nil && !had {
		return radarrMovie{}, nil, movieErr
	}
	cardMu.Lock()
	cardCache[id] = c
	cardMu.Unlock()
	return c.movie, c.credits, nil
}

// ── What the card says ────────────────────────────────────────────────────────

// cardSubtitles are the subtitle languages worth a mention; files often carry dozens.
var cardSubtitles = []string{"Hungarian", "Slovak", "English"}

type cardRow struct{ Label, Value string }

// cardEpisode is "2x01", its title and its badge kind (see sonarrBadge), which
// colours the code as on the calendar.
type cardEpisode struct{ Code, Title, Kind string }

func imdbLink(id string) string {
	if !strings.HasPrefix(id, "tt") {
		return ""
	}
	return "https://www.imdb.com/title/" + id + "/"
}

// tomatoesLink is the title's own page when Seerr found it, else a search for it.
func tomatoesLink(page, title string) string {
	if strings.HasPrefix(page, "https://www.rottentomatoes.com/") {
		return page
	}
	return "https://www.rottentomatoes.com/search?search=" + url.QueryEscape(title)
}

type detailsCard struct {
	Title        string // without the "(2026)" some shows carry; the year is in Meta
	Meta         string // "2026 · 2h 14m · Comedy, Drama"
	IMDb         string // "7.8"; empty when there is no score yet
	Tomatoes     string // "86%"
	IMDbLink     string
	TomatoesLink string
	Episodes     []cardEpisode
	More         int // episodes left off a long list
	Overview     string
	Rows         []cardRow
	App          string // "Radarr" | "Sonarr"
	Link         string
	Key          string       // who is also interested: see interested.go
	People       []cardPerson // nobody: not shown
	Taste        *taste.Row   // will you like it; nil: not in use
}

// row adds a line, unless there is nothing to say.
func (c *detailsCard) row(label, value string) {
	if value != "" {
		c.Rows = append(c.Rows, cardRow{label, value})
	}
}

// fileRows says what the files are: the qualities and languages among them, and
// when the last one came in.
func (c *detailsCard) fileRows(files []*arrFile, now time.Time) {
	var quality, audio, subs []string
	var added time.Time
	for _, f := range files {
		if q := qualityLabel(f.Quality.Quality.Name); q != "" {
			quality = appendNew(quality, q)
		}
		langs := langNames(f.MediaInfo.AudioLanguages)
		if len(langs) == 0 { // not analysed: what was taken from the release name
			for _, l := range f.Languages {
				if l.Name != "" && l.Name != "Unknown" {
					langs = append(langs, l.Name)
				}
			}
		}
		audio = appendNew(audio, langs...)
		has := langNames(f.MediaInfo.Subtitles)
		for _, l := range cardSubtitles {
			if slices.Contains(has, l) && !slices.Contains(subs, l) {
				subs = append(subs, l)
			}
		}
		if t, ok := parseArrTime(f.DateAdded); ok && t.After(added) {
			added = t
		}
	}
	c.row("Quality", strings.Join(quality, ", "))
	c.row("Audio", strings.Join(audio, ", "))
	c.row("Subtitles", strings.Join(subs, ", "))
	if !added.IsZero() {
		c.row("Added", cardDay(added, now)+" "+added.In(time.Local).Format("15:04"))
	}
}

func cardMeta(year, runtime int, genres []string, network string) string {
	var meta []string
	if year > 0 {
		meta = append(meta, strconv.Itoa(year))
	}
	if runtime > 0 {
		meta = append(meta, fmtRuntime(int64(runtime)*60000))
	}
	if len(genres) > 0 {
		meta = append(meta, strings.Join(genres[:min(len(genres), 3)], ", "))
	}
	if network != "" {
		meta = append(meta, network)
	}
	return strings.Join(meta, " · ")
}

func buildMovieCard(m radarrMovie, credits []radarrCredit, tomatoesPage string, now time.Time) detailsCard {
	c := detailsCard{Title: m.Title, Overview: strings.TrimSpace(m.Overview),
		Meta: cardMeta(m.Year, m.Runtime, m.Genres, ""), App: "Radarr",
		IMDbLink: imdbLink(m.ImdbID), TomatoesLink: tomatoesLink(tomatoesPage, m.Title)}
	if v := m.Ratings.Imdb.Value; v > 0 {
		c.IMDb = fmt.Sprintf("%.1f", v)
	}
	if v := m.Ratings.RottenTomatoes.Value; v > 0 {
		c.Tomatoes = fmt.Sprintf("%.0f%%", v)
	}

	var directors, cast []string
	credits = append([]radarrCredit(nil), credits...)
	sort.SliceStable(credits, func(i, j int) bool { return credits[i].Order < credits[j].Order })
	for _, p := range credits {
		switch {
		case p.PersonName == "":
		case strings.EqualFold(p.Type, "crew") && p.Job == "Director":
			directors = appendNew(directors, p.PersonName)
		case strings.EqualFold(p.Type, "cast") && len(cast) < cardActors:
			cast = appendNew(cast, p.PersonName)
		}
	}
	c.row("Director", strings.Join(directors, ", "))
	c.row("Cast", strings.Join(cast, ", "))
	if m.MovieFile != nil {
		c.fileRows([]*arrFile{m.MovieFile}, now)
	}
	if conf().RadarrPublicURL != "" && m.TitleSlug != "" {
		c.Link = conf().RadarrPublicURL + "/movie/" + m.TitleSlug
	}
	return c
}

// ── Shows ─────────────────────────────────────────────────────────────────────

type sonarrCardEpisode struct {
	Title         string           `json:"title"`
	SeasonNumber  int              `json:"seasonNumber"`
	EpisodeNumber int              `json:"episodeNumber"`
	FinaleType    string           `json:"finaleType"`
	Overview      string           `json:"overview"`
	Runtime       int              `json:"runtime"`
	EpisodeFile   *arrFile         `json:"episodeFile"`
	Series        sonarrCardSeries `json:"series"`
}

type sonarrCardSeries struct {
	Title     string       `json:"title"`
	Year      int          `json:"year"`
	Overview  string       `json:"overview"`
	Runtime   int          `json:"runtime"`
	Genres    []string     `json:"genres"`
	Network   string       `json:"network"`
	TitleSlug string       `json:"titleSlug"`
	TmdbID    int          `json:"tmdbId"`
	TvdbID    int          `json:"tvdbId"`
	ImdbID    string       `json:"imdbId"`
	Ratings   radarrRating `json:"ratings"`
	Images    []arrImage   `json:"images"`
}

type seerrTomatoes struct {
	CriticsScore int    `json:"criticsScore"`
	URL          string `json:"url"`
}

var (
	pageCache = map[int]string{} // a movie's Rotten Tomatoes page by TMDB id; guarded by cardMu
	pageAsked = map[int]time.Time{}
)

// moviePage is the movie's Rotten Tomatoes page, which Radarr doesn't know but
// Seerr can look up. It never waits: until Seerr has answered it is empty.
func moviePage(tmdb int) string {
	if tmdb == 0 || conf().SeerrURL == "" || conf().SeerrAPIKey == "" {
		return ""
	}
	cardMu.Lock()
	defer cardMu.Unlock()
	if pageCache[tmdb] == "" && time.Since(pageAsked[tmdb]) > time.Hour {
		pageAsked[tmdb] = time.Now()
		go func() {
			var rt seerrTomatoes
			if err := seerrGet(fmt.Sprintf("/movie/%d/ratings", tmdb), &rt); err != nil {
				logCalendarDebug("Calendar: no Rotten Tomatoes page for movie %d — %v", tmdb, err)
				return
			}
			cardMu.Lock()
			pageCache[tmdb] = rt.URL
			cardMu.Unlock()
		}()
	}
	return pageCache[tmdb]
}

// showExtras is what only Seerr knows about a show.
type showExtras struct {
	creators, cast []string
	tomatoes       int
	tomatoesPage   string
	at             time.Time
}

const (
	cardEpisodes = 6               // titles listed when several episodes share a day
	extrasWait   = 2 * time.Second // the card doesn't wait longer for Seerr
)

var extrasCache = map[int]showExtras{} // by TMDB id; guarded by cardMu

// fetchExtras asks Seerr about a show and keeps the answer. The Rotten Tomatoes
// score is looked up on their site by Seerr, and many shows have none.
func fetchExtras(tmdb int) showExtras {
	var d struct {
		CreatedBy []struct {
			Name string `json:"name"`
		} `json:"createdBy"`
		Credits struct {
			Cast []struct {
				Name  string `json:"name"`
				Order int    `json:"order"`
			} `json:"cast"`
		} `json:"credits"`
	}
	var rt seerrTomatoes
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := seerrGet(fmt.Sprintf("/tv/%d/ratings", tmdb), &rt); err != nil {
			logCalendarDebug("Calendar: no Rotten Tomatoes score for show %d — %v", tmdb, err)
		}
	}()
	err := seerrGet(fmt.Sprintf("/tv/%d", tmdb), &d)
	wg.Wait()
	if err != nil {
		logCalendarDebug("Calendar: no cast for show %d — %v", tmdb, err)
		return showExtras{tomatoes: rt.CriticsScore, tomatoesPage: rt.URL}
	}
	x := showExtras{tomatoes: rt.CriticsScore, tomatoesPage: rt.URL, at: time.Now()}
	for _, p := range d.CreatedBy {
		x.creators = appendNew(x.creators, p.Name)
	}
	sort.SliceStable(d.Credits.Cast, func(i, j int) bool { return d.Credits.Cast[i].Order < d.Credits.Cast[j].Order })
	for _, p := range d.Credits.Cast[:min(len(d.Credits.Cast), cardActors)] {
		x.cast = appendNew(x.cast, p.Name)
	}
	cardMu.Lock()
	extrasCache[tmdb] = x
	cardMu.Unlock()
	return x
}

// getExtras returns what is known within extrasWait; a slower answer is kept
// for the next time the card opens.
func getExtras(tmdb int) showExtras {
	if tmdb == 0 || conf().SeerrURL == "" || conf().SeerrAPIKey == "" {
		return showExtras{}
	}
	cardMu.Lock()
	x := extrasCache[tmdb]
	cardMu.Unlock()
	if !x.at.IsZero() && time.Since(x.at) < creditsTTL {
		return x
	}
	got := make(chan showExtras, 1)
	go func() { got <- fetchExtras(tmdb) }()
	select {
	case n := <-got:
		if !n.at.IsZero() || x.at.IsZero() {
			return n
		}
	case <-time.After(extrasWait):
	}
	return x
}

func getEpisodes(ids []string) ([]sonarrCardEpisode, error) {
	q := url.Values{"episodeIds": ids, "includeSeries": {"true"}, "includeEpisodeFile": {"true"}}
	var eps []sonarrCardEpisode
	if err := arrGet(conf().SonarrURL, conf().SonarrAPIKey, "/api/v3/episode?"+q.Encode(), &eps); err != nil {
		return nil, err
	}
	if len(eps) == 0 {
		return nil, fmt.Errorf("no such episode")
	}
	sort.SliceStable(eps, func(i, j int) bool {
		a, b := eps[i], eps[j]
		return a.SeasonNumber < b.SeasonNumber || a.SeasonNumber == b.SeasonNumber && a.EpisodeNumber < b.EpisodeNumber
	})
	return eps, nil
}

// buildShowCard describes the episodes of one show that share a day (mostly
// just one). A single episode brings its own summary, several the show's.
func buildShowCard(eps []sonarrCardEpisode, x showExtras, now time.Time) detailsCard {
	first, s := eps[0], eps[0].Series
	runtime := first.Runtime
	if runtime == 0 {
		runtime = s.Runtime
	}
	name, _ := splitYear(s.Title)
	c := detailsCard{Title: name, Overview: strings.TrimSpace(s.Overview),
		Meta: cardMeta(s.Year, runtime, s.Genres, s.Network), App: "Sonarr",
		IMDbLink: imdbLink(s.ImdbID), TomatoesLink: tomatoesLink(x.tomatoesPage, name)}
	if o := strings.TrimSpace(first.Overview); len(eps) == 1 && o != "" {
		c.Overview = o
	}
	if s.Ratings.Value > 0 { // Sonarr's score for a show is IMDb's
		c.IMDb = fmt.Sprintf("%.1f", s.Ratings.Value)
	}
	if x.tomatoes > 0 {
		c.Tomatoes = fmt.Sprintf("%d%%", x.tomatoes)
	}
	var files []*arrFile
	for i, e := range eps {
		if i < cardEpisodes {
			_, kind := sonarrBadge(sonarrCalEpisode{SeasonNumber: e.SeasonNumber, EpisodeNumber: e.EpisodeNumber, FinaleType: e.FinaleType})
			c.Episodes = append(c.Episodes, cardEpisode{fmt.Sprintf("%dx%02d", e.SeasonNumber, e.EpisodeNumber), e.Title, kind})
		} else {
			c.More++
		}
		if e.EpisodeFile != nil {
			files = append(files, e.EpisodeFile)
		}
	}
	c.row("Creator", strings.Join(x.creators, ", "))
	c.row("Cast", strings.Join(x.cast, ", "))
	if len(files) > 0 && len(files) < len(eps) {
		c.row("Have", fmt.Sprintf("%d of %d episodes", len(files), len(eps)))
	}
	c.fileRows(files, now)
	if conf().SonarrPublicURL != "" && s.TitleSlug != "" {
		c.Link = conf().SonarrPublicURL + "/series/" + s.TitleSlug
	}
	return c
}

func appendNew(list []string, add ...string) []string {
	for _, s := range add {
		if s != "" && !slices.Contains(list, s) {
			list = append(list, s)
		}
	}
	return list
}

// cardDay names a day short: Today, Tomorrow, 23 Dec, 23 Dec 2025.
func cardDay(t, now time.Time) string {
	d, today := dateOnly(t, time.Local), dateOnly(now, time.Local)
	switch {
	case d.Equal(today):
		return "Today"
	case d.Equal(today.AddDate(0, 0, 1)):
		return "Tomorrow"
	case d.Equal(today.AddDate(0, 0, -1)):
		return "Yesterday"
	case d.Year() == today.Year():
		return d.Format("2 Jan")
	}
	return d.Format("2 Jan 2006")
}

var qualityRe = regexp.MustCompile(`^(.+)-(\d+p)$`)

// qualityLabel turns Radarr's "WEBDL-2160p" into "2160p WEB-DL".
func qualityLabel(name string) string {
	m := qualityRe.FindStringSubmatch(name)
	if m == nil {
		return name
	}
	src := m[1]
	switch src {
	case "WEBDL":
		src = "WEB-DL"
	case "Bluray":
		src = "Blu-ray"
	}
	return m[2] + " " + src
}

// langNames spells out ffprobe's "eng/cze/eng": each language once, in the
// file's own order. A code not listed here is shown as it is.
func langNames(codes string) []string {
	var names []string
	for _, code := range strings.Split(codes, "/") {
		code = strings.ToLower(strings.TrimSpace(code))
		if code == "" || code == "und" || code == "zxx" || code == "mis" {
			continue
		}
		name, ok := langByCode[code]
		if !ok {
			name = strings.ToUpper(code)
		}
		names = appendNew(names, name)
	}
	return names
}

// ISO 639-2 codes, in both spellings where a language has two.
var langByCode = map[string]string{
	"alb": "Albanian", "sqi": "Albanian", "ara": "Arabic", "arm": "Armenian", "hye": "Armenian",
	"baq": "Basque", "eus": "Basque", "ben": "Bengali", "bos": "Bosnian", "bul": "Bulgarian",
	"cat": "Catalan", "chi": "Chinese", "zho": "Chinese", "cmn": "Mandarin", "yue": "Cantonese",
	"hrv": "Croatian", "scr": "Croatian", "cze": "Czech", "ces": "Czech", "dan": "Danish",
	"dut": "Dutch", "nld": "Dutch", "eng": "English", "est": "Estonian", "fil": "Filipino",
	"fin": "Finnish", "fre": "French", "fra": "French", "glg": "Galician", "geo": "Georgian", "kat": "Georgian",
	"ger": "German", "deu": "German", "gre": "Greek", "ell": "Greek", "heb": "Hebrew", "hin": "Hindi",
	"hun": "Hungarian", "ice": "Icelandic", "isl": "Icelandic", "ind": "Indonesian", "gle": "Irish",
	"ita": "Italian", "jpn": "Japanese", "kan": "Kannada", "kaz": "Kazakh", "kor": "Korean",
	"lat": "Latin", "lav": "Latvian", "lit": "Lithuanian", "mac": "Macedonian", "mkd": "Macedonian",
	"may": "Malay", "msa": "Malay", "mal": "Malayalam", "mar": "Marathi", "nor": "Norwegian",
	"nob": "Norwegian", "nno": "Norwegian", "per": "Persian", "fas": "Persian", "pol": "Polish",
	"por": "Portuguese", "pan": "Punjabi", "rum": "Romanian", "ron": "Romanian", "rus": "Russian",
	"srp": "Serbian", "scc": "Serbian", "slo": "Slovak", "slk": "Slovak", "slv": "Slovenian",
	"spa": "Spanish", "swe": "Swedish", "tgl": "Tagalog", "tam": "Tamil", "tel": "Telugu",
	"tha": "Thai", "tur": "Turkish", "ukr": "Ukrainian", "urd": "Urdu", "vie": "Vietnamese",
	"wel": "Welsh", "cym": "Welsh",
}

// ── HTTP ──────────────────────────────────────────────────────────────────────

// handleCalendarCard answers ?movie=<Radarr id> or ?eps=<Sonarr episode ids>.
func handleCalendarCard(w http.ResponseWriter, r *http.Request) {
	movie, eps := r.URL.Query().Get("movie"), strings.Split(r.URL.Query().Get("eps"), ",")
	var card detailsCard
	var err error
	switch {
	case isAllDigits(movie) && conf().RadarrURL != "":
		var m radarrMovie
		var credits []radarrCredit
		if m, credits, err = getMovie(movie); err == nil {
			card = buildMovieCard(m, credits, moviePage(m.TmdbID), time.Now())
			card.Taste = tasteApp.Card(m.ImdbID)
			if m.MovieFile == nil && m.TmdbID != 0 { // once it's here there's nothing left to tell
				card.addInterest(interestMovie(m.TmdbID))
			}
		}
	case movie == "" && len(eps) <= 100 && !slices.ContainsFunc(eps, func(s string) bool { return !isAllDigits(s) }) && conf().SonarrURL != "":
		var list []sonarrCardEpisode
		if list, err = getEpisodes(eps); err == nil {
			card = buildShowCard(list, getExtras(list[0].Series.TmdbID), time.Now())
			card.Taste = tasteApp.Card(list[0].Series.ImdbID)
			if id := list[0].Series.TvdbID; id != 0 {
				card.addInterest(interestShow(id))
			}
		}
	default:
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err != nil {
		logCalendarDebug("Calendar: no details for %s — %v", r.URL.RawQuery, err)
		http.Error(w, "details unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := cardTmpl.Execute(w, card); err != nil && !clientGone(err) {
		logError("Calendar: ERROR rendering details card — %v", err)
	}
}

// prewarmCards fetches the slow parts ahead, one title at a time, so a card opens at once.
func prewarmCards(entries []calEntry) {
	cardUsers()
	var titles []taste.Title
	var shows []string // an episode of each
	defer func() {
		if len(shows) > 0 && tasteApp.Rated() > 0 {
			if eps, err := getEpisodes(shows); err == nil {
				for _, e := range eps {
					titles = append(titles, tasteShow(e.Series))
				}
			}
		}
		tasteApp.Want(titles)
	}()
	done := map[int]bool{}
	for _, e := range entries {
		switch {
		case e.Source == "movie" && e.PosterID > 0:
			if m, _, err := getMovie(strconv.Itoa(e.PosterID)); err == nil {
				moviePage(m.TmdbID)
				titles = append(titles, tasteTitle(m))
			}
		case e.Source == "tv" && !done[e.PosterID]:
			done[e.PosterID] = true
			shows = append(shows, strconv.Itoa(e.EpID))
			getExtras(e.TmdbID)
		}
	}
}

var cardTmpl = template.Must(template.New("card").Parse(`<div class="mc-t">{{.Title}}</div>
{{if .Meta}}<div class="mc-m">{{.Meta}}</div>{{end}}
{{if .People}}<details class="mc-i" data-key="{{.Key}}" data-title="{{.Title}}"><summary aria-label="Also interested" title="Also interested"><svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9"/><path d="M13.7 21a2 2 0 0 1-3.4 0" fill="none"/></svg></summary><div class="mc-ip"><div class="mc-ih">Also interested</div>
{{range .People}}<button type="button" data-user="{{.ID}}" aria-pressed="{{.On}}"{{if .Note}} data-note="{{.Name}}: {{.Note}}"{{end}}>{{.Name}}</button>{{end}}
<div class="mc-in" role="status"></div></div></details>{{end}}
{{if or .IMDb .Tomatoes}}<div class="mc-r">{{if .IMDb}}<a{{if .IMDbLink}} href="{{.IMDbLink}}"{{end}} target="_blank" rel="noopener noreferrer"><b class="imdb">IMDb</b>{{.IMDb}}</a>{{end}}{{if .Tomatoes}}<a href="{{.TomatoesLink}}" target="_blank" rel="noopener noreferrer"><span role="img" aria-label="Rotten Tomatoes">🍅</span>{{.Tomatoes}}</a>{{end}}</div>{{end}}
{{with .Taste}}<a class="mc-w" href="/taste?q={{.ID}}">{{if .Mine}}<b class="You">You</b><strong>{{.Mine}}</strong>{{else}}{{with .Overall}}{{if .Verdict}}<b class="{{.Verdict}}">{{.Verdict}}</b>{{.Text}}{{else}}Will I like it?{{end}}{{end}}{{end}}</a>{{end}}
{{if .Episodes}}<div class="mc-e">{{range .Episodes}}<div><b{{if .Kind}} class="{{.Kind}}"{{end}}>{{.Code}}</b>{{.Title}}</div>{{end}}{{if .More}}<div class="more">+{{.More}} more</div>{{end}}</div>{{end}}
{{if .Overview}}<p class="mc-o">{{.Overview}}</p>{{end}}
{{if .Rows}}<dl>{{range .Rows}}<dt>{{.Label}}</dt><dd>{{.Value}}</dd>{{end}}</dl>{{end}}
{{if .Link}}<a class="mc-l" href="{{.Link}}" target="_blank" rel="noopener noreferrer">Open in {{.App}}</a>{{end}}
`))

const cardCSS = `
/* pointing at a title (or tapping it) opens its details beside its day;
   the box, title and facts look like the popovers on Cleanup */
#mcard {
  position: absolute; z-index: 45; left: 0; top: 0; width: 23rem; max-width: calc(100vw - 1rem);
  background: #1d2129; border: 1px solid #2c313c; border-radius: 10px; padding: .75rem .9rem;
  box-shadow: 0 16px 40px rgba(0, 0, 0, .5); font-size: .78rem; line-height: 1.45; color: var(--text);
  opacity: 0; visibility: hidden; pointer-events: none; transform: translateY(4px);
  transition: opacity .14s, visibility .14s, transform .14s;
}
#mcard.on { opacity: 1; visibility: visible; transform: none; pointer-events: auto; }
#mcard.plain:not(.tap) { pointer-events: none; } /* the mouse goes through it, to what's under it */
.mc-t { font-size: .9rem; font-weight: 650; line-height: 1.35; }
.mc-m { color: var(--text-faint); margin-top: .1rem; font-variant-numeric: tabular-nums; }
.mc-r { display: flex; gap: 1rem; margin-top: .5rem; font-weight: 650; font-variant-numeric: tabular-nums; }
.mc-r a { display: inline-flex; align-items: center; gap: .35rem; color: inherit; text-decoration: none; transition: transform .15s ease; }
.mc-r a[href]:hover, .mc-r a[href]:focus-visible { transform: scale(1.18); }
/* the badges under each other are equally wide, whatever they say */
.mc-r .imdb, .mc-w b { box-sizing: border-box; width: 2.6rem; text-align: center; border-radius: 4px; font-size: .64rem; font-weight: 800; line-height: 1.6; }
.mc-r .imdb { background: #f5c518; color: #14161c; }
/* will you like it: the chance of a 7 or more, and the ratings other sites expect from you */
.mc-w { display: flex; width: fit-content; align-items: center; gap: .35rem; margin-top: .4rem; color: var(--text-dim); text-decoration: none; font-weight: 550; }
.mc-w:hover { color: var(--text); text-decoration: underline; text-underline-offset: .2em; }
.mc-w strong { color: var(--text); font-weight: 650; }
.mc-w b.You { background: #323a66; color: #c3cbff; } .mc-w b.Yes { background: #1f4a33; color: #8fe3b0; } .mc-w b.Maybe { background: #4d4120; color: #f2d27a; } .mc-w b.No { background: #532a2d; color: #ffaaa8; }
.mc-e { margin-top: .55rem; font-weight: 600; }
.mc-e b { color: var(--ep-mid); font-weight: 700; margin-right: .5rem; font-variant-numeric: tabular-nums; }
.mc-e b.premiere { color: var(--ep-pre); }
.mc-e b.finale { color: var(--ep-fin); }
.mc-e .more { color: var(--text-faint); font-weight: 500; }
.mc-o {
  margin: .65rem 0 0; color: var(--text-dim);
  display: -webkit-box; -webkit-line-clamp: 4; -webkit-box-orient: vertical; overflow: hidden;
}
#mcard dl { display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: .2rem .8rem; align-items: baseline; margin: .9rem 0 0; }
#mcard dt { font-size: .64rem; font-weight: 700; letter-spacing: .07em; text-transform: uppercase; color: var(--text-faint); }
#mcard dd { margin: 0; }
/* who else wants to hear about it: a bell in the corner, lit when someone is ticked, that opens to the names */
#mcard:has(.mc-i) .mc-t, #mcard:has(.mc-i) .mc-m { padding-right: 1.6rem; }
.mc-i summary {
  position: absolute; top: .35rem; right: .4rem; padding: .4rem; border-radius: 8px;
  list-style: none; cursor: pointer; color: var(--text-faint); opacity: .7; transition: color .15s, opacity .15s;
}
.mc-i summary::-webkit-details-marker { display: none; }
.mc-i summary svg { display: block; }
.mc-i summary:hover, .mc-i[open] summary { color: var(--text); opacity: 1; }
.mc-i.lit summary { color: var(--today); opacity: 1; }
.mc-i.lit summary svg { fill: currentColor; }
.mc-ip { display: flex; flex-wrap: wrap; gap: .35rem; margin: .6rem 0 .75rem; }
.mc-ih { width: 100%; font-size: .64rem; font-weight: 700; letter-spacing: .07em; text-transform: uppercase; color: var(--text-faint); }
#mcard.tap .mc-i summary { padding: .7rem; top: .05rem; right: .1rem; }
.mc-i button {
  font: inherit; font-size: .74rem; font-weight: 600; line-height: 1.4; cursor: pointer; color: var(--text-dim);
  background: transparent; border: 1px solid #2c313c; border-radius: 999px; padding: .15rem .6rem;
  transition: background .15s, border-color .15s, color .15s;
}
.mc-i button:hover { border-color: rgba(var(--today-rgb), .6); }
.mc-i button[aria-pressed="true"] { color: #bfe6f7; background: rgba(var(--today-rgb), .18); border-color: rgba(var(--today-rgb), .55); }
.mc-i button:disabled { opacity: .5; }
.mc-in { width: 100%; color: var(--text-faint); font-size: .72rem; white-space: pre-line; }
.mc-in:empty { display: none; }
#mcard.tap .mc-i button { padding: .4rem .8rem; }
/* with a mouse the poster itself is the link; a tap opens the card, so it carries one */
.mc-l { display: none; }
#mcard.tap .mc-l {
  display: block; margin-top: .9rem; padding: .55rem; border-radius: 10px; text-align: center; text-decoration: none;
  font-weight: 650; color: var(--today); background: rgba(var(--today-rgb), .14);
}
`

const cardJS = `<script>
// a title's details: beside its day and level with the day's top (with its
// poster, for one further down the day), to the right or else the left; under
// or over it when neither side has room (phones). A day's reminder envelope
// and cleanup bin open in it too, each from its own template
(function () {
  var items = document.querySelectorAll('.item[data-card], .rem');
  if (!items.length) return;
  var card = document.createElement('div');
  card.id = 'mcard';
  document.body.appendChild(card);
  var cur = null, touch = false, gap = 8, edge = 8;
  function place(a) {
    var vw = document.documentElement.clientWidth, vh = document.documentElement.clientHeight;
    var bar = document.querySelector('.tabbar'), b = bar && bar.getBoundingClientRect();
    if (b && b.height && b.top > vh / 2) vh = b.top; // stay clear of the phone's tab bar
    var tb = document.querySelector('.topbar'), top = edge;
    if (tb && getComputedStyle(tb).position === 'sticky') top += tb.offsetHeight; // and of the desktop's top bar
    var r = a.getBoundingClientRect(), cell = a.closest('.cell');
    if (vw > 760 && cell) {
      var c = cell.getBoundingClientRect(), pw = a.querySelector('.pw'), first = !pw || r.top - a.parentNode.getBoundingClientRect().top < 2;
      // a poster under the mouse is lifted 3px and grown 4% (a.item:hover .pw): level with where its top
      // ends up, and 1.5px more as the card's border is too dark to see: its inside is what looks level
      var lift = pw && a.matches(':hover') ? 4.5 + pw.offsetHeight * .02 : 0;
      r = { left: c.left, right: c.right, top: first ? c.top : r.top - lift, bottom: r.bottom };
    }
    var w = card.offsetWidth, h = card.offsetHeight, x, y;
    if (r.right + gap + w <= vw - edge) x = r.right + gap;
    else if (r.left - gap - w >= edge) x = r.left - gap - w;
    if (x !== undefined) y = Math.max(top, Math.min(r.top, vh - h - edge));
    else {
      x = Math.max(edge, Math.min(r.left, vw - w - edge));
      y = vh - r.bottom >= h + gap + edge || r.top < h + gap ? r.bottom + gap : r.top - gap - h;
      y = Math.max(edge, Math.min(y, vh - h - edge)); // a long card may cover its row, but is all in view
    }
    card.style.left = (x + window.scrollX) + 'px';
    card.style.top = (y + window.scrollY) + 'px';
  }
  // a title's card stays while the mouse crosses the gap to it, and for as long as it is on it,
  // for its links and bell; a reminder's or cleanup's has nothing to click, so it goes at once
  var timer = 0;
  function plain(a) { return !!a.querySelector('template'); }
  function leave() { clearTimeout(timer); if (cur && plain(cur)) hide(); else timer = setTimeout(hide, 250); }
  function stay() { clearTimeout(timer); }
  function hide() { stay(); cur = null; card.classList.remove('on', 'tap'); }
  function show(a, tap) {
    stay();
    if (cur === a && card.classList.contains('on')) return;
    cur = a;
    var own = a.querySelector('template');
    (own ? Promise.resolve(own.innerHTML) : fetch('/calendar/card?' + a.dataset.card).then(function (res) {
      if (!res.ok) throw 0;
      return res.text();
    })).then(function (html) {
      if (cur !== a) return; // moved on meanwhile
      card.innerHTML = html;
      notes();
      card.classList.toggle('tap', tap);
      card.classList.toggle('plain', plain(a));
      place(a);
      card.classList.add('on');
    }).catch(function () {
      if (cur !== a) return;
      hide();
      if (tap && a.href) window.open(a.href, '_blank', 'noopener'); // no details: do what the tap did before
    });
  }
  // Also interested: a name is saved as it's ticked; the bell lights up
  // and names who is ticked when pointed at, and under the names is who of them gets no email and why
  function notes(err) {
    var box = card.querySelector('.mc-in');
    if (!box) return;
    var out = err ? [err] : [], names = [];
    card.querySelectorAll('.mc-i button[aria-pressed="true"]').forEach(function (b) { names.push(b.textContent); });
    var bell = card.querySelector('.mc-i summary');
    bell.title = 'Also interested' + (names.length ? ': ' + names.join(', ') : '');
    bell.setAttribute('aria-label', bell.title);
    bell.parentNode.classList.toggle('lit', names.length > 0);
    card.querySelectorAll('.mc-i button[aria-pressed="true"][data-note]').forEach(function (b) { out.push(b.dataset.note); });
    box.textContent = out.join('\n');
  }
  card.addEventListener('toggle', function () { if (cur) place(cur); }, true); // it grew or shrank
  card.addEventListener('click', function (e) {
    var b = e.target.closest('.mc-i button');
    if (!b) return;
    var box = b.closest('.mc-i'), on = b.getAttribute('aria-pressed') !== 'true';
    b.disabled = true;
    fetch('/calendar/interested', { method: 'POST', body: new URLSearchParams({
      key: box.dataset.key, title: box.dataset.title, user: b.dataset.user, on: on ? '1' : '0' }) }).then(function (res) {
      if (!res.ok) throw 0;
      b.setAttribute('aria-pressed', on);
      return '';
    }).catch(function () { return "Couldn't save. Try again."; }).then(function (err) {
      b.disabled = false;
      if (!card.contains(b)) return; // another title's card by now
      notes(err);
      if (cur) place(cur);
    });
  });
  items.forEach(function (a) {
    a.addEventListener('pointerenter', function (e) { if (e.pointerType !== 'touch') show(a, false); });
    a.addEventListener('pointerleave', function (e) { if (e.pointerType !== 'touch' && cur === a) leave(); });
    a.addEventListener('focus', function () { if (!touch && a.matches(':focus-visible')) show(a, false); });
    a.addEventListener('blur', function () { if (!touch && cur === a && !card.matches(':hover')) leave(); });
    a.addEventListener('click', function (e) {
      if (!touch) return;
      e.preventDefault();
      if (cur === a) hide(); else show(a, true);
    });
  });
  card.addEventListener('pointerenter', stay);
  card.addEventListener('pointerleave', function (e) { if (e.pointerType !== 'touch') leave(); });
  document.addEventListener('pointerdown', function (e) {
    touch = e.pointerType === 'touch';
    if (touch && cur && !card.contains(e.target) && !cur.contains(e.target)) hide();
  });
  document.addEventListener('keydown', function (e) { touch = false; if (e.key === 'Escape') hide(); });
  document.querySelectorAll('.filter button, .cycle').forEach(function (b) { b.addEventListener('click', hide); });
  window.addEventListener('resize', function () { if (cur) place(cur); });
})();
</script>
`
