package main

import (
	"html/template"
	"net/http"
	"path/filepath"

	"github.com/controllarr/controllarr/cmd/controllarr/taste"
)

// ── /taste — will you like it? ────────────────────────────────────────────────
//
// The work is in the taste package; this is its page. It does nothing, and
// fetches nothing, until an IMDb export is uploaded.

var tasteApp = taste.New("", func(string, ...any) {})

func setupTaste() {
	dir := "config"
	if logFilePath != "" {
		dir = filepath.Dir(logFilePath)
	}
	tasteApp = taste.New(filepath.Join(dir, "taste"), logTaste)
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
input::file-selector-button { font: inherit; font-size: .82rem; margin: -.1rem .7rem -.1rem -.2rem; padding: .15rem .6rem; border: 0; border-radius: 7px; background: var(--surface-2); color: var(--text); }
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
.why { display: flex; flex-wrap: wrap; gap: .3rem .9rem; font-size: .84rem; color: var(--text-dim); margin-top: .8rem; }
.why b { font-weight: 700; color: #8fe3b0; } .why .down b { color: #ffaaa8; }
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

/* where it all comes from: one row each */
.src { padding: .9rem 1.2rem; border-top: 1px solid var(--line-soft); }
.src:first-child { border-top: 0; }
.src > div { display: flex; justify-content: space-between; gap: 1rem; font-weight: 600; font-size: .92rem; }
.src > div span { font-weight: 400; color: var(--text-dim); font-size: .85rem; } .src .in { color: #8fe3b0; }
.src form { margin-top: .6rem; }
.src summary { margin-top: .6rem; cursor: pointer; }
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
}
` + tabbarCSS + `</style>
</head>
<body>
<aside class="side rail navonly">` + railHead("/taste") + `</aside>
<div class="topbar"><div class="bar"><div class="titles"><h1><a href="/taste">Taste</a></h1></div></div></div>
<main>
{{if .Rated}}<form class="find" method="get" action="/taste"><input name="q" value="{{.Q}}" placeholder="IMDb link or title" aria-label="IMDb link or title" autocomplete="off" required><button>Will I like it?</button></form>{{end}}
{{with .Error}}<p class="msg err" role="alert">{{.}}</p>{{end}}{{with .Note}}<p class="msg" role="status">{{.}}</p>{{end}}
{{if .List}}<div class="card flush">{{range .List}}<a class="pick" href="/taste?q={{.ID}}">{{.Name}}<small>{{if .Year}}{{.Year}} · {{end}}{{.Type}} · {{.IMDb}}</small></a>{{end}}</div>{{end}}
{{with .T}}<div class="card"><div class="name"><a href="https://www.imdb.com/title/{{.ID}}/" target="_blank" rel="noopener noreferrer" style="text-decoration:none">{{.Name}}</a> <span class="yr">{{if .Year}}{{.Year}}{{end}}</span></div>
<div class="dim">{{.Type}} · IMDb {{.IMDb}} · {{.Votes}} votes</div>
<div class="says"><div><h3>Chance of a 7 or more</h3>{{if $.Show}}{{template "chance" $.Chance}}{{else}}<small class="none">Too few votes yet</small>{{end}}</div>
{{with $.Saved}}{{if or .Stars (not $.Mine)}}<div><h3>MovieLens expects</h3>{{if .Stars}}{{template "ml" .}}{{else}}<small class="none">{{if $.MLNote}}{{$.MLNote}}{{else if $.MLIn}}No data yet{{else}}Not signed in{{end}}</small>{{end}}</div>{{end}}
{{if or .Criticker (not $.Mine)}}<div><h3>Criticker expects</h3>{{if .Criticker}}{{template "crit" .}}{{else}}<small class="none">{{if $.CritNote}}{{$.CritNote}}{{else if $.CritIn}}No data yet{{else}}Not signed in{{end}}</small>{{end}}</div>{{end}}{{end}}</div>
{{if $.Mine}}<p>You gave it <b>{{$.Mine}}</b>. That score was not used here.</p>{{end}}
{{if $.Early}}<p class="dim">Still early: the IMDb score may change.</p>{{end}}
{{if $.Why}}<div class="why">{{range $.Why}}<span{{if not .Up}} class="down"{{end}}><b>{{if .Up}}▲{{else}}▼{{end}}</b> {{.What}}</span>{{end}}</div>{{end}}</div>{{end}}

{{if .Waiting}}<h2>Will you like these?</h2><p class="dim">Watch them, rate them on IMDb and upload a fresh export. Yes means a 7 or more.</p>
<div class="card flush"><table><tr><th>Title<th>Controllarr<th>MovieLens<th>Criticker</tr>{{range .Waiting}}<tr><td><a href="/taste?q={{.ID}}">{{.Name}}</a> <span class="yr">{{if .Year}}{{.Year}}{{end}}</span><td>{{template "ours" .}}<td>{{template "ml" .}}<td>{{template "crit" .}}</tr>{{end}}</table></div>{{end}}

{{if .Done}}<h2>How it did</h2><p class="dim">Right on {{.TasteOK}} of {{len .Done}}. The IMDb score alone: {{.RawOK}}.{{range .Sites}}<br>On the {{.N}} with a {{.Name}} score: {{.Name}} {{.OK}}, Controllarr {{.TasteOK}}, IMDb alone {{.RawOK}}.{{end}}</p>
<div class="card flush"><table><tr><th>Title<th>Controllarr<th>MovieLens<th>Criticker<th>You</tr>{{range .Done}}<tr><td><a href="/taste?q={{.ID}}">{{.Name}}</a> <span class="yr">{{if .Year}}{{.Year}}{{end}}</span><td>{{template "ours" .}}<td>{{template "ml" .}}<td>{{template "crit" .}}<td><b>{{.Mine}}</b></tr>{{end}}</table></div>{{end}}

<h2>{{if .Rated}}Sources{{else}}Will you like a movie?{{end}}</h2>
{{if not .Rated}}<p class="dim">Controllarr learns it from your own IMDb ratings. On IMDb, open Your ratings, choose Export, and upload the file here.</p>{{end}}
<div class="card flush">
<div class="src"><div>IMDb ratings<span>{{if .Rated}}{{.Rated}} ratings{{end}}</span></div>
<form method="post" action="/taste" enctype="multipart/form-data"><input type="file" name="file" accept=".csv" aria-label="IMDb export" required><button>Upload</button></form></div>
{{if .Rated}}<div class="src"><div>MovieLens{{if .MLIn}}<span class="in">Signed in</span>{{end}}</div>
{{if not .MLIn}}<p class="dim">Import your IMDb ratings at movielens.org first. Your password is passed on to MovieLens and not saved.</p>
<form method="post" action="/taste"><input type="hidden" name="do" value="movielens"><input name="user" placeholder="Name or email" aria-label="MovieLens name or email" autocomplete="username" required><input type="password" name="pass" placeholder="Password" aria-label="MovieLens password" autocomplete="current-password" required><button>Sign in</button></form>{{end}}</div>
<div class="src"><div>Criticker{{if .CritIn}}<span class="in">Signed in</span>{{end}}</div>
{{if not .CritIn}}<p class="dim">Your password is passed on to Criticker and not saved.</p>
<form method="post" action="/taste"><input type="hidden" name="do" value="criticker"><input name="user" placeholder="Name (not email)" aria-label="Criticker name" autocomplete="username" required><input type="password" name="pass" placeholder="Password" aria-label="Criticker password" autocomplete="current-password" required><button>Sign in</button></form>
<details{{if .LinkSent}} open{{end}}><summary class="dim">No password? Use an email link</summary>
<form method="post" action="/taste"><input type="hidden" name="do" value="sendlink"><input name="user" placeholder="Criticker name" aria-label="Criticker name" required><button>1. Email me a link</button></form>
<form method="post" action="/taste"><input type="hidden" name="do" value="uselink"><input name="link" placeholder="Link from the email, copied without opening it" aria-label="Link from the email" autocomplete="off" required><button>2. Sign in</button></form></details>{{end}}</div>{{end}}
</div>
</main>
<script>
// a lookup or an upload takes a moment: no second click
document.querySelectorAll("form").forEach(function (f) {
  f.addEventListener("submit", function () { var b = f.querySelector("button"); setTimeout(function () { b.disabled = true; }); });
});
window.addEventListener("pageshow", function () { document.querySelectorAll("button:disabled").forEach(function (b) { b.disabled = false; }); });
</script>
` + tabbarHTML("/taste") + `</body>
</html>`))
