package main

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/controllarr/controllarr/cmd/controllarr/taste"
)

// ── /taste — will you like it? ────────────────────────────────────────────────
//
// The work is in the taste package; this is its page. It does nothing, and
// fetches nothing, until an IMDb export is uploaded on Settings. Movies and their
// IMDb scores come from Radarr.

var tasteApp = taste.New("", tasteSource, func(string, ...any) {})

var tasteSource = taste.Source{
	Movie: func(id string) (taste.Title, error) {
		var m radarrMovie
		if err := tasteRadarr("/api/v3/movie/lookup/imdb?imdbId="+url.QueryEscape(id), &m); err != nil {
			return taste.Title{}, err
		}
		if m.Title == "" || m.Year == 0 || len(m.Genres) == 0 && m.Runtime == 0 { // a show: an empty movie with its score
			return taste.Title{}, taste.ErrUnknown
		}
		m.ImdbID = id
		return tasteTitle(m), nil
	},
	Search: func(name string) ([]taste.Title, error) {
		var ms []radarrMovie
		if err := tasteRadarr("/api/v3/movie/lookup?term="+url.QueryEscape(name), &ms); err != nil {
			return nil, err
		}
		var out []taste.Title
		for _, m := range ms {
			if imdbLink(m.ImdbID) != "" {
				out = append(out, tasteTitle(m))
			}
		}
		return out, nil
	},
}

func tasteRadarr(path string, out any) error {
	c := conf()
	if c.RadarrURL == "" {
		return errors.New("this needs Radarr: add it in Settings")
	}
	if err := arrGet(c.RadarrURL, c.RadarrAPIKey, path, out); err != nil {
		logTaste("Radarr lookup failed — %v", err)
		return errors.New("Radarr could not look it up, check the link or try again later")
	}
	return nil
}

func tasteTitle(m radarrMovie) taste.Title {
	t := taste.Title{ID: m.ImdbID, Name: m.Title, Type: "Movie", Year: m.Year, Mins: m.Runtime, Genres: m.Genres, IMDb: m.Ratings.Imdb.Value, Votes: m.Ratings.Imdb.Votes}
	for _, i := range m.Images {
		if i.CoverType == "poster" && strings.HasPrefix(i.RemoteURL, "https://image.tmdb.org/") {
			t.Poster = i.RemoteURL
			break
		}
	}
	return t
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
	if err := tasteTmpl.Execute(w, v); err != nil && !clientGone(err) {
		logError("Taste: ERROR rendering page — %v", err)
	}
}

var tasteTmpl = template.Must(template.New("taste").Funcs(template.FuncMap{"pct": taste.Percent, "verdict": taste.Verdict}).Parse(`
{{- define "rm"}}<form class="rm" method="post" action="/taste"><input type="hidden" name="do" value="remove"><input type="hidden" name="id" value="{{.ID}}"><button aria-label="Delete {{.Name}}" title="Delete"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><path d="M7 7l10 10M17 7 7 17"/></svg></button></form>{{end}}
{{- define "chance"}}<span class="v {{verdict .}}">{{verdict .}}</span><small>{{pct .}}%</small>{{end}}
{{- define "ours"}}{{if .NoTaste}}<small class="none">Too early</small>{{else}}{{template "chance" .Taste}}{{end}}{{end}}
{{- define "crit"}}{{if .Criticker}}<span class="v {{if .CritLikes}}Yes{{else}}No{{end}}">{{if .CritLikes}}Yes{{else}}No{{end}}</span><small>{{.CritOutOf10}}</small>{{else}}<small class="none">No data</small>{{end}}{{end}}
{{- define "ml"}}{{if .Stars}}<span class="v {{if .MLLikes}}Yes{{else}}No{{end}}">{{if .MLLikes}}Yes{{else}}No{{end}}</span><small>{{.MLOutOf10}}</small>{{else}}<small class="none">No data</small>{{end}}{{end}}<!doctype html>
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
main { max-width: 820px; margin: 0 auto; }
h2 { margin: 2.2rem 0 .2rem; font-size: 1.02rem; font-weight: 650; }
p { margin: .3rem 0; }
.dim { color: var(--text-dim); font-size: .85rem; }
.msg { margin: .8rem 0 0; font-size: .88rem; color: var(--text-dim); }
.msg.err { color: var(--err); }

form { display: flex; flex-wrap: wrap; gap: .5rem; margin: 0; }
input:not([type=hidden]) {
  flex: 1 1 11rem; min-width: 0; background: var(--bg); border: 1px solid var(--surface-2); border-radius: 10px; color: var(--text);
  padding: .5rem .7rem; font-size: .9rem; transition: border-color .12s, box-shadow .12s;
}
input:focus { outline: none; border-color: var(--accent); box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent) 18%, transparent); }
button { flex: none; background: var(--accent); color: #14161c; border: 0; border-radius: 10px; padding: .5rem 1.1rem; font-weight: 650; font-size: .9rem; cursor: pointer; }
button:hover { filter: brightness(1.08); }
button:disabled { opacity: .6; cursor: default; }
.find input { background: var(--surface); padding: .7rem .9rem; font-size: 1rem; }

.card { background: var(--surface); border-radius: 10px; margin-top: .7rem; padding: 1.1rem 1.2rem; }
.card.flush { padding: 0; }
.name { font-size: 1.1rem; font-weight: 650; }
.says { display: grid; grid-template-columns: repeat(auto-fit, minmax(10rem, 1fr)); gap: 1rem; margin: 1rem 0 .3rem; }
.says h3 { margin: 0 0 .3rem; font-size: .8rem; font-weight: 600; color: var(--text-dim); }
.says .v { font-size: 1.05rem; padding: .2rem .7rem; }
.says small { font-size: 1.05rem; font-weight: 650; }
/* what moved the percentage, up or down */
.why { display: flex; flex-wrap: wrap; gap: .4rem; margin-top: 1rem; }
.why span { display: inline-flex; align-items: center; gap: .3rem; padding: .18rem .65rem .18rem .45rem; border-radius: 99px; font-size: .8rem; font-weight: 550; color: var(--text-dim); background: var(--surface-2); }
.why span::first-letter { text-transform: uppercase; }
.why svg { width: .95rem; height: .95rem; flex: none; } .why .up svg { color: #43d492; } .why .down svg { color: #ff7f7c; }
/* delete */
.rm { display: block; }
.rm button { display: grid; place-items: center; width: 1.9rem; height: 1.9rem; margin-left: auto; padding: 0; border-radius: 99px; background: none; color: var(--text-faint); }
.rm button:hover, .rm button:focus-visible { background: rgba(255, 107, 107, .14); color: var(--err); outline: none; filter: none; }
.rm svg { width: 1.1rem; height: 1.1rem; }
.t { position: relative; } .t .name { padding-right: 2rem; } .t > .rm { position: absolute; top: .8rem; right: .8rem; }
td.x, th.x { width: 2.6rem; padding-left: 0; } td.x { padding-right: .7rem; }
.empty { color: var(--text-dim); padding: 3rem 1rem; text-align: center; border: 1px dashed var(--line-soft); border-radius: 10px; font-size: .9rem; }
.empty b { display: block; margin-bottom: .3rem; color: var(--text); font-size: 1.02rem; } .empty a { color: var(--accent); }
.pick { display: block; padding: .6rem 1.2rem; text-decoration: none; border-top: 1px solid var(--line-soft); font-weight: 600; }
.pick:first-child { border-top: 0; }
.pick small { color: var(--text-faint); font-weight: 400; margin-left: .3rem; }

.v { display: inline-block; min-width: 3.9rem; text-align: center; border-radius: 6px; padding: .08rem .5rem; font-size: .82rem; font-weight: 650; }
.Yes { background: #1f4a33; color: #8fe3b0; } .Maybe { background: #4d4120; color: #f2d27a; } .No { background: #532a2d; color: #ffaaa8; }
.v + small { margin-left: .5rem; }
small { font-size: .82rem; font-variant-numeric: tabular-nums; } small.none { color: var(--text-faint); font-weight: 400; }
table { width: 100%; border-collapse: collapse; }
th { text-align: left; font-size: .78rem; font-weight: 600; color: var(--text-faint); padding: .6rem .5rem; }
td { border-top: 1px solid var(--line-soft); padding: .55rem .5rem; }
th:first-child, td:first-child { padding-left: 1.2rem; } th:last-child, td:last-child { padding-right: 1.2rem; }
td:first-child { font-weight: 600; } td a { text-decoration: none; } td a:hover { color: var(--accent); }
.yr { color: var(--text-faint); font-weight: 400; font-size: .85em; }

@media (max-width: 900px) { html { font-size: 17px; } body { font-size: 16px; } input:not([type=hidden]) { font-size: 16px; } }
@media (max-width: 640px) {
  body { padding-left: .8rem; padding-right: .8rem; } .topbar { margin-left: -.8rem; margin-right: -.8rem; }
  th, td { padding-left: .25rem; padding-right: .25rem; } th { font-size: .7rem; }
  th:first-child, td:first-child { padding-left: .8rem; } th:last-child, td:last-child { padding-right: .6rem; }
  td:first-child { font-size: .88rem; line-height: 1.35; }
  /* the number goes under its Yes or No */
  td .v { display: block; width: max-content; min-width: 3.1rem; padding: .05rem .3rem; font-size: .74rem; }
  td .v + small { display: block; margin: .1rem 0 0; width: 3.1rem; text-align: center; font-size: .74rem; }
  td small.none { font-size: .72rem; }
  td.x, th.x { width: 1.9rem; padding-right: .3rem; }
}
` + tabbarCSS + `</style>
</head>
<body>
<aside class="side rail navonly">` + railHead("/taste") + `</aside>
<div class="topbar"><div class="bar"><div class="titles"><h1><a href="/taste">Taste</a></h1></div></div></div>
<main>
{{if .Rated}}<form class="find" method="get" action="/taste"><input name="q" value="{{.Q}}" placeholder="IMDb link or title" aria-label="IMDb link or title" autocomplete="off" required><button>Will I like it?</button></form>{{end}}
{{with .Error}}<p class="msg err" role="alert">{{.}}</p>{{end}}
{{if .List}}<div class="card flush">{{range .List}}<a class="pick" href="/taste?q={{.ID}}">{{.Name}}<small>{{if .Year}}{{.Year}}{{end}}{{if .IMDb}} · {{.IMDb}}{{end}}</small></a>{{end}}</div>{{end}}
{{with .T}}<div class="card t" data-id="{{.ID}}">{{if not $.Mine}}{{template "rm" .}}{{end}}<div class="name"><a href="https://www.imdb.com/title/{{.ID}}/" target="_blank" rel="noopener noreferrer" style="text-decoration:none">{{.Name}}</a> <span class="yr">{{if .Year}}{{.Year}}{{end}}</span></div>
<div class="dim">{{if .IMDb}}IMDb {{.IMDb}} · {{.Votes}} votes{{else}}No IMDb score yet{{end}}</div>
<div class="says"><div><h3>Chance of a 7 or more</h3>{{if $.Show}}{{template "chance" $.Chance}}{{else}}<small class="none">Too few votes yet</small>{{end}}</div>
{{with $.Saved}}{{if or .Stars (not $.Mine)}}<div><h3>MovieLens expects</h3>{{if .Stars}}{{template "ml" .}}{{else}}<small class="none">{{if $.MLNote}}{{$.MLNote}}{{else if $.MLIn}}No data yet{{else}}<a href="/settings#taste">Sign in</a>{{end}}</small>{{end}}</div>{{end}}
{{if or .Criticker (not $.Mine)}}<div><h3>Criticker expects</h3>{{if .Criticker}}{{template "crit" .}}{{else}}<small class="none">{{if $.CritNote}}{{$.CritNote}}{{else if $.CritIn}}No data yet{{else}}<a href="/settings#taste">Sign in</a>{{end}}</small>{{end}}</div>{{end}}{{end}}</div>
{{if $.Mine}}<p>You gave it <b>{{$.Mine}}</b>. That score was not used here.</p>{{end}}
{{if $.Early}}<p class="dim">Still early: the IMDb score may change.</p>{{end}}
{{if $.Why}}<div class="why">{{range $.Why}}<span class="{{if .Up}}up{{else}}down{{end}}">{{if .Up}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7 17 17 7M9 7h8v8"/></svg>{{else}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7 7l10 10M17 9v8H9"/></svg>{{end}}{{.What}}</span>{{end}}</div>{{end}}</div>{{end}}

<div id="lists">{{if .Waiting}}<h2>Will you like these?</h2><p class="dim">Yes means you would probably rate it 7 or higher.</p>
<div class="card flush"><table><tr><th>Title<th>Controllarr<th>MovieLens<th>Criticker<th class="x"></tr>{{range .Waiting}}<tr><td><a href="/taste?q={{.ID}}">{{.Name}}</a> <span class="yr">{{if .Year}}{{.Year}}{{end}}</span><td>{{template "ours" .}}<td>{{template "ml" .}}<td>{{template "crit" .}}<td class="x">{{template "rm" .}}</tr>{{end}}</table></div>{{if not (and .MLIn .CritIn)}}<p class="msg">Sign in to {{if not .MLIn}}MovieLens{{if not .CritIn}} and {{end}}{{end}}{{if not .CritIn}}Criticker{{end}} on <a href="/settings#taste">Settings</a> for their side of it.</p>{{end}}{{end}}

{{if .Done}}<h2>How it did</h2><p class="dim">Right on {{.TasteOK}} of {{len .Done}}. The IMDb score alone: {{.RawOK}}.{{range .Sites}}<br>On the {{.N}} with a {{.Name}} score: {{.Name}} {{.OK}}, Controllarr {{.TasteOK}}, IMDb alone {{.RawOK}}.{{end}}</p>
<div class="card flush"><table><tr><th>Title<th>Controllarr<th>MovieLens<th>Criticker<th>You<th class="x"></tr>{{range .Done}}<tr><td><a href="/taste?q={{.ID}}">{{.Name}}</a> <span class="yr">{{if .Year}}{{.Year}}{{end}}</span><td>{{template "ours" .}}<td>{{template "ml" .}}<td>{{template "crit" .}}<td><b>{{.Mine}}</b><td class="x">{{template "rm" .}}</tr>{{end}}</table></div>{{end}}
</div>
{{if not .Rated}}<div class="empty"><b>Will you like a movie?</b>Controllarr learns it from your own IMDb ratings. <a href="/settings#taste">Add them in Settings</a>.</div>{{end}}
</main>
<script>
// a lookup takes a moment: no second click
document.querySelectorAll("form:not(.rm)").forEach(function (f) {
  f.addEventListener("submit", function () { var b = f.querySelector("button"); setTimeout(function () { b.disabled = true; }); });
});
// delete in place: the lists come back without it, its own card goes too
document.querySelector("main").addEventListener("submit", function (e) {
  var f = e.target;
  if (!f.matches(".rm")) return;
  e.preventDefault();
  var id = f.elements.id.value, row = f.closest("tr"), card = document.querySelector('.t[data-id="' + id + '"]');
  if (row) row.style.opacity = .35;
  fetch("/taste", { method: "POST", body: new URLSearchParams(new FormData(f)) }).then(function (r) {
    if (!r.ok) throw 0;
    return r.text();
  }).then(function (t) {
    document.getElementById("lists").replaceWith(new DOMParser().parseFromString(t, "text/html").getElementById("lists"));
    if (card) { card.remove(); document.querySelector(".find input").value = ""; history.replaceState(history.state, "", "/taste"); }
  }).catch(function () { if (row) row.style.opacity = ""; f.submit(); });
});
window.addEventListener("pageshow", function () { document.querySelectorAll("button:disabled").forEach(function (b) { b.disabled = false; }); });
</script>
` + tabbarHTML("/taste") + `</body>
</html>`))
