package main

import (
	"html/template"
	"net/http"
	"strconv"
)

// ── /settings page ────────────────────────────────────────────────────────────
//
// One form, a card per part, each in the colour that part has on the Logs
// page (Cleanup coral, Plex yellow, qBittorrent teal, Prowlarr rose). No
// accent of its own. A value that differs from its env var says so, with a
// button that puts the env value back in the box.

type stField struct {
	Key, Label, Help, Kind, Unit, Lead string
	Value, Default, Err                string
	EnvDefault                         string // Default as the env var spells it
	Changed, On                        bool
	Drift                              bool // the saved value isn't the env var's
}

// stRow is one line of a card: a single setting, or several that belong
// together (qBittorrent's tag, seed time and ratio).
type stRow struct {
	Label, Help string
	Multi       bool
	Fields      []stField
}

type stPart struct {
	ID, Name, Blurb string
	Rows            []stRow
}

// What a row of several settings is called on the page.
var settingsRows = map[string]struct{ Label, Help string }{
	"Untagged": {"Untagged torrents", "Removed after this long or at this ratio, whichever comes first."},
	"Long":     {"Long seeding", "Torrents with this tag. -1 means no limit."},
	"Short":    {"Short seeding", "Torrents with this tag. -1 means no limit."},
}

type stPage struct {
	Parts    []stPart
	Drift    []string // "KEY: value" lines for docker-compose's environment, so it matches the page
	Saved    bool
	Err      string
	Changed  int
	Overlays int    // Plex posters with days left on them: Purge posters shows
	Purged   string // what Purge posters did
}

var settingsParts = []struct{ ID, Name, Blurb string }{
	// in the sidebar's order: Plex (History), Cleanup, then the parts without a
	// page of their own, and General (Logs) last
	{"plex", "Plex", "Bedtime stream stops and transcode alerts."},
	{"cleanup", "Cleanup", "The rules that fill the collections, and how often they run."},
	{"qbit", "qBittorrent", "When finished torrents are removed. A tag gives a torrent other limits."},
	{"prowlarr", "Prowlarr", "Which indexers stay on between searches."},
	{"general", "General", ""},
}

// composeEnvLine writes one docker-compose environment entry, map style
// ("KEY: value"), quoting a value YAML could misread (times, lists, spaces).
func composeEnvLine(key, v string) string {
	plain := v != ""
	for _, r := range v {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' || r == '/') {
			plain = false
			break
		}
	}
	if plain {
		return key + ": " + v
	}
	return key + ": " + strconv.Quote(v)
}

func handleSettings(w http.ResponseWriter, r *http.Request) {
	var errs map[string]string
	values := map[string]string{}
	pg := stPage{Saved: r.URL.Query().Get("saved") != "", Purged: r.URL.Query().Get("purged")}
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
		part := stPart{ID: p.ID, Name: p.Name, Blurb: p.Blurb}
		for _, s := range settingsList {
			if s.Part != p.ID || !settingShown(c, s) {
				continue
			}
			f := stField{Key: s.Key, Label: s.Label, Help: s.Help, Kind: s.Kind, Unit: s.Unit, Lead: s.Lead,
				Value: s.get(c), Default: settingsDefaults[s.Key], Err: errs[s.Key]}
			f.EnvDefault = s.envValue(f.Default)
			if f.Value != f.Default {
				f.Drift = true
				pg.Drift = append(pg.Drift, composeEnvLine(s.Key, s.envValue(f.Value)))
			}
			if v, ok := values[s.Key]; ok {
				f.Value = v
			}
			f.Changed = f.Value != f.Default
			f.On = f.Value == "true"
			if n := len(part.Rows); s.Row != "" && n > 0 && part.Rows[n-1].Multi && part.Rows[n-1].Label == settingsRows[s.Row].Label {
				part.Rows[n-1].Fields = append(part.Rows[n-1].Fields, f)
			} else if s.Row != "" {
				part.Rows = append(part.Rows, stRow{Label: settingsRows[s.Row].Label, Help: settingsRows[s.Row].Help, Multi: true, Fields: []stField{f}})
			} else {
				part.Rows = append(part.Rows, stRow{Label: f.Label, Help: f.Help, Fields: []stField{f}})
			}
		}
		if len(part.Rows) > 0 {
			pg.Parts = append(pg.Parts, part)
		}
	}
	settingsMu.Unlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if len(errs) > 0 {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	if err := settingsTmpl.Execute(w, pg); err != nil {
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
<title>Settings</title>
<link rel="icon" type="image/png" sizes="256x256" href="/favicon.png">
` + fontPreload + `<style>` + fontCSS + `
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
.p-cleanup  { --c: #ff8a5b; }
.p-plex     { --c: #ffd166; }
.p-qbit     { --c: #2ab7a9; }
.p-prowlarr { --c: #ff7eb6; }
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
.part header p { margin: 0; font-size: .82rem; color: rgba(20, 22, 28, .72); font-weight: 500; text-align: right; }
@media (max-width: 640px) { .part header p { text-align: left; } }
.field { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 18rem); gap: .4rem 1.5rem; align-items: center; padding: .8rem 1.2rem; border-top: 1px solid var(--line-soft); }
.pbody > .field:first-child { border-top: 0; }
.field label { font-size: .9rem; font-weight: 600; color: var(--text); }
.field .help { display: block; font-size: .78rem; color: var(--text-faint); font-weight: 400; margin-top: .05rem; }
.box { display: flex; align-items: center; gap: .55rem; }
/* a switch sits at the right end of its column, where the text boxes end */
.box:has(> .sw) { justify-content: flex-end; }
/* several boxes on one line: tag · time · or · ratio */
.field.multi { grid-template-columns: minmax(0, 1fr) auto; }
/* days · or · ratio add up to the 18rem of a single box, so "Check torrents
   every" lines up with them: 2 × 7.85rem + 2 × .55rem gaps + 1.2rem "or" */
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
.fx input[type=text] {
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
/* settings whose saved value isn't the env's, and what to put in the env */
.drift { display: inline-block; margin-left: .5rem; padding: 0 .4rem; border-radius: 10px; vertical-align: .1em;
  font-size: .68rem; font-weight: 650; letter-spacing: .02em; line-height: 1.5;
  color: var(--err); background: rgba(255, 107, 107, .12); border: 1px solid rgba(255, 107, 107, .3); }
.driftbox { margin: 0 0 1.1rem; padding: .9rem 1.2rem 1rem; border-radius: 10px;
  background: rgba(255, 107, 107, .08); border: 1px solid rgba(255, 107, 107, .45); }
.driftbox header { display: flex; align-items: center; justify-content: space-between; gap: 1rem; }
.driftbox b { color: var(--err); font-weight: 650; }
.driftbox p { margin: .2rem 0 .6rem; font-size: .82rem; color: var(--text-faint); }
.driftbox pre { margin: 0; padding: .6rem .75rem; border-radius: 10px; background: var(--bg); border: 1px solid var(--surface-2);
  font-size: .8rem; color: var(--text); white-space: pre-wrap; word-break: break-all; }
.driftbox button { background: none; border: 1px solid rgba(255, 107, 107, .4); border-radius: 10px; color: var(--err);
  padding: .2rem .7rem; font-size: .78rem; cursor: pointer; }
.driftbox button:hover { background: rgba(255, 107, 107, .12); }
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
  .save { bottom: calc(5rem + env(safe-area-inset-bottom)); }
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
{{if .Drift}}<section class="driftbox">
<header><b>{{len .Drift}} setting{{if gt (len .Drift) 1}}s differ{{else}} differs{{end}} from the env</b><button type="button" id="cp">Copy</button></header>
<p>Put these under <code>environment:</code> in docker-compose so it matches what's used now:</p>
<pre id="dl">{{range .Drift}}{{.}}
{{end}}</pre>
</section>{{end}}
<form method="post" action="/settings" id="f">
{{range .Parts}}<section class="part p-{{.ID}}" id="{{.ID}}">
<header><h2><i></i>{{.Name}}</h2>{{if .Blurb}}<p>{{.Blurb}}</p>{{end}}</header>
<div class="pbody">
{{range .Rows}}{{$multi := .Multi}}<div class="field{{range .Fields}}{{if .Err}} bad{{end}}{{end}}{{if .Multi}} multi{{end}}">
  <label{{if not .Multi}} for="{{(index .Fields 0).Key}}"{{end}}>{{.Label}}{{range .Fields}}{{if .Drift}}<span class="drift" title="{{.Key}} in the env is {{if .EnvDefault}}{{.EnvDefault}}{{else}}empty{{end}}">≠ env</span>{{break}}{{end}}{{end}}{{if .Help}}<span class="help">{{.Help}}</span>{{end}}</label>
  <div class="box">
  {{range .Fields}}{{if .Lead}}<span class="lead">{{.Lead}}</span>{{end}}{{if eq .Kind "bool"}}<input type="hidden" name="{{.Key}}" value="false"><span class="sw"><input type="checkbox" id="{{.Key}}" name="{{.Key}}" value="true" {{if .On}}checked{{end}} data-default="{{.Default}}"><span></span></span>
  {{else}}<span class="fx{{if eq .Kind "text"}} tag{{end}}"><input type="text" id="{{.Key}}" name="{{.Key}}" value="{{.Value}}" data-default="{{.Default}}" {{if eq .Kind "number"}}inputmode="decimal"{{end}} autocomplete="off" spellcheck="false"{{if $multi}} aria-label="{{.Label}}"{{end}}>{{if .Unit}}<label class="unit" for="{{.Key}}">{{.Unit}}</label>{{else if $multi}}<label class="unit" for="{{.Key}}">tag</label>{{end}}</span>{{end}}{{end}}
  </div>
  {{range .Fields}}{{if .Err}}<div class="msg err">{{if $multi}}{{.Label}}: {{end}}{{.Err}}</div>{{end}}{{end}}
  {{range .Fields}}<div class="msg def" data-for="{{.Key}}" {{if not .Changed}}hidden{{end}}>Env default: {{if eq .Kind "bool"}}{{if eq .Default "true"}}on{{else}}off{{end}}{{else if .Default}}{{.Default}}{{if $multi}} {{if .Unit}}{{.Unit}}{{else}}tag{{end}}{{end}}{{else}}empty{{end}} <button type="button" data-reset="{{.Key}}">Use it</button></div>{{end}}
  {{range .Fields}}{{if eq .Key "CLEANUP_OVERLAYS"}}{{if $.Purged}}<div class="msg def">{{$.Purged}}</div>{{else if $.Overlays}}<div class="msg def">{{$.Overlays}} Plex poster{{if gt $.Overlays 1}}s show{{else}} shows{{end}} days left now. <button type="submit" form="purge">Purge posters</button></div>{{end}}{{end}}{{end}}
</div>
{{end}}</div></section>
{{end}}
<div class="save">
  <span class="st {{if .Saved}}ok{{end}}{{if .Err}} bad{{end}}" id="st">{{if .Err}}{{.Err}}{{else if .Saved}}{{if .Changed}}Saved{{else}}Nothing changed{{end}}{{else}}Changes count at once, no restart.{{end}}</span>
  <button id="sv">Save</button>
</div>
</form>
{{if .Overlays}}<form method="post" action="/cleanup/purge-posters" id="purge" onsubmit="return confirm({{printf "Put the original poster back on %d items in Plex, and turn Days-left posters off?" .Overlays}})"></form>{{end}}
<p class="note">The env vars are the starting values. Change one here and the page's value is used from then on (it's kept in <code>settings.json</code> next to the log) and marked <em>≠ env</em> until the env says the same; <em>Use it</em> goes back to the env value. URLs, API keys and which parts are on are set only in the env.</p>
</main>
<script>
(function () {
  var f = document.getElementById("f"), sv = document.getElementById("sv"), st = document.getElementById("st");
  function val(el) { return el.type === "checkbox" ? String(el.checked) : el.value.trim(); }
  var start = {};
  var els = f.querySelectorAll("[data-default]");
  els.forEach(function (el) { start[el.name] = val(el); });
  function update() {
    var dirty = 0;
    els.forEach(function (el) {
      if (val(el) !== start[el.name]) dirty++;
      var d = f.querySelector('.msg.def[data-for="' + el.name + '"]');
      if (d) d.hidden = val(el) === el.dataset.default;
    });
    sv.disabled = dirty === 0 && !f.querySelector(".field.bad");
    if (dirty) { st.className = "st"; st.textContent = dirty === 1 ? "1 unsaved change" : dirty + " unsaved changes"; }
    bar.classList.toggle("on", dirty > 0 || shown);
  }
  // after a save the bar stays up a moment to say how it went (an error stays)
  var bar = sv.parentNode, shown = !!st.className.match(/\b(ok|bad)\b/) || !!f.querySelector(".field.bad");
  if (shown && !st.classList.contains("bad") && !f.querySelector(".field.bad")) setTimeout(function () { shown = false; update(); }, 2500);
  f.addEventListener("input", update);
  f.addEventListener("change", update);
  f.querySelectorAll("[data-reset]").forEach(function (b) {
    b.addEventListener("click", function () {
      var el = document.getElementById(b.dataset.reset);
      if (el.type === "checkbox") el.checked = el.dataset.default === "true"; else el.value = el.dataset.default;
      update();
    });
  });
  update();
  var cp = document.getElementById("cp");
  if (cp) cp.addEventListener("click", function () {
    var text = document.getElementById("dl").textContent.trim();
    var done = function () { cp.textContent = "Copied"; setTimeout(function () { cp.textContent = "Copy"; }, 1500); };
    // the clipboard API only exists on https (or localhost); over plain http on
    // the LAN, copy through a hidden text box instead
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(done);
      return;
    }
    var ta = document.createElement("textarea");
    ta.value = text; ta.setAttribute("readonly", ""); ta.style.position = "fixed"; ta.style.opacity = "0";
    document.body.appendChild(ta); ta.select();
    try { if (document.execCommand("copy")) done(); } catch (e) {}
    document.body.removeChild(ta);
  });
})();
</script>
` + tabbarHTML("/settings") + `</body>
</html>`))
