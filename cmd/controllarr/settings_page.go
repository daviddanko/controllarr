package main

import (
	"html/template"
	"net/http"
	"strconv"
)

// ── /settings page ────────────────────────────────────────────────────────────
//
// One form, a card per part, each in the colour that part has on the Logs
// page (Cleanup coral, Plex yellow, qBittorrent teal, Prowlarr orange). No
// accent of its own. A value that differs from its env var says so, with a
// button that puts the env value back in the box.

type stField struct {
	Key, Label, Help, Kind, Unit string
	Value, Default, Err          string
	Changed, On                  bool
}

type stPart struct {
	ID, Name, Blurb string
	Fields          []stField
}

type stPage struct {
	Parts   []stPart
	Saved   bool
	Err     string
	Changed int
}

var settingsParts = []struct{ ID, Name, Blurb string }{
	{"cleanup", "Cleanup", "The rules that fill the collections, and how often they run."},
	{"plex", "Plex", "Bedtime stream stops and transcode alerts."},
	{"qbit", "qBittorrent", "How long finished torrents seed before they're removed."},
	{"prowlarr", "Prowlarr", "Which indexers stay on between searches."},
	{"general", "General", ""},
}

func handleSettings(w http.ResponseWriter, r *http.Request) {
	var errs map[string]string
	values := map[string]string{}
	pg := stPage{Saved: r.URL.Query().Get("saved") != ""}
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
			if s.Part != p.ID || !settingShown(c, s.Part) {
				continue
			}
			f := stField{Key: s.Key, Label: s.Label, Help: s.Help, Kind: s.Kind, Unit: s.Unit,
				Value: s.get(c), Default: settingsDefaults[s.Key], Err: errs[s.Key]}
			if v, ok := values[s.Key]; ok {
				f.Value = v
			}
			f.Changed = f.Value != f.Default
			f.On = f.Value == "true"
			part.Fields = append(part.Fields, f)
		}
		if len(part.Fields) > 0 {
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
<style>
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
.p-prowlarr { --c: #ff9e3d; }
.p-general  { --c: #6ea8ff; }
* { box-sizing: border-box; }
body {
  margin: 0; padding: 0 1.25rem calc(4rem + env(safe-area-inset-bottom));
  background: var(--bg); color: var(--text);
  font: 15px/1.5 ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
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
.bar { display: flex; align-items: center; max-width: calc(820px + 2.5rem); margin: 0 auto; padding: 0 1.25rem; }
.titles { display: flex; flex-direction: column; gap: .12rem; position: relative; }
h1 { margin: 0; font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em; }
h1 a { text-decoration: none; }
.subs { display: flex; gap: .8rem; }
.sub { font-size: .72rem; font-weight: 600; letter-spacing: .02em; color: var(--text-faint); text-decoration: none; transition: color .12s ease; }
.sub:hover { color: var(--text); }

main { max-width: 820px; margin: 0 auto; }
.jump { display: flex; flex-wrap: wrap; gap: .4rem; margin: 0 0 1.2rem; }
.jump a { display: flex; align-items: center; gap: .45rem; padding: .25rem .7rem; border-radius: 99px; border: 1px solid var(--line-soft); font-size: .8rem; color: var(--text-dim); text-decoration: none; }
.jump a:hover { color: var(--text); border-color: color-mix(in srgb, var(--c) 50%, transparent); }
.rjump { display: flex; flex-direction: column; gap: 2px; }
.rjump a { display: flex; align-items: center; gap: .65rem; padding: .42rem .65rem; border-radius: 8px; color: var(--text-dim); font-size: .87rem; text-decoration: none; }
.rjump a:hover { background: rgba(255, 255, 255, .04); color: var(--text); }
.rjump i { width: .5rem; height: .5rem; border-radius: 50%; background: var(--c); flex: none; margin: 0 .35rem; }
@media (min-width: 901px) { .jump { display: none; } }
.jump i, .part h2 i { width: .5rem; height: .5rem; border-radius: 50%; background: var(--c); flex: none; }

.part { background: var(--surface); border: 1px solid var(--line-soft); border-radius: 14px; margin-bottom: 1.1rem; overflow: hidden; scroll-margin-top: 1rem; }
.part > header { padding: 1rem 1.2rem .8rem; border-bottom: 1px solid var(--line-soft); box-shadow: inset 0 2px 0 var(--c); }
.part h2 { display: flex; align-items: center; gap: .55rem; margin: 0; font-size: 1.05rem; font-weight: 650; color: var(--c); }
.part header p { margin: .15rem 0 0; font-size: .82rem; color: var(--text-faint); }
.field { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 18rem); gap: .4rem 1.5rem; align-items: center; padding: .8rem 1.2rem; border-top: 1px solid var(--line-soft); }
.part > header + .field { border-top: 0; }
.field label { font-size: .9rem; font-weight: 600; color: var(--text); }
.field .help { display: block; font-size: .78rem; color: var(--text-faint); font-weight: 400; margin-top: .05rem; }
.box { display: flex; align-items: center; gap: .55rem; }
/* every field is one box the full width of the column; a unit sits inside it on the right */
.fx {
  flex: 1; min-width: 0; display: flex; align-items: center; gap: .5rem; background: var(--bg); border: 1px solid var(--surface-2); border-radius: 9px;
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
  margin-top: 1.4rem; padding: .7rem .8rem .7rem 1.1rem; border-radius: 12px;
  background: rgba(28, 31, 39, .85); border: 1px solid var(--line-soft);
  backdrop-filter: blur(14px); -webkit-backdrop-filter: blur(14px);
}
.save .st { margin-right: auto; font-size: .84rem; color: var(--text-faint); }
.save .st.ok { color: var(--ok); }
.save .st.bad { color: var(--err); }
.save button {
  background: var(--text); color: var(--bg); border: 0; border-radius: 9px; padding: .45rem 1.1rem; font-weight: 650; font-size: .88rem; cursor: pointer;
}
.save button:disabled { background: var(--surface-2); color: var(--text-faint); cursor: default; }
.note { font-size: .78rem; color: var(--text-faint); margin: 1rem .2rem 0; line-height: 1.5; }
code { font-size: .74rem; color: var(--text-dim); }

@media (max-width: 900px) {
  html { font-size: 17px; }
  body { font-size: 16px; }
  .sub + .sub { display: none; }
}
@media (max-width: 640px) {
  .field { grid-template-columns: minmax(0, 1fr); }
  .msg { justify-content: flex-start; }
  .save { bottom: calc(5rem + env(safe-area-inset-bottom)); }
}
` + tabbarCSS + `</style>
</head>
<body>
<aside class="side rail navonly">` + railHead("/settings") + `<nav class="rjump">{{range .Parts}}<a class="p-{{.ID}}" href="#{{.ID}}"><i></i>{{.Name}}</a>{{end}}</nav></aside>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/settings">Settings</a></h1>
<div class="subs"><a class="sub" href="/calendar">Calendar</a><a class="sub" href="/history">History</a><a class="sub" href="/cleanup">Cleanup</a><a class="sub" href="/logs">Logs</a></div>
</div>
</div></div>

<main>
<nav class="jump">{{range .Parts}}<a class="p-{{.ID}}" href="#{{.ID}}"><i></i>{{.Name}}</a>{{end}}</nav>
<form method="post" action="/settings" id="f">
{{range .Parts}}<section class="part p-{{.ID}}" id="{{.ID}}">
<header><h2><i></i>{{.Name}}</h2>{{if .Blurb}}<p>{{.Blurb}}</p>{{end}}</header>
{{range .Fields}}<div class="field {{if .Err}}bad{{end}}">
  <label for="{{.Key}}">{{.Label}}{{if .Help}}<span class="help">{{.Help}}</span>{{end}}</label>
  <div class="box">
  {{if eq .Kind "bool"}}<input type="hidden" name="{{.Key}}" value="false"><span class="sw"><input type="checkbox" id="{{.Key}}" name="{{.Key}}" value="true" {{if .On}}checked{{end}} data-default="{{.Default}}"><span></span></span>
  {{else}}<span class="fx"><input type="text" id="{{.Key}}" name="{{.Key}}" value="{{.Value}}" data-default="{{.Default}}" {{if eq .Kind "number"}}inputmode="decimal"{{end}} autocomplete="off" spellcheck="false">{{if .Unit}}<label class="unit" for="{{.Key}}">{{.Unit}}</label>{{end}}</span>{{end}}
  </div>
  {{if .Err}}<div class="msg err">{{.Err}}</div>{{end}}
  <div class="msg def" {{if not .Changed}}hidden{{end}}>Env default: {{if eq .Kind "bool"}}{{if eq .Default "true"}}on{{else}}off{{end}}{{else if .Default}}{{.Default}}{{else}}empty{{end}} <button type="button" data-reset="{{.Key}}">Use it</button></div>
</div>
{{end}}</section>
{{end}}
<div class="save">
  <span class="st {{if .Saved}}ok{{end}}{{if .Err}} bad{{end}}" id="st">{{if .Err}}{{.Err}}{{else if .Saved}}{{if .Changed}}Saved{{else}}Nothing changed{{end}}{{else}}Changes count at once, no restart.{{end}}</span>
  <button id="sv">Save</button>
</div>
</form>
<p class="note">Values here win over the env vars and are kept in <code>settings.json</code> next to the log. Put a value back to its env default and the env var counts again. URLs, API keys and which parts are on stay in the env.</p>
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
      var d = el.closest(".field").querySelector(".msg.def");
      if (d) d.hidden = val(el) === el.dataset.default;
    });
    sv.disabled = dirty === 0 && !f.querySelector(".field.bad");
    if (dirty) { st.className = "st"; st.textContent = dirty === 1 ? "1 unsaved change" : dirty + " unsaved changes"; }
  }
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
})();
</script>
` + tabbarHTML("/settings") + `</body>
</html>`))
