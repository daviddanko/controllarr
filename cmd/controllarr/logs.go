package main

import (
	"html/template"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// ── /logs — browser view of controllarr.log ───────────────────────────────────
//
// The on-disk log is plain text (ANSI stripped by plainWriter), so colour is
// reconstructed here from the same subsystem tokens the log* helpers use.

const logsDefaultTail = 2000

type logLine struct {
	TS  string // "2026/08/27 17:35:44"
	Msg string
	Lvl string // css class: start | sep | err | cleanup | prowlarr | plex | qbit | arr | calendar | ntfy | info
	Ver string // start lines: the version that started, if it said
}

// classifyLogLine mirrors the colour each log* helper applies in logging.go.
func classifyLogLine(msg string) string {
	switch {
	case strings.Trim(msg, "─ ") == "":
		return "sep"
	case strings.HasPrefix(strings.ToLower(msg), "starting controllarr"):
		return "start"
	case strings.Contains(msg, "ERROR"), strings.Contains(msg, "WARNING"),
		strings.Contains(msg, "FAILED"), strings.Contains(msg, "failed"),
		strings.Contains(msg, "gave up"):
		return "err"
	case strings.HasPrefix(msg, "ntfy:"):
		return "ntfy"
	case strings.HasPrefix(msg, "Calendar:"), strings.HasPrefix(msg, "calendar:"): // lowercase before 2.0
		return "calendar"
	case strings.HasPrefix(msg, "Cleanup:"):
		return "cleanup"
	case strings.Contains(msg, "Prowlarr"):
		return "prowlarr"
	case strings.Contains(msg, "Plex"):
		return "plex"
	case strings.Contains(msg, "qBit"):
		return "qbit"
	case strings.Contains(msg, "Radarr"), strings.Contains(msg, "Sonarr"):
		return "arr"
	default:
		return "info"
	}
}

func parseLogLine(raw string) logLine {
	// log.Ldate|log.Ltime prefix is "2006/01/02 15:04:05 " (20 chars incl. space).
	if len(raw) >= 20 && raw[4] == '/' && raw[7] == '/' && raw[10] == ' ' && raw[13] == ':' {
		msg := raw[20:]
		l := logLine{TS: raw[:19], Msg: msg, Lvl: classifyLogLine(msg)}
		if l.Lvl == "start" {
			l.Ver = strings.Trim(msg[len("Starting Controllarr"):], ". ")
		}
		return l
	}
	return logLine{Msg: raw, Lvl: classifyLogLine(raw)}
}

func handleLogs(w http.ResponseWriter, r *http.Request) {
	if logFilePath == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		logsTmpl.Execute(w, logsView{Unavailable: true})
		return
	}

	data, err := os.ReadFile(logFilePath)
	if err != nil {
		logError("Logs: ERROR reading %s — %v", logFilePath, err)
		http.Error(w, "could not read log file", http.StatusInternalServerError)
		return
	}

	rawLines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	qLower := strings.ToLower(q)
	if qLower != "" {
		filtered := rawLines[:0:0]
		for _, l := range rawLines {
			if strings.Contains(strings.ToLower(l), qLower) {
				filtered = append(filtered, l)
			}
		}
		rawLines = filtered
	}

	tail := logsDefaultTail
	if v, err := strconv.Atoi(r.URL.Query().Get("n")); err == nil && v > 0 {
		tail = v
	}
	truncated := false
	if len(rawLines) > tail {
		rawLines = rawLines[len(rawLines)-tail:]
		truncated = true
	}

	lines := make([]logLine, 0, len(rawLines))
	for _, l := range rawLines {
		if l == "" {
			continue
		}
		ll := parseLogLine(l)
		if ll.Lvl == "sep" {
			continue // the start bar marks each restart
		}
		lines = append(lines, ll)
	}

	// Newest first.
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := logsTmpl.Execute(w, logsView{
		Lines:     lines,
		Query:     q,
		Count:     len(lines),
		Truncated: truncated,
		Tail:      tail,
	}); err != nil {
		logError("Logs: ERROR rendering page — %v", err)
	}
}

type logsView struct {
	Lines       []logLine
	Query       string
	Count       int
	Truncated   bool
	Tail        int
	Unavailable bool
}

var logsTmpl = template.Must(template.New("logs").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#14161c">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="black">
<meta name="apple-mobile-web-app-title" content="Logs">
<link rel="manifest" href="/manifest.webmanifest">
<title>Logs</title>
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
  --err:       #ff6b6b;
  --prowlarr:  #ff7eb6;
  --cleanup:   #ff8a5b;
  --plex:      #ffd166;
  --qbit:      #2ab7a9;
  --arr:       #35d0e0;
  --calendar:  #b98aff;
  --ntfy:      #43d492;
  --info:      #6ea8ff;
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 0 1.25rem calc(4rem + env(safe-area-inset-bottom));
  background: var(--bg); color: var(--text);
  font: 15px/1.55 "Inter", ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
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
  display: flex; align-items: center; gap: .85rem; flex-wrap: wrap;
  max-width: calc(1200px + 2.5rem); margin: 0 auto; padding: 0 1.25rem;
}
.titles { display: flex; flex-direction: column; gap: .12rem; margin-right: auto; position: relative; }
.subs { display: flex; gap: .8rem; }
/* Phone only: the whole title block steps to the next page, rotating
   Calendar → History → Logs (desktop shows both other pages as links). */
.swap { display: none; }
h1 { margin: 0; font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em; }
h1 a { color: inherit; text-decoration: none; }
h1 a:hover { color: var(--text-dim); }
.sub {
  font-size: .72rem; font-weight: 600; letter-spacing: .02em;
  color: var(--text-faint); text-decoration: none; width: max-content;
  transition: color .12s ease;
}
.sub:hover { color: var(--arr); }
.bar a.link { color: var(--text-dim); text-decoration: none; font-size: .85rem; }
.bar a.link:hover { color: var(--arr); }
form { display: flex; gap: .4rem; }
input[type=search] {
  background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px;
  color: var(--text); padding: .35rem .6rem; font-size: .85rem; min-width: 12rem;
}
input[type=search]:focus { outline: none; border-color: var(--arr); }

.meta { color: var(--text-faint); font-size: .8rem; margin: .8rem 0 0; text-align: right; }
.log {
  background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px;
  padding: .9rem 1rem; overflow-x: auto;
  font: 12.5px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, "Liberation Mono", monospace;
}
.ln { white-space: pre-wrap; word-break: break-word; }
.ln .ts { color: var(--text-faint); margin-right: .7rem; }
.ln.err      { color: var(--err); }
.ln.prowlarr { color: var(--prowlarr); }
.ln.cleanup  { color: var(--cleanup); }
.ln.plex     { color: var(--plex); }
.ln.qbit     { color: var(--qbit); }
.ln.arr      { color: var(--arr); }
.ln.calendar { color: var(--calendar); }
.ln.ntfy     { color: var(--ntfy); }
.ln.info     { color: var(--info); }
/* each restart: a solid bar like the parts on /settings, in the Logs green
   from the sidebar; newest first, so it sits under everything that run logged */
.ln.start {
  display: flex; flex-wrap: wrap; align-items: baseline; justify-content: space-between; gap: .1rem 1rem;
  margin: .7rem 0; padding: .5rem .8rem; border-radius: 10px; background: #6ed8a3; color: #14161c;
  font: 650 .88rem/1.35 "Inter", ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
}
.ln.start:first-child { margin-top: 0; }
.ln.start:last-child { margin-bottom: 0; }
.ln.start span { font-weight: 500; font-size: .8rem; color: rgba(20, 22, 28, .72); font-variant-numeric: tabular-nums; }
.empty {
  color: var(--text-faint); padding: 3rem 1rem; text-align: center;
  border: 1px dashed var(--line-soft); border-radius: 10px; font-size: .9rem;
}
@media (max-width: 760px) {
  .sub + .sub { display: none; }
  .swap { display: block; position: absolute; inset: -.4rem -.6rem; -webkit-tap-highlight-color: transparent; }
  html { font-size: 17px; }
  body { font-size: 16px; }
  .log, pre { font-size: 13px; }
  /* timestamp on its own small line, so the message gets the full width */
  .log { padding: .8rem .85rem; line-height: 1.45; }
  .ln:not(.start) + .ln:not(.start) { margin-top: .6rem; }
  .ln .ts { display: block; margin: 0 0 .05rem; font-size: 11px; }
}
` + tabbarCSS + `</style>
</head>
<body>
<aside class="side rail navonly">` + railHead("/logs") + `</aside>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/logs">Logs</a></h1>
<div class="subs"><a class="sub" href="/calendar">Calendar</a><a class="sub" href="/history">History</a><a class="sub" href="/cleanup">Cleanup</a><a class="sub" href="/settings">Settings</a></div>
<a class="swap" href="/calendar" aria-hidden="true" tabindex="-1"></a>
</div>
<form method="get" action="/logs">
<input type="search" name="q" value="{{.Query}}" placeholder="Search logs" autocomplete="off">
</form>
</div></div>
<main id="main">
{{if .Unavailable}}
<div class="empty">File logging is disabled — no log directory is mounted.</div>
{{else if not .Lines}}
<div class="empty">No log lines{{if .Query}} matching “{{.Query}}”{{end}}.</div>
{{else}}
<div class="log" id="log">
{{range .Lines}}{{if eq .Lvl "start"}}<div class="ln start">Controllarr started{{if .Ver}} · {{.Ver}}{{end}}<span>{{.TS}}</span></div>{{else}}<div class="ln {{.Lvl}}">{{if .TS}}<span class="ts">{{.TS}}</span>{{end}}{{.Msg}}</div>{{end}}
{{end}}</div>
<div class="meta">
  {{.Count}} line{{if ne .Count 1}}s{{end}}{{if .Query}} matching “{{.Query}}”{{end}}
  {{if .Truncated}}· showing last {{.Tail}} (<a class="link" href="/logs?n=100000{{if .Query}}&amp;q={{.Query}}{{end}}">show more</a>){{end}}
  · auto-refreshes every 20s
</div>
{{end}}
</main>
<script>
// Refresh the lines in place every 20s, and search as you type (no button):
// the same fetch, with the box's text in the address.
(function () {
  var main = document.getElementById("main"), box = document.querySelector("input[name=q]");
  var seq = 0;
  async function load(url) {
    var my = ++seq;
    try {
      var res = await fetch(url, { headers: { "X-Requested-With": "fetch" } });
      if (!res.ok || my !== seq) return;
      var next = new DOMParser().parseFromString(await res.text(), "text/html").getElementById("main");
      if (next && my === seq) main.innerHTML = next.innerHTML;
    } catch (e) { /* keep trying */ }
  }
  setInterval(function () { load(location.href); }, 20000);
  var t;
  box.addEventListener("input", function () {
    clearTimeout(t);
    t = setTimeout(function () {
      var q = box.value.trim(), url = "/logs" + (q ? "?q=" + encodeURIComponent(q) : "");
      history.replaceState(null, "", url);
      load(url);
    }, 250);
  });
})();
</script>
` + tabbarHTML("/logs") + `</body>
</html>`))
