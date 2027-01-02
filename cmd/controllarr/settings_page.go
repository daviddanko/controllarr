package main

import (
	"html/template"
	"net/http"
	"net/url"
	"strconv"

	"github.com/controllarr/controllarr/cmd/controllarr/taste"
)

// ── /settings page ────────────────────────────────────────────────────────────
//
// One form, a card per part, each in the colour that part has on the Logs
// page (Calendar blue, Cleanup coral, Seerr purple, Plex yellow, qBittorrent teal, Prowlarr rose,
// Notifications ntfy's green). No
// accent of its own.

type stField struct {
	Key, Label, Help, Kind, Unit, Lead string
	Value, Err, Note, Pick             string
	On, One                            bool
}

// stRow is one line of a card: a single setting, or several that belong
// together (qBittorrent's tag, seed time and ratio).
type stRow struct {
	Label, Help string
	Multi       bool
	Fields      []stField
}

type stPart struct {
	ID, Name string
	Rows     []stRow
}

// What a row of several settings is called on the page.
var settingsRows = map[string]struct{ Label, Help string }{
	"Untagged": {"Normal torrents", "Torrents without a tag below. Removed at whichever limit is reached first."},
	"Long":     {"Long seeding", "Use -1 for no limit."},
	"Short":    {"Short seeding", "Use -1 for no limit."},
}

type stPage struct {
	Parts    []stPart
	Path     string // settings.json, where the page saves
	Saved    bool
	Err      string
	Changed  int
	Overlays int    // Plex posters with days left on them: Restore posters shows
	Purged   string // what Restore posters did
	Version  string // the build running
	Taste    taste.Accounts
}

var settingsParts = []struct{ ID, Name string }{
	// in the sidebar's order: Calendar, Plex (History), Cleanup, then the parts without a
	// page of their own, and General (Logs) last
	{"calendar", "Calendar"},
	{"plex", "Plex"},
	{"cleanup", "Cleanup"},
	{"taste", "Taste"}, // the IMDb ratings and sign-ins, which are saved on their own (taste/http.go)
	{"seerr", "Seerr"},
	{"qbit", "qBittorrent"},
	{"prowlarr", "Prowlarr"},
	{"notify", "Notifications"},
	{"links", "Connections"},
	{"general", "General"},
}

func handleSettings(w http.ResponseWriter, r *http.Request) {
	serveSettings(w, r, tasteApp.Accounts())
}

// showTasteAccounts is the page after a sign-in there that needs a next step.
func showTasteAccounts(w http.ResponseWriter, r *http.Request, acc taste.Accounts) {
	get := r.Clone(r.Context())
	get.Method, get.URL = http.MethodGet, &url.URL{Path: "/settings"}
	serveSettings(w, get, acc)
}

func serveSettings(w http.ResponseWriter, r *http.Request, acc taste.Accounts) {
	var errs map[string]string
	values := map[string]string{}
	pg := stPage{Taste: acc, Version: version, Path: settingsPath, Saved: r.URL.Query().Get("saved") != "", Purged: r.URL.Query().Get("purged")}
	if cleanupOn {
		pg.Overlays = overlayCount()
	}
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		form := func(key string) (string, bool) {
			vs := r.PostForm[key]
			if len(vs) == 0 {
				return "", false
			}
			return vs[len(vs)-1], true // a ticked box sends "false" then "true"
		}
		var changed []string
		errs, changed = saveSettings(form)
		if len(errs) == 0 {
			http.Redirect(w, r, "/settings?saved="+strconv.Itoa(len(changed)), http.StatusSeeOther)
			return
		}
		for _, s := range settingsList {
			if v, ok := form(s.Key); ok {
				values[s.Key] = v
			}
		}
		pg.Err = errs[""]
	}
	if pg.Saved {
		pg.Changed, _ = strconv.Atoi(r.URL.Query().Get("saved"))
	}

	c := conf()
	settingsMu.Lock()
	for _, p := range settingsParts {
		part := stPart{ID: p.ID, Name: p.Name}
		for _, s := range settingsList {
			if s.Part != p.ID || !settingShown(c, s) {
				continue
			}
			f := stField{Key: s.Key, Label: s.Label, Help: s.Help, Kind: s.Kind, Unit: s.Unit, Lead: s.Lead, Pick: s.Pick, One: s.One,
				Value: s.get(c), Err: errs[s.Key]}
			if s.note != nil {
				f.Note = s.note(c)
			}
			if v, ok := values[s.Key]; ok {
				f.Value = v
			}
			f.On = f.Value == "true"
			if n := len(part.Rows); s.Row != "" && n > 0 && part.Rows[n-1].Multi && part.Rows[n-1].Label == settingsRows[s.Row].Label {
				part.Rows[n-1].Fields = append(part.Rows[n-1].Fields, f)
			} else if s.Row != "" {
				part.Rows = append(part.Rows, stRow{Label: settingsRows[s.Row].Label, Help: settingsRows[s.Row].Help, Multi: true, Fields: []stField{f}})
			} else {
				part.Rows = append(part.Rows, stRow{Label: f.Label, Help: f.Help, Fields: []stField{f}})
			}
		}
		if len(part.Rows) > 0 || p.ID == "taste" {
			pg.Parts = append(pg.Parts, part)
		}
	}
	settingsMu.Unlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if len(errs) > 0 {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	if err := settingsTmpl.Execute(w, pg); err != nil && !clientGone(err) {
		logError("Settings: ERROR rendering page — %v", err)
	}
}

var settingsTmpl = template.Must(template.New("settings").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#14161c">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="black">
<meta name="apple-mobile-web-app-title" content="Settings">
<link rel="manifest" href="/manifest.webmanifest">
<link rel="apple-touch-icon" sizes="1024x1024" href="/apple-touch-icon.png?v=6">
<title>Settings</title>
<link rel="icon" type="image/png" sizes="256x256" href="/favicon.png?v=2">
` + faviconLink("/settings") + `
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
  --ok:        #43d492;
  --err:       #ff6b6b;
}
/* each part in its Logs colour */
.p-calendar { --c: #1ea7e0; }
.p-cleanup  { --c: #ff8a5b; }
.p-taste    { --c: #8c9bff; }
.p-seerr    { --c: #b56bff; }
.p-plex     { --c: #ffd166; }
.p-qbit     { --c: #2ab7a9; }
.p-prowlarr { --c: #ff7eb6; }
.p-notify   { --c: #43d492; }
.p-links    { --c: #35d0e0; }
.p-general  { --c: #6ea8ff; }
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
.subs { display: flex; gap: .8rem; }
.sub { font-size: .72rem; font-weight: 600; letter-spacing: .02em; color: var(--text-faint); text-decoration: none; transition: color .12s ease; }
.sub:hover { color: var(--text); }

/* the header starts where every other page's does; the form keeps a readable width, centred */
main { max-width: 820px; margin: 0 auto; }
.part h2 i { width: .5rem; height: .5rem; border-radius: 50%; background: var(--c); flex: none; }

/* a part: its header on its own, like the sidebar's current page (a solid
   button in the part's colour), and under it, apart, a plain card of fields */
.part { margin-bottom: 2.6rem; scroll-margin-top: 1rem; }
.part > header {
  display: flex; flex-wrap: wrap; align-items: baseline; justify-content: space-between; gap: .15rem 1.2rem;
  padding: .68rem .9rem; border-radius: 10px; margin-bottom: .5rem;
  background: var(--c); color: #14161c;
}
.pbody { background: var(--surface); border-radius: 10px; overflow: hidden; }
.part h2 { display: flex; align-items: center; gap: .55rem; margin: 0; font-size: 1.02rem; font-weight: 650; color: #14161c; }
.part h2 i { display: none; }
.field { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 18rem); gap: .4rem 1.5rem; align-items: center; padding: .8rem 1.2rem; border-top: 1px solid var(--line-soft); }
.pbody > .field:first-child { border-top: 0; }
.field label, .field .lb { font-size: .9rem; font-weight: 600; color: var(--text); }
.field .help { display: block; font-size: .78rem; color: var(--text-faint); font-weight: 400; margin-top: .05rem; }
.box { display: flex; align-items: center; gap: .55rem; }
/* a switch sits at the right end of its column, where the text boxes end */
.box:has(> .sw) { justify-content: flex-end; }
/* a sign-in: its boxes under each other, with its own button */
.acc, .acc details[open] { flex-direction: column; align-items: stretch; }
.acc .fx { flex: none; }
.acc button { border: 0; border-radius: 10px; padding: .45rem 1rem; background: var(--c); color: #14161c; font-size: .88rem; font-weight: 650; cursor: pointer; }
.acc.in { flex-direction: row; align-items: center; justify-content: flex-end; gap: .7rem; }
/* after a name: it is connected, or not */
.mk { display: inline-flex; vertical-align: -.1em; margin-left: .4rem; color: var(--ok); } .mk.no { color: var(--err); }
.mk svg { width: .95rem; height: .95rem; }
.acc .up { position: relative; cursor: pointer; } .acc .up input { position: absolute; inset: 0; opacity: 0; width: 100%; cursor: pointer; }
.acc .up span { display: block; border-radius: 10px; padding: .45rem 1rem; background: var(--c); color: #14161c; font-size: .88rem; font-weight: 650; }
.acc .up input::file-selector-button { cursor: pointer; } .acc .up input:focus-visible + span { box-shadow: 0 0 0 3px color-mix(in srgb, var(--c) 30%, transparent); }
.acc button.out { background: none; box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .16); color: var(--text-dim); transition: color .12s, box-shadow .12s; }
.acc.in button, .acc .up span { min-width: 6.2rem; text-align: center; }
.acc button.out:hover { color: var(--text); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .34); }
.acc summary { font-size: .8rem; color: var(--text-faint); cursor: pointer; }
.acc details > :not(summary) { margin-top: .5rem; } .acc details button { width: 100%; }
/* several boxes on one line: tag · time · or · ratio */
.field.multi { grid-template-columns: minmax(0, 1fr) auto; }
/* days · or · ratio add up to the 18rem of a single box, so "Torrent check
   interval" lines up with them: 2 × 7.85rem + 2 × .55rem gaps + 1.2rem "or" */
.field.multi .fx { flex: none; width: 7.85rem; }
.field.multi .fx.tag { width: 8rem; }
.lead { font-size: .82rem; color: var(--text-faint); }
.field.multi .lead { flex: none; width: 1.2rem; text-align: center; }
/* every field is one box the full width of the column; a unit sits inside it on the right */
.fx {
  flex: 1; min-width: 0; display: flex; align-items: center; gap: .5rem; background: var(--bg); border: 1px solid var(--surface-2); border-radius: 10px;
  padding: 0 .65rem; transition: border-color .12s, box-shadow .12s;
}
.fx:focus-within { border-color: var(--c); box-shadow: 0 0 0 3px color-mix(in srgb, var(--c) 18%, transparent); }
.fx input[type=text], .fx input[type=password] {
  flex: 1; min-width: 0; background: none; border: 0; outline: none; padding: .45rem 0;
  color: var(--text); font-size: .9rem; font-variant-numeric: tabular-nums;
}
.fx .unit { flex: none; font-size: .82rem; font-weight: 400; color: var(--text-faint); cursor: text; }
.field.bad .fx { border-color: var(--err); }
.msg { grid-column: 1 / -1; font-size: .76rem; display: flex; gap: .5rem; align-items: center; justify-content: flex-end; }
.msg.err { color: var(--err); }
.msg.def { color: var(--text-faint); }
.msg[hidden] { display: none; }
.msg button { background: none; border: 0; padding: 0; color: var(--c); cursor: pointer; font-size: .76rem; }
.msg button:hover { text-decoration: underline; }
/* a switch for on/off */
.sw { position: relative; width: 2.6rem; height: 1.5rem; flex: none; }
.sw input { position: absolute; opacity: 0; width: 100%; height: 100%; margin: 0; cursor: pointer; }
.sw span { position: absolute; inset: 0; border-radius: 99px; background: var(--surface-2); transition: background .15s; pointer-events: none; }
.sw span::after { content: ""; position: absolute; top: .2rem; left: .2rem; width: 1.1rem; height: 1.1rem; border-radius: 50%; background: var(--text-dim); transition: transform .15s, background .15s; }
.sw input:checked + span { background: color-mix(in srgb, var(--c) 35%, transparent); }
.sw input:checked + span::after { transform: translateX(1.1rem); background: var(--c); }
/* a picker of users or indexers: the chosen ones as chips, a menu to tick them */
.pbody:has(.pick) { overflow: visible; }
.fx.pick { position: relative; flex-wrap: wrap; gap: .3rem; padding: .3rem .35rem .3rem .4rem; min-height: 2.3rem; cursor: pointer; }
.fx.pick.open { border-color: var(--c); box-shadow: 0 0 0 3px color-mix(in srgb, var(--c) 18%, transparent); }
/* the chips wrap in their own column, so Add never ends up alone on a row */
.pick .chips { flex: 1 1 0; min-width: 0; display: flex; flex-wrap: wrap; gap: .3rem; }
.pick .chip {
  display: inline-flex; align-items: center; gap: .15rem; padding: .05rem .15rem .05rem .55rem; border-radius: 99px;
  border: 1px solid color-mix(in srgb, var(--c) 55%, transparent); color: var(--c); font-size: .82rem; font-weight: 600; cursor: default;
}
.pick .chip button { background: none; border: 0; padding: 0 .2rem; color: inherit; opacity: .65; font-size: .95rem; line-height: 1; cursor: pointer; border-radius: 99px; }
.pick .chip button:hover { opacity: 1; }
.pick .padd { flex: none; background: none; border: 0; padding: .15rem .35rem; color: var(--text-faint); font-size: .84rem; cursor: pointer; }
.pick .padd:hover { color: var(--text); }
/* next to names it takes no more than its word, so three names fit on one line */
.pick .chips:not(:empty) + .padd { padding: .15rem .15rem .15rem 0; }
.pick input[type=text]:not([hidden]) { flex-basis: 100%; padding: .3rem .2rem; }
.pmenu {
  position: absolute; z-index: 20; top: calc(100% + .35rem); left: -1px; right: -1px; max-height: 20rem; overflow: auto; cursor: default;
  background: var(--surface); border: 1px solid var(--surface-2); border-radius: 10px; padding: .3rem; box-shadow: 0 12px 32px rgba(0, 0, 0, .45);
}
.pmenu[hidden] { display: none; }
/* not enough room below (the bottom of the page, the tab bar): it opens upwards */
.pmenu.up { top: auto; bottom: calc(100% + .35rem); box-shadow: 0 -12px 32px rgba(0, 0, 0, .45); }
.popt { display: flex; align-items: center; gap: .65rem; width: 100%; text-align: left; background: none; border: 0; border-radius: 7px; padding: .45rem .55rem; color: var(--text); font-size: .88rem; cursor: pointer; }
.popt:hover, .popt:focus-visible { background: var(--surface-2); outline: none; }
.popt .ck { flex: none; width: 1rem; height: 1rem; border-radius: 4px; border: 1.5px solid var(--text-faint); display: grid; place-items: center; font-size: .68rem; font-weight: 800; color: transparent; }
.popt.on .ck { background: var(--c); border-color: var(--c); color: #14161c; }
.popt span { min-width: 0; }
.popt small { display: block; font-size: .74rem; color: var(--text-faint); }
.popt small.warn { color: var(--c); }
.pmsg { display: block; padding: .5rem .55rem; font-size: .8rem; color: var(--text-faint); }
.sw input:focus-visible + span { box-shadow: 0 0 0 3px color-mix(in srgb, var(--c) 25%, transparent); }

.save {
  position: sticky; bottom: 1rem; z-index: 5; display: flex; align-items: center; gap: 1rem; justify-content: flex-end;
  margin-top: 1.4rem; padding: .7rem .8rem .7rem 1.1rem; border-radius: 10px;
  background: rgba(28, 31, 39, .85); border: 1px solid var(--line-soft);
  backdrop-filter: blur(14px); -webkit-backdrop-filter: blur(14px);
}
/* it only pops up when there is something to save (or to say about a save) */
.save:not(.on) { display: none; }
.save.on { animation: pop .18s ease-out; }
@keyframes pop { from { opacity: 0; transform: translateY(.6rem); } }
.save .st { margin-right: auto; font-size: .84rem; color: var(--text-faint); }
.save .st.ok { color: var(--ok); }
.save .st.bad { color: var(--err); }
.save button {
  background: var(--text); color: var(--bg); border: 0; border-radius: 10px; padding: .45rem 1.1rem; font-weight: 650; font-size: .88rem; cursor: pointer;
}
.save button:disabled { background: var(--surface-2); color: var(--text-faint); cursor: default; }
.note { font-size: .78rem; color: var(--text-faint); margin: 1rem .2rem 0; line-height: 1.5; }
.note em { font-style: normal; color: var(--text-dim); }
code { font-size: .74rem; color: var(--text-dim); }

@media (max-width: 900px) {
  html { font-size: 17px; }
  body { font-size: 16px; }
  .sub + .sub { display: none; }
}
@media (max-width: 640px) {
  .field, .field.multi { grid-template-columns: minmax(0, 1fr); }
  .field.multi .fx { flex: 1; width: auto; }
  /* an on/off switch stays on its label's line */
  .field:has(.sw) { grid-template-columns: minmax(0, 1fr) auto; }
  .msg { justify-content: flex-start; }
}
` + tabbarCSS + `</style>
</head>
<body>
<aside class="side rail navonly">` + railHead("/settings") + `</aside>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/settings">Settings</a></h1>
<div class="subs"><a class="sub" href="/calendar">Calendar</a><a class="sub" href="/history">History</a><a class="sub" href="/cleanup">Cleanup</a><a class="sub" href="/logs">Logs</a></div>
</div>
</div></div>

<main>
<form method="post" action="/settings" id="f">
{{range .Parts}}<section class="part p-{{.ID}}" id="{{.ID}}">
<header><h2><i></i>{{.Name}}</h2></header>
<div class="pbody">
{{if eq .ID "taste"}}{{$t := $.Taste}}<div class="field{{if and $t.Err (eq $t.Site "IMDb")}} bad{{end}}">
  <div class="lb">IMDb ratings{{if $t.Rated}}<span class="mk" role="img" aria-label="Uploaded" title="Uploaded"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg></span>{{end}}<span class="help">{{if $t.Rated}}{{$t.Rated}} ratings.{{else}}What Taste learns from.{{end}} On IMDb, open Your ratings and choose Export.</span></div>
  <div class="box acc in"><label class="up"><input type="file" name="file" form="t-upload" accept=".csv" id="tup"><span>{{if $t.Rated}}Update{{else}}Upload{{end}}</span></label></div>
  {{if and $t.Err (eq $t.Site "IMDb")}}<div class="msg err">{{$t.Err}}</div>{{end}}
</div>
<div class="field{{if and $t.Err (eq $t.Site "MovieLens")}} bad{{end}}">
  <div class="lb">MovieLens{{if $t.MovieLens}}<span class="mk" role="img" aria-label="Signed in" title="Signed in"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg></span>{{end}}<span class="help">The rating it expects from you. Import your IMDb ratings at movielens.org first.</span></div>
  {{if $t.MovieLens}}<div class="box acc in"><button form="t-movielens-out" class="out">Sign out</button></div>
  {{else}}<div class="box acc"><span class="fx"><input type="text" name="user" form="t-movielens" placeholder="Name or email" aria-label="Name or email" autocomplete="username" spellcheck="false" autocapitalize="off" required></span><span class="fx"><input type="password" name="pass" form="t-movielens" placeholder="Password" aria-label="Password" autocomplete="current-password" spellcheck="false" autocapitalize="off" required></span><button form="t-movielens">Sign in</button></div>{{end}}
  {{if and $t.Err (eq $t.Site "MovieLens")}}<div class="msg err">{{$t.Err}}</div>{{end}}
</div>
<div class="field{{if and $t.Err (eq $t.Site "Criticker")}} bad{{end}}">
  <div class="lb">Criticker{{if $t.Criticker}}<span class="mk" role="img" aria-label="Signed in" title="Signed in"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg></span>{{end}}<span class="help">The rating it expects from you. Import your IMDb ratings there first.</span></div>
  {{if $t.Criticker}}<div class="box acc in"><button form="t-criticker-out" class="out">Sign out</button></div>
  {{else}}<div class="box acc"><span class="fx"><input type="text" name="user" form="t-criticker" placeholder="Name (not email)" aria-label="Name (not email)" autocomplete="username" spellcheck="false" autocapitalize="off" required></span><span class="fx"><input type="password" name="pass" form="t-criticker" placeholder="Password" aria-label="Password" autocomplete="current-password" spellcheck="false" autocapitalize="off" required></span><button form="t-criticker">Sign in</button><details{{if $t.LinkSent}} open{{end}}><summary>No password? Use an email link</summary><span class="fx"><input type="text" name="user" form="t-sendlink" placeholder="Name (not email)" aria-label="Name (not email)" autocomplete="off" spellcheck="false" autocapitalize="off" required></span><button form="t-sendlink">1. Email me a link</button>{{if $t.LinkSent}}<span class="help">Copy the link from the email without opening it.</span>{{end}}<span class="fx"><input type="text" name="link" form="t-uselink" placeholder="Link from the email" aria-label="Link from the email" autocomplete="off" spellcheck="false" autocapitalize="off" required></span><button form="t-uselink">2. Sign in</button></details></div>{{end}}
  {{if and $t.Err (eq $t.Site "Criticker")}}<div class="msg err">{{$t.Err}}</div>{{end}}
</div>
{{end}}
{{range .Rows}}{{$multi := .Multi}}<div class="field{{range .Fields}}{{if .Err}} bad{{end}}{{end}}{{if .Multi}} multi{{end}}">
  <label{{if not .Multi}} for="{{(index .Fields 0).Key}}"{{end}}>{{.Label}}{{if .Help}}<span class="help">{{.Help}}</span>{{end}}</label>
  <div class="box">
  {{range .Fields}}{{if .Lead}}<span class="lead">{{.Lead}}</span>{{end}}{{if eq .Kind "bool"}}<input type="hidden" name="{{.Key}}" value="false"><span class="sw"><input type="checkbox" id="{{.Key}}" name="{{.Key}}" value="true" {{if .On}}checked{{end}} data-field><span></span></span>
  {{else if eq .Kind "pick"}}<span class="fx pick" data-pick="{{.Pick}}"{{if .One}} data-one="1"{{end}}><span class="chips"></span><button type="button" class="padd" aria-haspopup="listbox">Choose</button><input type="text" id="{{.Key}}" name="{{.Key}}" value="{{.Value}}" data-field hidden autocomplete="off" spellcheck="false" placeholder="{{if .One}}Name{{else}}Names, comma-separated{{end}}"><span class="pmenu" role="listbox" aria-multiselectable="{{if .One}}false{{else}}true{{end}}" hidden></span></span>
  {{else}}<span class="fx{{if eq .Kind "text"}} tag{{end}}"><input type="text" id="{{.Key}}" name="{{.Key}}" value="{{.Value}}" data-field {{if eq .Kind "number"}}inputmode="decimal"{{else if eq .Kind "link"}}inputmode="url"{{end}} autocomplete="off" spellcheck="false"{{if $multi}} aria-label="{{.Label}}"{{end}}>{{if .Unit}}<label class="unit" for="{{.Key}}">{{.Unit}}</label>{{else if $multi}}<label class="unit" for="{{.Key}}">tag</label>{{end}}</span>{{end}}{{end}}
  </div>
  {{range .Fields}}{{if .Note}}<div class="msg def">{{.Note}}</div>{{end}}{{end}}
  {{range .Fields}}{{if .Err}}<div class="msg err">{{if $multi}}{{.Label}}: {{end}}{{.Err}}</div>{{end}}{{end}}
  {{range .Fields}}{{if eq .Key "cleanup.days_left_posters"}}{{if $.Purged}}<div class="msg def">{{$.Purged}}</div>{{else if $.Overlays}}<div class="msg def">{{$.Overlays}} Plex poster{{if gt $.Overlays 1}}s{{end}} currently show{{if eq $.Overlays 1}}s{{end}} days left. <button type="submit" form="purge">Restore posters</button></div>{{end}}{{end}}{{end}}
</div>
{{end}}</div></section>
{{end}}
<div class="save">
  <span class="st {{if .Saved}}ok{{end}}{{if .Err}} bad{{end}}" id="st">{{if .Err}}{{.Err}}{{else if .Saved}}{{if .Changed}}Saved{{else}}No changes{{end}}{{else}}Changes apply right away.{{end}}</span>
  <button id="sv">Save</button>
</div>
</form>
<form method="post" action="/settings/taste" enctype="multipart/form-data" id="t-upload"><input type="hidden" name="do" value="upload"></form><form method="post" action="/settings/taste" id="t-movielens"><input type="hidden" name="do" value="movielens"></form><form method="post" action="/settings/taste" id="t-movielens-out"><input type="hidden" name="do" value="movielens-out"></form><form method="post" action="/settings/taste" id="t-criticker"><input type="hidden" name="do" value="criticker"></form><form method="post" action="/settings/taste" id="t-criticker-out"><input type="hidden" name="do" value="criticker-out"></form><form method="post" action="/settings/taste" id="t-sendlink"><input type="hidden" name="do" value="sendlink"></form><form method="post" action="/settings/taste" id="t-uselink"><input type="hidden" name="do" value="uselink"></form>
{{if .Overlays}}<form method="post" action="/cleanup/purge-posters" id="purge" onsubmit="return confirm({{printf "Restore the original posters of %d items in Plex and turn off Days-left posters?" .Overlays}})"></form>{{end}}
<p class="note">Saved in <code>{{if .Path}}{{.Path}}{{else}}settings.json{{end}}</code>{{if not .Path}} (lost on restart: nothing is mounted at /config){{end}}. New links apply after a restart. API keys and the Plex token are set as environment variables.<br>Controllarr {{.Version}}</p>
</main>
<script>
(function () {
  var f = document.getElementById("f"), sv = document.getElementById("sv"), st = document.getElementById("st");
  function val(el) { return el.type === "checkbox" ? String(el.checked) : el.value.trim(); }
  var start = {};
  var els = f.querySelectorAll("[data-field]");
  els.forEach(function (el) { start[el.name] = val(el); });
  function unsaved() {
    var n = 0;
    els.forEach(function (el) { if (val(el) !== start[el.name]) n++; });
    return n;
  }
  // going to another page asks first (pageNav in tabbar.go); so does the
  // browser when the page is reloaded or closed, but not when a form is sent
  window.ctlUnsaved = unsaved;
  document.addEventListener("submit", function (e) { if (!e.defaultPrevented) window.ctlUnsaved = null; });
  window.addEventListener("beforeunload", function (e) { if (window.ctlUnsaved && ctlUnsaved()) { e.preventDefault(); e.returnValue = ""; } });
  function update() {
    var dirty = unsaved();
    sv.disabled = dirty === 0 && !f.querySelector(".field.bad");
    if (dirty) { st.className = "st"; st.textContent = dirty === 1 ? "1 unsaved change" : dirty + " unsaved changes"; }
    bar.classList.toggle("on", dirty > 0 || shown);
  }
  // after a save the bar stays up a moment to say how it went (an error stays)
  var bar = sv.parentNode, shown = !!st.className.match(/\b(ok|bad)\b/) || !!f.querySelector(".field.bad");
  if (shown && !st.classList.contains("bad") && !f.querySelector(".field.bad")) setTimeout(function () { shown = false; update(); }, 2500);
  f.addEventListener("input", update);
  f.addEventListener("change", update);
  update();

  // Connections: a mark after each name, once it has answered or not
  fetch("/settings/connections").then(function (r) { return r.ok ? r.json() : {}; }).then(function (d) {
    Object.keys(d).forEach(function (k) {
      var input = document.getElementById(k), field = input && input.closest(".field"), m = document.createElement("span"), bad = d[k];
      if (!field || field.querySelector(".mk")) return;
      m.className = "mk" + (bad ? " no" : ""); m.title = bad || "Connected";
      m.setAttribute("role", "img"); m.setAttribute("aria-label", m.title);
      m.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"><path d="' + (bad ? "M6 6l12 12M18 6 6 18" : "M5 12.5l4.5 4.5L19 7.5") + '"/></svg>';
      field.querySelector("label").insertBefore(m, field.querySelector(".help"));
      if (bad) { var e = document.createElement("div"); e.className = "msg err"; e.textContent = bad; field.appendChild(e); }
      input.addEventListener("input", function () { m.hidden = true; m.style.display = "none"; if (e) e.remove(); });
    });
  }).catch(function () {});

  // the IMDb export goes as soon as it is chosen
  var up = document.getElementById("tup");
  up.addEventListener("change", function () { if (up.files.length) { up.nextElementSibling.textContent = "Uploading…"; up.form.requestSubmit(); } });

  // pickers: the box keeps the names, comma-separated (or the one name); chips
  // show them by their display name and the menu ticks them on and off
  var whats = { "seerr-users": "Seerr users", "plex-users": "Plex users", "plex-accounts": "Plex users", "indexers": "indexers" };
  var lists = {}; // each list is fetched once, however many pickers use it
  function load(list) {
    return lists[list] = lists[list] || fetch("/settings/choices/" + list, { headers: { "Accept": "application/json" } })
      .then(function (r) { return r.json().then(function (d) { if (!r.ok) throw new Error(d.error || r.status); return d; }); })
      .then(function (d) { try { localStorage.setItem("choices:" + list, JSON.stringify(d)); } catch (e) {} return d; });
  }
  // the list as it was last time, so the chips have their display names at once
  function remembered(list) {
    try { var d = JSON.parse(localStorage.getItem("choices:" + list)); return Array.isArray(d) ? d : null; } catch (e) { return null; }
  }
  f.querySelectorAll("[data-pick]").forEach(function (box) {
    var input = box.querySelector("input"), chips = box.querySelector(".chips"), menu = box.querySelector(".pmenu"), add = box.querySelector(".padd");
    var users = remembered(box.dataset.pick), failed = "", one = box.hasAttribute("data-one"), what = whats[box.dataset.pick];
    function names() { return (one ? [input.value] : input.value.split(",")).map(function (s) { return s.trim(); }).filter(Boolean); }
    function same(a, b) { return a.toLowerCase() === b.toLowerCase(); }
    function userOf(n) {
      return (users || []).find(function (u) { return [u.value, u.name, u.sub].some(function (x) { return x && same(x, n); }); });
    }
    function set(list) { input.value = list.join(", "); input.dispatchEvent(new Event("input", { bubbles: true })); }
    function el(tag, cls, text) { var e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; }
    function render() {
      chips.textContent = "";
      names().forEach(function (n) {
        var u = userOf(n), c = el("span", "chip", u ? u.name : n), x = el("button", "", "×");
        x.type = "button"; x.setAttribute("aria-label", "Remove " + (u ? u.name : n));
        x.addEventListener("click", function (e) { e.stopPropagation(); set(names().filter(function (m) { return m !== n; })); });
        c.appendChild(x); chips.appendChild(c);
      });
      add.textContent = !names().length ? "Choose" : one ? "Change" : "Add";
      if (!menu.hidden) { fill(); place(); }
    }
    function fill() {
      menu.textContent = "";
      if (failed) { menu.appendChild(el("span", "pmsg", "Couldn't load " + what + " (" + failed + "). Type the name" + (one ? "" : "s") + " instead.")); return; }
      if (!users) { menu.appendChild(el("span", "pmsg", "Loading " + what + "…")); return; }
      if (!users.length) { menu.appendChild(el("span", "pmsg", "No " + what + " found.")); return; }
      var chosen = names();
      users.forEach(function (u) {
        var on = chosen.some(function (n) { return userOf(n) === u; });
        var b = el("button", "popt" + (on ? " on" : "")), t = el("span", "", u.name);
        b.type = "button"; b.setAttribute("role", "option"); b.setAttribute("aria-selected", on);
        b.appendChild(el("span", "ck", "✓"));
        if (u.sub) t.appendChild(el("small", "", u.sub));
        if (u.note && input.name.indexOf("cleanup.") !== 0 && !(u.arrivals_only && input.name !== "seerr.episode_emails")) t.appendChild(el("small", "warn", u.note));
        b.appendChild(t);
        b.addEventListener("click", function (e) {
          e.stopPropagation();
          set(on ? chosen.filter(function (n) { return userOf(n) !== u; }) : one ? [u.value] : chosen.concat([u.value]));
          if (one) open(false);
        });
        menu.appendChild(b);
      });
    }
    // opens where there's more room: below, or above when the space below
    // (down to the tab bar, if one shows) is too short for it
    function place() {
      if (menu.hidden) return;
      var r = box.getBoundingClientRect(), bottom = window.innerHeight, gap = 12;
      var tb = document.querySelector(".tabbar");
      if (tb && getComputedStyle(tb).display !== "none") bottom = Math.min(bottom, tb.getBoundingClientRect().top);
      var below = bottom - r.bottom - gap, above = r.top - gap;
      menu.style.maxHeight = "";
      var want = Math.min(menu.scrollHeight, 320);
      var up = below < want && above > below;
      menu.classList.toggle("up", up);
      menu.style.maxHeight = Math.max(120, Math.min(320, up ? above : below)) + "px";
    }
    function open(v) { menu.hidden = !v; box.classList.toggle("open", v); add.setAttribute("aria-expanded", v); if (v) { fill(); place(); } }
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, { passive: true });
    box.addEventListener("click", function (e) { if (!menu.contains(e.target) && e.target !== input) open(menu.hidden); });
    document.addEventListener("click", function (e) { if (!box.contains(e.target)) open(false); });
    document.addEventListener("keydown", function (e) { if (e.key === "Escape") open(false); });
    input.addEventListener("input", render);
    render();
    // nothing remembered yet: hold the chips back a moment rather than show
    // the stored names and then swap them
    function reveal() { chips.style.visibility = ""; }
    if (!users) { chips.style.visibility = "hidden"; setTimeout(reveal, 3000); }
    load(box.dataset.pick)
      .then(function (d) { users = d; render(); reveal(); })
      .catch(function (err) { failed = err.message; input.hidden = false; render(); reveal(); });
  });
})();
</script>
` + tabbarHTML("/settings") + `</body>
</html>`))
