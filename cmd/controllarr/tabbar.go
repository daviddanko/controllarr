package main

import "strings"

// ── Phone tab bar (and the header height all pages share) ─────────────────────
//
// Calendar, History, Cleanup, Logs and Settings share one bottom bar on phones (≤760px); on wider
// screens each page header links to the other two instead. tabbarCSS goes at
// the end of each page's <style> (so it wins), tabbarHTML(page) before </body>.

const tabbarCSS = `
/* No white flash between pages: dark from the first paint, and a short
   cross-fade (Safari 18.2+, Chrome) with the tab bar held in place. */
html { background: #14161c; color-scheme: dark; }
@view-transition { navigation: auto; }
::view-transition-old(root), ::view-transition-new(root) { animation-duration: .15s; }
.tabbar { view-transition-name: tabbar; }
/* Same header height on every page, whatever sits in it. */
.topbar .bar { min-height: 2.85rem; }
.tabbar { display: none; }
@media (max-width: 760px) {
  .topbar { padding-top: calc(.7rem + env(safe-area-inset-top)); padding-bottom: .7rem; }
  .topbar .bar { min-height: 2.6rem; flex-wrap: nowrap; }
  .topbar .bar form { flex: 1; min-width: 0; justify-content: flex-end; }
  .topbar .bar input[type=search] { min-width: 0; flex: 1; }
  body { padding-bottom: calc(5.75rem + env(safe-area-inset-bottom)); }
  .subs, .swap { display: none !important; }
  .tabbar {
    display: flex; position: fixed; left: 0; right: 0; bottom: 0; z-index: 50;
    padding: .35rem .5rem calc(.35rem + env(safe-area-inset-bottom));
    background: rgba(20, 22, 28, .82);
    backdrop-filter: blur(18px) saturate(140%);
    -webkit-backdrop-filter: blur(18px) saturate(140%);
    border-top: 1px solid #262a35;
  }
  .tabbar a {
    flex: 1; display: flex; flex-direction: column; align-items: center; gap: .15rem;
    padding: .3rem 0; text-decoration: none; color: #6b7280;
    font-size: .68rem; font-weight: 600; letter-spacing: .02em;
    -webkit-tap-highlight-color: transparent;
  }
  .tabbar a svg { width: 1.35rem; height: 1.35rem; }
  .tabbar a.on { color: #1ea7e0; }
}
`

var tabbarPages = []struct{ path, label, icon string }{
	{"/calendar", "Calendar", `<rect x="3.5" y="5" width="17" height="15.5" rx="2.5"/><path d="M3.5 10h17M8 3v4M16 3v4"/>`},
	{"/history", "History", `<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5V12l3 2"/>`},
	{"/cleanup", "Cleanup", `<path d="M4.5 7h15M9.5 7V4.5h5V7M6.5 7l1 12.5h9l1-12.5M10.5 11v5M13.5 11v5"/>`},
	{"/logs", "Logs", `<path d="M5 6.5h14M5 12h14M5 17.5h9"/>`},
	{"/settings", "Settings", `<path d="M4 7h9M17 7h3M4 17h3M11 17h9"/><circle cx="15" cy="7" r="2"/><circle cx="9" cy="17" r="2"/>`},
}

func tabbarHTML(active string) string {
	var b strings.Builder
	b.WriteString(`<nav class="tabbar">`)
	for _, p := range tabbarPages {
		cls := ""
		if p.path == active {
			cls = ` class="on" aria-current="page"`
		}
		b.WriteString(`<a href="` + p.path + `"` + cls + `><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">` + p.icon + `</svg>` + p.label + `</a>`)
	}
	b.WriteString(`</nav>`)
	// Fetch the other two pages in the background so a tap shows them at once
	// (Chrome; other browsers ignore it).
	b.WriteString(`<script type="speculationrules">{"prefetch":[{"source":"list","urls":["/calendar","/history","/cleanup","/logs","/settings"]}]}</script>`)
	return b.String()
}
