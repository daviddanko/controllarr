package main

import (
	"encoding/base64"
	"encoding/json"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// ── Sidebar, phone tab bar, and the header height all pages share ─────────────
//
// Wider than 900px every page has the same sidebar on the left: the name, the
// six pages with their icons, and nothing else: a page's own filters or
// sections live on the page itself (History's and Cleanup's in a closed panel
// at the top). It is the page's
// <aside class="side rail">, opened with railHead(page). Narrower screens (≤900px) get
// one bottom tab bar instead.
// tabbarCSS goes at the end of each page's <style> (so it wins),
// tabbarHTML(page) before </body>.

const tabbarCSS = `
/* No white flash between pages: dark from the first paint, and a short
   cross-fade (Safari 18.2+, Chrome) with the tab bar held in place. */
html { background: #14161c; color-scheme: dark; }
/* Room for the scrollbar is kept on every page, scrolling or not, so a
   long page isn't narrower than a short one (a grid then fits fewer, wider
   posters) and nothing shifts sideways between pages. */
html { scrollbar-gutter: stable; }
@view-transition { navigation: auto; }
::view-transition-old(root), ::view-transition-new(root) { animation-duration: .15s; }
.tabbar { view-transition-name: tabbar; }
/* the sidebar and the header are on every page: they swap in place at once
   instead of fading out and in with the rest, so they don't flicker */
aside.rail { view-transition-name: rail; }
.topbar { view-transition-name: topbar; }
::view-transition-old(rail), ::view-transition-new(rail),
::view-transition-old(topbar), ::view-transition-new(topbar) { animation: none; }
::view-transition-old(rail), ::view-transition-old(topbar) { display: none; }
/* Same header height on every page, whatever sits in it. */
.topbar .bar { min-height: 2.85rem; }
.tabbar, .tabedge { display: none; }

/* Sidebar */
.rail .rhead { display: none; }
@media (min-width: 901px) {
  :root { --rail: 15rem; }
  body { padding-left: calc(var(--rail) + 1.25rem) !important; }
  .subs, .swap { display: none !important; }
  .layout { grid-template-columns: minmax(0, 1fr) !important; }
  aside.rail {
    position: fixed; top: 0; left: 0; bottom: 0; width: var(--rail); max-height: none; z-index: 60;
    box-sizing: border-box; padding: 0 1rem 1.5rem; overflow-y: auto; scrollbar-width: none;
    background: #111318; border-right: 1px solid #262a35;
  }
  aside.rail::-webkit-scrollbar { display: none; }
  .rail .rhead { display: block; }
  .rail .brand {
    display: flex; align-items: center; gap: .7rem; box-sizing: border-box; height: calc(4.85rem + 1px);
    margin: 0 -1rem .9rem; padding: 0 1.25rem; border-bottom: 1px solid #262a35;
    color: #e8eaef; text-decoration: none; font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em;
  }
  /* the bare dial, no tile: bigger than the favicon it replaces */
  .rail .brand .mark { flex: none; width: 2.3rem; height: 2.56rem; }
  /* Like dankoot: big rows, the current page a solid button in its colour. */
  .rail .rnav { display: flex; flex-direction: column; gap: .35rem; }
  .rail .rnav a {
    display: flex; align-items: center; gap: .8rem; padding: .68rem .8rem; border-radius: 10px;
    color: #b4bac6; text-decoration: none; font-size: 1.02rem; font-weight: 600; line-height: 1.2;
    transition: background .12s, color .12s;
  }
  .rail .rnav a svg { width: 1.4rem; height: 1.4rem; flex: none; color: inherit; stroke-width: 1.9; }
  .rail .rnav a:hover { background: rgba(255, 255, 255, .05); color: #e8eaef; }
  .rail .rnav a.on { background: var(--c); color: #14161c; }
  .rail .rnav a.on svg { color: #14161c; stroke-width: 2.2; }
  /* the build, faint, at the foot of the sidebar */
  .rail .rver {
    position: fixed; left: 0; bottom: 0; width: var(--rail); box-sizing: border-box; padding: .9rem 1.25rem;
    font-size: .68rem; letter-spacing: .02em; color: #4b5160; font-variant-numeric: tabular-nums; pointer-events: none;
  }
  /* The page's own sections start under a line. */
  .rail .rhead:not(:last-child) { margin: 0 -1rem 1.1rem; padding: 0 1rem 1rem; border-bottom: 1px solid #262a35; }
}
/* The title sits beside the sidebar on every page and the bar's buttons end at
   the right; content narrower than the window is centred under it. */
@media (min-width: 901px) { .topbar .bar { max-width: none; } }
/* The top bar stays while the page scrolls; not on a short window, where it
   would take too much of it. --bar is its height. */
@media (min-width: 901px) and (min-height: 700px) {
  :root { --bar: calc(4.85rem + 1px); }
  html { scroll-padding-top: var(--bar); }
  .topbar { position: sticky; top: 0; z-index: 50; background: rgba(20, 22, 28, .86); }
}
@media (max-width: 900px) {
  aside.rail.navonly { display: none; }
}
/* Phones: no cross-fade. It holds the old page while the new one loads and
   then animates, which made switching tabs feel slow; the dark background
   above still keeps it from flashing white. */
@media (max-width: 900px) {
  @view-transition { navigation: none; }
}
@media (max-width: 900px) {
  .topbar { padding-top: calc(.7rem + env(safe-area-inset-top)); padding-bottom: .7rem; }
  .topbar .bar { min-height: 2.6rem; flex-wrap: nowrap; }
  .topbar .bar form { flex: 1; min-width: 0; justify-content: flex-end; }
  .topbar .bar input[type=search] { min-width: 0; flex: 1; }
  .subs, .swap { display: none !important; }
}
/* Phones: a floating bar of liquid glass. Glass only on what floats (the bar
   and Settings' save bar), never on cards. px on purpose: the pages use
   different root font sizes, and the bar must not change size between them. */
@media (max-width: 900px) {
  :root { --tb-gap: max(14px, calc(env(safe-area-inset-bottom) - 12px)); --tb-h: 62px;
    --jig: .5s cubic-bezier(.4, 1.7, .5, 1); /* the one bounce everything here shares; slide() in tabbarJS matches it */ }
  body { padding-bottom: calc(var(--tb-h) + var(--tb-gap) + 28px); }

  /* scroll edge: the page fades out a little towards the bottom of the screen */
  .tabedge {
    display: block; position: fixed; left: 0; right: 0; bottom: 0; z-index: 49; pointer-events: none;
    height: calc(var(--tb-h) + var(--tb-gap) + 34px);
    background: linear-gradient(to top, rgba(20, 22, 28, .82), rgba(20, 22, 28, .5) 45%, rgba(20, 22, 28, 0));
  }

  .tabbar, .save.on {
    --rim: inset 0 1px 0 rgba(255, 255, 255, .3), inset 0 0 0 1px rgba(255, 255, 255, .1), inset 0 -1px 0 rgba(255, 255, 255, .12);
    background: linear-gradient(180deg, rgba(255, 255, 255, .1), rgba(255, 255, 255, .03) 50%, rgba(255, 255, 255, .06)), rgba(24, 26, 33, .56);
    -webkit-backdrop-filter: blur(14px) saturate(180%) brightness(.8);
    backdrop-filter: blur(14px) saturate(180%) brightness(.8);
    border: 0; box-shadow: var(--rim), 0 10px 30px rgba(0, 0, 0, .4), 0 1px 4px rgba(0, 0, 0, .25);
  }
  .tabbar {
    display: flex; position: fixed; z-index: 50; left: 0; right: 0; bottom: var(--tb-gap); margin: 0 auto; box-sizing: border-box;
    width: min(calc(100% - 36px), 420px); height: var(--tb-h); padding: 4px; border-radius: 999px;
    background: linear-gradient(180deg, rgba(255, 255, 255, .12), rgba(255, 255, 255, .02) 50%, rgba(255, 255, 255, .07)), rgba(18, 20, 26, .35);
    -webkit-backdrop-filter: blur(5px) saturate(170%) brightness(.72);
    backdrop-filter: blur(5px) saturate(170%) brightness(.72);
    touch-action: none; user-select: none; -webkit-user-select: none; -webkit-touch-callout: none;
    transform-origin: 50% 100%; will-change: transform; transition: transform var(--jig);
  }

  /* the lens under the current tab */
  .tabbar .lens {
    display: block; position: absolute; left: 4px; top: 4px; bottom: 4px; width: calc((100% - 8px) / var(--n));
    transform: translateX(calc(var(--i) * 100%)); border-radius: 999px; pointer-events: none;
  }
  .tabbar .lens::before {
    content: ""; position: absolute; inset: 0; border-radius: inherit; background: var(--c);
    transition: transform var(--jig);
  }
  /* held: it lifts off the bar */
  .tabbar.held .lens::before { transform: scale(1.12, 1.16); box-shadow: 0 6px 18px rgba(0, 0, 0, .3); }
  .tabbar.still, .tabbar.still *, .tabbar.still .lens::before { transition: none !important; }

  .tabbar a {
    position: relative; flex: 1; min-width: 0; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 2px;
    border-radius: 999px; text-decoration: none; color: #eceef3; font-weight: 600; font-size: 11px; line-height: 14px; letter-spacing: 0; transition: color .18s;
    -webkit-tap-highlight-color: transparent; -webkit-user-drag: none; touch-action: none;
  }
  .tabbar a svg { width: 24px; height: 24px; flex: none; transition: transform var(--jig); }
  .tabbar a span { height: 14px; transition: opacity .3s; }
  .tabbar a.on { color: #14161c; } /* like the sidebar's current page */
  /* the current icon is filled in */
  .tabbar a.on :is(rect, circle), .tabbar a.on:is([href="/cleanup"], [href="/taste"]) path { fill: currentColor; fill-opacity: .2; }

  /* scrolling down: smaller, icons only, every tab still one tap away.
     Only transforms and opacity, so bar, pill and icons move as one piece and
     nothing is laid out again on the way */
  .tabbar.small { transform: scale(.8); }
  .tabbar.small a span { opacity: 0; }
  .tabbar.small a svg { transform: translateY(8px) scale(1.2); }

  /* Settings' save bar floats in the same layer, right above the tabs */
  .save.on { bottom: calc(var(--tb-h) + var(--tb-gap) + 10px); border-radius: 999px; padding: 7px 7px 7px 20px; }
  .save.on { animation: savejig var(--jig); }
  @keyframes savejig { from { opacity: 0; transform: translateY(16px) scale(.88); } }
  .save.on .st { color: #d5d9e1; }
  .save.on button { border-radius: 999px; min-height: 44px; padding: 0 20px; }
}
@media (max-width: 900px) and (prefers-reduced-transparency: reduce), (max-width: 900px) and (prefers-contrast: more) {
  .tabbar, .save.on { background: #22252e; -webkit-backdrop-filter: none; backdrop-filter: none; }
}
@media (prefers-reduced-motion: reduce) {
  .tabbar, .tabbar *, .tabbar .lens::before { transition: none !important; }
  .save.on { animation: none; }
}
`

var tabbarPages = []struct{ path, label, color, icon string }{
	{"/calendar", "Calendar", "#1ea7e0", `<rect x="3.5" y="5" width="17" height="15.5" rx="2.5"/><path d="M3.5 10h17M8 3v4M16 3v4"/>`},
	{"/history", "History", "#ffd166", `<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5V12l3 2"/>`},
	{"/cleanup", "Cleanup", "#ff8a5b", `<path d="M4.5 6.5h15M9 6.5V5.2a1.7 1.7 0 0 1 1.7-1.7h2.6A1.7 1.7 0 0 1 15 5.2v1.3M6.3 6.5l.9 11.6a2.6 2.6 0 0 0 2.6 2.4h4.4a2.6 2.6 0 0 0 2.6-2.4l.9-11.6"/>`},
	{"/taste", "Taste", "#8c9bff", `<path d="M12 20s-7.5-4.6-7.5-10A4.3 4.3 0 0 1 12 7.3 4.3 4.3 0 0 1 19.5 10c0 5.4-7.5 10-7.5 10Z"/>`},
	{"/logs", "Logs", "#6ed8a3", `<path d="M5 6.5h14M5 12h14M5 17.5h9"/>`},
	{"/settings", "Settings", "#ff6b6b", `<path d="M4 7h9M17 7h3M4 17h3M11 17h9"/><circle cx="15" cy="7" r="2"/><circle cx="9" cy="17" r="2"/>`},
}

func tabbarHTML(active string) string {
	var b strings.Builder
	at := 0
	for i, p := range tabbarPages {
		if p.path == active {
			at = i
		}
	}
	b.WriteString(`<div class="tabedge"></div><nav class="tabbar" aria-label="Pages" style="--n:` + strconv.Itoa(len(tabbarPages)) + `"><i class="lens" style="--i:` + strconv.Itoa(at) + `"></i>`)
	for _, p := range tabbarPages {
		cls := ""
		if p.path == active {
			cls = ` class="on" aria-current="page"`
		}
		b.WriteString(`<a href="` + p.path + `"` + cls + ` style="--c:` + p.color + `"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">` + p.icon + `</svg><span>` + p.label + `</span></a>`)
	}
	b.WriteString(`</nav>`)
	b.WriteString(`<script>` + tabbarJS + `</script>`)
	// Fetch the other pages in the background, and render one fully as soon as
	// the pointer rests on its link, so a click shows it at once (Chrome, Edge;
	// other browsers ignore it).
	b.WriteString(`<script type="speculationrules">{"prefetch":[{"source":"list","urls":["/calendar","/history","/cleanup","/taste","/logs","/settings"]}],` +
		`"prerender":[{"source":"list","urls":["/calendar","/history","/cleanup","/taste","/logs","/settings"],"eagerness":"moderate"}]}</script>`)
	return b.String()
}

// tabbarJS moves the lens, opens the tabs and shrinks the bar.
const tabbarJS = `(function () {
  var bar = document.querySelector('.tabbar'), lens = bar.querySelector('.lens'), tabs = Array.from(bar.querySelectorAll('a'));
  var home = tabs.findIndex(function (a) { return a.hasAttribute('aria-current'); }), cur = home, went = false;
  var calm = matchMedia('(prefers-reduced-motion: reduce)').matches, TIME = 500;
  lens.style.setProperty('--c', tabs[home].style.getPropertyValue('--c'));
  function at(i) { return 'translateX(' + i * 100 + '%)'; }
  function light(i) { cur = i; lens.style.setProperty('--c', tabs[i].style.getPropertyValue('--c')); tabs.forEach(function (a, j) { a.classList.toggle('on', j === i); }); }
  // The page is swapped in while the lens is still on its way, bar and all, so
  // the move is kept on window and the new bar picks it up where it was.
  function slide(m) {
    lens.getAnimations().forEach(function (a) { a.cancel(); });
    lens.style.setProperty('--i', m.to);
    if (calm || m.from === m.to) return;
    // past the tab and back by the same bit however far it came, so a move to
    // the next tab bounces as much as one across the bar
    var way = m.to > m.from ? 1 : -1;
    var a = lens.animate([
      { transform: at(m.from) + ' scale(1)', easing: 'ease-in' },
      { transform: at(m.from + (m.to - m.from) * .62) + ' scale(1.16, .95)', offset: .28, easing: 'ease-out' },
      { transform: at(m.to + way * .08) + ' scale(.94, 1.05)', offset: .56, easing: 'ease-in-out' },
      { transform: at(m.to - way * .02) + ' scale(1.02, .985)', offset: .8, easing: 'ease-in-out' },
      { transform: at(m.to) + ' scale(1)' }], { duration: TIME, fill: 'backwards' });
    a.startTime = m.t;
  }
  function move(from, to) { window.ctlLens = { from: from, to: to, t: performance.now() }; light(to); slide(window.ctlLens); }
  function open(i) { went = true; if (bar.classList.contains('small')) { window.ctlGrow = performance.now(); bar.classList.remove('small'); } if (window.ctlGo) ctlGo(tabs[i].href); else location.href = tabs[i].href; }
  var m = window.ctlLens;
  if (m && m.to === home && performance.now() - m.t < TIME) slide(m);

  // Another tab opens the moment it is touched. The current one can be held and
  // dragged along the bar, and the tab it is let go on opens.
  var drag = null;
  function spot(e) {
    var r = bar.getBoundingClientRect(), w = (r.width - 8) / tabs.length;
    return Math.max(0, Math.min(tabs.length - 1, (e.clientX - r.left - 4) / w - .5));
  }
  bar.addEventListener('pointerdown', function (e) {
    var i = tabs.indexOf(e.target.closest('a'));
    if (i < 0 || went || e.pointerType === 'mouse' && e.button !== 0) return;
    if (i !== cur) {
      // with unsaved changes the click that follows asks first
      if (e.pointerType !== 'mouse' && !(window.ctlUnsaved && ctlUnsaved())) { move(cur, i); open(i); }
      return;
    }
    drag = { id: e.pointerId, x: e.clientX, pos: i, moved: false };
    bar.classList.add('held');
    bar.setPointerCapture(e.pointerId);
  });
  bar.addEventListener('pointermove', function (e) {
    if (!drag || e.pointerId !== drag.id) return;
    if (!drag.moved && Math.abs(e.clientX - drag.x) < 6) return;
    drag.moved = true; drag.pos = spot(e);
    lens.getAnimations().forEach(function (a) { a.cancel(); });
    lens.style.setProperty('--i', drag.pos);
    light(Math.round(drag.pos));
  });
  function drop(e) {
    if (!drag || e.pointerId !== drag.id) return;
    var d = drag, to = e.type === 'pointerup' ? Math.round(d.pos) : home;
    drag = null; bar.classList.remove('held');
    if (d.moved) { if (to !== home && window.ctlLeave && !ctlLeave()) to = home; move(d.pos, to); if (to !== home) open(to); }
  }
  bar.addEventListener('pointerup', drop);
  bar.addEventListener('pointercancel', drop);
  bar.addEventListener('dragstart', function (e) { e.preventDefault(); });
  // a mouse or the keyboard opens a tab with an ordinary click
  bar.addEventListener('click', function (e) {
    var i = tabs.indexOf(e.target.closest('a'));
    // the finger lifts after the page was swapped in under it: that click lands
    // on this new bar's current tab and would load the page a second time
    var m = window.ctlLens;
    if (went || i === home && m && m.to === home && performance.now() - m.t < 1000) { e.preventDefault(); return; }
    if (i >= 0 && i !== cur && !(e.metaKey || e.ctrlKey || e.shiftKey || e.altKey)) { e.preventDefault(); if (window.ctlLeave && !ctlLeave()) return; move(cur, i); open(i); }
  });
  addEventListener('pageshow', function (e) { if (e.persisted) { went = false; light(home); slide({ from: home, to: home }); } });

  // A small bar starts growing on the tap; the new page's bar goes on from there.
  var grown = performance.now() - window.ctlGrow;
  if (grown < TIME && !calm) {
    // straight to small first, without a transition of its own
    bar.classList.add('still', 'small'); bar.offsetWidth;
    bar.classList.remove('still'); bar.offsetWidth; bar.classList.remove('small');
    bar.getAnimations({ subtree: true }).forEach(function (a) { if (a.transitionProperty) a.startTime = window.ctlGrow; });
  }
  // smaller while scrolling down, back on the way up and at the top
  function size(small) { bar.classList.toggle('small', small); }
  var turn = scrollY, last = scrollY, dir = 0;
  addEventListener('scroll', function () {
    if (went) return;
    var y = scrollY, end = document.documentElement.scrollHeight - innerHeight;
    if (y < 30) { size(false); turn = last = y; return; }
    if (y > end - 2 || y === last) return; // the bounce at the end
    var d = y > last ? 1 : -1;
    if (d !== dir) { dir = d; turn = last; }
    last = y;
    if (!drag && Math.abs(y - turn) > 14) size(d > 0);
  }, { passive: true });
})();`

// railHead is the top of the sidebar: the name and the pages, the active one
// lit in its own colour. Hidden on phones, where the tab bar does this.
func railHead(active string) string {
	var b strings.Builder
	b.WriteString(`<div class="rhead"><a class="brand" href="/calendar">` + dialSVG(active, `class="mark" viewBox="11 11 70 78" aria-hidden="true"`) + `Controllarr</a><nav class="rnav">`)
	for _, p := range tabbarPages {
		cls := ""
		if p.path == active {
			cls = ` class="on" aria-current="page"`
		}
		b.WriteString(`<a href="` + p.path + `"` + cls + ` style="--c:` + p.color + `"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">` + p.icon + `</svg>` + p.label + `</a>`)
	}
	b.WriteString(`</nav><div class="rver" title="` + html.EscapeString(version) + `">` + html.EscapeString(releaseVersion(version)) + `</div></div>`)
	return b.String()
}

// The dial (the Controllarr C with its needle) in each page's own colourway:
// a top-to-bottom blend of two colours near the page's tab colour, from the
// icon canvas (Ocean, Mint), Honey, Tangerine and Ruby. Ember is the app's own.
var dialColors = map[string][2]string{
	"":          {"#ffd166", "#ff8a5b"}, // Ember
	"/calendar": {"#3cc3ee", "#1a8fd6"}, // Ocean: around the sky blue of its button
	"/history":  {"#ffdc5a", "#ffab45"}, // Honey: Ember, but yellower at the bottom
	"/cleanup":  {"#ffa06a", "#ff7544"}, // Tangerine: around the coral of its button
	"/taste":    {"#a9b4ff", "#6d78f5"}, // Periwinkle: around its button
	"/logs":     {"#86efa0", "#2cc98a"}, // Mint, without the yellow at the top
	"/settings": {"#ff7b7b", "#e8364f"}, // Ruby: the tab red into crimson
}

// dialSVG is the dial for a page ("" for plain Ember), attrs going on <svg>.
// The blend runs over the whole dial (y 12 to 88), not per shape.
func dialSVG(page, attrs string) string {
	c, ok := dialColors[page]
	if !ok {
		c = dialColors[""]
	}
	return `<svg xmlns="http://www.w3.org/2000/svg" ` + attrs + `><defs><linearGradient id="dialg" x1="0" y1="12" x2="0" y2="88" gradientUnits="userSpaceOnUse"><stop offset="0" stop-color="` + c[0] + `"/><stop offset="1" stop-color="` + c[1] + `"/></linearGradient></defs>` +
		`<g fill="url(#dialg)" stroke="url(#dialg)" stroke-linecap="round"><path d="M74.5 29.4A32 32 0 1 0 74.5 70.6" fill="none" stroke-width="12"/><path d="M50 50L64 36" stroke-width="4"/><circle cx="50" cy="50" r="10" stroke="none"/></g></svg>`
}

// pageNav goes first in every page's <head>. Going to another page (the
// sidebar, the tab bar, Cleanup's collections) fetches it and swaps it in
// instead of loading it: Zen/Firefox showed the address in the tab and blinked
// on every full page load. The page's own scripts run again after the swap;
// what they hung on window and document, and their timers, are taken away
// first so nothing runs twice. Anything that goes wrong loads the page as usual.
var pageNav = strings.Replace(pageNavJS, "ICONS", pageIconsJSON(), 1)

const pageNavJS = `<script>(function () {
if (window.ctlGo) return;
var P = EventTarget.prototype, add = P.addEventListener, rm = P.removeEventListener;
var si = window.setInterval, st = window.setTimeout, ci = window.clearInterval, ct = window.clearTimeout;
var subs = [], ivs = [], tos = [];
[window, document].forEach(function (t) {
  t.addEventListener = function (type, fn, o) { subs.push([t, type, fn, o]); return add.call(t, type, fn, o); };
  t.removeEventListener = function (type, fn, o) { return rm.call(t, type, fn, o); };
});
window.setInterval = function () { var id = si.apply(window, arguments); ivs.push(id); return id; };
window.setTimeout = function () { var id = st.apply(window, arguments); tos.push(id); return id; };
var icons = ICONS;
// the tab icon changes on the click, not after the next page has come in
function setIcon(path) {
  var l = icons[path] && document.querySelector('link[rel="icon"][type="image/svg+xml"]');
  if (l && l.getAttribute("href") !== icons[path]) l.setAttribute("href", icons[path]);
}
var pages = /^\/(calendar|history|cleanup|taste|logs|settings)$/, here = location.pathname, busy = 0;
history.scrollRestoration = "manual";
if (!history.state) history.replaceState({ ctl: 1, y: 0 }, "");
function rerun(s) {
  if (s.type === "speculationrules") return;
  var n = document.createElement("script");
  for (var i = 0; i < s.attributes.length; i++) n.setAttribute(s.attributes[i].name, s.attributes[i].value);
  n.textContent = s.textContent; s.replaceWith(n);
}
function attrs(from, to) {
  for (var i = to.attributes.length - 1; i >= 0; i--) to.removeAttribute(to.attributes[i].name);
  for (var j = 0; j < from.attributes.length; j++) to.setAttribute(from.attributes[j].name, from.attributes[j].value);
}
function swap(doc, url, push, y) {
  subs.forEach(function (s) { rm.call(s[0], s[1], s[2], s[3]); }); subs = [];
  window.ctlUnsaved = null;
  ivs.forEach(ci); tos.forEach(ct); ivs = []; tos = [];
  document.querySelectorAll("dialog[open]").forEach(function (d) { d.close(); });
  if (push) { history.replaceState({ ctl: 1, y: scrollY }, ""); history.pushState({ ctl: 1, y: 0 }, "", url); }
  here = location.pathname;
  var title = doc.title;
  attrs(doc.documentElement, document.documentElement);
  document.head.replaceChildren.apply(document.head, Array.from(doc.head.childNodes));
  attrs(doc.body, document.body);
  document.body.replaceChildren.apply(document.body, Array.from(doc.body.childNodes));
  document.title = title;
  document.querySelectorAll("script").forEach(rerun);
  var h = location.hash && document.getElementById(location.hash.slice(1));
  if (h) h.scrollIntoView(); else scrollTo(0, y || 0);
}
async function get(href) {
  var res = await fetch(href, { headers: { "Accept": "text/html" } }), to = new URL(res.url);
  if (!res.ok || !pages.test(to.pathname) || !/text\/html/.test(res.headers.get("Content-Type") || "")) throw 0;
  return { text: await res.text(), to: to, t: Date.now() };
}
function parse(text) { return new DOMParser().parseFromString(text, "text/html"); }
// Phones: the other pages are kept ready, so a tap on the tab bar shows one at
// once instead of after a fetch. They are fetched again while the page is being
// used, at most every FRESH ms; an older one is still shown at once, then
// replaced if it has changed.
var warm = {}, asked = {}, FRESH = 20000, touched = 0;
function warmUp() {
  if (innerWidth > 900 || document.hidden) return;
  Object.keys(icons).forEach(function (p) {
    if (p === here || Date.now() - (asked[p] || 0) < FRESH) return;
    var t = asked[p] = Date.now();
    get(p).then(function (g) { if (p !== here && asked[p] === t) warm[p] = g; }, function () {});
  });
}
["pointerdown", "keydown", "scroll"].forEach(function (type) {
  add.call(window, type, function (e) {
    if (type !== "scroll") touched++;
    if (!(e.target.closest && e.target.closest(".tabbar"))) warmUp();
  }, { passive: true, capture: true });
});
add.call(document, "visibilitychange", warmUp);
add.call(window, "load", function () { st.call(window, warmUp, 300); });
// a form or a button here may change what the other pages show
add.call(document, "submit", function () { warm = {}; asked = {}; });
async function goWarm(w, u, n) {
  // one frame first, so the pill sets off before the page is drawn
  await new Promise(function (ok) { requestAnimationFrame(function () { st.call(window, ok, 0); }); });
  if (n !== busy) return;
  swap(parse(w.text), u.pathname, true, 0);
  var seen = touched;
  if (Date.now() - w.t > FRESH) {
    try {
      var g = await get(u.href);
      if (n === busy && seen === touched && g.text !== w.text && g.to.pathname === here) swap(parse(g.text), g.to.pathname, false, scrollY);
    } catch (e) { /* the kept page stays */ }
  }
  st.call(window, warmUp, 600);
}
async function go(url, push, y) {
  var u = new URL(url, location.href), n = ++busy, w = warm[u.pathname];
  setIcon(u.pathname);
  // used once: the page may be changed while it is open
  delete warm[u.pathname]; delete asked[u.pathname];
  if (w && push && innerWidth <= 900 && !u.search && !u.hash) return goWarm(w, u, n);
  try {
    var g = await get(u.href), to = g.to, doc = parse(g.text);
    if (n !== busy) return;
    var dest = to.pathname + to.search + u.hash;
    if (document.startViewTransition && innerWidth > 900) document.startViewTransition(function () { swap(doc, dest, push, y); });
    else swap(doc, dest, push, y);
    st.call(window, warmUp, 600);
  } catch (e) { if (n === busy) location.href = u.href; }
}
// Settings with unsaved changes (ctlUnsaved counts them) asks before it is left.
window.ctlLeave = function () {
  var n = window.ctlUnsaved ? ctlUnsaved() : 0;
  if (n && !confirm("Discard " + (n === 1 ? "1 unsaved change?" : n + " unsaved changes?"))) return false;
  window.ctlUnsaved = null;
  return true;
};
window.ctlGo = function (url) { go(url, true); };
add.call(document, "click", function (e) {
  var a = e.target.closest && e.target.closest("a[href]");
  if (!a || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  if (a.target || a.hasAttribute("download") || a.origin !== location.origin || !pages.test(a.pathname)) return;
  if (a.pathname === here) return;
  e.preventDefault(); if (ctlLeave()) go(a.href, true);
});
add.call(window, "popstate", function (e) {
  if (location.pathname === here && !(e.state && e.state.ctl)) return;
  e.stopImmediatePropagation();
  // the address has changed already: staying puts it back
  if (location.pathname !== here && !ctlLeave()) { history.pushState({ ctl: 1, y: scrollY }, "", here); return; }
  go(location.href, false, e.state && e.state.y);
});
})();</script>
`

// faviconLink is a page's tab icon: its dial in the page's own colourway,
// written in as a data URL. It goes after the shared favicon.png so browsers
// that take SVG icons pick it; pageNav swaps the <head> in place, so the tab
// icon changes with the page without a reload.
func faviconLink(page string) string {
	return `<link rel="icon" type="image/svg+xml" sizes="any" href="` + faviconURL(page) + `">`
}

func faviconURL(page string) string {
	svg := strings.Replace(dialSVG(page, `viewBox="7 11 78 78"`), "</defs>", "</defs>"+tileLook, 1)
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}

// tileLook turns the tab icon into the iOS icon (assets/icon.png: green to blue
// on white, with a margin) when it is drawn 60 screen pixels or bigger. Firefox and Zen use the SVG
// for their new-tab tiles too, whatever apple-touch-icon says, and stretch it
// over the whole tile; so the icon must also be square, or its ends are cut off.
const tileLook = `<linearGradient id="tile" x1="0" y1="12" x2="0" y2="88" gradientUnits="userSpaceOnUse"><stop offset="0" stop-color="#64ff8f"/><stop offset=".5" stop-color="#16cbe5"/><stop offset=".75" stop-color="#08b2ff"/></linearGradient>` +
	`<style>rect{display:none}@media(min-width:60px){rect{display:inline}g{fill:url(#tile);stroke:url(#tile);transform:translate(46px,50px) scale(.8) translate(-46px,-50px)}}</style>` +
	`<rect x="7" y="11" width="78" height="78" fill="#fff"/>`

// pageIconsJSON is every page's tab icon for pageNav, keyed by path.
func pageIconsJSON() string {
	m := map[string]string{}
	for p := range dialColors {
		if p != "" {
			m[p] = faviconURL(p)
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// releaseVersion drops git describe's build suffix: v2.1.1-7-gc59f9dc → v2.1.1.
func releaseVersion(v string) string {
	if m := buildSuffix.FindStringIndex(v); m != nil {
		return v[:m[0]]
	}
	return v
}

var buildSuffix = regexp.MustCompile(`-\d+-g[0-9a-f]+(-dirty)?$|-dirty$`)
