package main

import (
	"fmt"
	"html/template"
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
	Facts              []cuFact
	Note               string
	Episodes           int
	Show               string // a season's show: Ended | Running
}

// cuRuleGroup is a run of rules joined the same way, read in order: "Any of"
// the first ORs, "And all of" the ANDs after them, then "Or" any OR after that.
type cuRuleGroup struct {
	Head  string
	Items []string
}

func cuRuleGroups(rules []cuCheck) []cuRuleGroup {
	var out []cuRuleGroup
	for i, r := range rules {
		join := r.Op
		if i == 0 {
			join = "or"
		}
		if n := len(out); n == 0 || (join == "and") != (out[n-1].Head == "And all of") {
			head := "Or"
			switch {
			case join == "and":
				head = "And all of"
			case n == 0:
				head = "Any of"
			}
			out = append(out, cuRuleGroup{Head: head})
		}
		out[len(out)-1].Items = append(out[len(out)-1].Items, r.Label)
	}
	if len(out) > 0 && len(out[0].Items) == 1 {
		out[0].Head = "" // a single first rule needs no "Any of"
	}
	return out
}

type cuGroup struct {
	Head, Right string
	Due         bool
	Rows        []cuRow
}

type cuOpt struct {
	ID, Label string
	Hit       bool   // test media: in a collection or qualifies for one
	Tag       string // test media: "12d", "next run", "kept", "2 seasons"
}

type cuSel struct {
	ID, Name, Delay, Action string
	Rules                   []cuCheck
	RuleGroups              []cuRuleGroup
}

type cuCard struct {
	ID, Name, Kind, Blurb string
	Count                 int
	Size, NextOut         string
	Posters               []cuFanPoster
	More                  int  // queued but not on the card
	Kept                  bool // the Kept card: items kept out of every collection
}

// cuFanPoster is one poster on a collection card; Off is its place from the
// middle of the fan, which says how far it moves out on hover, Z its layer
// (the first one on top).
type cuFanPoster struct {
	Key string
	Off float64
	Z   int
}

// cuFanMax is how many posters a card shows: the ones leaving soonest.
const cuFanMax = 9

// cuTestItem is one item on the test page: what the rules saw and which
// checks hold, for the collection it belongs in (or would).
type cuTestItem struct {
	Key, Title, Sub, Status string
	Hit                     bool   // in a collection, or joins one on the next run
	ColID, Name             string // for Delete: the collection whose way it goes, and its full name
	Gone                    bool   // deleted already; Plex lists it until its next scan
	Checks                  []cuCheck
	Facts                   []cuFact
}

type cuTest struct {
	Q, Key        string
	Movies, Shows []cuOpt
	Head          string
	Items         []cuTestItem
	WholeShow     bool // a show with a season not deleted yet: Delete show
}

type cuPage struct {
	Overview                  bool
	Test                      *cuTest
	Grid                      bool // a collection: posters instead of rows
	Cards                     []cuCard
	KeptCount                 int
	Off                       bool
	Ran                       bool
	Sel                       string
	Col                       *cuSel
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
	Deleting                  bool   // cleanup.delete is on
	Msg                       string // what a Delete now did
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

// cuDaysLeft counts calendar days from today to the leave day, so an item that
// leaves on 16 Jan shows 29 days on 18 Dec whatever the time of day it entered.
func cuDaysLeft(due, now time.Time) int {
	d, n := due.Local(), now.Local()
	dd := time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, time.UTC)
	nd := time.Date(n.Year(), n.Month(), n.Day(), 12, 0, 0, 0, time.UTC)
	return int(dd.Sub(nd).Hours() / 24)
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

// cuDueDay is cuDay for a day ahead: "Tomorrow" when it is tomorrow.
// cuLeaveDay is a row's leave day: "Tomorrow", else the weekday and date.
func cuLeaveDay(due, now time.Time) string {
	if cuDaysLeft(due, now) == 1 {
		return "Tomorrow"
	}
	return due.Local().Format("Mon 2 Jan")
}

func cuDueDay(t time.Time) string {
	if !t.IsZero() && cuDaysLeft(t, time.Now()) == 1 {
		return "Tomorrow"
	}
	return cuDay(t)
}

func cuClock(t time.Time) string {
	t = t.Local()
	now := time.Now()
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("2 Jan 15:04")
}

// cuFact is one line of what the rules saw: a short label and its value.
type cuFact struct{ K, V string }

// factLines says in words what the rules saw.
func (it *cleanupItem) factLines() []cuFact {
	f := &it.Facts
	var out []cuFact
	switch {
	case f.SeerrUnknown:
		out = append(out, cuFact{"Requested", "couldn't look it up in Seerr"})
	case len(f.Requesters) > 0:
		out = append(out, cuFact{"Requested", strings.Join(f.Requesters, ", ") + " · " + cuDay(f.RequestDate)})
	default:
		out = append(out, cuFact{"Requested", "nobody"})
	}
	last := ""
	if !f.LastViewedAt.IsZero() {
		last = " · " + cuDay(f.LastViewedAt)
	}
	if it.Kind == "season" {
		out = append(out, cuFact{"Watched", fmt.Sprintf("%d of %d episodes%s", f.ViewedEpisodes, f.Episodes, last)})
		if len(f.AllEpisodesSeenBy) > 0 {
			out = append(out, cuFact{"Seen all", strings.Join(f.AllEpisodesSeenBy, ", ")})
		}
		switch {
		case !f.SonarrSeries:
			out = append(out, cuFact{"Show", "not in Sonarr"})
		case !f.SonarrSeasonListed:
			out = append(out, cuFact{"Show", "Sonarr doesn't list this season"})
		case f.Unaired:
			out = append(out, cuFact{"Show", f.SonarrStatus + " · season still airing"})
		default:
			out = append(out, cuFact{"Show", f.SonarrStatus + " · season finished airing"})
		}
	} else if len(f.SeenBy) > 0 {
		out = append(out, cuFact{"Watched", strings.Join(f.SeenBy, ", ") + last})
	} else {
		out = append(out, cuFact{"Watched", "never"})
	}
	return append(out, cuFact{"Downloaded", cuDay(f.AddDate)})
}

// currentLabels gives a saved result the wording of the rules as they are now:
// the last run is kept on disk with the labels it had then, so a wording or
// name change would otherwise only show after the next run.
func currentLabels(ev evalResult, col *cleanupCollection) evalResult {
	if col == nil || len(ev.Sections) != len(col.sections) {
		return ev
	}
	secs := make([]sectionTrace, len(ev.Sections))
	copy(secs, ev.Sections)
	for i := range secs {
		secs[i].Label = col.sections[i].Label
	}
	ev.Sections = secs
	return ev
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
	if it.Kind == "movie" {
		return withYear(it.Title, it.Year)
	}
	return it.Title
}

func handleCleanup(w http.ResponseWriter, r *http.Request) {
	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	q := r.URL.Query()
	pg := cuPage{Sel: q.Get("c"), HasMaint: conf().MaintainerrURL != "", Deleting: conf().CleanupDelete, Msg: q.Get("msg")}
	q.Del("msg")
	pg.Back = r.URL.Path
	if len(q) > 0 {
		pg.Back += "?" + q.Encode()
	}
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
		pg.LastRun, pg.RunTook = cuClock(run.At), fmt.Sprintf("%d ms", run.Duration.Milliseconds())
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
		return currentLabels(ev, cleanupCol(colID)), ok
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
				Since: cuDay(e.Added), LeaveDay: cuLeaveDay(due, now), Manual: e.Manual}
			row.DaysLeft = cuDaysLeft(due, now)
			row.Due = !now.Before(due)
			if it != nil {
				row.Size = humanSize(it.Size)
				if it.Kind == "season" {
					row.Episodes = it.Facts.Episodes
					row.Show = showState(it)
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
		pg.NextOut = cuDueDay(nextOut)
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
		sel.RuleGroups = cuRuleGroups(sel.Rules)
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
	if pg.Sel == "test" {
		pg.Test = cleanupTest(run, r.URL.Query().Get("key"), r.URL.Query().Get("q"), now)
		render(w, pg)
		return
	}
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
				c.NextOut = cuDueDay(t)
			}
			r := conf().CleanupRules
			switch col.ID {
			case "movies":
				c.Kind = "Movies"
				c.Blurb = fmt.Sprintf("Watched by whoever requested it, or on the server for %d days.", r.MovieAgeDays)
			default:
				c.Kind = "Seasons"
				c.Blurb = "Watched or forgotten seasons. A show that has ended leaves Sonarr with its last season."
			}
			var keys []string
			for _, row := range all { // soonest to leave first
				if row.ColID == col.ID {
					keys = append(keys, row.Key)
				}
			}
			if len(keys) > cuFanMax {
				c.More = len(keys) - cuFanMax
				keys = keys[:cuFanMax]
			}
			// the first poster is in front and the only one shown whole: the next to leave
			for i, k := range keys {
				c.Posters = append(c.Posters, cuFanPoster{Key: k, Off: float64(i) - float64(len(keys)-1)/2, Z: len(keys) - i})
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
			if rows[i].Due != rows[j].Due {
				return rows[i].Due
			}
			if rows[i].DaysLeft != rows[j].DaysLeft {
				return rows[i].DaysLeft < rows[j].DaysLeft
			}
			return rows[i].Title+rows[i].Season < rows[j].Title+rows[j].Season
		})
		// One list, first out first: what's due (shadow mode) under its own
		// header, then everything else in the order it leaves, with no header:
		// the panel and the top stats already give the count and size, and each
		// tile carries its own day.
		for _, row := range rows {
			g := len(pg.Groups) - 1
			if g < 0 || pg.Groups[g].Due != row.Due {
				pg.Groups = append(pg.Groups, cuGroup{Due: row.Due})
				g++
			}
			pg.Groups[g].Rows = append(pg.Groups[g].Rows, row)
		}
		for i := range pg.Groups {
			if g := &pg.Groups[i]; g.Due {
				g.Head = "Due"
				if pg.Deleting {
					g.Right = fmt.Sprintf("%s · deleted on the next run", cuItems(len(g.Rows)))
				} else {
					g.Right = fmt.Sprintf("%s · shadow mode, not deleted", cuItems(len(g.Rows)))
				}
			}
		}
		pg.Empty = "Nothing queued."
		if !pg.Ran {
			pg.Empty = "The first run starts a minute after Controllarr does."
		}
	}
	render(w, pg)
}

// showState is a season's show in a word, for its badge: Ended or Running
// (Sonarr's status); empty when Sonarr says anything else.
func showState(it *cleanupItem) string {
	switch it.Facts.SonarrStatus {
	case "ended":
		return "Ended"
	case "continuing":
		return "Running"
	}
	return ""
}

// cleanupTest builds the test page: every movie and show to pick from, and for
// the picked one (a movie, or each season of a show) its checks. The caller
// holds cleanupMu.
func cleanupTest(run *cleanupRun, key, q string, now time.Time) *cuTest {
	t := &cuTest{Q: q, Key: key}
	if run == nil || run.Snap == nil {
		return t
	}
	for _, it := range run.Snap.Movies {
		hit, tag := cleanupTestState(run, it, now)
		t.Movies = append(t.Movies, cuOpt{ID: it.Key, Label: it.Label(), Hit: hit, Tag: tag})
	}
	shows := map[string]int{} // show key → index in t.Shows
	hits := map[string]int{}  // show key → seasons in or qualifying
	for _, it := range run.Snap.Seasons {
		i, ok := shows[it.ShowKey]
		if !ok {
			label := withYear(it.Title, it.Year)
			i = len(t.Shows)
			shows[it.ShowKey] = i
			t.Shows = append(t.Shows, cuOpt{ID: it.ShowKey, Label: label})
		}
		hit, tag := cleanupTestState(run, it, now)
		o := &t.Shows[i]
		switch {
		case hit:
			o.Hit = true
			hits[it.ShowKey]++
			if n := hits[it.ShowKey]; n == 1 {
				sn := "Specials"
				if it.Season > 0 {
					sn = fmt.Sprintf("S%d", it.Season)
				}
				o.Tag = sn + " · " + tag
			} else {
				o.Tag = fmt.Sprintf("%d seasons", n)
			}
		case tag != "" && !o.Hit && o.Tag == "":
			o.Tag = tag
		}
	}
	for _, l := range [][]cuOpt{t.Movies, t.Shows} {
		sort.Slice(l, func(i, j int) bool { return strings.ToLower(l[i].Label) < strings.ToLower(l[j].Label) })
	}
	if key == "" {
		return t
	}
	for _, it := range run.Snap.Movies {
		if it.Key == key {
			t.Items = append(t.Items, cleanupTestItem(run, it, now))
		}
	}
	var seasons []*cleanupItem
	for _, it := range run.Snap.Seasons {
		if it.ShowKey == key {
			seasons = append(seasons, it)
		}
	}
	sort.Slice(seasons, func(i, j int) bool { return seasons[i].Season < seasons[j].Season })
	for _, it := range seasons {
		if t.Head == "" {
			t.Head = withYear(it.Title, it.Year)
		}
		ti := cleanupTestItem(run, it, now)
		if !ti.Gone {
			t.WholeShow = true
		}
		t.Items = append(t.Items, ti)
	}
	return t
}

// cleanupTestState says, for the test media list, whether an item is in a
// collection or qualifies for one, and a short tag: days left, "next run"
// (qualifies, joins on the next run) or "kept". The caller holds cleanupMu.
func cleanupTestState(run *cleanupRun, it *cleanupItem, now time.Time) (bool, string) {
	if cleanupState.Excluded[it.Key] != nil {
		return false, "kept"
	}
	for _, c := range cleanupCols {
		if c.Seasons != (it.Kind == "season") {
			continue
		}
		if e := cleanupState.Collections[c.ID][it.Key]; e != nil {
			due := dueAt(e, c)
			if !now.Before(due) {
				return true, "due"
			}
			return true, fmt.Sprintf("%dd", cuDaysLeft(due, now))
		}
	}
	for _, c := range cleanupCols {
		if c.Seasons == (it.Kind == "season") && run.Evals[c.ID][it.Key].Match {
			return true, "next run"
		}
	}
	return false, ""
}

func cleanupTestItem(run *cleanupRun, it *cleanupItem, now time.Time) cuTestItem {
	var cols []*cleanupCollection
	for _, c := range cleanupCols {
		if c.Seasons == (it.Kind == "season") {
			cols = append(cols, c)
		}
	}
	// the collection it is in, else one it matches, else the first
	var col *cleanupCollection
	for _, c := range cols {
		if cleanupState.Collections[c.ID][it.Key] != nil {
			col = c
			break
		}
	}
	if col == nil {
		for _, c := range cols {
			if run.Evals[c.ID][it.Key].Match {
				col = c
				break
			}
		}
	}
	if col == nil {
		col = cols[0]
	}
	ti := cuTestItem{Key: it.Key, Title: cuTitle(it, it.Label()), Facts: it.factLines(), ColID: col.ID, Name: it.Label()}
	if it.Kind == "season" {
		ti.Title = seasonTag(it)
	}
	ti.Sub = humanSize(it.Size)
	if it.Kind == "season" {
		ti.Sub = fmt.Sprintf("%d episodes · %s", it.Facts.Episodes, ti.Sub)
	}
	ev, ok := run.Evals[col.ID][it.Key]
	ev = currentLabels(ev, col)
	if ok {
		ti.Checks = cuChecks(ev)
	}
	e := cleanupState.Collections[col.ID][it.Key]
	switch {
	case cleanupState.Handled[it.Key] != nil:
		ti.Gone = true
		ti.Status = "Deleted " + cleanupState.Handled[it.Key].At.Local().Format("Mon 2 Jan, 15:04")
	case cleanupState.Excluded[it.Key] != nil:
		ti.Status = "Kept · never cleaned up"
	case e != nil:
		ti.Hit = true
		due := dueAt(e, col)
		switch n := cuDaysLeft(due, now); {
		case !now.Before(due):
			ti.Status = "In " + col.Name + " · due"
		case n == 0:
			ti.Status = "In " + col.Name + " · leaves today"
		case n == 1:
			ti.Status = "In " + col.Name + " · leaves tomorrow"
		default:
			ti.Status = fmt.Sprintf("In %s · leaves %s, in %d days", col.Name, due.Local().Format("Mon 2 Jan"), n)
		}
		if e.Manual {
			ti.Status += " · added by hand"
		}
	case ev.Match:
		ti.Hit = true
		ti.Status = "Qualifies for " + col.Name + " · joins on the next run"
	case ev.Transient:
		ti.Status = "Doesn't qualify for " + col.Name + " · couldn't check everything"
	default:
		ti.Status = "Doesn't qualify for " + col.Name
	}
	return ti
}

func render(w http.ResponseWriter, pg cuPage) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := cleanupTmpl.Execute(w, pg); err != nil && !clientGone(err) {
		logError("Cleanup: ERROR rendering page — %v", err)
	}
}

var cleanupTmpl = template.Must(template.New("cleanup").Funcs(template.FuncMap{
	"q": url.QueryEscape,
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
<link rel="apple-touch-icon" sizes="1024x1024" href="/apple-touch-icon.png?v=6">
<title>Cleanup</title>
<link rel="icon" type="image/png" sizes="256x256" href="/favicon.png?v=2">
` + faviconLink("/cleanup") + `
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
  font: 15px/1.5 "Inter", ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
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

.layout { max-width: 1200px; margin: 0 auto; }

/* ── collections, rules and status: a closed panel at the top, like History's filters ── */
.filters { background: var(--surface); border: 1px solid rgba(255, 138, 91, .22); border-radius: 10px; padding: 0 1rem; margin-bottom: 1.25rem; transition: border-color .12s; }
.filters:hover, .filters[open] { border-color: rgba(255, 138, 91, .38); }
.filters > summary {
  display: flex; align-items: center; gap: .6rem; padding: .65rem 0; cursor: pointer; list-style: none;
  font-size: .9rem; color: var(--text-dim); -webkit-tap-highlight-color: transparent;
}
.filters > summary::-webkit-details-marker { display: none; }
.filters > summary b { color: var(--accent); font-weight: 600; }
.filters > summary svg.fi { width: 1rem; height: 1rem; color: var(--accent); flex: none; }
.filters > summary em { flex: 1; min-width: 0; text-align: right; font-style: normal; color: var(--accent); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.filters > summary em.ok { color: var(--ok); }
.filters > summary em.bad { color: var(--err); }
.filters > summary .chev { width: 1rem; height: 1rem; color: var(--accent); flex: none; margin-left: auto; transition: transform .15s; }
.filters > summary em + .chev { margin-left: 0; }
.filters[open] > summary .chev { transform: rotate(180deg); }
.filters[open] { padding-bottom: 1rem; }
.filters[open] > summary { border-bottom: 1px solid rgba(255, 138, 91, .16); margin-bottom: .1rem; }
.fgrid { display: block; }
.filters h3 {
  margin: 1.1rem 0 .4rem; padding: 0 .1rem;
  font-size: .68rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase; color: var(--text-faint);
}
.rules { list-style: none; margin: 0; padding: 0 .1rem; font-size: .8rem; line-height: 1.4; color: var(--text-dim); }
.rules li { position: relative; padding: .22rem 0 .22rem .85rem; }
.rules li::before { content: ""; position: absolute; left: .1rem; top: .78em; width: .28rem; height: .28rem; border-radius: 50%; background: var(--text-faint); }
.rgroup + .rgroup { margin-top: .7rem; }
/* on wide screens the rules get two columns' worth of room, their groups side by side */
@media (min-width: 900px) {
  .rgroups { display: grid; grid-template-columns: repeat(auto-fit, minmax(13rem, 1fr)); gap: .7rem 1.75rem; }
  .rgroups .rgroup + .rgroup { margin-top: 0; }
  .qual .add { flex-direction: row; }
  .qual .add select { flex: 1; min-width: 0; }
  .qual .add .btn { flex: none; }
}
.rhd { font-size: .64rem; font-weight: 700; letter-spacing: .07em; text-transform: uppercase; color: var(--accent); margin-bottom: .1rem; padding: 0 .1rem; }
.rules em, .checks em { font-style: normal; font-size: .64rem; font-weight: 700; letter-spacing: .07em; text-transform: uppercase; color: var(--accent); margin-right: .35rem; }
/* what can be done by hand sits under the fixed rules, behind a line */
.manual { margin-top: 1.1rem; border-top: 1px solid var(--line-soft); }
.manual h3 { margin-top: .9rem; }
.after { margin: 0; padding: 0 .1rem; font-size: .8rem; color: var(--text-dim); }
.add { display: flex; flex-direction: column; gap: .4rem; }
.add select {
  width: 100%; background: var(--bg); border: 1px solid var(--line-soft); border-radius: 10px;
  color: var(--text); padding: .4rem .55rem; font-size: .82rem;
}
.add select:focus { outline: none; border-color: var(--accent); }
/* coral all the time; hover fills it in a bit more and goes bold */
.btn {
  background: var(--tint); border: 1px solid var(--tint-line); border-radius: 10px;
  color: var(--accent); padding: .35rem .7rem; font-size: .8rem; font-weight: 500; cursor: pointer;
  transition: background .12s, border-color .12s, text-shadow .12s;
}
.btn:hover, .btn:focus-visible { background: rgba(255, 138, 91, .2); border-color: var(--accent); outline: none;
  text-shadow: .35px 0 0 currentColor, -.35px 0 0 currentColor; } /* bolder without the button changing width */
.dot { width: .45rem; height: .45rem; border-radius: 50%; flex: none; background: var(--text-faint); }
.dot.shadow { background: var(--accent); box-shadow: 0 0 0 3px var(--tint); }
.dot.ok { background: var(--ok); }
.dot.bad { background: var(--err); }

/* ── list ── */
h2 {
  display: flex; justify-content: space-between; align-items: baseline; gap: 1rem;
  font-size: .7rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase;
  color: var(--text-faint); margin: 1.75rem 0 .55rem; padding: 0 .25rem;
}
main > h2:first-child, main > .alert + h2 { margin-top: .35rem; }
h2 span { font-weight: 550; letter-spacing: .02em; text-transform: none; font-variant-numeric: tabular-nums; }
h2.due { color: var(--accent); }
.list { background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px; }
.row {
  display: grid; grid-template-columns: 2.4rem minmax(0, 1fr) minmax(0, 15rem) 4.6rem 2rem; gap: 0 1rem; align-items: center;
  padding: .6rem .9rem; border-top: 1px solid var(--line-soft);
}
.row:first-child { border-top: 0; }
.poster { width: 2.4rem; height: 3.6rem; border-radius: 10px; object-fit: cover; background: var(--surface-2); display: block; }
.what { min-width: 0; }
.l1 { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; font-weight: 600; }
.l1 .sn { font-weight: 450; color: var(--text-dim); }
.l1 .sn::before { content: "·"; margin: 0 .4rem; color: var(--text-faint); }
.l2 { display: flex; flex-wrap: wrap; align-items: center; gap: .3rem .5rem; margin-top: .2rem; font-size: .8rem; line-height: 1.55; color: var(--text-faint); }
.l2 .d + .d::before { content: "·"; margin: 0 .5rem 0 0; }
.l2 .tm { display: none; }
.l2 .tm + .d::before { content: none; }
.tag { display: inline-block; font-size: .66rem; font-weight: 600; line-height: 1; letter-spacing: .03em; padding: .2rem .35rem; border-radius: 10px; background: var(--surface-2); color: var(--text-dim); white-space: nowrap; }

/* the reason: one line; pointing at it (or tapping) opens everything */
.why { position: relative; min-width: 0; outline: none; cursor: default; }
.reason { display: block; font-size: .8rem; color: var(--text-dim); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.reason::before { content: "✓"; color: var(--ok); margin-right: .4rem; font-weight: 700; }
.reason.no::before { content: "?"; color: var(--accent); }
.why:hover .reason, .why:focus .reason { color: var(--text); }
.pop {
  display: none; position: absolute; right: -.4rem; top: calc(100% + .5rem); z-index: 10;
  background: #1d2129; border: 1px solid #2c313c; border-radius: 10px;
  padding: .75rem .9rem; box-shadow: 0 16px 40px rgba(0, 0, 0, .5); font-size: .78rem; line-height: 1.45;
}
.why:hover .pop, .why:focus .pop, .why:focus-within .pop { display: block; }
.row:has(.why:hover), .row:has(.why:focus) { position: relative; z-index: 5; }
/* what the rules saw: small labels on the left, values beside them */
.facts {
  display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: .2rem .8rem; align-items: baseline;
  margin: 0 0 .6rem; padding: 0 0 .65rem; border-bottom: 1px solid #2c313c; color: var(--text);
}
.facts dt { font-size: .64rem; font-weight: 700; letter-spacing: .07em; text-transform: uppercase; color: var(--text-faint); }
.facts dd { margin: 0; min-width: 0; }
/* popovers: one line per fact and per rule, the box as wide as the longest */
.pop { width: max-content; max-width: min(30rem, calc(100vw - 1rem)); }
.pop .facts dd, .pop .checks li span { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.pop .checks li span { min-width: 0; }
.checks { list-style: none; margin: 0; padding: 0; color: var(--text-faint); }
.checks li { display: flex; gap: .45rem; padding: .12rem 0; }
.checks li::before { content: "✗"; color: var(--text-faint); width: .7rem; flex: none; font-weight: 700; }
.checks li.y { color: var(--text); }
.checks em { color: inherit; opacity: .8; }
.checks li.y em { color: var(--accent); opacity: 1; }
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
/* keep: a small pill with the word, not an icon */
.kp {
  border: 0; border-radius: 99px; padding: .28rem .7rem; font: inherit; font-size: .72rem; font-weight: 700; line-height: 1.2;
  letter-spacing: .03em; cursor: pointer; background: var(--surface-2); color: var(--text-dim); transition: background .12s, color .12s;
}
.kp:hover, .kp:focus-visible { background: var(--accent); color: #241109; outline: none; }
.shade .kp { background: rgba(20, 22, 28, .78); color: var(--text); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px); box-shadow: 0 4px 12px rgba(0, 0, 0, .35); }
.shade .kp:hover, .shade .kp:focus-visible { background: var(--accent); color: #241109; }
form.i { margin: 0; display: flex; justify-content: flex-end; }

.alert {
  margin: 0 0 1rem; padding: .55rem .8rem; border-radius: 10px; font-size: .85rem;
  background: rgba(255, 107, 107, .08); border: 1px solid rgba(255, 107, 107, .4); color: #ff9a9a;
}
.empty {
  color: var(--text-faint); padding: 3rem 1rem; text-align: center;
  border: 1px dashed var(--line-soft); border-radius: 10px; font-size: .9rem;
}
.phone-only { display: none; }

/* ── a collection: big posters, season art for seasons ── */
.grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(9.5rem, 1fr)); gap: 1.4rem 1rem; }
.grid + .grid { margin-top: 1.75rem; }
.tile { min-width: 0; position: relative; }
.art { position: relative; aspect-ratio: 2 / 3; border-radius: 10px; overflow: hidden; background: var(--surface-2); border: 1px solid var(--line-soft); }
.art img { display: block; width: 100%; height: 100%; object-fit: cover; }
.badge {
  position: absolute; top: .5rem; padding: .22rem .55rem; border-radius: 99px; font-size: .72rem; font-weight: 700; line-height: 1.2;
  letter-spacing: .03em; white-space: nowrap; box-shadow: 0 4px 12px rgba(0, 0, 0, .35);
}
.badge.left { right: .5rem; background: var(--accent); color: #241109; font-variant-numeric: tabular-nums; }
.badge.left.due { background: var(--err); color: #2a0b0b; }
/* a season's show: Ended (white ring) or Running (green ring), top-left */
.badge.show { left: .5rem; background: rgba(20, 22, 28, .82); color: var(--text); box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--text) 35%, transparent), 0 4px 12px rgba(0, 0, 0, .35); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px); }
.badge.show.run { color: var(--ok); box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--ok) 55%, transparent), 0 4px 12px rgba(0, 0, 0, .35); }
.tag.show { color: var(--text); }
.tag.show.run { color: var(--ok); }
/* the popover's title: the name, and the season beside it */
.ptitle { margin: 0 0 .55rem; font-size: .9rem; font-weight: 650; color: var(--text); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.ptitle span { margin-left: .5rem; font-size: .78rem; font-weight: 550; color: var(--text-dim); }
.shade {
  position: absolute; left: 0; right: 0; bottom: 0; display: flex; flex-direction: column; align-items: stretch; gap: .35rem;
  padding: 2.2rem .5rem .5rem; background: linear-gradient(to bottom, rgba(10, 11, 15, 0), rgba(10, 11, 15, .85));
  opacity: 0; transition: opacity .15s;
}
.art:hover .shade, .art:focus-within .shade { opacity: 1; }
.shade form { margin: 0; }
.shade .ibtn { background: rgba(20, 22, 28, .8); color: var(--text); }
.shade .ibtn:hover { background: var(--accent); color: #241109; }
/* keep (or take out) bottom-left, delete bottom-right */
.shade .sacts { display: flex; gap: .35rem; align-items: center; justify-content: space-between; }
/* delete: red outline and text, filled red on hover */
.kp.del, .shade .kp.del { background: transparent; color: var(--err); box-shadow: inset 0 0 0 1px var(--err); }
.shade .kp.del { background: rgba(20, 22, 28, .78); box-shadow: inset 0 0 0 1px var(--err), 0 4px 12px rgba(0, 0, 0, .35); }
.kp.del:hover, .kp.del:focus-visible, .shade .kp.del:hover, .shade .kp.del:focus-visible { background: var(--err); color: #2a0b0b; }
.tdel { margin: 0 0 0 auto; flex: none; }
/* Delete show sits after the season count in a show's heading, on one line
   however long the title (a show has no per-season Delete here) */
h2 .hr { display: flex; align-items: center; gap: .75rem; flex: none; white-space: nowrap; }
h2 .hr form { margin: 0; }
h2 .kp { text-transform: none; }
.alert.note { background: var(--tint); border-color: color-mix(in srgb, var(--accent) 45%, transparent); color: var(--text); }
.eps { font-size: .72rem; color: var(--text); font-weight: 600; }
.tt { margin-top: .55rem; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.tsn { font-size: .82rem; color: var(--text-dim); margin-top: .05rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.ts { font-size: .76rem; color: var(--text-faint); margin-top: .05rem; font-variant-numeric: tabular-nums; }
/* under a poster: the leave day on the left, the size against the right edge */
.tmeta { display: flex; align-items: baseline; justify-content: space-between; gap: .5rem; margin-top: .15rem; }
.tday { min-width: 0; color: var(--text-dim); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.tsz { flex: none; }
.nq { color: var(--accent); }
/* pointing at a poster (or tapping it) opens the rule checks in a popover beside it;
   it hangs off the tile, so it scrolls with the page instead of being moved by script */
.art { outline: none; }
.art:focus-visible { border-color: var(--tint-line); }
.art .badge, .art .shade { z-index: 2; }
/* until it is placed, a hidden popover lines up with its tile's right edge
   (not left), so one on the right-hand column can't widen the page */
.tpop {
  display: block; position: absolute; left: auto; top: 0; right: 0;
  opacity: 0; visibility: hidden; pointer-events: none; transform: translateY(4px);
  transition: opacity .14s, visibility .14s, transform .14s;
}
.art:focus-within ~ .tpop { opacity: 1; visibility: visible; transform: none; }
@media (hover: hover) { .art:hover ~ .tpop { opacity: 1; visibility: visible; transform: none; } }
/* no lines: more room under the title and between the facts and the rules */
.tpop .ptitle { margin-bottom: .9rem; }
.tpop .facts { border-bottom: 0; padding-bottom: 0; margin-bottom: 1rem; }
.why.up .pop { top: auto; bottom: calc(100% + .5rem); }
@media (hover: none) { .shade { opacity: 1; background: linear-gradient(to bottom, rgba(10, 11, 15, 0), rgba(10, 11, 15, .7)); } }

/* ── overview: one big card per collection ── */
.ov { max-width: 1200px; margin: 0 auto; }
/* the collections share the width: two, or three with Kept */
main.ov.home { max-width: none; }
.cols { display: grid; grid-template-columns: repeat(auto-fit, minmax(18rem, 1fr)); gap: 1.1rem; }
.ccard {
  position: relative; display: flex; flex-direction: column; overflow: hidden; text-decoration: none; cursor: pointer;
  background: linear-gradient(rgba(255, 138, 91, .035), rgba(255, 138, 91, .035)), var(--surface); /* a slight orange hue, even all over */
  border: 1px solid var(--line-soft); border-radius: 10px;
  transition: border-color .15s;
}
.ccard:hover, .ccard:focus-within { border-color: var(--tint-line); }
.ccard h3 a { color: inherit; text-decoration: none; outline: none; }
/* the posters leaving soonest, fanned (the first one in front, whole), the
   rest as "+N"; on hover each moves out from the middle, however many there
   are. */
.fan {
  --pw: 5.4rem; position: relative; height: 11.5rem; display: flex; align-items: center; justify-content: center;
  padding: 0 2.2rem; overflow: hidden; /* room to fan out into */
}
.fan span { position: relative; display: flex; justify-content: flex-end; /* each one peeks out to the right of the one before */
  flex: 0 1 calc(var(--pw) - 2rem); min-width: 0; transition: transform .22s ease; }
.fan span:first-of-type { flex: none; width: var(--pw); }
.fan img { flex: none; }
.ccard:hover .fan span, .ccard:focus-within .fan span { transform: translateX(calc(var(--o) * .4rem)); }
.fan .more { position: absolute; z-index: 20; right: .7rem; bottom: .6rem; font-style: normal; font-size: .72rem; font-weight: 600; color: var(--accent);
  background: rgba(20, 22, 28, .8); border: 1px solid var(--tint-line); border-radius: 99px; padding: .1rem .45rem; font-variant-numeric: tabular-nums; }
.fan img {
  display: block; width: var(--pw); height: calc(var(--pw) * 1.5); object-fit: cover; border-radius: 10px;
  box-shadow: 0 8px 22px rgba(0, 0, 0, .55); background: var(--surface-2);
}
.fan .none { color: var(--text-faint); font-size: .85rem; }
.cbody { position: relative; padding: .2rem 1.3rem 1.2rem; flex: 1; display: flex; flex-direction: column; }
.cbody .cfoot { margin-top: auto; }
.ck { font-size: .66rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase; color: var(--text-faint); }
.ccard h3 { display: flex; align-items: center; justify-content: space-between; gap: .8rem; margin: .1rem 0 .3rem; font-size: 1.3rem; font-weight: 700; letter-spacing: -.01em; color: var(--accent); }
/* how many: a pill at the right end of the name */
.ccard h3 .n { flex: none; font-size: .78rem; font-weight: 650; color: var(--accent); background: var(--tint); border-radius: 99px; padding: .1rem .6rem; font-variant-numeric: tabular-nums; letter-spacing: 0; }
.ccard p { margin: 0 0 1rem; color: var(--text-dim); font-size: .85rem; line-height: 1.45; }
/* next out on the left, the size on the right, under a line */
.cfoot { display: flex; justify-content: space-between; gap: 1rem; padding-top: .75rem; border-top: 1px solid var(--line-soft);
  font-size: .85rem; color: var(--text-dim); font-variant-numeric: tabular-nums; }
.cfoot b { color: var(--text); font-weight: 600; }
/* last run and the two actions: a quiet line at the bottom of the screen
   (under the cards when they run longer), no box */
body:has(main.home) { min-height: 100vh; min-height: 100dvh; display: flex; flex-direction: column; }
@media (min-width: 901px) { body:has(main.home) { padding-bottom: 1.25rem; } }
main.home { flex: 1; width: 100%; display: flex; flex-direction: column; }
.strip { display: flex; flex-wrap: wrap; align-items: center; gap: .5rem 1.4rem; margin: auto .2rem 0; padding-top: 1.4rem; font-size: .8rem; color: var(--text-dim); }
.strip .btn { padding: .28rem .65rem; font-size: .78rem; }
.strip .st { display: flex; align-items: center; gap: .5rem; text-decoration: none; }
.strip a.st:hover { color: var(--accent); }
.strip a.st.kept { color: var(--text-faint); }
.strip a.st.kept:hover { color: var(--accent); }
.strip .faint { color: var(--text-faint); }
.strip .acts { display: flex; gap: .5rem; margin-left: auto; }
.strip form { margin: 0; }
a.btn { text-decoration: none; display: inline-block; }

/* ── test media ── */
.test { display: grid; grid-template-columns: 30rem minmax(0, 1fr); gap: 2rem; align-items: start; }
.picker { position: sticky; top: 1rem; }
.search {
  width: 100%; background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px;
  color: var(--text); padding: .55rem .8rem; font-size: .95rem;
}
.search:focus { outline: none; border-color: var(--accent); }
.pcols { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: .8rem; margin-top: .8rem; }
.pcols h2 { margin: 0 0 .4rem; }
.plist { position: relative; list-style: none; margin: 0; padding: .3rem; height: calc(100vh - 14rem); min-height: 14rem; overflow-y: auto; background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px; }
.plist a { display: flex; align-items: baseline; gap: .5rem; padding: .28rem .5rem; border-radius: 10px; font-size: .84rem; color: var(--text-faint); text-decoration: none; }
.plist .lb { flex: 1; min-width: 0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.plist a::before { content: ""; flex: none; width: .45rem; height: .45rem; border-radius: 50%; align-self: center; }
.plist a.hit { color: var(--text); }
.plist a.hit::before { background: var(--accent); }
.plist small { flex: none; font-size: .72rem; color: var(--text-faint); font-variant-numeric: tabular-nums; }
.plist a.hit small { color: var(--accent); }
.plist a.on, .plist a.on small { color: var(--accent); }
.plist a:hover { background: var(--surface-2); color: var(--text); }
.plist a.on { background: var(--tint); color: var(--accent); font-weight: 550; }
.plist .none { padding: .5rem; font-size: .8rem; color: var(--text-faint); }
.tres h2:first-child { margin-top: .35rem; }
.tcards { display: grid; grid-template-columns: repeat(auto-fill, minmax(22rem, 1fr)); gap: 1rem; }
.tcard { display: flex; gap: 1rem; padding: .9rem; background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px; font-size: .8rem; line-height: 1.45; }
.tcard.hit { border-color: var(--tint-line); }
.tcard > img { width: 6rem; height: 9rem; flex: none; object-fit: cover; border-radius: 10px; background: var(--surface-2); }
.tcard .tb { min-width: 0; flex: 1; }
/* title and year wrap on the left; Delete stays in the top-right corner */
.thd { display: flex; align-items: flex-start; gap: .6rem; }
.tnm { display: flex; flex-wrap: wrap; align-items: baseline; gap: .1rem .6rem; min-width: 0; flex: 1; }
.tcard .tt { margin: 0; font-size: .95rem; font-weight: 600; }
.tcard .ts { color: var(--text-faint); }
.tstat { display: inline-block; margin: .45rem 0 .8rem; padding: .12rem .6rem; border-radius: 99px; font-size: .74rem; font-weight: 600;
  color: var(--text-dim); background: var(--surface-2); }
.tcard.hit .tstat { color: var(--accent); background: var(--tint); }
/* what the rules saw: one fact a line, the label on the left, the value on the right */
.tfacts { display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: .35rem 1rem; align-items: baseline; margin: 0 0 .85rem; padding-bottom: .85rem; border-bottom: 1px solid var(--line-soft); }
.tfacts div { display: contents; }
.tfacts dt { font-size: .62rem; font-weight: 700; letter-spacing: .07em; text-transform: uppercase; color: var(--text-faint); }
.tfacts dd { margin: 0; min-width: 0; color: var(--text); text-align: right; }
.tcard .checks li { padding: .08rem 0; }

@media (max-width: 900px) {
  .grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 1.2rem .9rem; }
}
@media (max-width: 1000px) {
  .test { grid-template-columns: minmax(0, 1fr); }
  .picker { position: static; }
  .plist { height: 15rem; }
  .cols { grid-template-columns: minmax(0, 1fr); }
  .fan { height: 9.5rem; }
  .fan { --pw: 4.6rem; }
}
@media (max-width: 900px) {
  html { font-size: 17px; }
  /* Test media: Movies above Shows, full width, so titles aren't cut to "The L…" */
  .pcols { grid-template-columns: minmax(0, 1fr); gap: 1rem; }
  .plist { height: 12rem; }
  .strip .acts { margin-left: 0; }
  .tcards { grid-template-columns: minmax(0, 1fr); }
  .tcard > img { width: 4.5rem; height: 6.75rem; }
  body { font-size: 16px; }
  .sub + .sub { display: none; }
  .swap { display: block; position: absolute; inset: -.4rem -.6rem; -webkit-tap-highlight-color: transparent; }
  .stat { gap: 1.1rem; }
  .filters { margin-bottom: .75rem; }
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
  .pop { left: -3.4rem; right: auto; max-width: calc(100vw - 2.5rem); }
  form.i { grid-column: 3; grid-row: 1; }
}
` + tabbarCSS + `</style>
</head>
<body>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/cleanup">Cleanup</a></h1>
<div class="subs"><a class="sub" href="/calendar">Calendar</a><a class="sub" href="/history">History</a><a class="sub" href="/logs">Logs</a><a class="sub" href="/settings">Settings</a></div>
<a class="swap" href="/calendar" aria-hidden="true" tabindex="-1"></a>
</div>
{{if not .Off}}<div class="stat">
<div><b>{{.Queued}}</b><span>Queued</span></div>
<div class="wide"><b>{{.ToFree}}</b><span>To free</span></div>
<div><b>{{.NextOut}}</b><span>Next out</span></div>
</div>{{end}}
</div></div>

{{if or .Off .Test .Overview}}<aside class="side rail navonly">` + railHead("/cleanup") + `</aside>{{end}}
{{if .Off}}
<main class="layout" style="display:block"><div class="empty">Cleanup is off. Set <code>seerr.url</code> in settings.json and <code>SEERR_API_KEY</code> in the env to turn it on (it also needs Plex and Sonarr).</div></main>
{{else if .Test}}{{with .Test}}{{$show := .Head}}
<main class="ov">
<div class="test">
<div class="picker">
<input id="q" class="search" type="search" placeholder="Search movies and shows" value="{{.Q}}" autocomplete="off" {{if not .Key}}autofocus{{end}}>
<div class="pcols">
<div><h2>Movies<span class="n">{{len .Movies}}</span></h2><ul class="plist">{{$k := .Key}}{{range .Movies}}<li><a href="/cleanup?c=test&amp;key={{.ID}}" class="{{if eq .ID $k}}on{{end}}{{if .Hit}} hit{{end}}"><span class="lb">{{.Label}}</span>{{if .Tag}}<small>{{.Tag}}</small>{{end}}</a></li>{{end}}<li class="none" hidden>No match</li></ul></div>
<div><h2>Shows<span class="n">{{len .Shows}}</span></h2><ul class="plist">{{range .Shows}}<li><a href="/cleanup?c=test&amp;key={{.ID}}" class="{{if eq .ID $k}}on{{end}}{{if .Hit}} hit{{end}}"><span class="lb">{{.Label}}</span>{{if .Tag}}<small>{{.Tag}}</small>{{end}}</a></li>{{end}}<li class="none" hidden>No match</li></ul></div>
</div>
</div>
<div class="tres" id="r">
{{if $.Msg}}<div class="alert note">{{$.Msg}}</div>{{end}}
{{if .Items}}{{if .Head}}<h2>{{.Head}}<span class="hr">{{len .Items}} {{if eq (len .Items) 1}}season{{else}}seasons{{end}}{{if .WholeShow}}<form method="post" action="/cleanup/delete-show" onsubmit="return confirm({{printf "Delete all of %s? The whole show is deleted from Sonarr with all its files (no new seasons either), marked deleted in Seerr and removed from Plex." .Head}})"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="back" value="{{$.Back}}"><button class="kp del" title="Delete the whole show everywhere, now">Delete show</button></form>{{end}}</span></h2>{{end}}
<div class="tcards">
{{range .Items}}<div class="tcard {{if .Hit}}hit{{end}}">
  <img src="/cleanup/poster?key={{.Key}}&amp;v=` + posterVersion + `" alt="" loading="lazy">
  <div class="tb">
    <div class="thd"><div class="tnm"><span class="tt">{{.Title}}</span><span class="ts">{{.Sub}}</span></div>{{if and $.Deleting (not .Gone) (not $show)}}<form class="tdel" method="post" action="/cleanup/delete" onsubmit="return confirm({{printf "Delete %s now? Its files are removed from disk and it's marked deleted in Seerr." .Name}})"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="c" value="{{.ColID}}"><input type="hidden" name="any" value="1"><input type="hidden" name="back" value="{{$.Back}}"><button class="kp del" title="Delete now: its files are removed from disk">Delete</button></form>{{end}}</div>
    <div class="tstat">{{.Status}}</div>
    {{if .Facts}}<dl class="tfacts">{{range .Facts}}<div><dt>{{.K}}</dt><dd>{{.V}}</dd></div>{{end}}</dl>{{end}}
    <ul class="checks">{{range .Checks}}<li class="{{if .OK}}y{{else if .Unknown}}u{{end}}"><span>{{if .Op}}<em class="{{.Op}}">{{.Op}}</em>{{end}}{{.Label}}</span></li>{{end}}</ul>
  </div>
</div>{{end}}
</div>
{{else if .Key}}<div class="empty">Not in Plex as of the last run.</div>
{{else if or .Movies .Shows}}<div class="empty">Pick a movie or show to see which rules it meets.</div>
{{else}}<div class="empty">Nothing to test until the first run is done.</div>{{end}}
</div>
</div>
</main>
{{end}}{{else if .Overview}}
<main class="ov home">
{{if .Err}}<div class="alert">Last run failed: {{.Err}}</div>{{end}}
{{if .MaintErr}}<div class="alert">Couldn't read Maintainerr for the comparison: {{.MaintErr}}</div>{{end}}
{{if not .Ran}}<div class="empty" style="margin-bottom:1.1rem">The first run starts a minute after Controllarr does.</div>{{end}}
<div class="cols">
{{range .Cards}}<div class="ccard" data-href="/cleanup?c={{.ID}}">
  <div class="fan">{{range .Posters}}<span style="--o: {{.Off}}; z-index: {{.Z}}"><img src="/cleanup/poster?key={{.Key}}&amp;v=` + posterVersion + `" alt="" loading="lazy"></span>{{else}}<span class="none">Nothing queued</span>{{end}}{{if .More}}<em class="more">+{{.More}}</em>{{end}}</div>
  <div class="cbody">
    <h3><a href="/cleanup?c={{.ID}}">{{.Name}}</a><span class="n">{{.Count}}</span></h3>
    <p>{{.Blurb}}</p>
    <div class="cfoot"><span>{{if .Kept}}Last kept{{else}}Next out{{end}} <b>{{.NextOut}}</b></span><span>{{.Size}}</span></div>
  </div>
</div>{{end}}
</div>
<div class="strip">
{{if and .HasMaint .Ran (not .MaintErr) .Differences}}<a class="st" href="/cleanup?c=diff"><i class="dot bad"></i>{{.Differences}} not like Maintainerr</a>{{end}}
{{if .Ran}}<span class="faint">Last run {{.LastRun}} in {{.RunTook}}{{if .NextRun}} · next {{.NextRun}}{{end}}{{if not .Deleting}} · shadow mode, nothing is deleted{{end}}</span>{{end}}
{{if .KeptCount}}<a class="st kept" href="/cleanup?c=kept">{{.KeptCount}} kept</a>{{end}}
<div class="acts"><form method="post" action="/cleanup/run"><input type="hidden" name="back" value="{{.Back}}"><button class="btn">Run now</button></form><a class="btn" href="/cleanup?c=test">Test media</a></div>
</div>
</main>
{{else}}
<div class="layout">
<aside class="side rail navonly">` + railHead("/cleanup") + `</aside>
<main>
{{if .Col}}<details class="filters">
<summary><svg class="fi" viewBox="0 0 16 16" aria-hidden="true"><path d="M2.5 4h11M4.5 8h7M6.5 12h3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg><b>{{.Col.Name}}</b>{{if .Err}}<em class="bad">last run failed</em>{{else if and .HasMaint (not .MaintErr) .Ran}}{{if .Differences}}<em class="bad">{{.Differences}} not like Maintainerr</em>{{else}}<em class="ok">same as Maintainerr</em>{{end}}{{else if not $.Deleting}}<em>shadow mode</em>{{end}}<svg class="chev" viewBox="0 0 16 16" aria-hidden="true"><path d="M4.5 6.5 8 10l3.5-3.5" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg></summary>
<div class="fgrid">{{with .Col}}
<div class="fg qual"><h3>Qualifies when</h3>
<div class="rgroups">{{range .RuleGroups}}<div class="rgroup">{{if .Head}}<div class="rhd">{{.Head}}</div>{{end}}<ul class="rules">{{range .Items}}<li>{{.}}</li>{{end}}</ul></div>{{end}}</div>
<div class="manual"><h3>Then</h3><p class="after">Deleted {{.Delay}} after it qualifies.</p></div>
{{if $.Candidates}}<div class="manual"><h3>Add by hand</h3>
<form class="add" method="post" action="/cleanup/add"><input type="hidden" name="c" value="{{.ID}}"><input type="hidden" name="back" value="{{$.Back}}">
<select name="key">{{range $.Candidates}}<option value="{{.ID}}">{{.Label}}</option>{{end}}</select>
<button class="btn">Add to {{.Name}}</button></form></div>{{end}}</div>
{{end}}</div>
</details>{{end}}
{{if .Msg}}<div class="alert note">{{.Msg}}</div>{{end}}
{{if .Err}}<div class="alert">Last run failed: {{.Err}}{{if .Groups}} — showing the run before it.{{end}}</div>{{end}}
{{if .MaintErr}}<div class="alert">Couldn't read Maintainerr for the comparison: {{.MaintErr}}</div>{{end}}
{{$p := .}}
{{if .Grid}}{{range .Groups}}
{{if .Head}}<h2 class="{{if .Due}}due{{end}}">{{.Head}}<span>{{.Right}}</span></h2>{{end}}
<div class="grid">
{{range .Rows}}<div class="tile">
  <div class="art" tabindex="0">
    <img src="/cleanup/poster?key={{.Key}}&amp;v=` + posterVersion + `" alt="" loading="lazy">
    <span class="badge left {{if .Due}}due{{end}}">{{if .Due}}Due{{else if eq .DaysLeft 0}}Today{{else}}{{.DaysLeft}}d{{end}}</span>
    {{if .Show}}<span class="badge show {{if eq .Show "Running"}}run{{end}}" title="{{if eq .Show "Running"}}Still running: the show stays in Sonarr for its next season{{else}}Ended: the show leaves Sonarr with its last season{{end}}">{{.Show}}</span>{{end}}
    <div class="shade">
      {{if .Episodes}}<span class="eps">{{.Episodes}} {{if eq .Episodes 1}}episode{{else}}episodes{{end}}</span>{{end}}
      <div class="sacts">
        {{if .Manual}}<form method="post" action="/cleanup/drop"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="c" value="{{.ColID}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="kp" title="Take it out again">Take out</button></form>
        {{else}}<form method="post" action="/cleanup/keep"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="kp" title="Keep: never clean this up">Keep</button></form>{{end}}
        {{if $p.Deleting}}<form method="post" action="/cleanup/delete" onsubmit="return confirm({{printf "Delete %s%s now? Its files are removed from disk." .Title (or (and .Season (printf " — %s" .Season)) "")}})"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="c" value="{{.ColID}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="kp del" title="Delete now: its files are removed from disk">Delete</button></form>{{end}}
      </div>
    </div>
  </div>
  {{if .Checks}}<div class="pop tpop" role="tooltip">
    <div class="ptitle">{{.Title}}{{if .Season}}<span>{{.Season}}</span>{{end}}</div>
    {{if .Facts}}<dl class="facts">{{range .Facts}}<dt>{{.K}}</dt><dd>{{.V}}</dd>{{end}}</dl>{{end}}
    <ul class="checks">{{range .Checks}}<li class="{{if .OK}}y{{else if .Unknown}}u{{end}}"><span>{{if .Op}}<em class="{{.Op}}">{{.Op}}</em>{{end}}{{.Label}}</span></li>{{end}}
    {{if not .Match}}<li class="verdict">Doesn't qualify right now</li>{{end}}</ul>
  </div>{{end}}
  <div class="tt" title="{{.Title}}">{{.Title}}</div>
  {{if .Season}}<div class="tsn">{{.Season}}</div>{{end}}
  <div class="ts tmeta"><span class="tday">{{if not .Due}}{{.LeaveDay}}{{end}}{{if .Manual}}{{if not .Due}} · {{end}}added by hand{{end}}{{if and .Checks (not .Match)}}{{if or (not .Due) .Manual}} · {{end}}<span class="nq" title="Doesn't qualify right now">doesn't qualify</span>{{end}}</span>{{if .Size}}<span class="tsz">{{.Size}}</span>{{end}}</div>
</div>{{end}}
</div>
{{else}}
<div class="empty">{{.Empty}}</div>
{{end}}{{else}}
{{range .Groups}}
<h2 class="{{if .Due}}due{{end}}">{{.Head}}<span>{{.Right}}</span></h2>
<div class="list">
{{range .Rows}}<div class="row">
  {{if .Key}}<img class="poster" src="/history/poster?key={{.Key}}&amp;v=` + posterVersion + `" alt="" loading="lazy">{{else}}<div class="poster"></div>{{end}}
  <div class="what">
    <div class="l1">{{.Title}}{{if .Season}}<span class="sn">{{.Season}}</span>{{end}}</div>
    <div class="l2">
      {{if and (not $p.Kept) (not $p.Diff)}}<span class="d tm {{if .Due}}due{{end}}">{{if .Due}}Due{{else if eq .DaysLeft 0}}today{{else}}{{.DaysLeft}}d left{{end}}</span>{{end}}
      {{if .Note}}<span class="d">{{.Note}}</span>{{else if $p.Kept}}<span class="d">Kept since {{.Since}}</span>{{else}}{{if ne $p.Sel .ColID}}<span class="d">{{.ColName}}</span>{{end}}{{if .Size}}<span class="d">{{.Size}}</span>{{end}}{{end}}
      {{if .Show}}<span class="tag show {{if eq .Show "Running"}}run{{end}}">{{.Show}}</span>{{end}}
      {{if .Manual}}<span class="tag">added by hand</span>{{end}}
    </div>
  </div>
  {{if .Checks}}<div class="why" tabindex="0">
    <span class="reason {{if not .Match}}no{{end}}">{{.Reason}}</span>
    <div class="pop">
      {{if .Facts}}<dl class="facts">{{range .Facts}}<dt>{{.K}}</dt><dd>{{.V}}</dd>{{end}}</dl>{{end}}
      <ul class="checks">{{range .Checks}}<li class="{{if .OK}}y{{else if .Unknown}}u{{end}}"><span>{{if .Op}}<em class="{{.Op}}">{{.Op}}</em>{{end}}{{.Label}}</span></li>{{end}}
      <li class="verdict">{{if .Match}}Qualifies for {{.ColName}}{{else}}Doesn't qualify for {{.ColName}} right now{{end}}</li></ul>
    </div>
  </div>{{else}}<div></div>{{end}}
  <div class="when">{{if $p.Kept}}{{else if $p.Diff}}{{else if .Due}}<b class="due">Due</b><small>{{.LeaveDay}}</small>{{else if eq .DaysLeft 0}}<b class="due">Today</b><small>{{.LeaveDay}}</small>{{else}}<b>{{.DaysLeft}}</b> {{if eq .DaysLeft 1}}day{{else}}days{{end}}<small>{{.LeaveDay}}</small>{{end}}</div>
  {{if $p.Kept}}<form class="i" method="post" action="/cleanup/unkeep"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="ibtn" title="Undo: let the rules pick it again" aria-label="Undo keep"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 14 4 9l5-5"/><path d="M4 9h10.5a5.5 5.5 0 0 1 0 11H11"/></svg></button></form>
  {{else if $p.Diff}}<div></div>
  {{else if .Manual}}<form class="i" method="post" action="/cleanup/drop"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="c" value="{{.ColID}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="ibtn" title="Take it out again" aria-label="Take out"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><path d="M6 6l12 12M18 6 6 18"/></svg></button></form>
  {{else}}<form class="i" method="post" action="/cleanup/keep"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="back" value="{{$p.Back}}"><button class="kp" title="Keep: never clean this up">Keep</button></form>{{end}}
</div>{{end}}
</div>
{{else}}
<div class="empty">{{.Empty}}</div>
{{end}}{{end}}
</main>
</div>
{{end}}
<script>
// a collection card opens on a click anywhere, but not when the click ends a
// text selection: its words can be selected and copied
document.querySelectorAll(".ccard[data-href]").forEach(function (c) {
  c.addEventListener("click", function (e) {
    if (e.target.closest("a")) return;
    if (String(window.getSelection())) return;
    if (e.metaKey || e.ctrlKey) window.open(c.dataset.href);
    else if (window.ctlGo) ctlGo(c.dataset.href); else location.href = c.dataset.href;
  });
});

// a popover opens upwards when it would run off the bottom of the screen
// (and has more room above); a tile's also opens to the left near the right edge
document.querySelectorAll(".why").forEach(function (w) {
  function place() {
    var r = w.getBoundingClientRect(), pop = w.querySelector(".pop");
    var below = document.documentElement.clientHeight - r.bottom, above = r.top;
    w.classList.toggle("up", pop.offsetHeight + 16 > below && above > below);
    if (!w.closest(".tile")) return;
    var em = parseFloat(getComputedStyle(document.documentElement).fontSize);
    w.classList.toggle("flip", r.left + 22.5 * em > document.documentElement.clientWidth);
  }
  w.addEventListener("mouseenter", place);
  w.addEventListener("focusin", place);
});

// a poster's popover sits beside it: to the right, or to the left near the
// right edge, or under/over it when neither side has room (phones)
(function () {
  var gap = 10, edge = 8;
  function place(art) {
    var pop = art.parentNode.querySelector(".tpop");
    if (!pop) return;
    var t = art.parentNode.getBoundingClientRect();
    var r = art.getBoundingClientRect(), vw = document.documentElement.clientWidth, vh = document.documentElement.clientHeight;
    var w = pop.offsetWidth, h = pop.offsetHeight, x, y;
    if (r.right + gap + w <= vw - edge) x = r.right + gap;
    else if (r.left - gap - w >= edge) x = r.left - gap - w;
    if (x !== undefined) y = Math.max(edge, Math.min(r.top, vh - h - edge));
    else {
      x = Math.max(edge, Math.min(r.left, vw - w - edge));
      y = vh - r.bottom >= h + gap + edge || r.top < h + gap ? r.bottom + gap : r.top - gap - h;
    }
    pop.style.right = "auto";
    pop.style.left = (x - t.left) + "px";
    pop.style.top = (y - t.top) + "px";
  }
  document.querySelectorAll(".tile .art").forEach(function (a) {
    a.addEventListener("mouseenter", function () { place(a); });
    a.addEventListener("focusin", function () { place(a); });
    // a second tap on the poster (not on its buttons) closes the popover again
    var open = false;
    a.addEventListener("pointerdown", function (e) { open = a.contains(document.activeElement) && !e.target.closest("button, form"); });
    a.addEventListener("click", function (e) {
      if (e.target.closest("button, form")) return;
      if (open) { a.blur(); if (document.activeElement && a.contains(document.activeElement)) document.activeElement.blur(); }
    });
  });
})();

// test media: filter both lists as you type; Enter opens the first match
(function () {
  var s = document.getElementById("q");
  if (!s) return;
  function norm(t) { return t.normalize("NFD").replace(/[\u0300-\u036f]/g, "").toLowerCase(); }
  var lists = document.querySelectorAll(".plist");
  lists.forEach(function (l) { l.querySelectorAll("li a").forEach(function (a) { a.parentNode.dataset.t = norm(a.querySelector(".lb").textContent); }); });
  function filter() {
    var q = norm(s.value.trim());
    lists.forEach(function (l) {
      var n = 0;
      l.querySelectorAll("li[data-t]").forEach(function (li) {
        var on = !q || li.dataset.t.indexOf(q) >= 0;
        li.hidden = !on;
        if (on) n++;
      });
      l.querySelector(".none").hidden = n > 0;
      l.parentNode.querySelector(".n").textContent = n;
    });
  }
  // the jump to the result is only for narrow screens, where it sits under
  // the lists; side by side, it would scroll the whole page down
  var stacked = window.matchMedia("(max-width: 1000px)");
  function go(a) { (window.ctlGo || function (u) { location.href = u; })(a.getAttribute("href") + (s.value ? "&q=" + encodeURIComponent(s.value) : "") + (stacked.matches ? "#r" : "")); }
  s.addEventListener("input", filter);
  s.addEventListener("keydown", function (e) {
    if (e.key !== "Enter") return;
    var a = document.querySelector(".plist li[data-t]:not([hidden]) a");
    if (a) { e.preventDefault(); go(a); }
  });
  document.querySelectorAll(".plist a").forEach(function (a) {
    a.addEventListener("click", function (e) { e.preventDefault(); go(a); });
  });
  filter();
  var on = document.querySelector(".plist a.on");
  if (on) { var l = on.closest(".plist"); l.scrollTop = on.offsetTop - l.clientHeight / 2; }
})();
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
			http.Redirect(w, r, "/history/poster?key="+key+"&v="+posterVersion, http.StatusFound)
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
	if orig, ok := overlayOriginal(key); ok {
		return resizePoster(orig, 300, 450) // Plex shows it with "N DAYS LEFT" on it
	}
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
		conf().PlexURL, url.QueryEscape(thumb)), nil)
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	return fetchBytes(req)
}
