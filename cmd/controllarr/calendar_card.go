package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ── Movie card ────────────────────────────────────────────────────────────────
//
// Pointing at a movie in the calendar (or tapping it) opens a card with its
// details. Everything comes from Radarr: the movie itself, which carries the
// IMDb and Rotten Tomatoes scores and the file's media info, and its credits.

type radarrRating struct {
	Value float64 `json:"value"`
}

type radarrMovie struct {
	Title          string   `json:"title"`
	Year           int      `json:"year"`
	Overview       string   `json:"overview"`
	Runtime        int      `json:"runtime"` // minutes
	Genres         []string `json:"genres"`
	DigitalRelease string   `json:"digitalRelease"`
	TitleSlug      string   `json:"titleSlug"`
	HasFile        bool     `json:"hasFile"`
	Ratings        struct {
		Imdb           radarrRating `json:"imdb"`
		RottenTomatoes radarrRating `json:"rottenTomatoes"`
	} `json:"ratings"`
	MovieFile *struct {
		Size      int64            `json:"size"`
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
	} `json:"movieFile"`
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

func radarrGet(path string, out any) error {
	resp, err := arrRequest(conf().RadarrURL, conf().RadarrAPIKey, path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Radarr returned status %d", resp.StatusCode)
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
			if movieErr = radarrGet("/api/v3/movie/"+id, &m); movieErr == nil {
				c.movie, c.at = m, time.Now()
			}
		}()
	}
	if c.creditsAt.IsZero() || time.Since(c.creditsAt) > creditsTTL {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var cr []radarrCredit
			if err := radarrGet("/api/v3/credit?movieId="+id, &cr); err != nil {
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

type movieCard struct {
	Title      string
	Year       int
	Meta       string // "2h 14m · Comedy, Drama"
	IMDb       string // "7.8"; empty when there is no score yet
	Tomatoes   string // "86%"
	Overview   string
	Director   string
	Cast       string
	ReleasedAs string // "Released" | "Releases"
	Released   string
	HasFile    bool
	File       string // "2160p WEB-DL · 18.4 GB"
	Audio      string
	Subtitles  string
	Added      string
	Link       string
}

func buildMovieCard(m radarrMovie, credits []radarrCredit, now time.Time) movieCard {
	c := movieCard{Title: m.Title, Year: m.Year, Overview: strings.TrimSpace(m.Overview), HasFile: m.HasFile || m.MovieFile != nil}

	var meta []string
	if m.Runtime > 0 {
		meta = append(meta, fmtRuntime(int64(m.Runtime)*60000))
	}
	if len(m.Genres) > 0 {
		meta = append(meta, strings.Join(m.Genres[:min(len(m.Genres), 3)], ", "))
	}
	c.Meta = strings.Join(meta, " · ")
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
	c.Director = strings.Join(directors, ", ")
	c.Cast = strings.Join(cast, ", ")

	if d, ok := parseArrDate(m.DigitalRelease); ok {
		c.ReleasedAs, c.Released = "Released", cardDay(d, now)
		if d.After(now) {
			c.ReleasedAs = "Releases"
		}
	}

	if f := m.MovieFile; f != nil {
		file := []string{}
		if q := qualityLabel(f.Quality.Quality.Name); q != "" {
			file = append(file, q)
		}
		if f.Size > 0 {
			file = append(file, humanSize(f.Size))
		}
		c.File = strings.Join(file, " · ")
		c.Audio = langNames(f.MediaInfo.AudioLanguages)
		if c.Audio == "" { // not analysed: what Radarr took from the release name
			var names []string
			for _, l := range f.Languages {
				if l.Name != "" && l.Name != "Unknown" {
					names = appendNew(names, l.Name)
				}
			}
			c.Audio = strings.Join(names, ", ")
		}
		c.Subtitles = langNames(f.MediaInfo.Subtitles)
		if t, ok := parseArrTime(f.DateAdded); ok {
			c.Added = cardDay(t, now) + " " + t.In(time.Local).Format("15:04")
		}
	}
	if conf().RadarrPublicURL != "" && m.TitleSlug != "" {
		c.Link = conf().RadarrPublicURL + "/movie/" + m.TitleSlug
	}
	return c
}

func appendNew(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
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
func langNames(codes string) string {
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
	return strings.Join(names, ", ")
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

func handleCalendarMovie(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !isAllDigits(id) || conf().RadarrURL == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	m, credits, err := getMovie(id)
	if err != nil {
		logCalendarDebug("Calendar: no details for movie %s — %v", id, err)
		http.Error(w, "movie details unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := movieCardTmpl.Execute(w, buildMovieCard(m, credits, time.Now())); err != nil && !clientGone(err) {
		logError("Calendar: ERROR rendering movie card — %v", err)
	}
}

// prewarmMovies fetches the calendar's movies ahead, so the first card opens at once.
func prewarmMovies(entries []calEntry) {
	for _, e := range entries {
		if e.Source == "movie" && e.PosterID > 0 {
			getMovie(strconv.Itoa(e.PosterID))
		}
	}
}

var movieCardTmpl = template.Must(template.New("card").Parse(`<div class="mc-t">{{.Title}}{{if .Year}} <span>{{.Year}}</span>{{end}}</div>
{{if .Meta}}<div class="mc-m">{{.Meta}}</div>{{end}}
{{if or .IMDb .Tomatoes}}<div class="mc-r">{{if .IMDb}}<span><b class="imdb">IMDb</b>{{.IMDb}}</span>{{end}}{{if .Tomatoes}}<span><span role="img" aria-label="Rotten Tomatoes">🍅</span>{{.Tomatoes}}</span>{{end}}</div>{{end}}
{{if .Overview}}<p class="mc-o">{{.Overview}}</p>{{end}}
<dl>
{{if .Director}}<dt>Director</dt><dd>{{.Director}}</dd>{{end}}
{{if .Cast}}<dt>Cast</dt><dd>{{.Cast}}</dd>{{end}}
{{if .Released}}<dt>{{.ReleasedAs}}</dt><dd>{{.Released}}</dd>{{end}}
{{if .HasFile}}{{if .File}}<dt>File</dt><dd>{{.File}}</dd>{{end}}
{{if .Audio}}<dt>Audio</dt><dd>{{.Audio}}</dd>{{end}}
{{if .Subtitles}}<dt>Subtitles</dt><dd>{{.Subtitles}}</dd>{{end}}
{{if .Added}}<dt>Added</dt><dd>{{.Added}}</dd>{{end}}{{else}}<dt>File</dt><dd class="no">Not downloaded yet</dd>{{end}}
</dl>
{{if .Link}}<a class="mc-l" href="{{.Link}}" target="_blank" rel="noopener noreferrer">Open in Radarr</a>{{end}}
`))

const movieCardCSS = `
/* pointing at a movie (or tapping it) opens its details beside the poster */
#mcard {
  position: absolute; z-index: 45; left: 0; top: 0; width: 23rem; max-width: calc(100vw - 1rem);
  background: #1d2129; border: 1px solid #2c313c; border-radius: 10px; padding: .9rem 1rem;
  box-shadow: 0 16px 40px rgba(0, 0, 0, .5); font-size: .78rem; line-height: 1.45; color: var(--text);
  opacity: 0; visibility: hidden; pointer-events: none; transition: opacity .14s, visibility .14s;
}
#mcard.on { opacity: 1; visibility: visible; }
#mcard.tap { pointer-events: auto; }
.mc-t { font-size: .95rem; font-weight: 650; line-height: 1.3; }
.mc-t span { color: var(--text-faint); font-weight: 500; }
.mc-m { color: var(--text-dim); margin-top: .15rem; }
.mc-r { display: flex; gap: 1rem; margin-top: .5rem; font-weight: 650; font-variant-numeric: tabular-nums; }
.mc-r > span { display: inline-flex; align-items: center; gap: .35rem; }
.mc-r .imdb { background: #f5c518; color: #14161c; border-radius: 4px; padding: 0 .3rem; font-size: .64rem; font-weight: 800; line-height: 1.6; }
.mc-o {
  margin: .65rem 0 0; color: var(--text-dim);
  display: -webkit-box; -webkit-line-clamp: 4; -webkit-box-orient: vertical; overflow: hidden;
}
#mcard dl { display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: .25rem .8rem; align-items: baseline; margin: .8rem 0 0; }
#mcard dt { font-size: .64rem; font-weight: 700; letter-spacing: .07em; text-transform: uppercase; color: var(--text-faint); }
#mcard dd { margin: 0; }
#mcard dd.no { color: var(--text-dim); }
/* with a mouse the poster itself is the link; a tap opens the card, so it carries one */
.mc-l { display: none; }
#mcard.tap .mc-l {
  display: block; margin-top: .9rem; padding: .55rem; border-radius: 10px; text-align: center; text-decoration: none;
  font-weight: 650; color: var(--today); background: rgba(var(--today-rgb), .14);
}
`

const movieCardJS = `<script>
// a movie's details: beside its poster, to the right or else the left; under or
// over it when neither side has room (phones)
(function () {
  var items = document.querySelectorAll('.item[data-movie]');
  if (!items.length) return;
  var card = document.createElement('div');
  card.id = 'mcard';
  document.body.appendChild(card);
  var cur = null, touch = false, gap = 10, edge = 8;
  function place(a) {
    var vw = document.documentElement.clientWidth, vh = document.documentElement.clientHeight;
    var bar = document.querySelector('.tabbar'), b = bar && bar.getBoundingClientRect();
    if (b && b.height && b.top > vh / 2) vh = b.top; // stay clear of the phone's tab bar
    var r = (vw > 760 ? a.querySelector('.pw') : a).getBoundingClientRect(), w = card.offsetWidth, h = card.offsetHeight, x, y;
    if (r.right + gap + w <= vw - edge) x = r.right + gap;
    else if (r.left - gap - w >= edge) x = r.left - gap - w;
    if (x !== undefined) y = Math.max(edge, Math.min(r.top, vh - h - edge));
    else {
      x = Math.max(edge, Math.min(r.left, vw - w - edge));
      y = vh - r.bottom >= h + gap + edge || r.top < h + gap ? r.bottom + gap : r.top - gap - h;
      y = Math.max(edge, Math.min(y, vh - h - edge)); // a long card may cover its row, but is all in view
    }
    card.style.left = (x + window.scrollX) + 'px';
    card.style.top = (y + window.scrollY) + 'px';
  }
  function hide() { cur = null; card.classList.remove('on', 'tap'); }
  function show(a, tap) {
    cur = a;
    fetch('/calendar/movie?id=' + a.dataset.movie).then(function (res) {
      if (!res.ok) throw 0;
      return res.text();
    }).then(function (html) {
      if (cur !== a) return; // moved on meanwhile
      card.innerHTML = html;
      card.classList.toggle('tap', tap);
      place(a);
      card.classList.add('on');
    }).catch(function () {
      if (cur !== a) return;
      hide();
      if (tap && a.href) window.open(a.href, '_blank', 'noopener'); // no details: do what the tap did before
    });
  }
  items.forEach(function (a) {
    a.addEventListener('pointerenter', function (e) { if (e.pointerType !== 'touch') show(a, false); });
    a.addEventListener('pointerleave', function (e) { if (e.pointerType !== 'touch' && cur === a) hide(); });
    a.addEventListener('focus', function () { if (!touch && a.matches(':focus-visible')) show(a, false); });
    a.addEventListener('blur', function () { if (!touch && cur === a) hide(); });
    a.addEventListener('click', function (e) {
      if (!touch) return;
      e.preventDefault();
      if (cur === a) hide(); else show(a, true);
    });
  });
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
