package main

import (
	"bytes"
	"net/http"
	"strconv"
	"strings"
)

// ── Light mode ────────────────────────────────────────────────────────────────
//
// lightCleanupCSS is Cleanup's accent, a shade darker; History's accent is
// var(--plex), which lightCSS sets.
const lightCleanupCSS = `:root { --accent: #e2602a; --tint: rgba(226, 96, 42, .1); --tint-line: rgba(226, 96, 42, .45); }`

// Every page is written dark. With light_mode on (General on /settings),
// themed adds lightCSS at the end of each page's <head>, after the page's own
// styles, so its colours win; the page's own CSS stays untouched. It sets the
// pages' colour variables to light ones (text accents a shade darker so they
// read on white) and covers the few colours a page writes out itself. Only
// HTML pages are touched; posters, JSON and the rest pass straight through.

const (
	darkBackground  = "#14161c"
	lightBackground = "#f3f4f7"
)

// themeBackground is the page background, for the app manifest.
func themeBackground() string {
	if conf().LightMode {
		return lightBackground
	}
	return darkBackground
}

func themed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !conf().LightMode {
			next.ServeHTTP(w, r)
			return
		}
		tw := &themeWriter{ResponseWriter: w, status: http.StatusOK, css: lightCSS}
		if strings.HasPrefix(r.URL.Path, "/cleanup") {
			tw.css += lightCleanupCSS
		}
		next.ServeHTTP(tw, r)
		tw.finish()
	})
}

// themeWriter holds back an HTML response so lightCSS can go into its head;
// anything else is passed on as it comes.
type themeWriter struct {
	http.ResponseWriter
	status  int
	css     string
	decided bool
	html    bool
	buf     bytes.Buffer
}

func (t *themeWriter) decide() {
	if t.decided {
		return
	}
	t.decided = true
	t.html = strings.HasPrefix(t.Header().Get("Content-Type"), "text/html")
	if !t.html {
		t.ResponseWriter.WriteHeader(t.status)
	}
}

func (t *themeWriter) WriteHeader(code int) {
	if t.decided {
		return
	}
	t.status = code
	t.decide()
}

func (t *themeWriter) Write(p []byte) (int, error) {
	if !t.decided {
		if t.Header().Get("Content-Type") == "" {
			t.Header().Set("Content-Type", http.DetectContentType(p))
		}
		t.decide()
	}
	if t.html {
		return t.buf.Write(p)
	}
	return t.ResponseWriter.Write(p)
}

func (t *themeWriter) finish() {
	if !t.decided {
		t.decide()
	}
	if !t.html {
		return
	}
	body := t.buf.Bytes()
	if i := bytes.Index(body, []byte("</head>")); i >= 0 {
		var b bytes.Buffer
		b.Grow(len(body) + len(t.css) + 32)
		head := string(body[:i])
		head = strings.Replace(head, `name="theme-color" content="`+darkBackground+`"`, `name="theme-color" content="`+lightBackground+`"`, 1)
		head = strings.Replace(head, `name="apple-mobile-web-app-status-bar-style" content="black"`, `name="apple-mobile-web-app-status-bar-style" content="default"`, 1)
		b.WriteString(head)
		b.WriteString("<style>")
		b.WriteString(t.css)
		b.WriteString("</style>")
		b.Write(body[i:])
		body = b.Bytes()
	}
	t.Header().Del("Content-Length")
	t.Header().Set("Content-Length", strconv.Itoa(len(body)))
	t.ResponseWriter.WriteHeader(t.status)
	t.ResponseWriter.Write(body)
}

const lightCSS = `
/* ── light mode (theme.go) ── */
:root {
  color-scheme: light;
  --bg:        #f3f4f7;
  --bg-2:      #eceef2;
  --surface:   #ffffff;
  --surface-2: #e9ecf1;
  --line:      #d3d7df;
  --line-soft: #e1e4ea;
  --text:      #1a1d24;
  --text-dim:  #4a5160;
  --text-faint:#7b8391;
  --err:       #d43c3c;
  --ok:        #14935c;
  --shadow:    0 1px 2px rgba(20,22,28,.06), 0 8px 24px -14px rgba(20,22,28,.28);
  /* calendar */
  --tv:        #0a93a6;
  --movie:     #c27f05;
  --done:      #14935c;
  --today:     #0a84bf;
  --today-rgb: 10, 132, 191;
  --ep-mid:    #3a6fd0;
  --ep-pre:    #17975b;
  --ep-fin:    #cc4646;
  /* history (its accent follows --plex) and logs */
  --plex:      #b98200;
  --arr:       #0a8799;
  --s1: #f2b632; --s2: #c97b12; --s3: #f3d98f; --s4: #8a5a0c;
  --prowlarr:  #d23f86;
  --cleanup:   #de5f2a;
  --qbit:      #11877b;
  --calendar:  #7a4bd6;
  --ntfy:      #138f57;
  --info:      #3a6fd0;
}
html { background: var(--bg); color-scheme: light; }
.topbar { background: rgba(243, 244, 247, .78); }

/* popovers and tooltips */
.pop, .tip:hover::after, .tip:focus::after {
  background: #ffffff; border-color: var(--line); box-shadow: 0 16px 40px rgba(20, 22, 28, .16);
}
.facts, .checks .verdict { border-color: var(--line-soft); }
.alert { background: rgba(212, 60, 60, .07); border-color: rgba(212, 60, 60, .35); color: #b42f2f; }
.alert.note { color: var(--text); }
.warn { color: #8a5a00; background: linear-gradient(180deg, rgba(194,127,5,.12), rgba(194,127,5,.06)); border-color: rgba(194,127,5,.3); }

/* calendar */
.pw { box-shadow: 0 2px 10px rgba(20, 22, 28, .18), inset 0 0 0 1px rgba(20, 22, 28, .06); }
a.item:hover .cap-t { color: #000; }

/* cleanup: posters keep their dark shade, so what sits on it stays light */
.shade { --text: #e8eaef; }
.ibtn { background: rgba(20, 22, 28, .05); }
.fan img { box-shadow: 0 8px 22px rgba(20, 22, 28, .22); }
.fan .more { background: rgba(255, 255, 255, .92); }

/* history */
.nprog .track { --notch: #fffcf4; }
.stop.nstop { background: rgba(20, 22, 28, .06); }
.stop.nstop:hover, .stop.nstop:focus-visible { background: rgba(212, 60, 60, .12); color: #c43a3a; }
.track .seg.rest.on { background: rgba(20, 22, 28, .14); }
.pop .rest i { box-shadow: inset 0 0 0 1px rgba(20, 22, 28, .35); }
.pst { background: rgba(185, 130, 0, .13); }

/* settings: a part's colour as text is a shade darker, so Plex yellow reads */
.save { background: rgba(255, 255, 255, .9); }
.msg button { color: color-mix(in srgb, var(--c) 70%, #000); }

/* sidebar and phone tab bar */
aside.rail { background: #fbfbfc; border-right-color: var(--line-soft); }
.rail .brand { border-bottom-color: var(--line-soft); color: var(--text); }
.rail .rhead:not(:last-child) { border-bottom-color: var(--line-soft); }
.rail .rnav a { color: var(--text-dim); }
.rail .rnav a:hover { background: rgba(20, 22, 28, .05); color: var(--text); }
.rail .rnav a.on, .rail .rnav a.on svg { color: #14161c; }
.tabbar { background: rgba(251, 251, 252, .86); border-top-color: var(--line-soft); }
.tabbar a { color: var(--text-faint); }
.tabbar a.on { color: color-mix(in srgb, var(--c) 72%, #000); }
`
