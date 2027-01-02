package main

import (
	"cmp"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/controllarr/controllarr/cmd/controllarr/taste"
)

// ── /taste — will you like it? ────────────────────────────────────────────────
//
// The work is in the taste package; this is its page. It does nothing, and
// fetches nothing, until an IMDb export is uploaded on Settings. Movies and their
// IMDb scores come from Radarr, shows from Sonarr.

var tasteApp = taste.New("", tasteSource, func(string, ...any) {})

var tasteSource = taste.Source{
	Find: func(id string) (taste.Title, error) {
		c, q, failed := conf(), url.QueryEscape(id), error(nil)
		if c.RadarrURL == "" && c.SonarrURL == "" {
			return taste.Title{}, errNoArr
		}
		if c.RadarrURL != "" {
			var m radarrMovie
			failed = arrGet(c.RadarrURL, c.RadarrAPIKey, "/api/v3/movie/lookup/imdb?imdbId="+q, &m)
			if failed == nil && m.Title != "" && m.Year != 0 && (len(m.Genres) > 0 || m.Runtime > 0) { // a show is an empty movie with its score
				m.ImdbID = id
				return tasteTitle(m), nil
			}
		}
		if c.SonarrURL != "" {
			var ss []sonarrCardSeries
			if err := arrGet(c.SonarrURL, c.SonarrAPIKey, "/api/v3/series/lookup?term=imdb:"+q, &ss); err != nil {
				failed = err
			} else if failed != nil && failed.Error() == "status 500" {
				failed = nil // Radarr's answer to what is not a movie, like an episode
			}
			for _, s := range ss {
				if s.ImdbID == id {
					return tasteShow(s), nil
				}
			}
		}
		if failed != nil {
			return taste.Title{}, lookupFailed(failed)
		}
		return taste.Title{}, taste.ErrUnknown
	},
	Search: func(name string) ([]taste.Title, error) {
		c, q := conf(), url.QueryEscape(name)
		if c.RadarrURL == "" && c.SonarrURL == "" {
			return nil, errNoArr
		}
		var ms []radarrMovie
		var ss []sonarrCardSeries
		var mErr, sErr error
		var wg sync.WaitGroup
		if c.RadarrURL != "" {
			wg.Go(func() { mErr = arrGet(c.RadarrURL, c.RadarrAPIKey, "/api/v3/movie/lookup?term="+q, &ms) })
		}
		if c.SonarrURL != "" {
			wg.Go(func() { sErr = arrGet(c.SonarrURL, c.SonarrAPIKey, "/api/v3/series/lookup?term="+q, &ss) })
		}
		wg.Wait()
		var movies, shows []taste.Title
		for _, m := range ms {
			movies = append(movies, tasteTitle(m))
		}
		for _, s := range ss {
			shows = append(shows, tasteShow(s))
		}
		out := mixTitles(name, movies, shows)
		if err := cmp.Or(mErr, sErr); err != nil && len(out) == 0 {
			return nil, lookupFailed(err)
		}
		return out, nil
	},
}

var errNoArr = errors.New("this needs Radarr or Sonarr: add them in Settings")

func lookupFailed(err error) error {
	logTaste("lookup failed — %v", err)
	return errors.New("Radarr or Sonarr could not look it up, try again later")
}

// mixTitles takes movies and shows in turn, those called exactly name first.
func mixTitles(name string, movies, shows []taste.Title) []taste.Title {
	var out []taste.Title
	for i := range max(len(movies), len(shows)) {
		for _, l := range [][]taste.Title{movies, shows} {
			if i < len(l) && imdbLink(l[i].ID) != "" {
				out = append(out, l[i])
			}
		}
	}
	other := func(t taste.Title) int {
		if n, _ := splitYear(t.Name); strings.EqualFold(n, name) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b taste.Title) int { return other(a) - other(b) })
	return out
}

func tasteTitle(m radarrMovie) taste.Title {
	return taste.Title{ID: m.ImdbID, Name: m.Title, Type: "Movie", Year: m.Year, Mins: m.Runtime, Genres: m.Genres,
		IMDb: m.Ratings.Imdb.Value, Votes: m.Ratings.Imdb.Votes, Poster: tastePoster(m.Images, "https://image.tmdb.org/")}
}

// tasteShow: Sonarr's score for a show is IMDb's. The types are as in IMDb's export.
func tasteShow(s sonarrCardSeries) taste.Title {
	name, _ := splitYear(s.Title)
	t := taste.Title{ID: s.ImdbID, Name: name, Type: "TV Series", Year: s.Year, Mins: s.Runtime, Genres: s.Genres,
		IMDb: s.Ratings.Value, Votes: s.Ratings.Votes, Poster: tastePoster(s.Images, "https://artworks.thetvdb.com/")}
	if slices.Contains(s.Genres, "Mini-Series") {
		t.Type = "TV Mini Series"
	}
	return t
}

func tastePoster(images []arrImage, site string) string {
	for _, i := range images {
		if i.CoverType == "poster" && strings.HasPrefix(i.RemoteURL, site) {
			return i.RemoteURL
		}
	}
	return ""
}

func setupTaste() {
	dir := "config"
	if logFilePath != "" {
		dir = filepath.Dir(logFilePath)
	}
	tasteApp = taste.New(filepath.Join(dir, "taste"), tasteSource, logTaste)
	if n := tasteApp.Rated(); n > 0 {
		logTaste("on — learned from %d ratings", n)
	}
	go tasteApp.Start()
}

func renderTaste(w http.ResponseWriter, v taste.View) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := tasteTmpl.Execute(w, groupTaste(v)); err != nil && !clientGone(err) {
		logError("Taste: ERROR rendering page — %v", err)
	}
}

// tasteCard is a movie with its three predictions: the one searched for (Top)
// or one on the list. Twin is that same movie on the list, hidden meanwhile.
type tasteCard struct {
	taste.Row
	Top, Twin, Early, MLIn, CritIn bool
	MLNote, CritNote               string
}

type tasteGroup struct {
	Name  string
	Cards []tasteCard
}

type tastePage struct {
	taste.View
	Top    *tasteCard
	Newest []tasteCard
	Groups []tasteGroup // the same, by what most predictions say, the likeliest first
}

func groupTaste(v taste.View) tastePage {
	p := tastePage{View: v}
	if t := v.T; t != nil {
		c := tasteCard{Top: true, Early: v.Early, MLIn: v.MLIn, CritIn: v.CritIn, MLNote: v.MLNote, CritNote: v.CritNote}
		if v.Saved != nil {
			c.Check = *v.Saved
		}
		c.Mine, c.ID, c.Name, c.Year, c.IMDb, c.Votes, c.Poster = v.Mine, t.ID, t.Name, t.Year, t.IMDb, t.Votes, t.Poster
		c.Show = t.Type != "Movie"
		c.Taste, c.NoTaste = v.Chance, !v.Show
		if v.Mine > 0 || len(c.Why) == 0 {
			c.Why = v.Why
		}
		p.Top = &c
	}
	for _, r := range v.Waiting {
		p.Newest = append(p.Newest, tasteCard{Row: r, Twin: v.T != nil && v.T.ID == r.ID, MLIn: v.MLIn, CritIn: v.CritIn})
	}
	cards := slices.Clone(p.Newest)
	slices.SortStableFunc(cards, func(a, b tasteCard) int { return cmp.Compare(b.Taste, a.Taste) })
	for _, g := range []struct{ verdict, name string }{{"Yes", "You'll like these"}, {"Maybe", "Could go either way"}, {"No", "Probably not"}, {"", "Too early to say"}} {
		var in []tasteCard
		for _, c := range cards {
			if c.Overall().Verdict == g.verdict {
				in = append(in, c)
			}
		}
		if len(in) > 0 {
			p.Groups = append(p.Groups, tasteGroup{g.name, in})
		}
	}
	return p
}

var tasteTmpl = template.Must(template.New("taste").Funcs(template.FuncMap{"art": taste.Art}).Parse(`
{{- define "rm"}}<form class="rm" method="post" action="/taste"><input type="hidden" name="do" value="remove"><input type="hidden" name="id" value="{{.ID}}"><button aria-label="Delete {{.Name}}" title="Delete"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><path d="M7 7l10 10M17 7 7 17"/></svg></button></form>{{end}}
{{- define "art"}}<span class="ph">{{.Name}}</span>{{with art .Poster}}<img src="{{.}}" alt="" loading="lazy" referrerpolicy="no-referrer" onerror="this.remove()">{{end}}{{end}}
{{- define "tile"}}<div class="tile"><div class="art"><a href="/taste?q={{.ID}}" aria-label="{{.Name}}">{{template "art" .}}</a>{{if not .NoTaste}}<span class="bd {{.Verdict}}">{{.Percent}}%</span>{{end}}{{template "rm" .}}</div>
<div class="l1" title="{{.Name}}">{{.Name}}</div><div class="l2">{{if .Mine}}<span>You <b class="me">{{.Mine}}</b></span>{{end}}{{if .Stars}}<span>MovieLens <b>{{.MLOutOf10}}</b></span>{{end}}{{if .Criticker}}<span>Criticker <b>{{.CritOutOf10}}</b></span>{{end}}</div></div>{{end}}
{{- define "card"}}<div class="t{{if .Top}} top{{end}}{{if .Twin}} twin{{end}}" data-id="{{.ID}}"><a class="art" href="https://www.imdb.com/title/{{.ID}}/" target="_blank" rel="noopener noreferrer" aria-label="{{.Name}} on IMDb">{{template "art" .}}</a><div class="in">
<div class="hd"><div><div class="name"><a href="https://www.imdb.com/title/{{.ID}}/" target="_blank" rel="noopener noreferrer">{{.Name}}</a> <span class="yr">{{if .Year}}{{.Year}}{{end}}{{if .Show}} · Show{{end}}</span></div>
<div class="im">{{if .IMDb}}<b>IMDb</b>{{printf "%.1f" .IMDb}}{{else}}<span>No IMDb score yet</span>{{end}}{{if .Early}}<span>still early, may change</span>{{end}}</div></div>
{{with .Overall}}<div class="ov {{.Verdict}}">{{with .Verdict}}<b>{{.}}</b>{{end}}<small>{{.Text}}</small></div>{{end}}</div>
<div class="scs">{{if .NoTaste}}<div class="sc"><small>Chance</small><span class="none">Too few votes yet</span></div>{{else}}<div class="sc {{.Check.Verdict}}"><small>Chance</small><b>{{.Percent}}%</b><i><u style="width:{{.Percent}}%"></u></i></div>{{end}}
{{if .Stars}}<div class="sc {{if .MLLikes}}Yes{{else}}No{{end}}"><small>MovieLens</small><b>{{.MLOutOf10}}<em>/10</em></b><i><u style="width:{{.MLPercent}}%"></u></i></div>{{else if not (or .Mine .Show)}}<div class="sc"><small>MovieLens</small><span class="none">{{if .MLNote}}{{.MLNote}}{{else if .MLIn}}No data yet{{else}}<a href="/settings#taste">Sign in</a>{{end}}</span></div>{{end}}
{{if .Criticker}}<div class="sc {{if .CritLikes}}Yes{{else}}No{{end}}"><small>Criticker</small><b>{{.CritOutOf10}}<em>/10</em></b><i><u style="width:{{.Criticker}}%"></u></i></div>{{else if not .Mine}}<div class="sc"><small>Criticker</small><span class="none">{{if .CritNote}}{{.CritNote}}{{else if .CritIn}}No data yet{{else}}<a href="/settings#taste">Sign in</a>{{end}}</span></div>{{end}}</div>
{{if .Mine}}<p class="dim">You gave it <b>{{.Mine}}</b>. That score was not used here.</p>{{end}}
{{if .Why}}<div class="why">{{range .Why}}<span class="{{if .Up}}up{{else}}down{{end}}">{{if .Up}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7 17 17 7M9 7h8v8"/></svg>{{else}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7 7l10 10M17 9v8H9"/></svg>{{end}}{{.Label}}</span>{{end}}</div>{{end}}</div>
{{if .Top}}<a class="shut" href="/taste">Close<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><path d="M7 7l10 10M17 7 7 17"/></svg></a>{{else}}{{template "rm" .}}{{end}}</div>{{end}}<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#14161c">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="black">
<meta name="apple-mobile-web-app-title" content="Taste">
<link rel="manifest" href="/manifest.webmanifest">
<link rel="apple-touch-icon" sizes="1024x1024" href="/apple-touch-icon.png?v=6">
<title>Taste</title>
<link rel="icon" type="image/png" sizes="256x256" href="/favicon.png?v=2">
` + faviconLink("/taste") + `
<script>try { if (localStorage.getItem("tasteOrder") === "new") document.documentElement.dataset.o = "new"; } catch (e) {}</script>
` + pageNav + fontPreload + `<style>` + fontCSS + `
:root {
  color-scheme: dark;
  --bg:        #14161c;
  --surface:   #1c1f27;
  --surface-2: #262a35;
  --line-soft: #262a35;
  --text:      #e8eaef;
  --text-dim:  #9aa1af;
  --text-faint:#6b7280;
  --accent:    #8c9bff;
  --err:       #ff6b6b;
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 0 1.25rem calc(4rem + env(safe-area-inset-bottom));
  background: var(--bg); color: var(--text);
  font: 15px/1.5 "Inter", ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
a { color: inherit; }
button, input { font: inherit; }
.topbar {
  margin: 0 -1.25rem 1.5rem; padding: 1.1rem 0 .9rem;
  background: rgba(20, 22, 28, .6);
  backdrop-filter: blur(18px) saturate(140%);
  -webkit-backdrop-filter: blur(18px) saturate(140%);
  border-bottom: 1px solid var(--line-soft);
}
.bar { display: flex; align-items: center; max-width: calc(1200px + 2.5rem); margin: 0 auto; padding: 0 1.25rem; }
.titles { display: flex; flex-direction: column; gap: .12rem; position: relative; }
h1 { margin: 0; font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em; }
h1 a { text-decoration: none; }
.stat { display: flex; gap: 1.5rem; margin-left: auto; }
.stat div { display: flex; flex-direction: column; align-items: flex-end; }
.stat b { font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em; line-height: 1.25; font-variant-numeric: tabular-nums; }
.stat span { font-size: .64rem; color: var(--text-faint); text-transform: uppercase; letter-spacing: .07em; font-weight: 600; }
main { max-width: 1200px; margin: 0 auto; }
h2 { font-size: .7rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase; color: var(--text-faint); margin: 1.75rem 0 .55rem; padding: 0 .25rem; }
p { margin: .3rem 0; }
.dim { color: var(--text-dim); font-size: .85rem; }
.msg { margin: 1rem .25rem 0; font-size: .85rem; color: var(--text-dim); }
.msg.err { color: var(--err); }
.key { margin: 1.1rem .25rem 0; font-size: .82rem; color: var(--text-faint); }
form { margin: 0; }
/* the order of the list, a switch like the calendar's filter */
#lists { display: flow-root; } .order { float: right; margin: 1.4rem .25rem .75rem; } .t { clear: right; } .foot { margin-top: 1.75rem; }
.sort { display: flex; gap: 1.1rem; flex: none; }
.sort button { position: relative; background: none; padding: 0 0 .3rem; font-size: .85rem; font-weight: 600; color: var(--text-faint); transition: color .12s; }
.sort button::after { content: ""; position: absolute; left: 0; right: 0; bottom: 0; height: 2px; border-radius: 2px; background: var(--accent); transform: scaleX(0); transition: transform .15s; }
.sort button:hover { color: var(--text-dim); }
html:not([data-o]) .sort [data-o="best"], html[data-o] .sort [data-o="new"] { color: var(--text); }
html:not([data-o]) .sort [data-o="best"]::after, html[data-o] .sort [data-o="new"]::after { transform: scaleX(1); }
html:not([data-o]) .by-new, html[data-o] .by-best { display: none; }
.by-new { margin-top: 1.1rem; }
button { border: 0; cursor: pointer; }

/* the search, like History's and Cleanup's panel at the top */
.find { display: flex; align-items: center; gap: .6rem; background: var(--surface); border: 1px solid rgba(140, 155, 255, .22); border-radius: 10px; padding: 0 .4rem 0 1rem; transition: border-color .12s; }
.find:hover, .find:focus-within { border-color: rgba(140, 155, 255, .5); }
.find svg { width: 1rem; height: 1rem; flex: none; color: var(--accent); }
.find input { flex: 1; min-width: 0; background: none; border: 0; outline: none; color: var(--text); padding: .65rem 0; font-size: .9rem; }
.find button { background: none; color: var(--accent); font-weight: 600; font-size: .85rem; padding: .4rem .7rem; border-radius: 8px; white-space: nowrap; }
.find button:hover { background: rgba(140, 155, 255, .12); } .find button:disabled { opacity: .6; }
.pop { background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px; margin-top: .6rem; overflow: hidden; }
.pick { display: flex; align-items: center; gap: .9rem; padding: .5rem; text-decoration: none; border-top: 1px solid var(--line-soft); font-weight: 600; }
.pick:first-child { border-top: 0; } .pick:hover { background: rgba(255, 255, 255, .03); }
.pick .art { width: 2.7rem; flex: none; } .pick .ph { display: none; } .pick small { display: block; color: var(--text-faint); font-weight: 400; font-size: .8rem; }

/* posters */
.art { position: relative; aspect-ratio: 2 / 3; border-radius: 10px; overflow: hidden; background: var(--surface-2); }
.art img { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: cover; }
.ph { position: absolute; inset: 0; display: grid; place-items: center; padding: .6rem; text-align: center; font-size: .82rem; font-weight: 600; color: var(--text-faint); }
.grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(9.5rem, 1fr)); gap: 1.4rem 1rem; }
.tile { min-width: 0; } .tile .art a { position: absolute; inset: 0; }
.tile .art img { transition: transform .25s; } .tile .art:hover img { transform: scale(1.03); }
.tile .l1 { margin-top: .5rem; font-size: .9rem; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.tile .l2 { display: flex; flex-wrap: wrap; gap: 0 .7rem; font-size: .76rem; color: var(--text-faint); font-variant-numeric: tabular-nums; }
.tile .l2 b { font-weight: 650; color: var(--text); } .tile .l2 .me { color: var(--accent); }
.bd { position: absolute; top: .5rem; right: .5rem; padding: .22rem .55rem; border-radius: 99px; font-size: .74rem; font-weight: 700; line-height: 1.2; color: #14161c; box-shadow: 0 4px 12px rgba(0, 0, 0, .35); font-variant-numeric: tabular-nums; pointer-events: none; }
.bd.Yes { background: #43d492; } .bd.Maybe { background: #ffd166; } .bd.No { background: #ff6b6b; }
/* delete */
.rm button { display: grid; place-items: center; width: 1.9rem; height: 1.9rem; padding: 0; border-radius: 99px; background: none; color: var(--text-faint); transition: background .12s, color .12s, opacity .15s; }
.rm svg { width: 1.05rem; height: 1.05rem; }
.rm button:hover, .rm button:focus-visible { background: rgba(255, 107, 107, .16); color: var(--err); outline: none; }
.tile .rm { position: absolute; top: .35rem; left: .35rem; }
.tile .rm button { background: rgba(20, 22, 28, .78); color: var(--text); opacity: 0; }
.tile:hover .rm button, .tile .rm button:focus-visible { opacity: 1; } .tile .rm button:hover { background: var(--err); color: #2a0b0b; }
@media (hover: none) { .tile .rm button { opacity: .85; } }

/* what you searched for */
.t { position: relative; display: flex; gap: 1.3rem; background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px; margin-top: .9rem; padding: 1.1rem; }
.t > .art { width: 9rem; flex: none; align-self: flex-start; box-shadow: 0 10px 30px rgba(0, 0, 0, .45); }
.t > .in { flex: 1; min-width: 0; align-self: center; }
.t.top { border-color: rgba(140, 155, 255, .45); padding-top: 2.6rem; }
.t > .rm { position: absolute; top: .6rem; right: .6rem; }
.shut { position: absolute; top: .55rem; right: .6rem; display: flex; align-items: center; gap: .25rem; padding: .25rem .5rem .25rem .7rem; border-radius: 99px; font-size: .8rem; text-decoration: none; color: var(--text-faint); }
.shut:hover, .shut:focus-visible { background: var(--surface-2); color: var(--text); outline: none; } .shut svg { width: 1rem; height: 1rem; }
/* while it is at the top, the list goes without it */
main:has(.t.top) .twin, main:has(.t.top) section:not(:has(.t:not(.twin))) { display: none; }
/* the summary in the corner */
.hd { display: flex; align-items: flex-start; justify-content: space-between; gap: 1.2rem; } .hd > :first-child { min-width: 0; }
.ov { flex: none; text-align: right; margin-right: 2.4rem; } .t.top .ov { margin-right: .4rem; }
.ov b { display: block; font-size: 2.3rem; font-weight: 700; letter-spacing: -.03em; line-height: 1; } .ov small { display: block; margin-top: .35rem; font-size: .8rem; color: var(--text-dim); }
.ov.Yes b { color: #43d492; } .ov.Maybe b { color: #ffd166; } .ov.No b { color: #ff8783; }
.name { font-size: 1.3rem; font-weight: 650; line-height: 1.3; letter-spacing: -.01em; } .name a { text-decoration: none; } .yr { white-space: nowrap; color: var(--text-faint); font-weight: 400; font-size: .75em; }
.im { display: flex; flex-wrap: wrap; align-items: center; gap: .1rem .4rem; margin-top: .3rem; font-size: .9rem; font-weight: 650; font-variant-numeric: tabular-nums; }
.im b { background: #f5c518; color: #14161c; border-radius: 4px; padding: 0 .35rem; font-size: .7rem; font-weight: 800; line-height: 1.6; } .im span { color: var(--text-faint); font-weight: 400; font-size: .85rem; }
.t > .art img { transition: transform .25s; } .t > .art:hover img { transform: scale(1.03); }
.scs { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 1.4rem; max-width: 42rem; margin: 1.1rem 0; }
.sc > small { display: block; font-size: .76rem; color: var(--text-faint); } .sc b { font-size: 1.35rem; font-weight: 650; line-height: 1.35; font-variant-numeric: tabular-nums; }
.sc em { margin-left: .1rem; font-style: normal; font-size: .75rem; font-weight: 500; color: var(--text-faint); }
.sc .none { font-size: .85rem; line-height: 1.9rem; color: var(--text-faint); } .sc .none a { color: var(--accent); }
.sc i { display: block; height: 5px; margin-top: .25rem; border-radius: 9px; background: var(--surface-2); overflow: hidden; } .sc u { display: block; height: 100%; border-radius: 9px; }
.sc.Yes b { color: #43d492; } .sc.Maybe b { color: #ffd166; } .sc.No b { color: #ff8783; } .sc.Yes u { background: #43d492; } .sc.Maybe u { background: #ffd166; } .sc.No u { background: #ff6b6b; }
.why { display: flex; flex-wrap: wrap; gap: .4rem; }
.why span { display: inline-flex; align-items: center; gap: .3rem; padding: .18rem .65rem .18rem .45rem; border-radius: 99px; font-size: .78rem; font-weight: 550; color: var(--text-dim); background: var(--surface-2); }
.why svg { width: .95rem; height: .95rem; flex: none; } .why .up svg { color: #43d492; } .why .down svg { color: #ff7f7c; }
.empty { color: var(--text-dim); padding: 3rem 1rem; text-align: center; border: 1px dashed var(--line-soft); border-radius: 10px; font-size: .9rem; }
.empty b { display: block; margin-bottom: .3rem; color: var(--text); font-size: 1.02rem; } .empty a, .msg a { color: var(--accent); }
@media (max-width: 900px) { html { font-size: 17px; } body { font-size: 16px; } .find input { font-size: 16px; } }
@media (max-width: 640px) {
  body { padding-left: .8rem; padding-right: .8rem; } .topbar { margin-left: -.8rem; margin-right: -.8rem; }
  .grid { grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 1rem .6rem; }
  .tile .l1 { font-size: .8rem; margin-top: .35rem; } .tile .l2 { display: block; font-size: .7rem; } .tile .l2 span { display: block; }
  .tile .rm { top: 0; left: 0; } .tile .rm button { width: 2.1rem; height: 2.1rem; background: none; }
  .tile .rm svg { width: 1.35rem; height: 1.35rem; padding: .2rem; border-radius: 99px; background: rgba(20, 22, 28, .78); } .bd { top: .4rem; right: .35rem; font-size: .7rem; padding: .2rem .45rem; }
  .t { gap: .9rem; padding: .8rem; } .t > .art { width: 5.4rem; } .name { font-size: 1.1rem; }
  .hd { flex-direction: column; gap: .5rem; } .t:not(.top) .name { padding-right: 1.6rem; }
  .ov { text-align: left; display: flex; align-items: baseline; gap: .5rem; } .ov b { font-size: 1.6rem; } .ov small { margin: 0; }
  .scs { gap: .6rem; margin: .8rem 0; } .sc b { font-size: 1.1rem; } .sc > small { font-size: .68rem; }
}
` + tabbarCSS + `</style>
</head>
<body>
<aside class="side rail navonly">` + railHead("/taste") + `</aside>
<div class="topbar"><div class="bar"><div class="titles"><h1><a href="/taste">Taste</a></h1></div>
<div class="stat" id="stat">{{if .Waiting}}<div><b>{{len .Waiting}}</b><span>To watch</span></div>{{end}}{{if .Done}}<div><b>{{.TasteOK}} / {{len .Done}}</b><span>Right</span></div>{{end}}</div></div></div>
<main>
{{if .Rated}}<form class="find" method="get" action="/taste"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4 4"/></svg><input name="q" value="{{if .T}}{{.T.Name}}{{else}}{{.Q}}{{end}}" placeholder="Title or IMDb link" aria-label="Title or IMDb link" autocomplete="off" enterkeyhint="search" required><button>Will I like it?</button></form>{{end}}
{{with .Error}}<p class="msg err" role="alert">{{.}}</p>{{end}}
{{if .List}}<div class="pop">{{range .List}}<a class="pick" href="/taste?q={{.ID}}"><span class="art">{{template "art" .}}</span><span>{{.Name}}<small>{{if .Year}}{{.Year}}{{end}}{{if ne .Type "Movie"}} · Show{{end}}{{if .IMDb}} · IMDb {{.IMDb}}{{end}}</small></span></a>{{end}}</div>{{end}}
{{with .Top}}{{template "card" .}}{{end}}
<div id="lists">{{if .Groups}}<div class="order"><div class="sort" role="group" aria-label="Order"><button type="button" data-o="best">Best</button><button type="button" data-o="new">Newest</button></div></div>
<div class="by-best">{{range .Groups}}<section><h2>{{.Name}}</h2>{{range .Cards}}{{template "card" .}}{{end}}</section>{{end}}</div>
<div class="by-new">{{range .Newest}}{{template "card" .}}{{end}}</div>{{end}}
{{if and .Waiting (not (and .MLIn .CritIn))}}<p class="msg">Sign in to {{if not .MLIn}}MovieLens{{if not .CritIn}} and {{end}}{{end}}{{if not .CritIn}}Criticker{{end}} in <a href="/settings#taste">Settings</a> to see what they expect.</p>{{end}}
{{if .Done}}<h2>How it did</h2><p class="key" style="margin-top:0">Right on {{.TasteOK}} of {{len .Done}}. The IMDb score alone: {{.RawOK}}.{{range .Sites}}<br>On the {{.N}} with a {{.Name}} score: {{.Name}} {{.OK}}, Controllarr {{.TasteOK}}, IMDb alone {{.RawOK}}.{{end}}</p><br>
<div class="grid">{{range .Done}}{{template "tile" .}}{{end}}</div>{{end}}
{{if .Groups}}<p class="key foot">The big answer is what most predictions say. Chance: how likely you are to rate it 7 or higher.</p>{{end}}</div>
{{if not .Rated}}<div class="empty"><b>Will you like it?</b>Controllarr learns it from your own IMDb ratings. <a href="/settings#taste">Add them in Settings</a>.</div>{{end}}
</main>
<script>
// a lookup takes a moment: no second click
document.querySelectorAll("form:not(.rm)").forEach(function (f) {
  f.addEventListener("submit", function () { var b = f.querySelector("button"); setTimeout(function () { b.disabled = true; }); });
});
// the card of a search is closed by its X, and gone after a reload
function shut() { document.querySelector(".t.top").remove(); document.querySelector(".find input").value = ""; }
if (document.querySelector(".t.top")) {
  history.replaceState(history.state, "", "/taste");
  document.querySelector(".shut").addEventListener("click", function (e) { e.preventDefault(); shut(); });
}
// best or newest first, remembered
document.querySelector("main").addEventListener("click", function (e) {
  var b = e.target.closest(".sort button"), root = document.documentElement;
  if (!b) return;
  if (b.dataset.o === "new") root.dataset.o = "new"; else delete root.dataset.o;
  try { localStorage.setItem("tasteOrder", b.dataset.o); } catch (e) {}
});
// delete in place: the lists come back without it, its own card goes too
document.querySelector("main").addEventListener("submit", function (e) {
  var f = e.target;
  if (!f.matches(".rm")) return;
  e.preventDefault();
  var id = f.elements.id.value, row = f.closest(".tile, .t"), card = document.querySelector(".t.top");
  if (row) row.style.opacity = .35;
  fetch("/taste", { method: "POST", body: new URLSearchParams(new FormData(f)) }).then(function (r) {
    if (!r.ok) throw 0;
    return r.text();
  }).then(function (t) {
    var d = new DOMParser().parseFromString(t, "text/html");
    ["lists", "stat"].forEach(function (k) { document.getElementById(k).replaceWith(d.getElementById(k)); });
    if (card && card.dataset.id === id) shut();
    else if (card) document.querySelectorAll('#lists .t[data-id="' + card.dataset.id + '"]').forEach(function (c) { c.classList.add("twin"); });
  }).catch(function () { if (row) row.style.opacity = ""; f.submit(); });
});
window.addEventListener("pageshow", function () { document.querySelectorAll("button:disabled").forEach(function (b) { b.disabled = false; }); });
</script>
` + tabbarHTML("/taste") + `</body>
</html>`))
