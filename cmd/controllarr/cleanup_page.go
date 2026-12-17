package main

import (
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── /cleanup page ─────────────────────────────────────────────────────────────
//
// Laid out like /history: a sidebar to pick a collection (with its rules in
// plain words, "add by hand" and the run status), and a list grouped by the day
// items leave. Each row's reason opens the full check list and what the rules
// saw. ?c= picks the view: all (default), a collection ID, kept, or diff.

type cuCheck struct {
	Op, Label   string
	OK, Unknown bool
}

type cuRow struct {
	Key, Title, Season string
	ColID, ColName     string
	Size               string
	Since              string
	LeaveDay           string
	DaysLeft           int
	Due, Manual        bool
	Reason             string
	Match              bool
	Checks             []cuCheck
	Facts              []string
	Note               string
	Episodes           int
}

type cuGroup struct {
	Head, Right string
	Due         bool
	Rows        []cuRow
}

type cuOpt struct {
	ID, Label string
	Count     int
	On, Warn  bool
}

type cuSel struct {
	ID, Name, Delay, Action string
	Rules                   []cuCheck
}

type cuCard struct {
	ID, Name, Kind, Blurb, Foot string
	Count                       int
	Size, NextOut               string
	Posters                     []string
}

type cuPage struct {
	Overview                  bool
	Grid                      bool // a collection: posters instead of rows
	Cards                     []cuCard
	KeptCount                 int
	Off                       bool
	Ran                       bool
	Sel                       string
	Col                       *cuSel
	Opts                      []cuOpt
	Candidates                []cuOpt
	Groups                    []cuGroup
	Empty                     string
	Kept                      bool
	Diff                      bool
	Queued                    int
	ToFree, NextOut           string
	LastRun, NextRun, RunTook string
	Err, MaintErr             string
	HasMaint                  bool
	Differences               int
	Back                      string
}

func humanSize(b int64) string {
	switch {
	case b >= 1<<40:
		return fmt.Sprintf("%.1f TB", float64(b)/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%d KB", b>>10)
}

func cuDay(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	t = t.Local()
	// the year only when the date is far enough off to be ambiguous
	if d := time.Since(t); d > 300*24*time.Hour || d < -300*24*time.Hour {
		return t.Format("2 Jan 2006")
	}
	return t.Format("2 Jan")
}

func cuClock(t time.Time) string {
	t = t.Local()
	now := time.Now()
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("2 Jan 15:04")
}

// factLines says in words what the rules saw.
func (it *cleanupItem) factLines() []string {
	f := &it.Facts
	var out []string
	switch {
	case f.SeerrUnknown:
		out = append(out, "Couldn't look it up in Seerr")
	case len(f.Requesters) > 0:
		out = append(out, "Requested by "+strings.Join(f.Requesters, ", ")+" on "+cuDay(f.RequestDate))
	default:
		out = append(out, "Not requested through Seerr")
	}
	last := ""
	if !f.LastViewedAt.IsZero() {
		last = " · last " + cuDay(f.LastViewedAt)
	}
	if it.Kind == "season" {
		out = append(out, fmt.Sprintf("%d of %d episodes watched%s", f.ViewedEpisodes, f.Episodes, last))
		if len(f.AllEpisodesSeenBy) > 0 {
			out = append(out, "Every episode seen by "+strings.Join(f.AllEpisodesSeenBy, ", "))
		}
		switch {
		case !f.SonarrSeries:
			out = append(out, "Not in Sonarr")
		case !f.SonarrSeasonListed:
			out = append(out, "Sonarr doesn't list this season")
		case f.Unaired:
			out = append(out, "Show "+f.SonarrStatus+" · season still airing")
		default:
			out = append(out, "Show "+f.SonarrStatus+" · season finished airing")
		}
	} else {
		if len(f.SeenBy) > 0 {
			out = append(out, "Watched by "+strings.Join(f.SeenBy, ", ")+last)
		} else {
			out = append(out, "Never watched")
		}
	}
	out = append(out, "On Plex since "+cuDay(f.AddDate))
	return out
}

func cuChecks(ev evalResult) []cuCheck {
	var out []cuCheck
	for i, s := range ev.Sections {
		op := ""
		if i > 0 {
			op = strings.ToLower(s.Op)
		}
		out = append(out, cuCheck{Op: op, Label: s.Label, OK: s.Result, Unknown: s.Unknown && !s.Result})
	}
	return out
}

// cuReason is the short why: the first "or" check that holds.
func cuReason(ev evalResult, manual bool) string {
	if manual && !ev.Match {
		return "Added by hand"
	}
	if !ev.Match {
		if ev.Transient {
			return "Couldn't check this run"
		}
		return "No longer matches"
	}
	for _, s := range ev.Sections {
		if s.Op == "OR" && s.Result {
			return s.Label
		}
	}
	return "Matches"
}

func cuItems(n int) string {
	if n == 1 {
		return "1 item"
	}
	return fmt.Sprintf("%d items", n)
}

func seasonTag(it *cleanupItem) string {
	if it == nil || it.Kind != "season" {
		return ""
	}
	if it.Season == 0 {
		return "Specials"
	}
	return fmt.Sprintf("Season %d", it.Season)
}

func cuTitle(it *cleanupItem, fallback string) string {
	if it == nil {
		return fallback
	}
	if it.Kind == "movie" && it.Year > 0 {
		return fmt.Sprintf("%s (%d)", it.Title, it.Year)
	}
	return it.Title
}

func handleCleanup(w http.ResponseWriter, r *http.Request) {
	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	pg := cuPage{Sel: r.URL.Query().Get("c"), HasMaint: cfg.MaintainerrURL != "", Back: r.URL.RequestURI()}
	if pg.Sel == "" {
		pg.Sel = "all"
	}
	if !cleanupOn {
		pg.Off = true
		render(w, pg)
		return
	}
	now := time.Now()
	run := cleanupLast
	byKey := map[string]*cleanupItem{}
	if run != nil {
		pg.Ran = true
		pg.LastRun, pg.RunTook = cuClock(run.At), formatDuration(run.Duration.Round(time.Second))
		if !run.NextRunAt.IsZero() {
			pg.NextRun = cuClock(run.NextRunAt)
		}
		pg.Err, pg.MaintErr = run.Err, run.MaintErr
		if run.Snap != nil {
			for _, items := range [][]*cleanupItem{run.Snap.Movies, run.Snap.Seasons} {
				for _, it := range items {
					byKey[it.Key] = it
				}
			}
		}
	}
	eval := func(colID, key string) (evalResult, bool) {
		if run == nil || run.Evals == nil {
			return evalResult{}, false
		}
		ev, ok := run.Evals[colID][key]
		return ev, ok
	}

	// every queued item, as rows
	var all []cuRow
	var total int64
	var nextOut time.Time
	counts := map[string]int{}
	colSize := map[string]int64{}
	colNext := map[string]time.Time{}
	for _, col := range cleanupCols {
		for k, e := range cleanupState.Collections[col.ID] {
			it := byKey[k]
			due := dueAt(e, col)
			row := cuRow{Key: k, Title: cuTitle(it, e.Title), Season: seasonTag(it), ColID: col.ID, ColName: col.Name,
				Since: cuDay(e.Added), LeaveDay: due.Local().Format("Mon 2 Jan"), Manual: e.Manual}
			row.DaysLeft = int(math.Ceil(due.Sub(now).Hours() / 24))
			row.Due = !now.Before(due)
			if it != nil {
				row.Size = humanSize(it.Size)
				if it.Kind == "season" {
					row.Episodes = it.Facts.Episodes
				}
				total += it.Size
				colSize[col.ID] += it.Size
				row.Facts = it.factLines()
			}
			ev, ok := eval(col.ID, k)
			if ok {
				row.Checks, row.Match, row.Reason = cuChecks(ev), ev.Match, cuReason(ev, e.Manual)
			} else if e.Manual {
				row.Reason = "Added by hand"
			}
			counts[col.ID]++
			if !row.Due && (nextOut.IsZero() || due.Before(nextOut)) {
				nextOut = due
			}
			if cn := colNext[col.ID]; cn.IsZero() || due.Before(cn) {
				colNext[col.ID] = due
			}
			all = append(all, row)
		}
	}
	pg.Queued, pg.ToFree = len(all), humanSize(total)
	if len(all) == 0 {
		pg.ToFree = "0 GB"
	}
	pg.NextOut = "—"
	if !nextOut.IsZero() {
		pg.NextOut = cuDay(nextOut)
	}

	// differences from Maintainerr
	var diff []cuRow
	if run != nil && run.Maint != nil {
		for _, col := range cleanupCols {
			mc := run.Maint[col.ID]
			entries := cleanupState.Collections[col.ID]
			if mc == nil {
				diff = append(diff, cuRow{Title: "Maintainerr has no " + strings.ToLower(col.Name) + " collection", ColName: col.Name})
				continue
			}
			for k, e := range entries {
				if _, ok := mc.Keys[k]; !ok {
					it := byKey[k]
					row := cuRow{Key: k, Title: cuTitle(it, e.Title), Season: seasonTag(it), ColID: col.ID, ColName: col.Name,
						Note: "Here, not in Maintainerr", Manual: e.Manual}
					if ev, ok := eval(col.ID, k); ok {
						row.Checks, row.Match, row.Reason = cuChecks(ev), ev.Match, cuReason(ev, e.Manual)
					}
					if it != nil {
						row.Facts = it.factLines()
					}
					diff = append(diff, row)
				}
			}
			for k, added := range mc.Keys {
				if entries[k] != nil {
					continue
				}
				it := byKey[k]
				row := cuRow{Key: k, Title: cuTitle(it, "Plex item "+k), Season: seasonTag(it), ColID: col.ID, ColName: col.Name}
				ev, ok := eval(col.ID, k)
				switch {
				case cleanupState.Excluded[k] != nil:
					row.Note = "In Maintainerr since " + cuDay(added) + " · you kept it here"
				case it == nil:
					row.Note = "In Maintainerr since " + cuDay(added) + " · not in Plex any more"
				case ok && ev.Match:
					row.Note = "In Maintainerr since " + cuDay(added) + " · matches here too, joins on the next run"
				default:
					row.Note = "In Maintainerr since " + cuDay(added) + " · doesn't match here"
				}
				if ok {
					row.Checks, row.Match = cuChecks(ev), ev.Match
					row.Reason = "Not in this collection"
				}
				if it != nil {
					row.Facts = it.factLines()
				}
				diff = append(diff, row)
			}
		}
	}
	pg.Differences = len(diff)

	// sidebar
	for _, col := range cleanupCols {
		pg.Opts = append(pg.Opts, cuOpt{ID: col.ID, Label: col.Name, Count: counts[col.ID]})
	}
	pg.Opts = append(pg.Opts, cuOpt{ID: "kept", Label: "Kept", Count: len(cleanupState.Excluded)})
	if len(diff) > 0 || pg.Sel == "diff" {
		pg.Opts = append(pg.Opts, cuOpt{ID: "diff", Label: "Not like Maintainerr", Count: len(diff), Warn: true})
	}
	for i := range pg.Opts {
		pg.Opts[i].On = pg.Opts[i].ID == pg.Sel
	}
	if col := cleanupCol(pg.Sel); col != nil {
		sel := &cuSel{ID: col.ID, Name: col.Name, Delay: fmt.Sprintf("%d days", col.DeleteAfterDays)}
		switch {
		case col.Action == "delete-show-if-empty":
			sel.Action = "Deletes the season's files, and the show from Sonarr once no season is left."
		case col.Seasons:
			sel.Action = "Deletes the season's files and unmonitors it. The show stays in Sonarr for new seasons."
		default:
			sel.Action = "Deletes the movie and its files from Radarr."
		}
		for i, s := range col.sections {
			op := ""
			if i > 0 {
				op = strings.ToLower(s.Op)
			}
			sel.Rules = append(sel.Rules, cuCheck{Op: op, Label: s.Label})
		}
		pg.Col = sel
		if run != nil && run.Snap != nil {
			for _, it := range run.Snap.items(col) {
				if cleanupState.Collections[col.ID][it.Key] == nil && cleanupState.Excluded[it.Key] == nil {
					pg.Candidates = append(pg.Candidates, cuOpt{ID: it.Key, Label: it.Label()})
				}
			}
			sort.Slice(pg.Candidates, func(i, j int) bool { return pg.Candidates[i].Label < pg.Candidates[j].Label })
		}
	}

	pg.KeptCount = len(cleanupState.Excluded)
	if pg.Sel == "all" {
		pg.Overview = true
		sort.Slice(all, func(i, j int) bool {
			if all[i].DaysLeft != all[j].DaysLeft {
				return all[i].DaysLeft < all[j].DaysLeft
			}
			return all[i].Title+all[i].Season < all[j].Title+all[j].Season
		})
		for _, col := range cleanupCols {
			c := cuCard{ID: col.ID, Name: col.Name, Count: counts[col.ID], Size: humanSize(colSize[col.ID]), NextOut: "—"}
			if counts[col.ID] == 0 {
				c.Size = "0 GB"
			}
			if t := colNext[col.ID]; !t.IsZero() {
				c.NextOut = cuDay(t)
			}
			r := cfg.CleanupRules
			switch col.ID {
			case "movies":
				c.Kind = "Movies"
				c.Blurb = fmt.Sprintf("Watched by whoever asked for it, or on the server for %d days.", r.MovieAgeDays)
				c.Foot = fmt.Sprintf("Waits %d days, then deleted from Radarr", col.DeleteAfterDays)
			case "ended":
				c.Kind = "Seasons"
				c.Blurb = "Watched or forgotten seasons of shows that have ended."
				c.Foot = fmt.Sprintf("Waits %d days, then the season goes; the show once it's empty", col.DeleteAfterDays)
			default:
				c.Kind = "Seasons"
				c.Blurb = "Finished seasons of shows still running."
				c.Foot = fmt.Sprintf("Waits %d days, then the season goes; the show stays for what's next", col.DeleteAfterDays)
			}
			for _, row := range all {
				if row.ColID == col.ID && len(c.Posters) < 6 {
					c.Posters = append(c.Posters, row.Key)
				}
			}
			pg.Cards = append(pg.Cards, c)
		}
		render(w, pg)
		return
	}

	// the list
	switch pg.Sel {
	case "kept":
		pg.Kept = true
		var rows []cuRow
		for k, ex := range cleanupState.Excluded {
			it := byKey[k]
			rows = append(rows, cuRow{Key: k, Title: cuTitle(it, ex.Title), Season: seasonTag(it), Since: cuDay(ex.At)})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Title+rows[i].Season < rows[j].Title+rows[j].Season })
		if len(rows) > 0 {
			pg.Groups = []cuGroup{{Head: "Kept", Right: cuItems(len(rows)) + " · never cleaned up", Rows: rows}}
		}
		pg.Empty = "Nothing kept. Keep on a queued item takes it out of every collection for good."
	case "diff":
		pg.Diff = true
		sort.Slice(diff, func(i, j int) bool { return diff[i].ColName+diff[i].Title < diff[j].ColName+diff[j].Title })
		if len(diff) > 0 {
			pg.Groups = []cuGroup{{Head: "Not like Maintainerr", Right: cuItems(len(diff)), Rows: diff}}
		}
		pg.Empty = "Every collection holds exactly what Maintainerr's does."
	default:
		pg.Grid = true
		var rows []cuRow
		for _, row := range all {
			if pg.Sel == "all" || row.ColID == pg.Sel {
				rows = append(rows, row)
			}
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].DaysLeft != rows[j].DaysLeft {
				return rows[i].DaysLeft < rows[j].DaysLeft
			}
			return rows[i].Title+rows[i].Season < rows[j].Title+rows[j].Season
		})
		var sizes []int64
		for _, row := range rows {
			g := len(pg.Groups) - 1
			if g < 0 || pg.Groups[g].Due != row.Due || (!row.Due && pg.Groups[g].Head != "Leaves "+row.LeaveDay) {
				head := "Leaves " + row.LeaveDay
				if row.Due {
					head = "Due"
				}
				pg.Groups = append(pg.Groups, cuGroup{Head: head, Due: row.Due})
				sizes = append(sizes, 0)
				g++
			}
			pg.Groups[g].Rows = append(pg.Groups[g].Rows, row)
			if it := byKey[row.Key]; it != nil {
				sizes[g] += it.Size
			}
		}
		for i := range pg.Groups {
			g := &pg.Groups[i]
			n := len(g.Rows)
			switch {
			case g.Due:
				g.Right = fmt.Sprintf("%s · shadow mode, not deleted", cuItems(n))
			case g.Rows[0].DaysLeft == 1:
				g.Right = fmt.Sprintf("tomorrow · %s · %s", cuItems(n), humanSize(sizes[i]))
			default:
				g.Right = fmt.Sprintf("in %d days · %s · %s", g.Rows[0].DaysLeft, cuItems(n), humanSize(sizes[i]))
			}
		}
		pg.Empty = "Nothing queued."
		if !pg.Ran {
			pg.Empty = "The first run starts a minute after controllarr does."
		}
	}
	render(w, pg)
}

func render(w http.ResponseWriter, pg cuPage) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := cleanupTmpl.Execute(w, pg); err != nil {
		logError("Cleanup: ERROR rendering page — %v", err)
	}
}

var cleanupTmpl = template.Must(template.New("cleanup").Funcs(template.FuncMap{
	"q": url.QueryEscape,
	"index_first": func(l []string) string {
		if len(l) == 0 {
			return ""
		}
		return l[0]
	},
}).Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#14161c">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="black">
<meta name="apple-mobile-web-app-title" content="Cleanup">
<link rel="manifest" href="/manifest.webmanifest">
<title>Cleanup</title>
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
  --accent:    #ff8a5b; /* cleanup coral */
  --tint:      rgba(255, 138, 91, .1);
  --tint-line: rgba(255, 138, 91, .45);
  --ok:        #43d492;
  --err:       #ff6b6b;
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 0 1.25rem calc(4rem + env(safe-area-inset-bottom));
  background: var(--bg); color: var(--text);
  font: 15px/1.5 ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
a { color: inherit; }
button { font: inherit; }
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
h1 a:hover { color: var(--text-dim); }
.subs { display: flex; gap: .8rem; }
.swap { display: none; }
.sub { font-size: .72rem; font-weight: 600; letter-spacing: .02em; color: var(--text-faint); text-decoration: none; transition: color .12s ease; }
.sub:hover { color: var(--accent); }
.stat { display: flex; gap: 1.5rem; margin-left: auto; }
.stat div { display: flex; flex-direction: column; align-items: flex-end; }
.stat b { font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em; line-height: 1.25; font-variant-numeric: tabular-nums; }
.stat span { font-size: .64rem; color: var(--text-faint); text-transform: uppercase; letter-spacing: .07em; font-weight: 600; }

.layout { display: grid; grid-template-columns: 14.5rem minmax(0, 1fr); gap: 2.25rem; max-width: 1200px; margin: 0 auto; align-items: start; }

/* ── sidebar ── */
.side { position: sticky; top: 1rem; }
.side h3 {
  margin: 1.35rem 0 .4rem; padding: 0 .1rem;
  font-size: .68rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase; color: var(--text-faint);
}
.side h3:first-child { margin-top: .35rem; }
.opts { display: flex; flex-direction: column; gap: 1px; }
.opts a {
  display: flex; justify-content: space-between; gap: .5rem; align-items: baseline;
  padding: .3rem .6rem; border-radius: 7px; text-decoration: none; font-size: .87rem; color: var(--text-dim);
}
.opts a small { color: var(--text-faint); font-size: .75rem; font-variant-numeric: tabular-nums; }
.opts a:hover { background: var(--surface); color: var(--text); }
.opts a.on { background: var(--tint); color: var(--accent); font-weight: 550; }
.opts a.on small { color: var(--accent); opacity: .8; }
.opts a.warn small { color: var(--err); }
.opts .gap { height: .5rem; }
.rules { list-style: none; margin: 0; padding: 0 .1rem; font-size: .8rem; line-height: 1.4; color: var(--text-dim); }
.rules li { padding: .18rem 0; }
.rules em, .checks em { font-style: normal; font-size: .64rem; font-weight: 700; letter-spacing: .07em; text-transform: uppercase; color: var(--text-faint); margin-right: .35rem; }
.rules em.and, .checks em.and { color: var(--accent); }
.note { font-size: .76rem; color: var(--text-faint); line-height: 1.45; margin: .55rem .1rem 0; }
.add { display: flex; flex-direction: column; gap: .4rem; }
.add select {
  width: 100%; background: var(--surface); border: 1px solid var(--line-soft); border-radius: 9px;
  color: var(--text); padding: .4rem .55rem; font-size: .82rem;
}
.add select:focus { outline: none; border-color: var(--accent); }
.btn {
  background: var(--surface); border: 1px solid var(--line-soft); border-radius: 9px;
  color: var(--text-dim); padding: .35rem .7rem; font-size: .8rem; cursor: pointer;
}
.btn:hover { color: var(--accent); border-color: var(--tint-line); }
.status { margin-top: 1.6rem; padding-top: 1rem; border-top: 1px solid var(--line-soft); font-size: .8rem; color: var(--text-dim); display: flex; flex-direction: column; gap: .35rem; }
.status .st { display: flex; align-items: center; gap: .5rem; }
.status a.st { text-decoration: none; }
.status a.st:hover { color: var(--text); }
.dot { width: .45rem; height: .45rem; border-radius: 50%; flex: none; background: var(--text-faint); }
.dot.shadow { background: var(--accent); box-shadow: 0 0 0 3px var(--tint); }
.dot.ok { background: var(--ok); }
.dot.bad { background: var(--err); }
.status .faint { color: var(--text-faint); font-size: .74rem; }
.status form { margin: .35rem 0 0; }

/* ── list ── */
h2 {
  display: flex; justify-content: space-between; align-items: baseline; gap: 1rem;
  font-size: .7rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase;
  color: var(--text-faint); margin: 1.75rem 0 .55rem; padding: 0 .25rem;
}
main > h2:first-child, main > .alert + h2 { margin-top: .35rem; }
h2 span { font-weight: 550; letter-spacing: .02em; text-transform: none; font-variant-numeric: tabular-nums; }
h2.due { color: var(--accent); }
.list { background: var(--surface); border: 1px solid var(--line-soft); border-radius: 12px; }
.row {
  display: grid; grid-template-columns: 2.4rem minmax(0, 1fr) minmax(0, 15rem) 4.6rem 2rem; gap: 0 1rem; align-items: center;
  padding: .6rem .9rem; border-top: 1px solid var(--line-soft);
}
.row:first-child { border-top: 0; }
.poster { width: 2.4rem; height: 3.6rem; border-radius: 5px; object-fit: cover; background: var(--surface-2); display: block; }
.what { min-width: 0; }
.l1 { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; font-weight: 600; }
.l1 .sn { font-weight: 450; color: var(--text-dim); }
.l1 .sn::before { content: "·"; margin: 0 .4rem; color: var(--text-faint); }
.l2 { display: flex; flex-wrap: wrap; align-items: center; gap: .3rem .5rem; margin-top: .2rem; font-size: .8rem; line-height: 1.55; color: var(--text-faint); }
.l2 .d + .d::before { content: "·"; margin: 0 .5rem 0 0; }
.l2 .tm { display: none; }
.l2 .tm + .d::before { content: none; }
.tag { display: inline-block; font-size: .66rem; font-weight: 600; line-height: 1; letter-spacing: .03em; padding: .2rem .35rem; border-radius: 4px; background: var(--surface-2); color: var(--text-dim); white-space: nowrap; }

/* the reason: one line; pointing at it (or tapping) opens everything */
.why { position: relative; min-width: 0; outline: none; cursor: default; }
.reason { display: block; font-size: .8rem; color: var(--text-dim); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.reason::before { content: "✓"; color: var(--ok); margin-right: .4rem; font-weight: 700; }
.reason.no::before { content: "?"; color: var(--accent); }
.why:hover .reason, .why:focus .reason { color: var(--text); }
.pop {
  display: none; position: absolute; right: -.4rem; top: calc(100% + .5rem); z-index: 10; width: 22rem;
  background: #1d2129; border: 1px solid #2c313c; border-radius: 12px;
  padding: .75rem .9rem; box-shadow: 0 16px 40px rgba(0, 0, 0, .5); font-size: .78rem; line-height: 1.45;
}
.why:hover .pop, .why:focus .pop, .why:focus-within .pop { display: block; }
.row:has(.why:hover), .row:has(.why:focus) { position: relative; z-index: 5; }
.facts { list-style: none; margin: 0 0 .6rem; padding: 0 0 .6rem; border-bottom: 1px solid #2c313c; color: var(--text); }
.facts li { padding: .05rem 0; }
.checks { list-style: none; margin: 0; padding: 0; color: var(--text-faint); }
.checks li { display: flex; gap: .45rem; padding: .12rem 0; }
.checks li::before { content: "✗"; color: var(--text-faint); width: .7rem; flex: none; font-weight: 700; }
.checks li.y { color: var(--text); }
.checks li.y::before { content: "✓"; color: var(--ok); }
.checks li.u::before { content: "?"; color: var(--accent); }
.checks .verdict { margin-top: .5rem; padding-top: .5rem; border-top: 1px solid #2c313c; color: var(--text-dim); font-weight: 600; }
.checks .verdict::before { content: none; }

.when { white-space: nowrap; text-align: right; line-height: 1.2; font-variant-numeric: tabular-nums; }
.when b { font-size: 1.05rem; font-weight: 650; color: var(--text); }
.when b.due { color: var(--accent); font-size: .9rem; }
.when small { display: block; color: var(--text-faint); font-size: .7rem; }
.ibtn {
  display: inline-flex; align-items: center; justify-content: center; width: 1.9rem; height: 1.9rem; padding: 0;
  border-radius: 99px; border: 0; background: rgba(255, 255, 255, .06); color: var(--text-dim); cursor: pointer;
}
.ibtn svg { width: 1rem; height: 1rem; }
.ibtn:hover, .ibtn:focus-visible { background: var(--tint); color: var(--accent); outline: none; }
form.i { margin: 0; display: flex; justify-content: flex-end; }

.alert {
  margin: 0 0 1rem; padding: .55rem .8rem; border-radius: 9px; font-size: .85rem;
  background: rgba(255, 107, 107, .08); border: 1px solid rgba(255, 107, 107, .4); color: #ff9a9a;
}
.empty {
  color: var(--text-faint); padding: 3rem 1rem; text-align: center;
  border: 1px dashed var(--line-soft); border-radius: 12px; font-size: .9rem;
}
.phone-only { display: none; }

/* ── a collection: big posters, season art for seasons ── */
.grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(10.5rem, 1fr)); gap: 1.4rem 1.1rem; }
.tile { min-width: 0; }
.art { position: relative; aspect-ratio: 2 / 3; border-radius: 10px; overflow: hidden; background: var(--surface-2); border: 1px solid var(--line-soft); }
.art img { display: block; width: 100%; height: 100%; object-fit: cover; }
.badge {
  position: absolute; top: .5rem; padding: .22rem .55rem; border-radius: 99px; font-size: .72rem; font-weight: 700; line-height: 1.2;
  letter-spacing: .03em; white-space: nowrap; box-shadow: 0 4px 12px rgba(0, 0, 0, .35);
}
.badge.sn { left: .5rem; background: rgba(20, 22, 28, .78); color: var(--text); text-transform: uppercase; backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px); }
.badge.left { right: .5rem; background: var(--accent); color: #241109; font-variant-numeric: tabular-nums; }
.badge.left.due { background: var(--err); color: #2a0b0b; }
.shade {
  position: absolute; left: 0; right: 0; bottom: 0; display: flex; align-items: flex-end; justify-content: space-between; gap: .5rem;
  padding: 2.2rem .5rem .5rem; background: linear-gradient(to bottom, rgba(10, 11, 15, 0), rgba(10, 11, 15, .85));
  opacity: 0; transition: opacity .15s;
}
.tile:hover .shade, .tile:focus-within .shade { opacity: 1; }
.shade form { margin: 0; }
.shade .ibtn { background: rgba(20, 22, 28, .8); color: var(--text); }
.shade .ibtn:hover { background: var(--accent); color: #241109; }
.eps { font-size: .72rem; color: var(--text); font-weight: 600; padding-bottom: .2rem; }
.tt { margin-top: .55rem; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.ts { font-size: .76rem; color: var(--text-faint); margin-top: .05rem; font-variant-numeric: tabular-nums; }
.tile .why { margin-top: .25rem; }
.tile .reason { font-size: .76rem; }
.tile .pop { left: -.4rem; right: auto; }
.grid .tile:nth-child(4n) .pop { left: auto; right: -.4rem; }
@media (hover: none) { .shade { opacity: 1; background: linear-gradient(to bottom, rgba(10, 11, 15, 0), rgba(10, 11, 15, .7)); } }

/* ── overview: one big card per collection ── */
.ov { max-width: 1200px; margin: 0 auto; }
.cols { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 1.1rem; }
.ccard {
  position: relative; display: flex; flex-direction: column; overflow: hidden; text-decoration: none;
  background: var(--surface); border: 1px solid var(--line-soft); border-radius: 16px;
  transition: border-color .15s, transform .15s, box-shadow .15s;
}
.ccard:hover, .ccard:focus-visible { border-color: var(--tint-line); transform: translateY(-2px); box-shadow: 0 14px 36px rgba(0, 0, 0, .35); outline: none; }
.fan { position: relative; height: 11.5rem; display: flex; align-items: center; justify-content: center; padding-left: 2rem; overflow: hidden; }
.fan .glow { position: absolute; inset: -30px; background-size: cover; background-position: center; filter: blur(28px) saturate(140%); opacity: .35; }
.fan::after { content: ""; position: absolute; inset: 0; background: linear-gradient(to bottom, rgba(28, 31, 39, 0) 40%, var(--surface)); }
.fan img {
  position: relative; z-index: 1; width: 5.4rem; height: 8.1rem; object-fit: cover; border-radius: 7px; margin-left: -2rem;
  box-shadow: 0 8px 22px rgba(0, 0, 0, .55); background: var(--surface-2); transition: margin .2s ease;
}
.ccard:hover .fan img { margin-left: -1.3rem; }
.fan .none { position: relative; z-index: 1; margin-left: -2rem; color: var(--text-faint); font-size: .85rem; }
.cbody { position: relative; padding: .2rem 1.3rem 1.1rem; flex: 1; }
.ck { font-size: .66rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase; color: var(--text-faint); }
.ccard h3 { margin: .1rem 0 .3rem; font-size: 1.3rem; font-weight: 700; letter-spacing: -.01em; }
.ccard:hover h3 { color: var(--accent); }
.ccard p { margin: 0 0 1rem; color: var(--text-dim); font-size: .85rem; line-height: 1.45; }
.cstats { display: grid; grid-template-columns: repeat(3, auto); justify-content: space-between; gap: .5rem; }
.cstats div { display: flex; flex-direction: column; }
.cstats div:nth-child(2) { align-items: center; }
.cstats div:nth-child(3) { align-items: flex-end; }
.cstats b { font-size: 1.15rem; font-weight: 650; color: var(--accent); font-variant-numeric: tabular-nums; line-height: 1.25; }
.cstats span { font-size: .62rem; color: var(--text-faint); text-transform: uppercase; letter-spacing: .07em; font-weight: 600; }
.cfoot { display: flex; justify-content: space-between; align-items: center; gap: .6rem; padding: .7rem 1.3rem; border-top: 1px solid var(--line-soft); font-size: .76rem; color: var(--text-faint); }
.cfoot svg { width: 1rem; height: 1rem; flex: none; transition: transform .15s; }
.ccard:hover .cfoot svg { transform: translateX(3px); color: var(--accent); }
.strip { display: flex; flex-wrap: wrap; align-items: center; gap: .6rem 1.4rem; margin-top: 1.4rem; padding: .8rem 1rem; border: 1px solid var(--line-soft); border-radius: 12px; font-size: .82rem; color: var(--text-dim); }
.strip .st { display: flex; align-items: center; gap: .5rem; text-decoration: none; }
.strip a.st:hover { color: var(--accent); }
.strip .faint { color: var(--text-faint); }
.strip form { margin: 0 0 0 auto; }
.back { display: inline-flex; align-items: center; gap: .35rem; font-size: .8rem; color: var(--text-faint); text-decoration: none; margin: .35rem 0 .2rem .1rem; }
.back:hover { color: var(--accent); }
.back svg { width: .9rem; height: .9rem; }

@media (max-width: 900px) {
  .grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 1.2rem .9rem; }
  .tile .pop { width: min(20rem, calc(100vw - 2.5rem)); }
  .grid .tile:nth-child(2n) .pop { left: auto; right: -.4rem; }
  .grid .tile:nth-child(2n+1) .pop { left: -.4rem; right: auto; }
}
@media (max-width: 1000px) {
  .cols { grid-template-columns: minmax(0, 1fr); }
  .fan { height: 9.5rem; }
  .fan img { width: 4.6rem; height: 6.9rem; }
}
@media (max-width: 900px) {
  html { font-size: 17px; }
  .strip form { margin-left: 0; }
  .back { margin-bottom: .7rem; }
  body { font-size: 16px; }
  .sub + .sub { display: none; }
  .swap { display: block; position: absolute; inset: -.4rem -.6rem; -webkit-tap-highlight-color: transparent; }
  .stat { gap: 1.1rem; }
  .layout { grid-template-columns: minmax(0, 1fr); gap: 0; }
  .side { position: static; }
  /* collections become a row of chips; rules and status fold away */
  .side > h3:first-of-type { display: none; }
  .opts { flex-direction: row; flex-wrap: wrap; gap: .35rem; margin-bottom: 1rem; }
  .opts .gap { display: none; }
  .opts a { padding: .25rem .65rem; border-radius: 99px; border: 1px solid var(--line-soft); font-size: .82rem; }
  .opts a.on { border-color: var(--tint-line); }
  .more { background: var(--surface); border: 1px solid var(--line-soft); border-radius: 12px; padding: 0 .9rem; margin-bottom: 1rem; }
  .more > summary { display: flex; justify-content: space-between; padding: .65rem 0; cursor: pointer; list-style: none; font-size: .88rem; color: var(--text-dim); }
  .more > summary::-webkit-details-marker { display: none; }
  .more > summary em { font-style: normal; color: var(--accent); }
  .more > summary em.ok { color: var(--ok); }
  .more > summary em.bad { color: var(--err); }
  .more[open] { padding-bottom: 1rem; }
  .more[open] > summary { border-bottom: 1px solid var(--line-soft); }
  .phone-only { display: flex; }
  .row { grid-template-columns: 2.6rem minmax(0, 1fr) 2rem; gap: .15rem .8rem; align-items: start; padding: .7rem .8rem; }
  .poster { width: 2.6rem; height: 3.9rem; grid-row: span 2; }
  .when { display: none; }
  .l1 { white-space: normal; line-height: 1.35; }
  .l2 .tm { display: inline; color: var(--text-dim); font-weight: 600; }
  .l2 .tm + .d::before { content: "·"; }
  .stat div.wide { display: none; }
  .l2 .tm.due { color: var(--accent); }
  .why { grid-column: 2 / -1; grid-row: 2; }
  .pop { left: -3.4rem; right: auto; width: min(22rem, calc(100vw - 2.5rem)); }
  form.i { grid-column: 3; grid-row: 1; }
}
@media (min-width: 901px) {
  .more { display: contents; }
  .more > summary { display: none; }
}
` + tabbarCSS + `</style>
</head>
<body>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/cleanup">Cleanup</a></h1>
<div class="subs"><a class="sub" href="/calendar">Calendar</a><a class="sub" href="/history">History</a><a class="sub" href="/logs">Logs</a></div>
<a class="swap" href="/calendar" aria-hidden="true" tabindex="-1"></a>
</div>
{{if not .Off}}<div class="stat">
<div><b>{{.Queued}}</b><span>Queued</span></div>
<div class="wide"><b>{{.ToFree}}</b><span>To free</span></div>
<div><b>{{.NextOut}}</b><span>Next out</span></div>
</div>{{end}}
</div></div>

{{if .Off}}
<main class="layout" style="display:block"><div class="empty">Cleanup is off. Set <code>SEERR_URL</code> and <code>SEERR_API_KEY</code> to turn it on (it also needs Plex and Sonarr).</div></main>
{{else if .Overview}}
<main class="ov">
{{if .Err}}<div class="alert">Last run failed: {{.Err}}</div>{{end}}
{{if .MaintErr}}<div class="alert">Couldn't read Maintainerr for the comparison: {{.MaintErr}}</div>{{end}}
{{if not .Ran}}<div class="empty" style="margin-bottom:1.1rem">The first run starts a minute after controllarr does.</div>{{end}}
<div class="cols">
{{range .Cards}}<a class="ccard" href="/cleanup?c={{.ID}}">
  <div class="fan">{{with index_first .Posters}}<div class="glow" style="background-image:url('/history/poster?key={{.}}')"></div>{{end}}{{range .Posters}}<img src="/history/poster?key={{.}}" alt="" loading="lazy">{{else}}<span class="none">Nothing queued</span>{{end}}</div>
  <div class="cbody">
    <h3>{{.Name}}</h3>
    <p>{{.Blurb}}</p>
    <div class="cstats">
      <div><b>{{.Count}}</b><span>Queued</span></div>
      <div><b>{{.Size}}</b><span>Size</span></div>
      <div><b>{{.NextOut}}</b><span>Next out</span></div>
    </div>
  </div>
  <div class="cfoot"><span>{{.Foot}}</span><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12h14M13 6l6 6-6 6"/></svg></div>
</a>{{end}}
</div>
<div class="strip">
<span class="st"><i class="dot shadow"></i>Shadow mode — nothing is deleted</span>
{{if .HasMaint}}{{if .MaintErr}}<span class="st"><i class="dot bad"></i>Couldn't read Maintainerr</span>
{{else if .Ran}}{{if .Differences}}<a class="st" href="/cleanup?c=diff"><i class="dot bad"></i>{{.Differences}} not like Maintainerr</a>{{else}}<span class="st"><i class="dot ok"></i>Same as Maintainerr</span>{{end}}{{end}}{{end}}
<a class="st" href="/cleanup?c=kept"><i class="dot"></i>Kept: {{.KeptCount}}</a>
{{if .Ran}}<span class="faint">Last run {{.LastRun}}{{if .NextRun}} · next {{.NextRun}}{{end}}</span>{{end}}
<form method="post" action="/cleanup/run"><input type="hidden" name="back" value="{{.Back}}"><button class="btn">Run now</button></form>
</div>
</main>
{{else}}
<div class="layout">
<aside class="side">
<a class="back" href="/cleanup"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M19 12H5M11 6l-6 6 6 6"/></svg>All collections</a>
<h3>Collections</h3>
<nav class="opts">
{{range .Opts}}{{if eq .ID "kept"}}<div class="gap"></div>{{end}}<a href="/cleanup?c={{.ID}}" class="{{if .On}}on{{end}}{{if .Warn}} warn{{end}}">{{.Label}}<small>{{.Count}}</small></a>
{{end}}</nav>
<details class="more" open>
<summary><span>{{if .Col}}Rules &amp; add by hand{{else}}Status{{end}}</span>{{if .Err}}<em class="bad">last run failed</em>{{else if and .HasMaint (not .MaintErr) .Ran}}{{if .Differences}}<em class="bad">{{.Differences}} not like Maintainerr</em>{{else}}<em class="ok">same as Maintainerr</em>{{end}}{{else}}<em>shadow mode</em>{{end}}</summary>
{{with .Col}}
<h3>Qualifies when</h3>
<ol class="rules">{{range .Rules}}<li>{{if .Op}}<em class="{{.Op}}">{{.Op}}</em>{{end}}{{.Label}}</li>{{end}}</ol>
<p class="note">Then it waits {{.Delay}}. {{.Action}}</p>
{{end}}
{{if .Candidates}}<h3>Add by hand</h3>
<form class="add" method="post" action="/cleanup/add"><input type="hidden" name="c" value="{{.Col.ID}}"><input type="hidden" name="back" value="{{.Back}}">
<select name="key">{{range .Candidates}}<option value="{{.ID}}">{{.Label}}</option>{{end}}</select>
<button class="btn">Add to {{.Col.Name}}</button></form>{{end}}
<div class="status">
<div class="st"><i class="dot shadow"></i>Shadow mode — nothing is deleted</div>
{{if .HasMaint}}{{if .MaintErr}}<div class="st"><i class="dot bad"></i>Couldn't read Maintainerr</div>
{{else if .Ran}}{{if .Differences}}<a class="st" href="/cleanup?c=diff"><i class="dot bad"></i>{{.Differences}} not like Maintainerr</a>{{else}}<div class="st"><i class="dot ok"></i>Same as Maintainerr</div>{{end}}{{end}}{{end}}
{{if .Ran}}<div class="faint">Last run {{.LastRun}} · took {{.RunTook}}{{if .NextRun}}<br>Next run {{.NextRun}}{{end}}</div>{{end}}
<form method="post" action="/cleanup/run"><input type="hidden" name="back" value="{{.Back}}"><button class="btn">Run now</button></form>
</div>
</details>
</aside>

<main>
{{if .Err}}<div class="alert">Last run failed: {{.Err}}{{if .Groups}} — showing the run before it.{{end}}</div>{{end}}
{{if .MaintErr}}<div class="alert">Couldn't read Maintainerr for the comparison: {{.MaintErr}}</div>{{end}}
{{$p := .}}
{{if .Grid}}{{range .Groups}}
<h2 class="{{if .Due}}due{{end}}">{{.Head}}<span>{{.Right}}</span></h2>
<div class="grid">
{{range .Rows}}<div class="tile">
  <div class="art">
    <img src="/cleanup/poster?key={{.Key}}" alt="" loading="lazy">
    {{if .Season}}<span class="badge sn">{{.Season}}</span>{{end}}
    <span class="badge left {{if .Due}}due{{end}}">{{if .Due}}Due{{else}}{{.DaysLeft}}d{{end}}</span>
    <div class="shade">
      {{if .Episodes}}<span class="eps">{{.Episodes}} {{if eq .Episodes 1}}episode{{else}}episodes{{end}}</span>{{else}}<span></span>{{end}}
      {{if .Manual}}<form method="post" action="/cleanup/drop"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="c" value="{{.ColID}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="ibtn" title="Take it out again" aria-label="Take out"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><path d="M6 6l12 12M18 6 6 18"/></svg></button></form>
      {{else}}<form method="post" action="/cleanup/keep"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="ibtn" title="Keep: never clean this up" aria-label="Keep"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3.5 5 6.2v5.3c0 4.3 2.9 7.6 7 9 4.1-1.4 7-4.7 7-9V6.2z"/><path d="m9 12 2.2 2.2L15.5 10"/></svg></button></form>{{end}}
    </div>
  </div>
  <div class="tt" title="{{.Title}}">{{.Title}}</div>
  <div class="ts">{{if .Size}}{{.Size}} · {{end}}{{if .Manual}}added by hand{{else}}in since {{.Since}}{{end}}</div>
  {{if .Checks}}<div class="why" tabindex="0">
    <span class="reason {{if not .Match}}no{{end}}">{{.Reason}}</span>
    <div class="pop">
      {{if .Facts}}<ul class="facts">{{range .Facts}}<li>{{.}}</li>{{end}}</ul>{{end}}
      <ul class="checks">{{range .Checks}}<li class="{{if .OK}}y{{else if .Unknown}}u{{end}}"><span>{{if .Op}}<em class="{{.Op}}">{{.Op}}</em>{{end}}{{.Label}}</span></li>{{end}}
      <li class="verdict">{{if .Match}}Qualifies for {{.ColName}}{{else}}Doesn't qualify for {{.ColName}} right now{{end}}</li></ul>
    </div>
  </div>{{end}}
</div>{{end}}
</div>
{{else}}
<div class="empty">{{.Empty}}</div>
{{end}}{{else}}
{{range .Groups}}
<h2 class="{{if .Due}}due{{end}}">{{.Head}}<span>{{.Right}}</span></h2>
<div class="list">
{{range .Rows}}<div class="row">
  {{if .Key}}<img class="poster" src="/history/poster?key={{.Key}}" alt="" loading="lazy">{{else}}<div class="poster"></div>{{end}}
  <div class="what">
    <div class="l1">{{.Title}}{{if .Season}}<span class="sn">{{.Season}}</span>{{end}}</div>
    <div class="l2">
      {{if and (not $p.Kept) (not $p.Diff)}}<span class="d tm {{if .Due}}due{{end}}">{{if .Due}}Due{{else}}{{.DaysLeft}}d left{{end}}</span>{{end}}
      {{if .Note}}<span class="d">{{.Note}}</span>{{else if $p.Kept}}<span class="d">Kept since {{.Since}}</span>{{else}}{{if ne $p.Sel .ColID}}<span class="d">{{.ColName}}</span>{{end}}{{if .Size}}<span class="d">{{.Size}}</span>{{end}}<span class="d">in since {{.Since}}</span>{{end}}
      {{if .Manual}}<span class="tag">added by hand</span>{{end}}
    </div>
  </div>
  {{if .Checks}}<div class="why" tabindex="0">
    <span class="reason {{if not .Match}}no{{end}}">{{.Reason}}</span>
    <div class="pop">
      {{if .Facts}}<ul class="facts">{{range .Facts}}<li>{{.}}</li>{{end}}</ul>{{end}}
      <ul class="checks">{{range .Checks}}<li class="{{if .OK}}y{{else if .Unknown}}u{{end}}"><span>{{if .Op}}<em class="{{.Op}}">{{.Op}}</em>{{end}}{{.Label}}</span></li>{{end}}
      <li class="verdict">{{if .Match}}Qualifies for {{.ColName}}{{else}}Doesn't qualify for {{.ColName}} right now{{end}}</li></ul>
    </div>
  </div>{{else}}<div></div>{{end}}
  <div class="when">{{if $p.Kept}}{{else if $p.Diff}}{{else if .Due}}<b class="due">Due</b><small>{{.LeaveDay}}</small>{{else}}<b>{{.DaysLeft}}</b> {{if eq .DaysLeft 1}}day{{else}}days{{end}}<small>{{.LeaveDay}}</small>{{end}}</div>
  {{if $p.Kept}}<form class="i" method="post" action="/cleanup/unkeep"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="ibtn" title="Undo: let the rules pick it again" aria-label="Undo keep"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 14 4 9l5-5"/><path d="M4 9h10.5a5.5 5.5 0 0 1 0 11H11"/></svg></button></form>
  {{else if $p.Diff}}<div></div>
  {{else if .Manual}}<form class="i" method="post" action="/cleanup/drop"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="c" value="{{.ColID}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="ibtn" title="Take it out again" aria-label="Take out"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><path d="M6 6l12 12M18 6 6 18"/></svg></button></form>
  {{else}}<form class="i" method="post" action="/cleanup/keep"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="ibtn" title="Keep: never clean this up" aria-label="Keep"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3.5 5 6.2v5.3c0 4.3 2.9 7.6 7 9 4.1-1.4 7-4.7 7-9V6.2z"/><path d="m9 12 2.2 2.2L15.5 10"/></svg></button></form>{{end}}
</div>{{end}}
</div>
{{else}}
<div class="empty">{{.Empty}}</div>
{{end}}{{end}}
</main>
</div>
{{end}}
<script>
// phones start with the rules/status folded away; wider screens always show them
if (matchMedia("(max-width: 900px)").matches) document.querySelectorAll("details.more").forEach(function (d) { d.open = false; });
</script>
` + tabbarHTML("/cleanup") + `</body>
</html>`))

// ── Big posters ───────────────────────────────────────────────────────────────
// The collection grid wants more than the 96 px history thumbnails: Plex
// scales the item's own art (the season's, for a season) to 300×450. Kept in
// memory for six hours, so new artwork shows up the same day.

type bigPoster struct {
	img []byte
	at  time.Time
}

var (
	bigPosterMu sync.Mutex
	bigPosters  = map[string]bigPoster{}
)

func handleCleanupPoster(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" || !isAllDigits(key) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	bigPosterMu.Lock()
	p, ok := bigPosters[key]
	bigPosterMu.Unlock()
	if !ok || time.Since(p.at) > 6*time.Hour {
		img, err := fetchBigPoster(key)
		if err != nil {
			http.Redirect(w, r, "/history/poster?key="+key, http.StatusFound)
			return
		}
		p = bigPoster{img, time.Now()}
		bigPosterMu.Lock()
		bigPosters[key] = p
		bigPosterMu.Unlock()
	}
	w.Header().Set("Content-Type", http.DetectContentType(p.img))
	w.Header().Set("Cache-Control", "public, max-age=21600")
	w.Write(p.img)
}

func fetchBigPoster(key string) ([]byte, error) {
	var meta struct {
		MediaContainer struct {
			Metadata []struct {
				Thumb       string `json:"thumb"`
				ParentThumb string `json:"parentThumb"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := plexGetJSON("/library/metadata/"+key, &meta); err != nil {
		return nil, err
	}
	if len(meta.MediaContainer.Metadata) == 0 {
		return nil, fmt.Errorf("not in Plex")
	}
	m := meta.MediaContainer.Metadata[0]
	thumb := m.Thumb
	if thumb == "" {
		thumb = m.ParentThumb // a season without its own art: the show's
	}
	if thumb == "" {
		return nil, fmt.Errorf("no artwork")
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("%s/photo/:/transcode?width=300&height=450&minSize=1&upscale=1&url=%s",
		cfg.PlexURL, url.QueryEscape(thumb)), nil)
	req.Header.Set("X-Plex-Token", cfg.PlexToken)
	return fetchBytes(req)
}
