package main

import (
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A film and an episode watched in turns over two days: each is one play, with
// a row on both days. Today's row has yesterday's session, not the reverse.
func TestPlaysByDay(t *testing.T) {
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, time.Local) }
	rec := func(key string, day, hour, from, to int) playRecord {
		return playRecord{User: "u", RatingKey: key, Media: key, Player: "tv",
			Start: at(day, hour), Stop: at(day, hour).Add(40 * time.Minute), From: from, Progress: to, PlayedSec: 2400}
	}
	plays := groupPlays([]playRecord{
		rec("wire", 16, 18, 0, 46),
		rec("rocky", 16, 22, 0, 20),
		rec("wire", 17, 10, 46, 100),
		rec("rocky", 17, 13, 22, 84),
		rec("rocky", 17, 17, 84, 100),
		rec("rocky", 17, 20, 0, 30), // finished before, so a new play
	})
	if len(plays) != 3 {
		t.Fatalf("got %d plays, want 3", len(plays))
	}
	days := plays[1].byDay()
	if len(days) != 2 {
		t.Fatalf("got %d day rows, want 2", len(days))
	}
	yesterday, today := toRow(days[0], ""), toRow(days[1], "")
	if len(yesterday.Sessions) != 1 || yesterday.Finished || yesterday.Progress != "20%" || yesterday.Abandoned {
		t.Errorf("yesterday: %+v", yesterday)
	}
	if len(today.Sessions) != 3 || !today.Finished || today.Sessions[0].When != "Wed 16 Dec · 22:00–22:40" {
		t.Errorf("today: %+v", today)
	}
}

// The page keeps yesterday's row when the film is finished, or playing, today.
func TestHistoryPageKeepsEarlierDay(t *testing.T) {
	oldCfg, oldPath, oldActive := *conf(), historyPath, historyActive
	t.Cleanup(func() { setConf(oldCfg); historyPath, historyActive = oldPath, oldActive })
	c := *conf()
	c.PlexURL, c.PlexToken, c.PlexHistory = "http://127.0.0.1:1", "x", true
	setConf(c)
	liveRefreshed = time.Now() // don't ask Plex
	historyActive = map[string]*activePlay{}
	historyPath = filepath.Join(t.TempDir(), "h.jsonl")

	today := dateOnly(time.Now(), time.Local)
	rec := func(start time.Time, from, to int) playRecord {
		return playRecord{User: "u", RatingKey: "1", Media: "Film (2026)", Player: "tv", Type: "movie",
			Start: start, Stop: start.Add(time.Minute), From: from, Progress: to, PlayedSec: 60}
	}
	saveRecord(rec(today.Add(-2*time.Hour), 0, 22))
	page := func(query string) string {
		w := httptest.NewRecorder()
		handleHistory(w, httptest.NewRequest("GET", "/history"+query, nil))
		return w.Body.String()
	}
	rows := func(html string) int { return len(regexp.MustCompile(`class="pop"`).FindAllString(html, -1)) }

	live := rec(today, 22, 40)
	historyActive["x"] = &activePlay{rec: live, sessionKey: "x", state: "playing"}
	if h := page(""); rows(h) != 2 || !strings.Contains(h, "Yesterday") || strings.Contains(h, ">Today</h") {
		t.Errorf("live: %d rows, want the live card and yesterday's row", rows(h))
	}

	// just stopped and not saved yet: already listed as finished
	historyActive["x"] = &activePlay{rec: rec(today, 22, 100), sessionKey: "x", state: "stopped", gone: true}
	if h := page(""); rows(h) != 2 || !strings.Contains(h, "22 → 100%") {
		t.Errorf("just stopped: %d rows, want today's finished one and yesterday's", rows(h))
	}

	historyActive = map[string]*activePlay{}
	saveRecord(rec(today, 22, 100))
	if h := page(""); rows(h) != 2 || !strings.Contains(h, "Yesterday") {
		t.Errorf("finished: %d rows, want one today and one yesterday", rows(h))
	}
	if h := page("?days=1"); rows(h) != 1 {
		t.Errorf("days=1: %d rows, want today's only", rows(h))
	}
}

// A sitting that runs past midnight, with a pause that made Plex start a new
// session, is one row on the day it started, live or finished.
func TestSittingPastMidnight(t *testing.T) {
	oldCfg, oldPath, oldActive := *conf(), historyPath, historyActive
	t.Cleanup(func() { setConf(oldCfg); historyPath, historyActive = oldPath, oldActive })
	c := *conf()
	c.PlexURL, c.PlexToken, c.PlexHistory = "http://127.0.0.1:1", "x", true
	setConf(c)
	liveRefreshed = time.Now() // don't ask Plex
	historyActive = map[string]*activePlay{}
	historyPath = filepath.Join(t.TempDir(), "h.jsonl")

	today := dateOnly(time.Now(), time.Local)
	rec := func(start, stop time.Duration, from, to int) playRecord {
		return playRecord{User: "u", RatingKey: "1", Media: "Film (2026)", Player: "tv", Type: "movie",
			Start: today.Add(start), Stop: today.Add(stop), From: from, Progress: to, PlayedSec: 1800}
	}
	recs := []playRecord{
		rec(-7*time.Hour, -6*time.Hour, 0, 27),
		rec(-2*time.Hour, 0, 27, 59),
		rec(5*time.Minute, time.Hour, 59, 100),
	}
	views := groupPlays(recs)[0].byDay()
	if len(views) != 1 {
		t.Fatalf("got %d day rows, want 1", len(views))
	}
	if row := toRow(views[0], ""); !row.Finished || row.Time != "22:00–01:00" || len(row.Sessions) != 2 || row.Sessions[1].When != "22:00–01:00" {
		t.Errorf("row: %+v", row)
	}

	page := func(query string) string {
		w := httptest.NewRecorder()
		handleHistory(w, httptest.NewRequest("GET", "/history"+query, nil))
		return w.Body.String()
	}
	rows := func(html string) int { return len(regexp.MustCompile(`class="pop"`).FindAllString(html, -1)) }
	saveRecord(recs[0])
	saveRecord(recs[1])
	historyActive["x"] = &activePlay{rec: recs[2], sessionKey: "x", state: "playing"}
	for _, q := range []string{"", "?days=1"} {
		if n := rows(page(q)); n != 1 {
			t.Errorf("live %q: %d rows, want the live card only", q, n)
		}
	}
	historyActive = map[string]*activePlay{}
	saveRecord(recs[2])
	if h := page(""); rows(h) != 1 || !strings.Contains(h, "Yesterday") {
		t.Errorf("finished: %d rows, want one, yesterday", rows(h))
	}
	if n := rows(page("?days=1")); n != 0 {
		t.Errorf("days=1: %d rows, want none", n)
	}
}

// A play past 90% that is still going shows where it really is; once it has
// stopped, the last bit is the credits and it counts as the whole thing.
func TestLivePlayNotRoundedUp(t *testing.T) {
	at := time.Date(2026, 12, 17, 18, 0, 0, 0, time.Local)
	p := groupPlays([]playRecord{
		{User: "u", RatingKey: "evo", Media: "Evolution", Player: "tv", Start: at, Stop: at.Add(40 * time.Minute), From: 0, Progress: 33, PlayedSec: 1900},
		{User: "u", RatingKey: "evo", Media: "Evolution", Player: "tv", Start: at.Add(3 * time.Hour), Stop: at.Add(4 * time.Hour), From: 33, Progress: 92, PlayedSec: 3500},
	})[0]
	live := toRow(p, "playing")
	if live.Finished || live.Progress != "92%" {
		t.Errorf("live: finished %v, progress %s", live.Finished, live.Progress)
	}
	if n := len(live.Segments); n != 3 || !live.Segments[n-1].Rest || live.Segments[1].Range != "33 → 92%" {
		t.Errorf("live segments: %+v", live.Segments)
	}
	done := toRow(p, "")
	if !done.Finished || done.Progress != "100%" || done.Segments[len(done.Segments)-1].Rest {
		t.Errorf("done: %+v", done)
	}
}

// Stopped at 92% (a server restart ends the session) and picked up there: the
// same play, not a new one that is only the last few percent. Starting again
// from the top after finishing is a new play.
func TestResumeInCredits(t *testing.T) {
	at := time.Date(2026, 12, 17, 18, 0, 0, 0, time.Local)
	rec := func(h, from, to int) playRecord {
		return playRecord{User: "u", RatingKey: "evo", Media: "Evolution", Player: "tv",
			Start: at.Add(time.Duration(h) * time.Hour), Stop: at.Add(time.Duration(h)*time.Hour + 30*time.Minute), From: from, Progress: to, PlayedSec: 1800}
	}
	plays := groupPlays([]playRecord{rec(0, 0, 33), rec(3, 33, 92), rec(4, 92, 95), rec(6, 0, 10)})
	if len(plays) != 2 || len(plays[0].sessions) != 3 || len(plays[1].sessions) != 1 {
		t.Fatalf("got %d plays: %+v", len(plays), plays)
	}
}

// Stopped at 91% on the Mac, picked up at 89% on the Apple TV: one play.
func TestResumeJustBeforeCredits(t *testing.T) {
	at := time.Date(2026, 12, 30, 17, 42, 0, 0, time.Local)
	plays := groupPlays([]playRecord{
		{User: "u", RatingKey: "f", Media: "F", Player: "Mac", Runtime: 9495616, Start: at, Stop: at.Add(37 * time.Minute), From: 0, Progress: 91, PlayedSec: 8600},
		{User: "u", RatingKey: "f", Media: "F", Player: "Apple TV", Runtime: 9495616, Start: at.Add(2 * time.Hour), Stop: at.Add(127 * time.Minute), From: 89, Progress: 94, PlayedSec: 336},
	})
	if len(plays) != 1 || len(plays[0].sessions) != 2 {
		t.Fatalf("got %d plays, want 1 with both sessions", len(plays))
	}
}

// Plex marked it watched at 87% and forgot the position, so the next sessions
// start at 0 and skip ahead: they show where they picked it up. Really starting
// over stays a start from 0.
func TestSkipBackToPosition(t *testing.T) {
	at := time.Date(2026, 12, 29, 13, 0, 0, 0, time.Local)
	rec := func(h, from, to, minutes int) playRecord { // of a 200-minute film
		start := at.Add(time.Duration(h) * time.Hour)
		return playRecord{User: "u", RatingKey: "f", Media: "F", Player: "tv", Runtime: 200 * 60 * 1000,
			Start: start, Stop: start.Add(time.Duration(minutes) * time.Minute), From: from, Progress: to, PlayedSec: int64(minutes) * 60}
	}
	for _, c := range []struct {
		name  string
		recs  []playRecord
		plays int
		from  int // of the last session
	}{
		{"skipped to where it was", []playRecord{rec(0, 0, 87, 174), rec(4, 0, 88, 2)}, 1, 87},
		{"twice", []playRecord{rec(0, 0, 87, 174), rec(4, 0, 88, 2), rec(5, 0, 97, 18)}, 1, 88},
		{"a bit further back", []playRecord{rec(0, 0, 87, 174), rec(4, 0, 88, 16)}, 1, 80},
		{"after 90%", []playRecord{rec(0, 0, 92, 184), rec(4, 0, 99, 14)}, 1, 92},
		{"from the top again", []playRecord{rec(0, 0, 87, 174), rec(4, 0, 30, 60)}, 1, 0},
		{"watched again", []playRecord{rec(0, 0, 97, 194), rec(4, 0, 97, 194)}, 2, 0},
		{"first session skips", []playRecord{rec(0, 0, 60, 10)}, 1, 0},
	} {
		plays := groupPlays(c.recs)
		if got := plays[len(plays)-1].last().From; len(plays) != c.plays || got != c.from {
			t.Errorf("%s: %d plays, from %d, want %d and %d", c.name, len(plays), got, c.plays, c.from)
		}
	}
}

// A first session that barely played must not cut off the bar's round start:
// the next one is drawn from 0, while its popup keeps the real range.
func TestBarStartAfterSliver(t *testing.T) {
	at := time.Date(2026, 12, 17, 18, 0, 0, 0, time.Local)
	p := groupPlays([]playRecord{
		{User: "u", RatingKey: "e", Media: "E", Player: "tv", Start: at, Stop: at.Add(time.Minute), From: 0, Progress: 1, PlayedSec: 60},
		{User: "u", RatingKey: "e", Media: "E", Player: "tv", Start: at.Add(time.Hour), Stop: at.Add(2 * time.Hour), From: 1, Progress: 50, PlayedSec: 3500},
		{User: "u", RatingKey: "e", Media: "E", Player: "tv", Start: at.Add(3 * time.Hour), Stop: at.Add(4 * time.Hour), From: 50, Progress: 100, PlayedSec: 3500},
	})[0]
	s := toRow(p, "").Segments
	if len(s) != 3 || s[0].Start || !s[1].Start || s[2].Start {
		t.Fatalf("segments: %+v", s)
	}
	if s[1].DrawLeft() != 0 || s[1].DrawWidth() != 50 || s[1].Left != 1 || s[1].Range != "1 → 50%" {
		t.Errorf("second part: %+v", s[1])
	}
	if s[2].DrawLeft() != 50 || s[2].DrawWidth() != 50 {
		t.Errorf("third part: %+v", s[2])
	}
}

// The kept copy follows the file, and callers can't change it.
func TestReadHistoryCache(t *testing.T) {
	oldPath := historyPath
	t.Cleanup(func() { historyPath = oldPath })
	historyPath = filepath.Join(t.TempDir(), "h.jsonl")
	rec := playRecord{User: "u", Media: "a", PlayedSec: 600}
	saveRecord(rec)
	first, _ := readHistory()
	first[0].Media = "changed"
	if again, _ := readHistory(); len(again) != 1 || again[0].Media != "a" {
		t.Fatalf("got %+v", again)
	}
	rec.Media = "b"
	saveRecord(rec)
	if recs, _ := readHistory(); len(recs) != 2 || recs[1].Media != "b" {
		t.Fatalf("after a new play: %+v", recs)
	}
}

func BenchmarkReadHistory(b *testing.B) {
	oldPath := historyPath
	defer func() { historyPath = oldPath }()
	historyPath = filepath.Join(b.TempDir(), "h.jsonl")
	for range 5000 {
		saveRecord(playRecord{User: "someone", Media: "Some Show · S01E02", Title: "An episode", Show: "Some Show",
			Type: "episode", Player: "Living Room (Plex for Apple TV)", Decision: "direct play", PlayedSec: 600, Start: time.Now(), Stop: time.Now()})
	}
	for _, kept := range []bool{false, true} {
		b.Run(map[bool]string{false: "file", true: "kept"}[kept], func(b *testing.B) {
			for b.Loop() {
				if !kept {
					historyCache.recs = nil
				}
				readHistory()
			}
		})
	}
}

// Watch time follows the position, also when Plex is late with it; pauses and
// seeks don't count.
func TestWatchedTime(t *testing.T) {
	oldPath, oldActive := historyPath, historyActive
	t.Cleanup(func() { historyPath, historyActive = oldPath, oldActive })
	historyPath = ""
	type poll struct {
		after, pos int // seconds since the last poll, position
		state      string
	}
	every := func(n, step, posStep int) (out []poll) { // n polls, the position moving every posStep
		for i := 1; i <= n; i++ {
			out = append(out, poll{step, i * step / posStep * posStep, "playing"})
		}
		return out
	}
	for name, c := range map[string]struct {
		polls []poll
		want  int64
	}{
		"on time":            {every(20, 30, 30), 600},
		"uneven":             {[]poll{{30, 20, "playing"}, {30, 60, "playing"}, {30, 80, "playing"}, {30, 120, "playing"}}, 120},
		"late by minutes":    {every(40, 30, 300), 1200},
		"pause":              {[]poll{{30, 30, "playing"}, {30, 40, "paused"}, {600, 40, "paused"}, {30, 70, "playing"}}, 70},
		"seek while playing": {[]poll{{30, 30, "playing"}, {30, 3000, "playing"}, {30, 3030, "playing"}}, 90},
		"seek after a pause": {[]poll{{30, 30, "playing"}, {600, 30, "paused"}, {30, 3000, "playing"}}, 60},
		"back":               {[]poll{{30, 30, "playing"}, {30, 0, "playing"}, {30, 30, "playing"}}, 60},
	} {
		historyActive = map[string]*activePlay{}
		now := time.Date(2026, 12, 31, 19, 45, 0, 0, time.UTC)
		s := PlexSession{Duration: 9326655, RatingKey: "8471", SessionKey: "1"}
		s.Player.State = "playing"
		trackHistory([]PlexSession{s}, now)
		for _, p := range c.polls {
			now = now.Add(time.Duration(p.after) * time.Second)
			s.ViewOffset, s.Player.State = int64(p.pos)*1000, p.state
			trackHistory([]PlexSession{s}, now)
		}
		for _, ap := range historyActive {
			if ap.rec.PlayedSec != c.want {
				t.Errorf("%s: watched %ds, want %d", name, ap.rec.PlayedSec, c.want)
			}
		}
	}
}
