package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ── Plex watch history ────────────────────────────────────────────────────────
//
// A lightweight stand-in for Tautulli's history: the session poll that drives
// the transcode alerts also follows each stream, and when it ends one line is
// appended to plex-history.jsonl next to controllarr.log. /history reads that
// file back. Plays are kept forever (a line is ~350 bytes).

const sessionPollInterval = 60 * time.Second

// historyEndAfter is how many polls a stream may be missing before it counts as
// finished. A quality change restarts the stream, so it can vanish for a poll.
const historyEndAfter = 3

// historyMinPlayed drops plays too short to be worth keeping (a misclick, a
// trailer, scrubbing through to find something).
const historyMinPlayed = 60 * time.Second

const (
	decisionDirectPlay   = "direct play"
	decisionDirectStream = "direct stream"
	decisionTranscode    = "transcode"
)

type playRecord struct {
	Start     time.Time `json:"start"`
	Stop      time.Time `json:"stop"`
	User      string    `json:"user"`
	Media     string    `json:"media"`          // "Show · S01E02" or "Film (1999)"
	Title     string    `json:"title"`          // episode or film title
	Show      string    `json:"show,omitempty"` // series name, episodes only
	Type      string    `json:"type"`           // movie, episode, track, ...
	Library   string    `json:"library,omitempty"`
	RatingKey string    `json:"ratingKey,omitempty"`
	Player    string    `json:"player"`
	IP        string    `json:"ip,omitempty"`
	Location  string    `json:"location,omitempty"` // lan, wan
	Quality   string    `json:"quality,omitempty"`  // "1080p HEVC"
	Decision  string    `json:"decision"`           // worst seen: direct play < direct stream < transcode
	PlayedSec int64     `json:"playedSec"`          // time actually playing, pauses excluded
	Progress  int       `json:"progress"`           // furthest point reached, % of runtime
	Source    string    `json:"source,omitempty"`   // "tautulli" for imported plays
}

func sessionDecision(s PlexSession) string {
	switch {
	case s.TranscodeSession == nil:
		return decisionDirectPlay
	case s.TranscodeSession.transcoding():
		return decisionTranscode
	}
	return decisionDirectStream
}

func decisionRank(d string) int {
	switch d {
	case decisionTranscode:
		return 2
	case decisionDirectStream:
		return 1
	}
	return 0
}

func sessionQuality(s PlexSession) string {
	if len(s.Media) == 0 {
		return ""
	}
	res := strings.ToLower(s.Media[0].VideoResolution)
	switch {
	case res == "":
	case isAllDigits(res):
		res += "p"
	default:
		res = strings.ToUpper(res) // 4k, sd
	}
	return strings.TrimSpace(res + " " + strings.ToUpper(s.Media[0].VideoCodec))
}

type activePlay struct {
	rec      playRecord
	lastPoll time.Time
	missed   int
	state    string
}

var (
	historyMu     sync.Mutex
	historyActive = map[string]*activePlay{} // keyed by user + player + media
	historyPath   string                     // empty = history not persisted
)

func historyKey(s PlexSession) string {
	return transcodeKey(s) + "|" + mediaID(s)
}

func trackHistory(sessions []PlexSession, now time.Time) {
	historyMu.Lock()
	defer historyMu.Unlock()

	live := map[string]bool{}
	for _, s := range sessions {
		key := historyKey(s)
		live[key] = true
		ap, ok := historyActive[key]
		if !ok {
			rec := playRecord{
				Start: now, User: s.User.Title, Media: s.mediaLabel(), Title: s.Title,
				Type: s.Type, Library: s.Library, RatingKey: s.RatingKey, Player: s.playerLabel(),
				IP: s.Player.Address, Location: s.Session.Location, Decision: decisionDirectPlay,
			}
			if s.Type == "episode" {
				rec.Show = s.GrandparentTitle
			}
			ap = &activePlay{rec: rec, lastPoll: now}
			historyActive[key] = ap
		} else if s.Player.State == "playing" || s.Player.State == "buffering" {
			// Cap the gap so a stalled poll (Plex down, host asleep) isn't
			// counted as hours of watching.
			gap := now.Sub(ap.lastPoll)
			if gap > 2*sessionPollInterval {
				gap = 2 * sessionPollInterval
			}
			ap.rec.PlayedSec += int64(gap.Seconds())
		}
		ap.lastPoll, ap.missed, ap.state = now, 0, s.Player.State
		ap.rec.Stop = now
		if s.Duration > 0 {
			if p := int(s.ViewOffset * 100 / s.Duration); p > ap.rec.Progress {
				ap.rec.Progress = min(p, 100)
			}
		}
		if d := sessionDecision(s); decisionRank(d) > decisionRank(ap.rec.Decision) {
			ap.rec.Decision = d
		}
		if q := sessionQuality(s); q != "" && ap.rec.Quality == "" {
			ap.rec.Quality = q
		}
	}
	for key, ap := range historyActive {
		if live[key] {
			continue
		}
		if ap.missed++; ap.missed >= historyEndAfter {
			delete(historyActive, key)
			saveRecord(ap.rec)
		}
	}
}

// saveRecord appends a finished play. Callers hold historyMu.
func saveRecord(r playRecord) {
	if time.Duration(r.PlayedSec)*time.Second < historyMinPlayed {
		return
	}
	logPlexDebug("Plex: history — %s watched %s on %s (%s, %d%%)",
		r.User, r.Media, r.Player, fmtPlayTime(r.PlayedSec*1000), r.Progress)
	if historyPath == "" {
		return
	}
	line, _ := json.Marshal(r)
	f, err := os.OpenFile(historyPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		logError("Plex: ERROR writing history: %v", err)
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// flushHistory saves streams still playing, so a container restart doesn't
// lose them.
func flushHistory() {
	historyMu.Lock()
	defer historyMu.Unlock()
	for key, ap := range historyActive {
		saveRecord(ap.rec)
		delete(historyActive, key)
	}
}

func readHistory() ([]playRecord, error) {
	if historyPath == "" {
		return nil, nil
	}
	f, err := os.Open(historyPath)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	var recs []playRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var r playRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			recs = append(recs, r)
		}
	}
	return recs, sc.Err()
}

// startSessionWatcher is the one Plex session poll: it feeds the transcode
// alerts (when enabled) and the watch history.
func startSessionWatcher(transcodes bool) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		flushHistory()
		os.Exit(0)
	}()
	for {
		sessions, err := getPlexSessions()
		if err != nil {
			// Connectivity problems are alerted by the Plex reconnect loop.
			logPlexDebug("Plex: session poll failed — %v", err)
		} else {
			if transcodes {
				checkTranscodes(sessions)
			}
			if cfg.PlexHistory {
				trackHistory(sessions, time.Now())
			}
		}
		time.Sleep(sessionPollInterval)
	}
}

// setupHistory picks the history file (next to the log) and reports it.
func setupHistory() {
	if !cfg.PlexHistory || cfg.PlexURL == "" || cfg.PlexToken == "" {
		return
	}
	if logFilePath == "" {
		logPlex("Plex: history — no log directory mounted, plays are not saved")
		return
	}
	historyPath = filepath.Join(filepath.Dir(logFilePath), "plex-history.jsonl")
	recs, _ := readHistory()
	logPlex("Plex: history — %d play(s) in %s, viewable at /history", len(recs), historyPath)
}

// ── /history page ─────────────────────────────────────────────────────────────

const historyDefaultRows = 500

type historyRow struct {
	Time, User, Media, Title, Player, Quality, Played, State, Decision, Where string
	Progress                                                                  int
}

type historyDay struct {
	Label  string
	Played string
	Rows   []historyRow
}

type historyOpt struct {
	Value, Label string
	Selected     bool
}

type userTotal struct {
	User, Played string
	Plays        int
	URL          template.URL
}

type historyView struct {
	Now        []historyRow
	Days       []historyDay
	Users      []historyOpt
	Players    []historyOpt
	Types      []historyOpt
	Decisions  []historyOpt
	Periods    []historyOpt
	Query      string
	Filtered   bool
	Count      int
	Total      int
	Played     string
	UserTotals []userTotal
	Truncated  bool
	MoreURL    template.URL
	Disabled   bool
}

// fmtHours renders a watch total: "45m", "3h 20m", "112h".
func fmtHours(sec int64) string {
	d := time.Duration(sec) * time.Second
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case h >= 100 || m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}

func toRow(r playRecord, state string) historyRow {
	t := r.Start.Local().Format("15:04")
	if state == "" {
		t += "–" + r.Stop.Local().Format("15:04")
	}
	title := r.Title
	if title == r.Media || strings.HasPrefix(r.Media, title+" (") {
		title = ""
	}
	where := ""
	if r.Location == "wan" {
		where = "remote"
		if r.IP != "" {
			where += " " + r.IP
		}
	}
	decision := r.Decision
	if decision == decisionDirectPlay {
		decision = ""
	}
	return historyRow{
		Time: t, User: r.User, Media: r.Media, Title: title, Player: r.Player,
		Quality: r.Quality, Played: fmtPlayTime(r.PlayedSec * 1000), Progress: r.Progress,
		Decision: decision, Where: where, State: state,
	}
}

func dayLabel(t time.Time) string {
	t = t.Local()
	today := dateOnly(time.Now(), time.Local)
	switch d := dateOnly(t, time.Local); {
	case d.Equal(today):
		return "Today"
	case d.Equal(today.AddDate(0, 0, -1)):
		return "Yesterday"
	case t.Year() == today.Year():
		return t.Format("Monday 2 January")
	}
	return t.Format("Monday 2 January 2006")
}

func typeLabel(t string) string {
	switch t {
	case "movie":
		return "Movies"
	case "episode":
		return "TV"
	case "track":
		return "Music"
	}
	return strings.ToUpper(t[:1]) + t[1:]
}

// options builds a <select>'s choices from the values seen, sorted by label.
func options(values map[string]bool, selected string, label func(string) string) []historyOpt {
	opts := make([]historyOpt, 0, len(values))
	for v := range values {
		if v == "" {
			continue
		}
		opts = append(opts, historyOpt{Value: v, Label: label(v), Selected: v == selected})
	}
	sort.Slice(opts, func(i, j int) bool { return strings.ToLower(opts[i].Label) < strings.ToLower(opts[j].Label) })
	return opts
}

func handleHistory(w http.ResponseWriter, r *http.Request) {
	recs, err := readHistory()
	if err != nil {
		logError("Plex: ERROR reading history: %v", err)
		http.Error(w, "could not read history", http.StatusInternalServerError)
		return
	}
	qs := r.URL.Query()
	user := strings.TrimSpace(qs.Get("user"))
	player := strings.TrimSpace(qs.Get("player"))
	typ := strings.TrimSpace(qs.Get("type"))
	decision := strings.TrimSpace(qs.Get("decision"))
	q := strings.TrimSpace(qs.Get("q"))
	qLower := strings.ToLower(q)
	days, _ := strconv.Atoi(qs.Get("days"))
	var since time.Time
	if days > 0 {
		since = dateOnly(time.Now(), time.Local).AddDate(0, 0, -(days - 1))
	}
	// matchExceptUser lets the per-user totals honour every other filter.
	matchExceptUser := func(p playRecord) bool {
		switch {
		case player != "" && p.Player != player,
			typ != "" && p.Type != typ,
			decision != "" && p.Decision != decision,
			!since.IsZero() && p.Start.Before(since):
			return false
		case qLower != "":
			hay := strings.ToLower(p.Media + " " + p.Title + " " + p.Show + " " + p.Library + " " + p.Player + " " + p.IP)
			return strings.Contains(hay, qLower)
		}
		return true
	}
	match := func(p playRecord) bool {
		return (user == "" || strings.EqualFold(p.User, user)) && matchExceptUser(p)
	}

	users, players, types := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var filtered []playRecord
	var playedTotal int64
	perUser := map[string]*struct {
		sec   int64
		plays int
	}{}
	for _, p := range recs {
		users[p.User], players[p.Player], types[p.Type] = true, true, true
		if matchExceptUser(p) {
			t := perUser[p.User]
			if t == nil {
				t = &struct {
					sec   int64
					plays int
				}{}
				perUser[p.User] = t
			}
			t.sec += p.PlayedSec
			t.plays++
		}
		if match(p) {
			filtered = append(filtered, p)
			playedTotal += p.PlayedSec
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].Start.After(filtered[j].Start) })

	var now []historyRow
	historyMu.Lock()
	for _, ap := range historyActive {
		users[ap.rec.User], players[ap.rec.Player], types[ap.rec.Type] = true, true, true
		if match(ap.rec) {
			state := ap.state
			if state == "" {
				state = "playing"
			}
			now = append(now, toRow(ap.rec, state))
		}
	}
	historyMu.Unlock()
	sort.Slice(now, func(i, j int) bool { return now[i].User < now[j].User })

	if qs.Get("format") == "json" {
		if filtered == nil {
			filtered = []playRecord{}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(filtered)
		return
	}

	limit := historyDefaultRows
	if v, err := strconv.Atoi(qs.Get("n")); err == nil && v > 0 {
		limit = v
	}
	total := len(filtered)
	truncated := total > limit
	if truncated {
		filtered = filtered[:limit]
	}

	var dayList []historyDay
	var daySec []int64
	for _, p := range filtered {
		label := dayLabel(p.Start)
		if len(dayList) == 0 || dayList[len(dayList)-1].Label != label {
			dayList = append(dayList, historyDay{Label: label})
			daySec = append(daySec, 0)
		}
		i := len(dayList) - 1
		dayList[i].Rows = append(dayList[i].Rows, toRow(p, ""))
		daySec[i] += p.PlayedSec
	}
	for i := range dayList {
		dayList[i].Played = fmtHours(daySec[i])
	}

	var totals []userTotal
	if user == "" && len(perUser) > 1 {
		for u, t := range perUser {
			v := url.Values{}
			for k, vals := range qs {
				if k != "n" {
					v[k] = vals
				}
			}
			v.Set("user", u)
			totals = append(totals, userTotal{User: u, Played: fmtHours(t.sec), Plays: t.plays, URL: template.URL("?" + v.Encode())})
		}
		sort.Slice(totals, func(i, j int) bool { return perUser[totals[i].User].sec > perUser[totals[j].User].sec })
	}

	more := url.Values{}
	for k, vals := range qs {
		more[k] = vals
	}
	more.Set("n", "100000")

	ident := func(s string) string { return s }
	periods := []historyOpt{}
	for _, d := range []struct {
		v     int
		label string
	}{{1, "Today"}, {7, "Last 7 days"}, {30, "Last 30 days"}, {90, "Last 90 days"}, {365, "Last year"}} {
		periods = append(periods, historyOpt{Value: strconv.Itoa(d.v), Label: d.label, Selected: d.v == days})
	}
	decisions := []historyOpt{}
	for _, d := range []string{decisionDirectPlay, decisionDirectStream, decisionTranscode} {
		decisions = append(decisions, historyOpt{Value: d, Label: strings.ToUpper(d[:1]) + d[1:], Selected: d == decision})
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := historyTmpl.Execute(w, historyView{
		Now: now, Days: dayList,
		Users: options(users, user, ident), Players: options(players, player, ident),
		Types: options(types, typ, typeLabel), Decisions: decisions, Periods: periods,
		Query: q, Filtered: user != "" || player != "" || typ != "" || decision != "" || days > 0 || q != "",
		Count: len(filtered), Total: total, Played: fmtHours(playedTotal), UserTotals: totals,
		Truncated: truncated, MoreURL: template.URL("?" + more.Encode()),
		Disabled: cfg.PlexURL == "" || cfg.PlexToken == "" || !cfg.PlexHistory,
	}); err != nil {
		logError("Plex: ERROR rendering history page: %v", err)
	}
}

var historyTmpl = template.Must(template.New("history").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#14161c">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="black">
<meta name="apple-mobile-web-app-title" content="History">
<link rel="manifest" href="/manifest.webmanifest">
<title>History</title>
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
  --plex:      #ffd166;
  --arr:       #35d0e0;
  --err:       #ff6b6b;
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 0 1.25rem calc(4rem + env(safe-area-inset-bottom));
  background: var(--bg); color: var(--text);
  font: 15px/1.55 ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
main { max-width: 1000px; margin: 0 auto; }
.topbar {
  margin: 0 -1.25rem 1.25rem; padding: 1.1rem 0 .9rem;
  background: rgba(20, 22, 28, .6);
  backdrop-filter: blur(18px) saturate(140%);
  -webkit-backdrop-filter: blur(18px) saturate(140%);
  border-bottom: 1px solid var(--line-soft);
}
.bar {
  display: flex; align-items: center; gap: .85rem; flex-wrap: wrap;
  max-width: 1000px; margin: 0 auto; padding: 0 1.25rem;
}
.titles { display: flex; flex-direction: column; gap: .12rem; margin-right: auto; position: relative; }
h1 { margin: 0; font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em; }
h1 a { color: inherit; text-decoration: none; }
h1 a:hover { color: var(--text-dim); }
.subs { display: flex; gap: .8rem; }
/* Phone only: the whole title block steps to the next page, rotating
   Calendar → History → Logs (desktop shows both other pages as links). */
.swap { display: none; }
.sub {
  font-size: .72rem; font-weight: 600; letter-spacing: .02em;
  color: var(--text-faint); text-decoration: none; transition: color .12s ease;
}
.sub:hover { color: var(--arr); }
form.filters { display: flex; gap: .4rem; flex-wrap: wrap; align-items: center; }
input[type=search], select {
  background: var(--surface); border: 1px solid var(--line-soft); border-radius: 9px;
  color: var(--text); padding: .35rem .6rem; font-size: .85rem; max-width: 14rem;
}
select.on { border-color: var(--plex); color: var(--plex); }
input[type=search] { min-width: 11rem; }
input[type=search]:focus, select:focus { outline: none; border-color: var(--arr); }
button, a.clear {
  background: var(--surface); border: 1px solid var(--line-soft); border-radius: 9px;
  color: var(--text-dim); padding: .35rem .7rem; font-size: .85rem; cursor: pointer; text-decoration: none;
}
button:hover, a.clear:hover { color: var(--arr); border-color: var(--arr); }
.summary { display: flex; flex-wrap: wrap; gap: .4rem 1.2rem; align-items: baseline; margin: .2rem 0 0; color: var(--text-dim); font-size: .9rem; }
.summary b { color: var(--text); font-weight: 650; }
.totals { display: flex; flex-wrap: wrap; gap: .4rem; margin: .7rem 0 0; }
.totals a {
  background: var(--surface); border: 1px solid var(--line-soft); border-radius: 999px;
  padding: .15rem .65rem; font-size: .8rem; color: var(--text-dim); text-decoration: none;
}
.totals a:hover { border-color: var(--plex); color: var(--text); }
.totals a span { color: var(--text-faint); margin-left: .35rem; }
h2 {
  display: flex; justify-content: space-between;
  font-size: .75rem; font-weight: 650; letter-spacing: .06em; text-transform: uppercase;
  color: var(--text-faint); margin: 1.6rem 0 .5rem;
}
h2 span { font-weight: 550; letter-spacing: .02em; text-transform: none; }
h2.now { color: var(--plex); }
.list { background: var(--surface); border: 1px solid var(--line-soft); border-radius: 12px; overflow: hidden; }
.row {
  display: grid; grid-template-columns: 6.5rem 1fr auto; gap: .2rem 1rem; align-items: baseline;
  padding: .6rem 1rem; border-top: 1px solid var(--line-soft);
}
.row:first-child { border-top: 0; }
.time { color: var(--text-faint); font-variant-numeric: tabular-nums; font-size: .85rem; }
.what { min-width: 0; }
.media { font-weight: 600; }
.title { color: var(--text-dim); }
.detail { color: var(--text-faint); font-size: .82rem; }
.detail .user { color: var(--text-dim); }
.stats { text-align: right; font-variant-numeric: tabular-nums; font-size: .85rem; color: var(--text-dim); white-space: nowrap; }
.pct { display: block; width: 5rem; height: 3px; margin: .35rem 0 0 auto; background: var(--surface-2); border-radius: 2px; }
.pct span { display: block; height: 100%; background: var(--plex); border-radius: 2px; }
.tag { font-size: .7rem; font-weight: 650; padding: .05rem .4rem; border-radius: 5px; margin-left: .35rem; vertical-align: 1px; border: 1px solid currentColor; white-space: nowrap; }
.tag.transcode { color: var(--err); }
.tag.direct { color: var(--arr); }
.tag.st { color: var(--plex); }
.meta { color: var(--text-faint); font-size: .8rem; margin: .8rem 0 0; text-align: right; }
.meta a { color: var(--text-dim); }
.empty {
  color: var(--text-faint); padding: 3rem 1rem; text-align: center;
  border: 1px dashed var(--line-soft); border-radius: 12px; font-size: .9rem; margin-top: 1rem;
}
@media (max-width: 760px) {
  html { font-size: 17px; }
  body { font-size: 16px; }
  .sub + .sub { display: none; }
  .swap { display: block; position: absolute; inset: -.4rem -.6rem; -webkit-tap-highlight-color: transparent; }
  form.filters { width: 100%; }
  form.filters select, form.filters input[type=search] { flex: 1 1 45%; max-width: none; min-width: 0; }
  .row { grid-template-columns: 1fr auto; }
  .time { grid-column: 1 / -1; }
}
</style>
</head>
<body>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/history">History</a></h1>
<div class="subs"><a class="sub" href="/logs">Logs</a><a class="sub" href="/calendar">Calendar</a></div>
<a class="swap" href="/logs" aria-hidden="true" tabindex="-1"></a>
</div>
<form class="filters" method="get" action="/history">
<select name="user" onchange="this.form.submit()"{{if .Users}}{{range .Users}}{{if .Selected}} class="on"{{end}}{{end}}{{end}}>
<option value="">All users</option>
{{range .Users}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
</select>
<select name="type" onchange="this.form.submit()"{{range .Types}}{{if .Selected}} class="on"{{end}}{{end}}>
<option value="">All media</option>
{{range .Types}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
</select>
<select name="player" onchange="this.form.submit()"{{range .Players}}{{if .Selected}} class="on"{{end}}{{end}}>
<option value="">All players</option>
{{range .Players}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
</select>
<select name="decision" onchange="this.form.submit()"{{range .Decisions}}{{if .Selected}} class="on"{{end}}{{end}}>
<option value="">Any stream</option>
{{range .Decisions}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
</select>
<select name="days" onchange="this.form.submit()"{{range .Periods}}{{if .Selected}} class="on"{{end}}{{end}}>
<option value="">All time</option>
{{range .Periods}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}
</select>
<input type="search" name="q" value="{{.Query}}" placeholder="title, library, IP…" autocomplete="off">
<button type="submit">Filter</button>
{{if .Filtered}}<a class="clear" href="/history">Clear</a>{{end}}
</form>
</div></div>
<main id="content">
{{define "row"}}<div class="row">
<div class="time">{{.Time}}</div>
<div class="what">
<div><span class="media">{{.Media}}</span>{{if .Title}} <span class="title">· {{.Title}}</span>{{end}}{{if eq .Decision "transcode"}}<span class="tag transcode">transcode</span>{{else if .Decision}}<span class="tag direct">{{.Decision}}</span>{{end}}{{if and .State (ne .State "playing")}}<span class="tag st">{{.State}}</span>{{end}}</div>
<div class="detail"><span class="user">{{.User}}</span> · {{.Player}}{{if .Quality}} · {{.Quality}}{{end}}{{if .Where}} · {{.Where}}{{end}}</div>
</div>
<div class="stats">{{.Played}}<span class="pct"><span style="width: {{.Progress}}%"></span></span></div>
</div>{{end}}
{{if .Disabled}}
<div class="empty">History is off — set PLEX_URL and PLEX_TOKEN (and leave PLEX_HISTORY on).</div>
{{else}}
{{if .Total}}<div class="summary"><span><b>{{.Total}}</b> play{{if ne .Total 1}}s{{end}}</span><span><b>{{.Played}}</b> watched</span></div>{{end}}
{{if .UserTotals}}<div class="totals">{{range .UserTotals}}<a href="{{.URL}}">{{.User}}<span>{{.Played}} · {{.Plays}}</span></a>{{end}}</div>{{end}}
{{if .Now}}<h2 class="now">Now playing</h2><div class="list">{{range .Now}}{{template "row" .}}{{end}}</div>{{end}}
{{range .Days}}<h2>{{.Label}}<span>{{.Played}}</span></h2><div class="list">{{range .Rows}}{{template "row" .}}{{end}}</div>
{{else}}{{if not .Now}}<div class="empty">No plays recorded{{if .Filtered}} matching these filters{{end}} yet.</div>{{end}}{{end}}
{{if .Days}}<div class="meta">{{if .Truncated}}showing latest {{.Count}} of {{.Total}} · <a href="{{.MoreURL}}">show all</a> · {{end}}auto-refreshes every 60s</div>{{end}}
{{end}}
</main>
<script>
(function () {
  setInterval(async function () {
    if (document.activeElement && document.activeElement.form) return; // don't yank a half-typed filter
    try {
      var res = await fetch(window.location.href);
      if (!res.ok) return;
      var doc = new DOMParser().parseFromString(await res.text(), "text/html");
      var next = doc.getElementById("content");
      if (next) document.getElementById("content").replaceWith(next);
    } catch (e) { /* keep trying */ }
  }, 60000);
})();
</script>
</body>
</html>`))
