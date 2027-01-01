package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ── Plex watch history ────────────────────────────────────────────────────────
//
// A lightweight stand-in for Tautulli's history: the watcher that drives the
// transcode alerts (watcher.go) also follows each stream, and when it ends one line is
// appended to history/plays.jsonl (JSON Lines: one JSON object per line, so a
// play is a cheap append) next to controllarr.log. Each line is one session;
// /history joins sessions that resume the same item into one play,
// listed on each day it was watched. Kept forever (a line is ~350 bytes).

// sessionInterval is how often the streams playing are gone over. That takes
// no request to Plex (see watcher.go).
const sessionInterval = 30 * time.Second

// streamGoneAfter is how long a stream may be missing before it counts as
// finished. A quality change restarts the stream, so it can vanish for a moment.
const streamGoneAfter = 2 * sessionInterval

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
	Decision  string    `json:"decision"`           // video, worst seen: direct play < direct stream < transcode
	AudioTC   bool      `json:"audioTranscode,omitempty"`
	PlayedSec int64     `json:"playedSec"`         // time actually playing, pauses excluded
	From      int       `json:"from"`              // where the session started, % of runtime
	Progress  int       `json:"progress"`          // where it got to, % of runtime
	Runtime   int64     `json:"runtime,omitempty"` // ms; older records lack it (see runtimeOf)
	Source    string    `json:"source,omitempty"`  // "tautulli" for imported plays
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
	case strings.HasSuffix(res, "p") && isAllDigits(strings.TrimSuffix(res, "p")): // Plex sometimes sends "1080p"
	default:
		res = strings.ToUpper(res) // 4k, sd
	}
	return strings.TrimSpace(res + " " + strings.ToUpper(s.Media[0].VideoCodec))
}

type activePlay struct {
	rec        playRecord
	sessionKey string // for the Stop button
	lastPoll   time.Time
	missing    time.Time // when it was first missing; zero: it is there
	state      string
	stateSince time.Time     // when it last changed state, for "Paused · 14m"
	gone       bool          // missing from Plex's last session list, or stopped here: off Now playing
	pollOffset int64         // position at the last poll, ms: watch time is how far it moved
	played     time.Duration // watch time so far; rec has it in whole seconds
	unspent    time.Duration // time passed that the position hasn't accounted for yet
	offset     int64         // playback position at offsetAt, ms
	offsetAt   time.Time     // when offset was read
	duration   int64         // ms
	decision   string        // what the stream is right now; rec keeps the worst seen
	audioTC    bool          // the same for the sound
}

// setStream notes how the stream is sent now, and on the record the worst it
// has been.
func (ap *activePlay) setStream(s PlexSession) {
	ap.decision = sessionDecision(s)
	ap.audioTC = s.TranscodeSession != nil && s.TranscodeSession.AudioDecision == "transcode"
	if decisionRank(ap.decision) > decisionRank(ap.rec.Decision) {
		ap.rec.Decision = ap.decision
	}
	ap.rec.AudioTC = ap.rec.AudioTC || ap.audioTC
}

var liveRefreshed time.Time

// stoppedLive takes a stream stopped from here (or already over) off Now
// playing at once, rather than after the polls that end it, and says what it
// was for the log ("" if it isn't tracked).
func stoppedLive(sessionKey string) string {
	historyMu.Lock()
	defer historyMu.Unlock()
	for _, ap := range historyActive {
		if ap.sessionKey == sessionKey {
			ap.gone = true
			return fmt.Sprintf("%s's stream: %s on %s", ap.rec.User, ap.rec.Media, ap.rec.Player)
		}
	}
	return ""
}

// setState records the player state, noting when it changed.
func (ap *activePlay) setState(state string, now time.Time) {
	if state != ap.state || ap.stateSince.IsZero() {
		ap.stateSince = now
	}
	ap.state = state
}

// refreshLive re-reads Plex's sessions when the History page loads, so a
// pause, seek or stop shows straight away instead of after the next poll. It
// only updates state and position of streams already tracked, and hides ones
// Plex no longer lists; starting and ending plays stays with the poller. At
// most once every 5s.
func refreshLive() {
	historyMu.Lock()
	if len(historyActive) == 0 || time.Since(liveRefreshed) < 5*time.Second {
		historyMu.Unlock()
		return
	}
	liveRefreshed = time.Now()
	historyMu.Unlock()
	sessions, err := getPlexSessions()
	if err != nil {
		return
	}
	historyMu.Lock()
	defer historyMu.Unlock()
	seen := map[string]bool{}
	for _, s := range sessions {
		seen[historyKey(s)] = true
	}
	for key, ap := range historyActive {
		ap.gone = !seen[key]
	}
	for _, s := range sessions {
		if ap, ok := historyActive[historyKey(s)]; ok {
			ap.setState(s.Player.State, time.Now())
			ap.setStream(s)
			ap.offset, ap.duration, ap.offsetAt = s.ViewOffset, s.Duration, time.Now()
		}
	}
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
			if s.Duration > 0 {
				rec.From = min(int(s.ViewOffset*100/s.Duration), 100)
			}
			ap = &activePlay{rec: rec, lastPoll: now, pollOffset: s.ViewOffset}
			historyActive[key] = ap
		} else {
			// Watched time is how far the position moved, never more than the
			// time that passed: a pause adds nothing, a seek forward only the
			// real time. Time the position didn't account for is kept, as Plex
			// can be late with it and then jump ahead; a pause drops it.
			ap.unspent += now.Sub(ap.lastPoll)
			if moved := time.Duration(s.ViewOffset-ap.pollOffset) * time.Millisecond; moved > 0 {
				moved = min(moved, ap.unspent)
				ap.unspent -= moved
				ap.played += moved
				ap.rec.PlayedSec = int64(ap.played.Seconds())
			}
		}
		if s.Player.State == "paused" {
			ap.unspent = 0
		}
		ap.pollOffset = s.ViewOffset
		ap.lastPoll, ap.missing, ap.sessionKey, ap.gone = now, time.Time{}, s.SessionKey, false
		ap.setState(s.Player.State, now)
		ap.rec.Stop = now
		ap.offset, ap.duration, ap.offsetAt = s.ViewOffset, s.Duration, now
		if s.Duration > 0 {
			ap.rec.Runtime = s.Duration
		}
		if s.Duration > 0 {
			if p := int(s.ViewOffset * 100 / s.Duration); p > ap.rec.Progress {
				ap.rec.Progress = min(p, 100)
			}
		}
		ap.setStream(s)
		if q := sessionQuality(s); q != "" && ap.rec.Quality == "" {
			ap.rec.Quality = q
		}
	}
	for key, ap := range historyActive {
		if live[key] {
			continue
		}
		ap.gone = true
		if ap.missing.IsZero() {
			ap.missing = now
		}
		if now.Sub(ap.missing) >= streamGoneAfter {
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
	logPlexDebug("Plex history: %s watched %s on %s (%s, %d%%)",
		r.User, r.Media, r.Player, fmtPlayTime(r.PlayedSec*1000), r.Progress)
	if historyPath == "" {
		return
	}
	line, _ := json.Marshal(r)
	f, err := os.OpenFile(historyPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		logError("Plex history: ERROR writing — %v", err)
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

// historyCache is the file as last read, good until it changes (a play added,
// or an edit by hand).
var historyCache struct {
	path string
	size int64
	mod  time.Time
	recs []playRecord
}

// readHistory returns the saved plays, the caller's own copy. Callers hold
// historyMu.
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
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	c := &historyCache
	if c.recs != nil && c.path == historyPath && c.size == st.Size() && c.mod.Equal(st.ModTime()) {
		return slices.Clone(c.recs), nil
	}
	var recs []playRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var r playRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			recs = append(recs, r)
		}
	}
	if err := sc.Err(); err != nil {
		return recs, err
	}
	c.path, c.size, c.mod, c.recs = historyPath, st.Size(), st.ModTime(), recs
	return slices.Clone(recs), nil
}

// historyRecords returns the saved plays, and those that have stopped but
// aren't saved yet: a stream is kept for streamGoneAfter in case it comes back,
// and without them its last session would be on neither list until then.
func historyRecords() (saved, ended []playRecord, err error) {
	historyMu.Lock() // so none is saved between the two
	defer historyMu.Unlock()
	if saved, err = readHistory(); err != nil || historyPath == "" {
		return saved, nil, err
	}
	for _, ap := range historyActive {
		if ap.gone && time.Duration(ap.rec.PlayedSec)*time.Second >= historyMinPlayed {
			ended = append(ended, ap.rec)
		}
	}
	return saved, ended, nil
}

// setupHistory picks the history file (in /config/history) and reports it.
func setupHistory() {
	if !conf().PlexHistory || conf().PlexURL == "" || conf().PlexToken == "" {
		return
	}
	if logFilePath == "" {
		logPlex("Plex history: off — nothing mounted at /config, plays are not saved")
		return
	}
	// the plays and their posters sit in their own folder in /config
	dir := filepath.Join(filepath.Dir(logFilePath), "history")
	if err := os.MkdirAll(dir, 0755); err != nil {
		logError("Plex history: ERROR creating %s — %v (plays are not saved)", dir, err)
		return
	}
	historyPath = filepath.Join(dir, "plays.jsonl")
	setupPosterStore()
	logPlex("Plex history: on")
}

// ── /history page ─────────────────────────────────────────────────────────────

// historyDefaultRows is the page length unless the sidebar's "Rows" setting
// (a cookie) says otherwise; 0 there means all.
const historyDefaultRows = 100

var historyRowChoices = []int{50, 100, 250, 500, 0}

func historyRowLimit(r *http.Request) int {
	if v, err := strconv.Atoi(r.URL.Query().Get("n")); err == nil && v > 0 {
		return v
	}
	if c, err := r.Cookie("history_rows"); err == nil {
		if v, err := strconv.Atoi(c.Value); err == nil && v >= 0 {
			if v == 0 {
				return math.MaxInt
			}
			return v
		}
	}
	return historyDefaultRows
}

// handleHistoryRows saves the default page length and goes back:
// GET /history/rows?n=100&back=/history?user=x
func handleHistoryRows(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil || n < 0 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "history_rows", Value: strconv.Itoa(n), Path: "/", MaxAge: 10 * 365 * 24 * 3600, SameSite: http.SameSiteLaxMode})
	back := r.URL.Query().Get("back")
	if back != "/history" && !strings.HasPrefix(back, "/history?") {
		back = "/history"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// A play is one or more sessions of the same item by the same user, each one
// resuming the last (Tautulli calls this grouping). A play stays open for
// resuming until it reaches playFinishedPct or goes quiet for playResumeWithin;
// past that, only a session that starts in the last 10% still joins it.
const (
	playFinishedPct  = 90
	playResumeWithin = 14 * 24 * time.Hour
)

type play struct {
	sessions    []playRecord // oldest first
	continued   bool         // a day's view of a play that went on after that day
	live        bool         // playing right now
	nowDecision string       // live: how it is sent right now ("" otherwise)
	nowAudioTC  bool
}

// byDay returns one view of the play per day it was watched, oldest first.
// Each holds every session up to the end of that day: a later day shows what
// was watched before it, an earlier day doesn't show what came after. A sitting
// that runs past midnight, paused or not, belongs to the day it started.
func (p *play) byDay() []*play {
	var views []*play
	var sitting time.Time // when the current sitting started
	for i, s := range p.sessions {
		if i == 0 || !pausedInto(p.sessions[i-1], s) {
			sitting = s.Start
		}
		last := i == len(p.sessions)-1
		if last || !pausedInto(s, p.sessions[i+1]) &&
			!dateOnly(p.sessions[i+1].Start, time.Local).Equal(dateOnly(sitting, time.Local)) {
			views = append(views, &play{sessions: p.sessions[:i+1], continued: !last})
		}
	}
	return views
}

func (p *play) last() playRecord { return p.sessions[len(p.sessions)-1] }

// sittingStart is when the latest sitting began: its first session, not the
// one Plex started after a pause. It decides the day the play is listed on.
func (p *play) sittingStart() time.Time {
	i := len(p.sessions) - 1
	for i > 0 && pausedInto(p.sessions[i-1], p.sessions[i]) {
		i--
	}
	return p.sessions[i].Start
}

func (p *play) played() int64 {
	var n int64
	for _, s := range p.sessions {
		n += s.PlayedSec
	}
	return n
}

func (p *play) progress() int {
	m := 0
	for _, s := range p.sessions {
		m = max(m, s.Progress)
	}
	return m
}

// decision is the worst of the play's sessions, or for a live one what it is
// right now: a transcode that has ended must not stay on Now playing.
func (p *play) decision() string {
	if p.nowDecision != "" {
		return p.nowDecision
	}
	d := decisionDirectPlay
	for _, s := range p.sessions {
		if decisionRank(s.Decision) > decisionRank(d) {
			d = s.Decision
		}
	}
	return d
}

func (p *play) audioTranscode() bool {
	if p.nowDecision != "" {
		return p.nowAudioTC
	}
	for _, s := range p.sessions {
		if s.AudioTC {
			return true
		}
	}
	return false
}

func playItemKey(r playRecord) string {
	if r.RatingKey != "" {
		return strings.ToLower(r.User) + "|" + r.RatingKey
	}
	return strings.ToLower(r.User) + "|" + r.Media
}

// resumeNearEndPct: a session of a finished play that starts this late is
// watching the end. It sits below playFinishedPct because players pick up a
// little before where the last one stopped (91% on one, 89% on the next).
const resumeNearEndPct = playFinishedPct - 10

// resumes reports whether r carries on this play. A session that starts near
// the end carries it on even when it already got there: watching the end after
// a restart or on another player, not watching it again.
func (p *play) resumes(r playRecord) bool {
	return playItemKey(p.last()) == playItemKey(r) &&
		(p.progress() < playFinishedPct || r.From >= resumeNearEndPct) &&
		r.Start.Sub(p.last().Stop) < playResumeWithin
}

// skipSlackPct is how much more than its watch time a session may cover before
// it must have skipped ahead: positions are whole percents, read every 30s.
const skipSlackPct = 5

// skippedTo is where r really picked this play up. Once Plex marks an item
// watched (at its own threshold, before the end) it forgets the position, so
// the next session starts at 0 and the viewer skips to where they were. Such
// a session covers far more than it played: count back from where it ended,
// but not past what was already watched.
func (p *play) skippedTo(r playRecord) int {
	if r.From > barStartPct || r.Runtime <= 0 {
		return r.From
	}
	start := r.Progress - int(r.PlayedSec*1000*100/r.Runtime)
	if start <= r.From+skipSlackPct {
		return r.From
	}
	return min(start, p.progress())
}

// groupPlays joins each user's sessions of the same item, also when they
// watched something else in between.
// recs must be sorted oldest first.
func groupPlays(recs []playRecord) []*play {
	var plays []*play
	open := map[string]*play{} // user and item → the latest play of it
	for _, r := range recs {
		k := playItemKey(r)
		p := open[k]
		if p != nil {
			r.From = p.skippedTo(r)
		}
		if p != nil && p.resumes(r) {
			p.sessions = append(p.sessions, r)
			continue
		}
		p = &play{sessions: []playRecord{r}}
		plays = append(plays, p)
		open[k] = p
	}
	return plays
}

// segment is one part of a progress bar: a watched session, or the rest not
// watched yet. Pointing at any part opens the popup listing every part, with
// that part's line highlighted.
type segment struct {
	Left, Width, N  int
	Rest            bool
	Start           bool   // drawn from the bar's very start, over a sliver before it
	When, Range     string // its line in the popup
	Watched, Paused string
}

type sessionNote struct {
	N                  int
	When, Range, Spent string
}

// PosterSet is the poster's srcset, shown w CSS pixels wide.
func (r historyRow) PosterSet(w int) template.Srcset { return posterSet(r.Poster, w) }

type historyRow struct {
	Time, User, Media, Title, Player, Quality, Played, State, Where string
	Device, Res, IP                                                 string
	Remote, DirectStream, Finished, Abandoned                       bool
	ItemURL, StopKey, Progress                                      string
	Pos, Length, StateFor                                           string // live: position / runtime, how long paused
	Poster                                                          string
	VideoTC, AudioTC                                                bool
	Segments                                                        []segment
	Sessions                                                        []sessionNote
}

type historyDay struct {
	Label string
	Rows  []historyRow
}

// navItem is one choice in the sidebar: a link that sets one filter and
// keeps the rest.
type navItem struct {
	Label, Note, Tip string
	URL              template.URL
	On               bool
}

type hiddenField struct{ Name, Value string }

type historyView struct {
	Now       []historyRow
	Days      []historyDay
	Users     []navItem
	Types     []navItem
	Streams   []navItem
	Periods   []navItem
	Progress  []navItem
	KeepNoQ   []hiddenField // other filters, carried by the search form
	Query     string
	Active    []string // short labels of the filters in use, for the phone summary
	Count     int
	Total     int
	Played    string
	Truncated bool
	MoreURL   template.URL
	More      int
	Rows      []navItem
	Focus     string // the show or film the list is narrowed to
	FocusURL  template.URL
	Disabled  bool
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

// pauseGap: a new Plex session on the same player within this long of the
// last one ending is a pause (Plex often hands out a new session on resume),
// so the page shows them as one.
const pauseGap = 15 * time.Minute

// pausedInto reports whether s carries on prev's sitting after a pause.
func pausedInto(prev, s playRecord) bool {
	return prev.Player == s.Player && s.Start.Sub(prev.Stop) <= pauseGap
}

// mergePauses joins back-to-back sessions split only by a pause.
func mergePauses(in []playRecord) []playRecord {
	out := make([]playRecord, 0, len(in))
	for _, s := range in {
		if n := len(out); n > 0 {
			prev := &out[n-1]
			if pausedInto(*prev, s) {
				prev.Stop, prev.PlayedSec = s.Stop, prev.PlayedSec+s.PlayedSec
				prev.Progress = max(prev.Progress, s.Progress)
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// barStartPct: a later session that picks up this close to the beginning is
// drawn from 0. The one before it barely played, and a sliver plus a notch
// would only make the bar's rounded start look cut off.
const barStartPct = 2

// DrawLeft and DrawWidth place the part on the bar; Left and Width stay the
// real range, which is what pointing at the bar goes by.
func (s segment) DrawLeft() int {
	if s.Start {
		return 0
	}
	return s.Left
}

func (s segment) DrawWidth() int { return s.Left + s.Width - s.DrawLeft() }

func toRow(p *play, state string) historyRow {
	last := p.last()
	live := state != ""
	title := last.Title
	if title == last.Media || strings.HasPrefix(last.Media, title+" (") {
		title = ""
	}
	where := ""
	if last.Location == "wan" {
		where = "remote"
		if last.IP != "" {
			where += " " + last.IP
		}
	}
	quality := ""
	for _, s := range p.sessions {
		if s.Quality != "" {
			quality = s.Quality
		}
	}
	videoTC := p.decision() == decisionTranscode
	row := historyRow{
		Time: last.Start.Local().Format("15:04"), User: last.User, Media: last.Media, Title: title,
		Player: last.Player, Quality: quality, Played: fmtRuntime(p.played() * 1000),
		VideoTC: videoTC, AudioTC: !videoTC && p.audioTranscode(), Where: where, State: state,
		DirectStream: p.decision() == decisionDirectStream && !p.audioTranscode(),
	}
	row.Poster = posterURL(last)
	row.ItemURL = itemURL(last)
	reached := p.progress()
	// Past 90% counts as finished, but not while it is still playing: the bar
	// then shows where it really is, not the whole thing.
	row.Finished = !live && reached >= playFinishedPct
	prog := reached
	if row.Finished {
		prog = 100 // past 90% is the credits: count it as the whole thing
	}
	row.Progress = fmt.Sprintf("%d%%", prog)
	row.Abandoned = !live && !p.continued && !row.Finished && time.Since(last.Stop) > playResumeWithin
	row.Device = shortDevice(last.Player)
	row.Res = resLabel(quality)
	row.Remote, row.IP = last.Location == "wan", last.IP
	sessions := mergePauses(p.sessions)
	// When: the latest sitting, from its first piece (a pause or restart
	// splits it in Plex) to where it stopped.
	if sl := sessions[len(sessions)-1]; live {
		row.Time = sl.Start.Local().Format("15:04")
	} else {
		row.Time = sl.Start.Local().Format("15:04") + "–" + sl.Stop.Local().Format("15:04")
	}
	multi := len(sessions) > 1
	lastDay := dateOnly(p.sittingStart(), time.Local)
	for i, s := range sessions {
		from, to := s.From, s.Progress
		if to < from {
			from = to
		}
		if row.Finished && to == reached {
			to = 100
		}
		n := 1
		if multi {
			n = i%4 + 1
		}
		start := s.Start.Local()
		when := start.Format("15:04")
		if !dateOnly(start, time.Local).Equal(lastDay) {
			when = start.Format("Mon 2 Jan") + " · " + when
		}
		if live && i == len(sessions)-1 {
			when += "–now"
		} else {
			when += "–" + s.Stop.Local().Format("15:04")
		}
		// Paused: the time the sitting lasted but nothing played. The live
		// sitting gets "paused now" instead.
		paused := ""
		if d := s.Stop.Sub(s.Start) - time.Duration(s.PlayedSec)*time.Second; d >= time.Minute && !(live && i == len(sessions)-1) {
			paused = fmtRuntime(d.Milliseconds()) + " paused"
		}
		row.Segments = append(row.Segments, segment{Left: from, Width: max(to-from, 1), N: n, Start: i > 0 && from <= barStartPct,
			When: when, Range: fmt.Sprintf("%d → %d%%", from, to), Watched: fmtRuntime(s.PlayedSec*1000) + " watched", Paused: paused})
		row.Sessions = append(row.Sessions, sessionNote{
			N: n, When: when, Range: fmt.Sprintf("%d → %d%%", from, to), Spent: fmtRuntime(s.PlayedSec * 1000),
		})
	}
	if prog < 100 {
		left := ""
		if rt := runtimeOf(last); rt > 0 {
			left = fmtRuntime(rt*int64(100-prog)/100) + " unwatched"
		}
		row.Segments = append(row.Segments, segment{Left: prog, Width: 100 - prog, Rest: true,
			When: "Not watched yet", Range: fmt.Sprintf("%d → 100%%", prog), Watched: left})
	}
	return row
}

// resLabel is the resolution from a saved quality, "1080p" even when older
// records (or Plex) wrote "1080P".
func resLabel(quality string) string {
	res, _, _ := strings.Cut(quality, " ")
	if n := strings.TrimSuffix(strings.ToLower(res), "p"); n != "" && n != strings.ToLower(res) && isAllDigits(n) {
		return n + "p"
	}
	return res
}

// shortDevice turns "Davids-MacBook-Air.local (Plex for Mac)" into "Mac" and
// "Living Room (Plex for Apple TV)" into "Apple TV"; the full label goes in
// the tooltip.
func shortDevice(player string) string {
	name, product := player, ""
	if i := strings.LastIndex(player, " ("); i > 0 && strings.HasSuffix(player, ")") {
		name, product = player[:i], player[i+2:len(player)-1]
	}
	product = strings.TrimPrefix(strings.TrimPrefix(product, "Plex for "), "Plex ")
	switch product {
	case "Samsung", "LG", "Vizio", "Hisense", "Sony", "Philips", "Panasonic", "TCL", "Android TV":
		if !strings.HasSuffix(product, "TV") {
			product += " TV"
		}
	}
	if product != "" {
		return product
	}
	return strings.TrimSuffix(name, ".local")
}

// itemURL lists every play of the row's item: the whole show for an
// episode, the film for anything else.
func itemURL(r playRecord) string {
	if r.Type == "episode" {
		show := r.Show
		if show == "" {
			show, _, _ = strings.Cut(r.Media, " · ")
		}
		return "/history?" + url.Values{"show": {show}}.Encode()
	}
	return "/history?" + url.Values{"item": {r.Media}}.Encode()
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

const streamAudioTC = "audio"

// What each stream type means, for the pill and sidebar tooltips.
const (
	tipDirectPlay   = "Direct play: the file is sent exactly as stored and the device decodes it itself. No work for the server, full quality."
	tipDirectStream = "Direct stream: video and audio are untouched, but Plex repackages them into a container the device accepts (e.g. MKV to MP4). Very light on the server, no quality loss."
	tipVideoTC      = "Video transcode: the server re-encodes the picture because the device can't play the codec, resolution or bitrate, or the connection is too slow. Heavy on the server and lowers quality."
	tipAudioTC      = "Audio transcode: the picture is untouched; only the sound is converted (e.g. TrueHD or DTS to AC3/AAC) because the device or its speakers can't play it. Cheap, no picture loss."
)

func handleHistory(w http.ResponseWriter, r *http.Request) {
	refreshLive()
	recs, ended, err := historyRecords()
	if err != nil {
		logError("Plex history: ERROR reading — %v", err)
		http.Error(w, "could not read history", http.StatusInternalServerError)
		return
	}
	qs := r.URL.Query()

	if qs.Get("format") == "json" {
		if recs == nil {
			recs = []playRecord{}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(recs)
		return
	}

	user := strings.TrimSpace(qs.Get("user"))
	show := strings.TrimSpace(qs.Get("show"))
	item := strings.TrimSpace(qs.Get("item"))
	typ := strings.TrimSpace(qs.Get("type"))
	stream := strings.TrimSpace(qs.Get("decision"))
	done := strings.TrimSpace(qs.Get("done")) // "no": started but not finished, "yes": finished
	q := strings.TrimSpace(qs.Get("q"))
	qLower := strings.ToLower(q)
	days, _ := strconv.Atoi(qs.Get("days"))
	var since time.Time
	if days > 0 {
		since = dateOnly(time.Now(), time.Local).AddDate(0, 0, -(days - 1))
	}
	// A play matches on its latest sitting's day (always, while it is live) and on any session's player
	// or text. matchExceptUser lets the per-user totals honour every other
	// filter.
	matchExceptUser := func(p *play) bool {
		last := p.last()
		switch {
		case show != "" && !strings.EqualFold(last.Show, show) && !strings.HasPrefix(strings.ToLower(last.Media), strings.ToLower(show)+" · "),
			item != "" && !strings.EqualFold(last.Media, item),
			typ != "" && last.Type != typ,
			!since.IsZero() && !p.live && p.sittingStart().Before(since),
			stream == streamAudioTC && (!p.audioTranscode() || p.decision() == decisionTranscode),
			stream != "" && stream != streamAudioTC && p.decision() != stream,
			done == "no" && p.progress() >= playFinishedPct,
			done == "yes" && p.progress() < playFinishedPct:
			return false
		}
		okQ := qLower == ""
		for _, s := range p.sessions {
			if !okQ {
				hay := strings.ToLower(s.Media + " " + s.Title + " " + s.Show + " " + s.Library + " " + s.Player + " " + s.IP)
				okQ = strings.Contains(hay, qLower)
			}
		}
		return okQ
	}
	match := func(p *play) bool {
		return (user == "" || strings.EqualFold(p.last().User, user)) && matchExceptUser(p)
	}

	recs = append(recs, ended...)
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].Start.Before(recs[j].Start) })
	plays := groupPlays(recs)

	types := map[string]bool{}
	userSec := map[string]int64{}
	var allUsersSec int64
	var filtered []*play
	var playedTotal int64
	for _, p := range plays {
		for _, s := range p.sessions {
			types[s.Type] = true
		}
		if _, ok := userSec[p.last().User]; !ok {
			userSec[p.last().User] = 0
		}
		if matchExceptUser(p) {
			userSec[p.last().User] += p.played()
			allUsersSec += p.played()
		}
		if match(p) {
			filtered = append(filtered, p)
			playedTotal += p.played()
		}
	}

	// Now playing: a live stream that resumes a recent play shows its earlier
	// sessions too.
	var now []historyRow
	resumed := map[*play]time.Time{} // play → the day it is live on, shown in Now playing
	historyMu.Lock()
	for _, ap := range historyActive {
		if ap.gone {
			continue // still tracked in case it comes back, but not playing: listed with the ended ones
		}
		types[ap.rec.Type] = true
		if _, ok := userSec[ap.rec.User]; !ok {
			userSec[ap.rec.User] = 0
		}
		p := &play{sessions: []playRecord{ap.rec}, live: true, nowDecision: ap.decision, nowAudioTC: ap.audioTC}
		for i := len(plays) - 1; i >= 0; i-- {
			prev := plays[i]
			if playItemKey(prev.last()) == playItemKey(ap.rec) {
				rec := ap.rec
				rec.From = prev.skippedTo(rec)
				if prev.resumes(rec) {
					p.sessions = append(append([]playRecord{}, prev.sessions...), rec)
					resumed[prev] = dateOnly(p.sittingStart(), time.Local)
				}
				break
			}
		}
		if match(p) {
			state := ap.state
			if state == "" {
				state = "playing"
			}
			row := toRow(p, state)
			row.StopKey = ap.sessionKey
			if state != "playing" {
				if d := time.Since(ap.stateSince); d >= time.Minute {
					row.StateFor = fmtRuntime(d.Milliseconds())
				}
				// and on the current part's popup in the progress bar
				note := state + " now"
				if row.StateFor != "" {
					note = row.StateFor + " " + note
				}
				for i := len(row.Segments) - 1; i >= 0; i-- {
					if !row.Segments[i].Rest {
						row.Segments[i].Paused = note
						break
					}
				}
			}
			if ap.duration > 0 {
				// The last poll can be up to a minute old: move on by the
				// time since, while it is playing.
				off := ap.offset
				if ap.state == "playing" {
					off += time.Since(ap.offsetAt).Milliseconds()
				}
				row.Pos, row.Length = fmtRuntime(min(off, ap.duration)), fmtRuntime(ap.duration)
				if n := len(row.Segments); n > 0 && row.Segments[n-1].Rest && off < ap.duration {
					row.Segments[n-1].Watched = fmtRuntime(ap.duration-off) + " unwatched"
				}
			}
			now = append(now, row)
		}
	}
	historyMu.Unlock()
	sort.Slice(now, func(i, j int) bool { return now[i].User < now[j].User })

	// One row per day a play was watched, newest first. The day a play is live
	// on is left out: Now playing already shows it.
	var rows []*play
	for _, p := range filtered {
		liveDay, isLive := resumed[p]
		for _, v := range p.byDay() {
			start := v.sittingStart()
			if start.Before(since) || isLive && !dateOnly(start, time.Local).Before(liveDay) {
				continue
			}
			rows = append(rows, v)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].sittingStart().After(rows[j].sittingStart()) })

	limit := historyRowLimit(r)
	total := len(rows)
	truncated := total > limit
	if truncated {
		rows = rows[:limit]
	}

	var dayList []historyDay
	for _, p := range rows {
		label := dayLabel(p.sittingStart())
		if len(dayList) == 0 || dayList[len(dayList)-1].Label != label {
			dayList = append(dayList, historyDay{Label: label})
		}
		i := len(dayList) - 1
		dayList[i].Rows = append(dayList[i].Rows, toRow(p, ""))
	}

	// link returns this page's URL with one filter changed (and the row
	// limit reset).
	link := func(key, value string) template.URL {
		v := url.Values{}
		for k, vals := range qs {
			if k != "n" && k != key {
				v[k] = vals
			}
		}
		if value != "" {
			v.Set(key, value)
		}
		if len(v) == 0 {
			return "/history"
		}
		return template.URL("/history?" + v.Encode())
	}
	keep := func(skip string) []hiddenField {
		var f []hiddenField
		for _, k := range []string{"user", "show", "item", "type", "decision", "days", "done", "q"} {
			if k != skip && qs.Get(k) != "" {
				f = append(f, hiddenField{k, qs.Get(k)})
			}
		}
		return f
	}

	userNames := make([]string, 0, len(userSec))
	for u := range userSec {
		userNames = append(userNames, u)
	}
	sort.Slice(userNames, func(i, j int) bool {
		if userSec[userNames[i]] != userSec[userNames[j]] {
			return userSec[userNames[i]] > userSec[userNames[j]]
		}
		return strings.ToLower(userNames[i]) < strings.ToLower(userNames[j])
	})
	usersNav := []navItem{{Label: "Everyone", Note: fmtHours(allUsersSec), URL: link("user", ""), On: user == ""}}
	for _, u := range userNames {
		usersNav = append(usersNav, navItem{Label: u, Note: fmtHours(userSec[u]), URL: link("user", u), On: strings.EqualFold(u, user)})
	}

	typesNav := []navItem{{Label: "All", URL: link("type", ""), On: typ == ""}}
	typeKeys := make([]string, 0, len(types))
	for t := range types {
		if t != "" {
			typeKeys = append(typeKeys, t)
		}
	}
	sort.Slice(typeKeys, func(i, j int) bool { return typeLabel(typeKeys[i]) < typeLabel(typeKeys[j]) })
	for _, t := range typeKeys {
		typesNav = append(typesNav, navItem{Label: typeLabel(t), URL: link("type", t), On: t == typ})
	}

	streamsNav := []navItem{{Label: "Any", URL: link("decision", ""), On: stream == ""}}
	for _, s := range []struct{ v, label, tip string }{
		{decisionDirectPlay, "Direct play", tipDirectPlay}, {decisionDirectStream, "Direct stream", tipDirectStream},
		{decisionTranscode, "Video transcode", tipVideoTC}, {streamAudioTC, "Audio transcode", tipAudioTC},
	} {
		streamsNav = append(streamsNav, navItem{Label: s.label, Tip: s.tip, URL: link("decision", s.v), On: s.v == stream})
	}

	periodsNav := []navItem{{Label: "All time", URL: link("days", ""), On: days <= 0}}
	for _, d := range []struct {
		v     int
		label string
	}{{1, "Today"}, {7, "7 days"}, {30, "30 days"}, {90, "90 days"}, {365, "Year"}} {
		periodsNav = append(periodsNav, navItem{Label: d.label, URL: link("days", strconv.Itoa(d.v)), On: d.v == days})
	}

	progressNav := []navItem{
		{Label: "All", URL: link("done", ""), On: done == ""},
		{Label: "Unfinished", URL: link("done", "no"), On: done == "no"},
		{Label: "Finished", URL: link("done", "yes"), On: done == "yes"},
	}

	var active []string
	focus, focusClear := show, link("show", "")
	if item != "" {
		focus, focusClear = item, link("item", "")
	}
	if focus != "" {
		active = append(active, focus)
	}
	for _, nav := range [][]navItem{usersNav[1:], typesNav[1:], progressNav[1:], streamsNav[1:], periodsNav[1:]} {
		for _, n := range nav {
			if n.On {
				active = append(active, n.Label)
			}
		}
	}
	if q != "" {
		active = append(active, "“"+q+"”")
	}

	moreN := min(total-len(rows), max(limit, 1))
	more := url.Values{}
	for k, vals := range qs {
		more[k] = vals
	}
	more.Set("n", strconv.Itoa(len(rows)+moreN))

	// Rows setting: link back to this view without an explicit ?n=.
	backV := url.Values{}
	for k, vals := range qs {
		if k != "n" {
			backV[k] = vals
		}
	}
	back := "/history"
	if len(backV) > 0 {
		back += "?" + backV.Encode()
	}
	cur := historyDefaultRows
	if c, err := r.Cookie("history_rows"); err == nil {
		if v, err := strconv.Atoi(c.Value); err == nil && v >= 0 {
			cur = v
		}
	}
	var rowsNav []navItem
	for _, n := range historyRowChoices {
		label := strconv.Itoa(n)
		if n == 0 {
			label = "All"
		}
		rowsNav = append(rowsNav, navItem{Label: label, On: n == cur,
			URL: template.URL("/history/rows?" + url.Values{"n": {strconv.Itoa(n)}, "back": {back}}.Encode())})
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := historyTmpl.Execute(w, historyView{
		Now: now, Days: dayList,
		Users: usersNav, Types: typesNav, Streams: streamsNav, Periods: periodsNav, Progress: progressNav,
		KeepNoQ: keep("q"),
		Query:   q, Active: active,
		Count: len(rows), Total: total, Played: fmtHours(playedTotal),
		Truncated: truncated, MoreURL: template.URL("/history?" + more.Encode()), More: moreN, Rows: rowsNav, Focus: focus, FocusURL: focusClear,
		Disabled: conf().PlexURL == "" || conf().PlexToken == "" || !conf().PlexHistory,
	}); err != nil && !clientGone(err) {
		logError("Plex history: ERROR rendering page — %v", err)
	}
}

var historyTmpl = template.Must(template.New("history").Funcs(template.FuncMap{"join": strings.Join, "tip": func(k string) string {
	return map[string]string{"video": tipVideoTC, "audio": tipAudioTC, "direct": tipDirectStream}[k]
}}).Parse(`<!doctype html>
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
<link rel="apple-touch-icon" sizes="1024x1024" href="/apple-touch-icon.png?v=6">
<title>History</title>
<link rel="icon" type="image/png" sizes="256x256" href="/favicon.png?v=2">
` + faviconLink("/history") + `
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
  --plex:      #ffd166;
  --accent:    var(--plex); /* Plex yellow: selection and highlights */
  --arr:       #35d0e0;
  --err:       #ff6b6b;
  /* Session segments: Plex yellow, honey, cream, deep gold (light/dark in
     turn), plus a 2px notch where two meet. */
  --s1: #ffd166; --s2: #e39a2d; --s3: #fff3cf; --s4: #8a6420;
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 0 1.25rem calc(4rem + env(safe-area-inset-bottom));
  background: var(--bg); color: var(--text);
  font: 15px/1.5 "Inter", ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
a { color: inherit; }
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
/* Phone only: the whole title block steps to the next page, rotating
   Calendar → History → Logs (desktop shows both other pages as links). */
.swap { display: none; }
.sub {
  font-size: .72rem; font-weight: 600; letter-spacing: .02em;
  color: var(--text-faint); text-decoration: none; transition: color .12s ease;
}
.sub:hover { color: var(--arr); }

.layout { max-width: 1200px; margin: 0 auto; }
.stat { display: flex; gap: 1.5rem; margin-left: auto; }
.stat div { display: flex; flex-direction: column; align-items: flex-end; }
.stat b { font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em; line-height: 1.25; font-variant-numeric: tabular-nums; }
.stat span { font-size: .64rem; color: var(--text-faint); text-transform: uppercase; letter-spacing: .07em; font-weight: 600; }

/* ── filters: a closed panel at the top of the list; the bar says what's on ── */
.filters { background: var(--surface); border: 1px solid rgba(255, 209, 102, .22); border-radius: 10px; padding: 0 1rem; margin-bottom: 1.25rem; }
.filters:hover, .filters[open] { border-color: rgba(255, 209, 102, .38); }
.filters > summary {
  display: flex; align-items: center; gap: .6rem; padding: .65rem 0; cursor: pointer; list-style: none;
  font-size: .9rem; color: var(--text-dim); -webkit-tap-highlight-color: transparent;
}
.filters > summary::-webkit-details-marker { display: none; }
.filters > summary b { color: var(--accent); font-weight: 600; }
.filters > summary svg.fi { width: 1rem; height: 1rem; color: var(--accent); flex: none; }
.filters > summary em { flex: 1; min-width: 0; text-align: right; font-style: normal; color: var(--accent); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.filters > summary .chev { width: 1rem; height: 1rem; color: var(--accent); flex: none; margin-left: auto; transition: transform .15s; }
.filters > summary em + .reset + .chev { margin-left: 0; }
.filters[open] > summary .chev { transform: rotate(180deg); }
.filters[open] { padding-bottom: 1rem; }
.filters[open] > summary { border-bottom: 1px solid rgba(255, 209, 102, .16); margin-bottom: 1rem; }
/* One line per filter: its name on the left, its choices as chips. */
.fgrid { display: grid; grid-template-columns: 7rem minmax(0, 1fr); gap: .7rem 1rem; align-items: start; margin-top: 1.1rem; }
.fgrid .sep { grid-column: 1 / -1; height: 1px; background: var(--line-soft); margin: .15rem 0; }
.search input {
  width: 100%; background: var(--bg); border: 1px solid var(--line-soft); border-radius: 10px;
  color: var(--text); padding: .45rem .7rem; font-size: .85rem;
}
.search input:focus { outline: none; border-color: var(--arr); }
.filters input::placeholder { color: var(--text-faint); opacity: .55; }
.filters input.on { border-color: rgba(255, 209, 102, .45); color: var(--accent); }
.filters h3 {
  margin: 0; padding-top: .45rem;
  font-size: .68rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase; color: var(--text-faint);
}
/* Every choice is the same chip: one height, one radius. */
.chips { display: flex; flex-wrap: wrap; gap: .35rem; }
.chips a {
  display: inline-flex; align-items: baseline; gap: .45rem;
  padding: .3rem .7rem; border-radius: 10px; border: 1px solid var(--line-soft); background: var(--bg);
  text-decoration: none; font-size: .82rem; line-height: 1.25; color: var(--text-dim); white-space: nowrap;
}
.chips a small { color: var(--text-faint); font-size: .72rem; font-variant-numeric: tabular-nums; }
.chips a:hover { color: var(--text); border-color: var(--text-faint); }
.chips a.on { background: rgba(255, 209, 102, .1); border-color: rgba(255, 209, 102, .45); color: var(--accent); font-weight: 550; }
.chips a.on small { color: var(--accent); opacity: .75; }
/* Reset: quiet, only there while a filter is on, in the Filters bar. */
.reset { display: inline-flex; align-items: center; gap: .25rem; line-height: 1; font-size: .72rem; color: var(--text-faint); text-decoration: none; opacity: .75; flex: none; }
.reset svg { width: .8rem; height: .8rem; }
.reset:hover { color: var(--accent); opacity: 1; }

/* ── list ── */
h2 {
  display: flex; justify-content: space-between; align-items: baseline;
  font-size: .7rem; font-weight: 650; letter-spacing: .08em; text-transform: uppercase;
  color: var(--text-faint); margin: 1.75rem 0 .55rem; padding: 0 .25rem;
}
main > h2:first-child { margin-top: .35rem; }
h2 span { font-weight: 550; letter-spacing: .02em; text-transform: none; font-variant-numeric: tabular-nums; }
/* Now playing: its own tinted box, compact rows with the bar under the pills,
   and a line under the whole block before the history starts. */
.nowbox { margin: .35rem 0 0; }
.nowbox + h2, .nowbox + .meta, .nowbox + .empty { margin-top: 1.6rem; padding-top: 1.4rem; border-top: 1px solid var(--line-soft); }
h2.now { color: var(--accent); margin: 0 0 .55rem; }
h2.now span { color: var(--text-faint); }
.nowgrid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: .75rem; }
.nrow {
  display: grid; grid-template-columns: 4.9rem minmax(0, 1fr) auto; grid-template-rows: auto 1fr auto auto;
  gap: .3rem 1.25rem; padding: .85rem 1rem .85rem .85rem; border-radius: 10px;
  background: rgba(255, 209, 102, .045); border: 1px solid rgba(255, 209, 102, .22);
}
/* Fixed slots, so nothing moves when a stream pauses: poster down the left,
   title with the state right after it + Stop, user and device, then at the
   bottom the stream tags and the bar. */
.nrow .poster { grid-column: 1; grid-row: 1 / -1; width: 4.9rem; height: 7.35rem; align-self: center; border-radius: 10px; object-fit: cover; }
.nrow .l1 { grid-column: 2; grid-row: 1; align-self: center; }
.nrow .stop.nstop { grid-column: 3; grid-row: 1; justify-self: end; }
.nrow .l2 { grid-column: 2 / -1; grid-row: 2; align-self: start; margin: 0; }
.nrow .pslot { grid-column: 2 / -1; grid-row: 3; align-self: end; min-height: 1.3rem; display: flex; flex-wrap: wrap; align-items: center; gap: .3rem .5rem; }
.nrow .pslot .tag, .nrow .pslot .pill { margin-left: 0; vertical-align: 0; }
/* the title gives way to the state: it is cut short, the state never is */
.nrow .l1 { display: flex; align-items: center; gap: .6rem; min-width: 0; }
.nrow .nt { min-width: 0; overflow: hidden; text-overflow: ellipsis; }
.nrow .nprog { grid-column: 2 / -1; grid-row: 4; margin-top: .3rem; }
.nprog { margin-top: .45rem; position: relative; outline: none; }
.nprog .track { --notch: #1e1e1f; margin: 0; height: 8px; border-radius: 4px; }
/* Stop: a quiet icon, filled red when pointed at; a click asks first.
   It grows when its text becomes "Stopping…" or "Failed". */
.stop.nstop {
  display: inline-flex; align-items: center; justify-content: center; margin: 0;
  min-width: 1.6rem; height: 1.6rem; padding: 0 .3rem; border-radius: 99px; border: 0;
  background: rgba(255, 255, 255, .07); color: var(--text-dim); font-size: .72rem;
}
.nstop svg { width: 1rem; height: 1rem; }
.stop.nstop:hover, .stop.nstop:focus-visible { background: var(--err); color: #2a0b0b; outline: none; }
/* under the bar like a player: where it is on the left, the runtime on the right */
.nprog .dur { display: flex; justify-content: space-between; margin-top: .35rem; font-size: .74rem; line-height: 1.3; color: var(--text-faint); text-align: left; white-space: nowrap; font-variant-numeric: tabular-nums; }
.nprog .dur b { color: var(--text); font-weight: 550; }
/* paused / buffering: a yellow pill right after the title */
.pst { flex: none; display: inline-flex; align-items: center; gap: .2rem; padding: .18rem .55rem .18rem .4rem; border-radius: 99px; background: rgba(255, 209, 102, .14); font-size: .74rem; line-height: 1.3; color: var(--plex); font-weight: 650; text-transform: capitalize; white-space: nowrap; }
.pst em { font-style: normal; font-weight: 500; text-transform: none; opacity: .75; margin-left: .15rem; }
.pst svg { width: .8rem; height: .8rem; }
.list { background: var(--surface); border: 1px solid var(--line-soft); border-radius: 10px; }
/* the same slim gap above, below and left of the poster */
.row {
  display: grid; grid-template-columns: 4rem minmax(0, 1fr) auto 8rem; gap: 0 .9rem; align-items: center;
  padding: .5rem .9rem .5rem .5rem; border-top: 1px solid var(--line-soft);
}
.row .when, .row .prog { margin-left: .35rem; } /* the rest keeps its wider spacing */
.row:first-child { border-top: 0; }
.poster { width: 4rem; height: 6rem; border-radius: 10px; object-fit: cover; background: var(--surface-2); display: block; }
.what { min-width: 0; }
.l1 { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.media { font-weight: 600; text-decoration: none; }
a.media:hover { color: var(--accent); }
.row.ab { opacity: .5; }
.row.ab:hover { opacity: .85; }
.done { display: inline-flex; color: var(--text-faint); opacity: .7; margin-left: .45rem; vertical-align: -.12em; }
.done svg { width: .9rem; height: .9rem; }
.stop {
  margin-left: .5rem; vertical-align: 1px; font: inherit; font-size: .68rem; font-weight: 650; line-height: 1;
  padding: .22rem .55rem; border-radius: 999px; cursor: pointer;
  background: transparent; color: var(--err); border: 1px solid rgba(255, 107, 107, .5);
}
.stop:hover { background: rgba(255, 107, 107, .12); }
.stop:disabled { opacity: .6; cursor: default; }
.focus {
  display: flex; justify-content: space-between; align-items: center; gap: .5rem;
  margin: 0 0 1rem; padding: .45rem .5rem .45rem .7rem; border-radius: 10px;
  background: rgba(255, 209, 102, .1); border: 1px solid rgba(255, 209, 102, .45); color: var(--accent); font-weight: 600; font-size: .88rem;
}
.focus a { text-decoration: none; font-size: 1.1rem; line-height: 1; padding: 0 .3rem; color: var(--accent); }
.title { color: var(--text-dim); font-size: .9em; }
.title::before { content: "·"; margin: 0 .4rem; color: var(--text-faint); }
/* Details wrap as a flex row with fixed gaps, so a tag or pill that wraps
   starts flush left with even space above and below it. */
.l2 { display: flex; flex-wrap: wrap; align-items: center; gap: .3rem .5rem; margin-top: .2rem; font-size: .8rem; line-height: 1.55; color: var(--text-faint); }
.l2 .tag, .l2 .pill { margin-left: 0; vertical-align: 0; }
.l2 .d + .d::before { content: "·"; margin: 0 .5rem 0 0; }
.l2 .user { color: var(--text-dim); }
.l2 .tm { display: none; }
/* resolution, remote and stream type all share one tag look; only a video
   transcode is coloured, as the one worth noticing */
.tag, .pill { display: inline-block; vertical-align: 1px; margin-left: .5rem; font-size: .66rem; font-weight: 600; line-height: 1; letter-spacing: .03em; padding: .2rem .35rem; border-radius: 10px; background: var(--surface-2); color: var(--text-dim); white-space: nowrap; }
.pill.vtc { color: var(--err); }
.tip { position: relative; cursor: help; outline: none; }
.tip:hover::after, .tip:focus::after {
  content: attr(data-tip); position: absolute; left: -.2rem; top: calc(100% + .45rem); z-index: 20;
  width: 17rem; white-space: normal; text-align: left;
  background: #20242d; border: 1px solid #323846; border-radius: 10px; padding: .55rem .7rem;
  box-shadow: 0 12px 32px rgba(0, 0, 0, .45);
  font-size: .76rem; font-weight: 450; line-height: 1.45; letter-spacing: 0; color: var(--text-dim);
}
.pill.st { color: var(--plex); }
.when { white-space: nowrap; color: var(--text-dim); font-size: .85rem; font-variant-numeric: tabular-nums; text-align: right; line-height: 1.3; }
.when small { display: block; color: var(--text-faint); font-size: .7rem; white-space: nowrap; }

/* progress bar: one part per session, plus what is not watched yet */
/* .when and .prog share line metrics, so the time sits level with the watched
   total and the session count with the bar */
.prog { position: relative; outline: none; cursor: default; }
.prog .track { margin: .3rem 0; }
.dur { text-align: right; line-height: 1.3; white-space: nowrap; font-size: .85rem; color: var(--text-dim); font-variant-numeric: tabular-nums; }
.track { position: relative; height: 5px; margin-top: .35rem; background: var(--surface-2); border-radius: 3px; }
.track span { position: absolute; top: 0; height: 100%; min-width: 3px; background: var(--c); }
/* One continuous pill: only its outer ends are round. Where two sessions
   meet, a 2px notch in the card's colour separates them. */
.track .seg:first-child, .track .seg.start { border-top-left-radius: 99px; border-bottom-left-radius: 99px; }
.track .seg:last-child, .track .seg:has(+ .rest) { border-top-right-radius: 99px; border-bottom-right-radius: 99px; }
.track .seg:not(.rest) + .seg:not(.rest):not(.start) { box-shadow: -2px 0 0 var(--notch, var(--surface)); }
.n1 { --c: var(--s1); } .n2 { --c: var(--s2); } .n3 { --c: var(--s3); } .n4 { --c: var(--s4); }
/* Pointing anywhere along the bar (or tapping it) picks the part under the
   pointer, or the nearest one, so there are no blind spots between thin
   parts; the zone reaches a little above and below. That part and its popup
   line stay bright while the rest fade; the bar keeps its shape. */
.track::before { content: ""; position: absolute; inset: -9px 0; }
.track .seg { cursor: default; outline: none; transition: background-color .12s; }
.track .seg.rest { background: transparent; }
/* faded by colour, not opacity, so the notches stay crisp */
.track:has(.seg.on) .seg:not(.on):not(.rest) { background: color-mix(in srgb, var(--c) 50%, var(--surface-2)); }
.track .seg.rest.on { background: rgba(255, 255, 255, .12); }
.pop {
  display: none; position: absolute; right: -.4rem; top: calc(100% + .5rem); z-index: 10; min-width: 15rem;
  background: #1d2129; border: 1px solid #2c313c; border-radius: 10px;
  padding: .7rem .85rem; box-shadow: 0 16px 40px rgba(0, 0, 0, .5);
  font-size: .78rem; white-space: nowrap; font-variant-numeric: tabular-nums;
  grid-template-columns: auto 1fr auto; column-gap: .65rem; row-gap: .1rem;
}
.nprog .pop { left: 0; right: auto; }
.pop.up { top: auto; bottom: calc(100% + .5rem); }
.prog.open .pop, .nprog.open .pop { display: grid; }
/* lift the row whose popup is open above the rows after it */
.row:has(.open), .nrow:has(.open) { position: relative; z-index: 5; }
.pop .pr { display: contents; }
.pop .pr > * { opacity: .62; transition: opacity .12s; }
.pop .pr.hl > * { opacity: 1; }
.pop i { grid-column: 1; grid-row: span 2; align-self: start; margin-top: .45em; width: .85rem; height: .3rem; border-radius: 2px; background: var(--c); }
.pop .rest i { background: none; box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .3); }
.pop .w { grid-column: 2; color: var(--text); font-weight: 550; }
.pop .r { grid-column: 3; color: var(--text-dim); font-weight: 400; text-align: right; padding-left: 1rem; }
.pop .sub { grid-column: 2 / 4; color: var(--text-faint); font-size: .72rem; font-weight: 400; margin-bottom: .5rem; }
.pop .pr:last-child .sub { margin-bottom: 0; }

.meta { color: var(--text-faint); font-size: .8rem; margin: .9rem .25rem 0; text-align: right; }
.meta a { color: var(--text-dim); }
.empty {
  color: var(--text-faint); padding: 3rem 1rem; text-align: center;
  border: 1px dashed var(--line-soft); border-radius: 10px; font-size: .9rem;
}

@media (max-width: 900px) {
  .nowgrid { grid-template-columns: minmax(0, 1fr); }
  .nrow { grid-template-columns: 4.3rem minmax(0, 1fr) auto; column-gap: 1rem; }
  .nrow .poster { width: 4.3rem; height: 6.45rem; }
  .pst em { display: none; } /* no room; the bar's popup has it */
  /* the title wraps here, and the state follows its last word */
  .nrow .l1 { display: block; }
  .nrow .nt { overflow: visible; }
  .nrow .nt::after { content: " "; } /* a space, so a wrapped pill starts flush */
  .nrow .pst { vertical-align: .12em; }
  html { font-size: 17px; }
  body { font-size: 16px; }
  .sub + .sub { display: none; }
  .swap { display: block; position: absolute; inset: -.4rem -.6rem; -webkit-tap-highlight-color: transparent; }
  .filters { margin-bottom: .75rem; }
  .fgrid { grid-template-columns: minmax(0, 1fr); gap: .35rem; }
  .fgrid h3 { padding-top: .5rem; }
  .fgrid .sep { margin: .5rem 0 .2rem; }
  /* the same gap on all four sides of the poster: left, top, bottom (it sits
     in the middle when the text runs taller) and to the title */
  .row { grid-template-columns: 3.4rem minmax(0, 1fr); gap: 0 .8rem; align-items: start; padding: .5rem .8rem .5rem .5rem; }
  .row .prog { margin-left: 0; }
  .poster { width: 3.4rem; height: 5.1rem; grid-row: span 2; align-self: center; }
  .when { display: none; }
  .l1 { white-space: normal; line-height: 1.35; }
  .l2 .tm { display: inline; color: var(--text-dim); }
  .l2 .tm::after { content: "·"; margin: 0 0 0 .5rem; color: var(--text-faint); }
  .prog { grid-column: 2; display: flex; align-items: center; gap: .7rem; padding: .45rem 0 0; }
  .dur { order: 2; font-size: .8rem; min-width: 3.4rem; }
  .track, .prog .track { flex: 1; margin: 0; }
}
` + tabbarCSS + `</style>
</head>
<body>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/history">History</a></h1>
<div class="subs"><a class="sub" href="/logs">Logs</a><a class="sub" href="/calendar">Calendar</a><a class="sub" href="/cleanup">Cleanup</a><a class="sub" href="/settings">Settings</a></div>
<a class="swap" href="/logs" aria-hidden="true" tabindex="-1"></a>
</div>
{{if not .Disabled}}<div class="stat"><div><b>{{.Total}}</b><span>plays</span></div><div><b>{{.Played}}</b><span>watched</span></div></div>{{end}}
</div></div>
{{define "row"}}<div class="row{{if .Abandoned}} ab{{end}}"{{if .Abandoned}} title="Not finished: stopped at {{.Progress}}"{{end}}>
{{if .Poster}}<img class="poster" src="{{.Poster}}" srcset="{{.PosterSet 64}}" loading="lazy" alt="">{{else}}<div class="poster"></div>{{end}}
<div class="what">
<div class="l1"><a class="media" href="{{.ItemURL}}">{{.Media}}</a>{{if .Title}}<span class="title">{{.Title}}</span>{{end}}{{if .Finished}}<span class="done" title="Finished" aria-label="Finished"><svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="8" cy="8" r="6.6"/><path d="M5.3 8.2l1.8 1.8 3.6-3.8"/></svg></span>{{end}}</div>
<div class="l2"><span class="tm">{{.Time}}</span><span class="d user">{{.User}}</span><span class="d" title="{{.Player}}">{{.Device}}</span>{{if .Res}}<span class="tag" title="{{.Quality}}">{{.Res}}</span>{{end}}{{if .Remote}}<span class="tag" title="{{if .IP}}{{.IP}}{{else}}remote{{end}}">remote</span>{{end}}{{if .VideoTC}}<span class="pill vtc tip" tabindex="0" data-tip="{{tip "video"}}">video transcode</span>{{else if .AudioTC}}<span class="pill atc tip" tabindex="0" data-tip="{{tip "audio"}}">audio transcode</span>{{else if .DirectStream}}<span class="pill ds tip" tabindex="0" data-tip="{{tip "direct"}}">direct stream</span>{{end}}{{if and .State (ne .State "playing")}}<span class="pill st">{{.State}}</span>{{end}}{{if .StopKey}}<button class="stop" data-session="{{.StopKey}}" data-what="{{.Media}} for {{.User}}">Stop</button>{{end}}</div>
</div>
<div class="when">{{.Time}}{{if gt (len .Sessions) 1}}<small>{{len .Sessions}} sessions</small>{{end}}</div>
<div class="prog">
<div class="dur" title="Watched (pauses not counted)">{{.Played}}</div>
<div class="track">{{range $i, $s := .Segments}}<span class="seg{{if .Rest}} rest{{else}} n{{.N}}{{end}}{{if .Start}} start{{end}}" data-i="{{$i}}" data-l="{{.Left}}" data-w="{{.Width}}" tabindex="0" style="left: {{.DrawLeft}}%; width: {{.DrawWidth}}%"></span>{{end}}</div>
<div class="pop">{{range $i, $s := .Segments}}<div class="pr{{if .Rest}} rest{{else}} n{{.N}}{{end}}" data-i="{{$i}}"><i></i><span class="w">{{.When}}</span><span class="r">{{.Range}}</span><span class="sub">{{.Watched}}{{if and .Watched .Paused}} · {{end}}{{.Paused}}</span></div>{{end}}</div>
</div>
</div>{{end}}
{{define "nowrow"}}<div class="nrow">
{{if .Poster}}<img class="poster" src="{{.Poster}}" srcset="{{.PosterSet 78}}" loading="lazy" alt="">{{else}}<div class="poster"></div>{{end}}
<div class="l1"><span class="nt"><a class="media" href="{{.ItemURL}}">{{.Media}}</a>{{if .Title}}<span class="title">{{.Title}}</span>{{end}}</span>{{if and .State (ne .State "playing")}}<span class="pst"><svg viewBox="0 0 16 16" aria-hidden="true"><rect x="4" y="3.5" width="2.6" height="9" rx="1" fill="currentColor"/><rect x="9.4" y="3.5" width="2.6" height="9" rx="1" fill="currentColor"/></svg>{{.State}}{{if .StateFor}}<em>· {{.StateFor}}</em>{{end}}</span>{{end}}</div>
<div class="l2"><span class="d user">{{.User}}</span><span class="d" title="{{.Player}}">{{.Device}}</span></div>
{{if .StopKey}}<button class="stop nstop" data-session="{{.StopKey}}" data-what="{{.Media}} for {{.User}}" title="Stop this stream"><svg viewBox="0 0 16 16" aria-hidden="true"><rect x="4" y="4" width="8" height="8" rx="1.5" fill="currentColor"/></svg></button>{{end}}
<div class="pslot">{{if .Res}}<span class="tag" title="{{.Quality}}">{{.Res}}</span>{{end}}{{if .Remote}}<span class="tag" title="{{if .IP}}{{.IP}}{{else}}remote{{end}}">remote</span>{{end}}{{if .VideoTC}}<span class="pill vtc tip" tabindex="0" data-tip="{{tip "video"}}">video transcode</span>{{else if .AudioTC}}<span class="pill atc tip" tabindex="0" data-tip="{{tip "audio"}}">audio transcode</span>{{else if .DirectStream}}<span class="pill ds tip" tabindex="0" data-tip="{{tip "direct"}}">direct stream</span>{{end}}</div>
<div class="nprog">
<div class="track">{{range $i, $s := .Segments}}<span class="seg{{if .Rest}} rest{{else}} n{{.N}}{{end}}{{if .Start}} start{{end}}" data-i="{{$i}}" data-l="{{.Left}}" data-w="{{.Width}}" tabindex="0" style="left: {{.DrawLeft}}%; width: {{.DrawWidth}}%"></span>{{end}}</div>
<div class="pop">{{range $i, $s := .Segments}}<div class="pr{{if .Rest}} rest{{else}} n{{.N}}{{end}}" data-i="{{$i}}"><i></i><span class="w">{{.When}}</span><span class="r">{{.Range}}</span><span class="sub">{{.Watched}}{{if and .Watched .Paused}} · {{end}}{{.Paused}}</span></div>{{end}}</div>
<div class="dur">{{if .Pos}}<b>{{.Pos}}</b><span>{{.Length}}</span>{{else}}<b>{{.Progress}}</b>{{end}}</div>
</div>
</div>{{end}}
<div class="layout">
<aside class="side rail navonly">` + railHead("/history") + `</aside>
<details class="filters">
<summary><svg class="fi" viewBox="0 0 16 16" aria-hidden="true"><path d="M2.5 4h11M4.5 8h7M6.5 12h3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg><b>Filters</b>{{if .Active}}<em>{{join .Active " · "}}</em><a class="reset" href="/history" title="Reset filters"><svg viewBox="0 0 16 16" aria-hidden="true"><path d="M3.2 8a4.8 4.8 0 1 0 1.4-3.4M3 2.6v2.6h2.6" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>Reset</a>{{end}}<svg class="chev" viewBox="0 0 16 16" aria-hidden="true"><path d="M4.5 6.5 8 10l3.5-3.5" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg></summary>
{{if .Focus}}<div class="focus"><span>{{.Focus}}</span><a href="{{.FocusURL}}" title="Show everything">×</a></div>{{end}}
<form class="search" method="get" action="/history">
{{range .KeepNoQ}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{end}}
<input type="search" name="q" value="{{.Query}}"{{if .Query}} class="on"{{end}} placeholder="Search title, library, IP…" autocomplete="off">
</form>
<div class="fgrid">
<h3>Users</h3>
<nav class="chips">{{range .Users}}<a{{if .On}} class="on"{{end}} href="{{.URL}}">{{.Label}}{{if .Note}}<small>{{.Note}}</small>{{end}}</a>{{end}}</nav>
<h3>Media</h3>
<nav class="chips">{{range .Types}}<a{{if .On}} class="on"{{end}} href="{{.URL}}">{{.Label}}</a>{{end}}</nav>
<h3>Progress</h3>
<nav class="chips">{{range .Progress}}<a{{if .On}} class="on"{{end}} href="{{.URL}}">{{.Label}}</a>{{end}}</nav>
<h3>Period</h3>
<nav class="chips">{{range .Periods}}<a{{if .On}} class="on"{{end}} href="{{.URL}}">{{.Label}}</a>{{end}}</nav>
<h3>Stream</h3>
<nav class="chips">{{range .Streams}}<a{{if .On}} class="on"{{end}} href="{{.URL}}"{{if .Tip}} title="{{.Tip}}"{{end}}>{{.Label}}</a>{{end}}</nav>
<div class="sep"></div>
<h3>Rows per page</h3>
<nav class="chips">{{range .Rows}}<a{{if .On}} class="on"{{end}} href="{{.URL}}">{{.Label}}</a>{{end}}</nav>
</div>
</details>
<main id="content">
{{if .Disabled}}
<div class="empty">History is off — set plex.url in settings.json and PLEX_TOKEN in the env (and leave plex.history on).</div>
{{else}}
{{if .Now}}<section class="nowbox"><h2 class="now">Now playing{{if gt (len .Now) 1}}<span>{{len .Now}} streams</span>{{end}}</h2><div class="nowgrid">{{range .Now}}{{template "nowrow" .}}{{end}}</div></section>{{end}}
{{range .Days}}<h2>{{.Label}}</h2><div class="list">{{range .Rows}}{{template "row" .}}{{end}}</div>
{{else}}{{if not .Now}}<div class="empty">No plays recorded{{if .Active}} matching these filters{{end}} yet.</div>{{end}}{{end}}
{{if .Days}}<div class="meta">{{if .Truncated}}showing latest {{.Count}} of {{.Total}} · <a class="more" href="{{.MoreURL}}">show {{.More}} more</a> · {{end}}auto-refreshes every {{if .Now}}15{{else}}60{{end}}s</div>{{end}}
{{end}}
</main>
</div>
<script>
(function () {
  // "show more" grows the list in place: no navigation, so the scroll
  // position stays put; the URL is updated so a reload keeps the length.
  // Filters, Reset, rows per page, search and title links swap the page in
  // place instead of reloading it, so it doesn't blink: the sidebar, list
  // and header totals are replaced, the scroll position and the phone's
  // Filters panel stay as they are. Back/Forward still work.
  // An answer that comes late is dropped: after another tap, or after the
  // page was left (root is only replaced when another page is swapped in).
  var seq = 0, root = document.querySelector(".layout");
  function late(my) { return my !== seq || !root.isConnected; }
  async function swapTo(url, push, my) {
    var res = await fetch(url, { headers: { "Accept": "text/html" } });
    if (!res.ok) throw new Error(res.status);
    var doc = new DOMParser().parseFromString(await res.text(), "text/html");
    if (late(my)) return;
    var f = document.querySelector(".filters"), open = f && f.open;
    var q = document.activeElement && document.activeElement.name === "q";
    [".filters", "#content", ".topbar .stat"].forEach(function (sel) {
      var cur = document.querySelector(sel), next = doc.querySelector(sel);
      if (cur && next) cur.replaceWith(next);
    });
    f = document.querySelector(".filters"); if (f) f.open = open;
    if (q) { var i = document.querySelector('.search input[name="q"]'); if (i) { i.focus(); i.setSelectionRange(i.value.length, i.value.length); } }
    if (push) history.pushState(null, "", res.redirected ? res.url : url);
  }
  function swapOrGo(url, push) { var my = ++seq; swapTo(url, push, my).catch(function () { if (!late(my)) window.location = url; }); }
  document.addEventListener("click", function (e) {
    var a = e.target.closest("a");
    if (!a || a.classList.contains("more") || a.target || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    if (a.origin !== location.origin || !/^\/history(\/rows)?$/.test(a.pathname) || a.closest(".tabbar")) return;
    e.preventDefault();
    swapOrGo(a.href, true);
  });
  document.addEventListener("submit", function (e) {
    var form = e.target.closest("form.search");
    if (!form) return;
    e.preventDefault();
    swapOrGo("/history?" + new URLSearchParams(new FormData(form)).toString(), true);
  });
  window.addEventListener("popstate", function () { swapOrGo(location.href, false); });
  document.addEventListener("click", async function (e) {
    var a = e.target.closest("a.more");
    if (!a) return;
    e.preventDefault();
    a.textContent = "loading…";
    var my = ++seq;
    try {
      var res = await fetch(a.href);
      var doc = new DOMParser().parseFromString(await res.text(), "text/html");
      var next = doc.getElementById("content");
      if (next && !late(my)) { document.getElementById("content").replaceWith(next); history.replaceState(null, "", a.href); }
    } catch (err) { if (!late(my)) window.location = a.href; }
  });
  // Progress bar: the part under the pointer, or the nearest one (so the
  // gaps between thin parts have no blind spots), is lit along with its
  // popup line. A tap keeps it open until a tap elsewhere.
  function setPart(box, i) {
    if (!box) return;
    box.querySelectorAll(".seg").forEach(function (s) { s.classList.toggle("on", s.dataset.i === i); });
    box.querySelectorAll(".pop .pr").forEach(function (r) { r.classList.toggle("hl", r.dataset.i === i); });
    var wasOpen = box.classList.contains("open");
    box.classList.toggle("open", i != null);
    if (i != null && !wasOpen) fitPop(box.querySelector(".pop"));
  }
  // Keep the popup on screen. On a phone it is pinned to the screen, full
  // width, just below the bar, or above it when there's no room (the tab
  // bar counts); on a wider screen it is shifted sideways off an edge.
  function fitPop(pop) {
    if (!pop) return;
    pop.style.cssText = ""; pop.classList.remove("up");
    var m = 8, phone = window.innerWidth <= 900;
    // Pin it first on a phone: while it sticks out past the edge the page is
    // wider, and the tab bar would measure lower than it is.
    if (phone) pop.style.cssText = "position: fixed; left: " + m + "px; right: " + m + "px; min-width: 0; white-space: normal;";
    var tab = document.querySelector(".tabbar"), floor = window.innerHeight - m;
    if (tab && getComputedStyle(tab).display !== "none") floor = tab.getBoundingClientRect().top - m;
    if (phone) {
      var bar = pop.parentElement.querySelector(".track").getBoundingClientRect();
      var h = pop.getBoundingClientRect().height, top = bar.bottom + m;
      if (top + h > floor && bar.top - m - h >= m) top = bar.top - m - h;
      pop.style.top = Math.max(m, top) + "px"; pop.style.bottom = "auto";
      return;
    }
    var r = pop.getBoundingClientRect(), dx = 0;
    if (r.right > window.innerWidth - m) dx = window.innerWidth - m - r.right;
    if (r.left + dx < m) dx = m - r.left;
    if (dx) pop.style.transform = "translateX(" + dx + "px)";
    if (r.bottom > floor) {
      pop.classList.add("up");
      if (pop.getBoundingClientRect().top < m) pop.classList.remove("up"); // no room above either
    }
  }
  // A popup pinned to a phone screen would float away from its bar.
  window.addEventListener("scroll", function () {
    if (window.innerWidth <= 900) document.querySelectorAll(".prog.open, .nprog.open").forEach(function (b) { setPart(b, null); });
  }, { passive: true });
  function partAt(track, x) {
    var r = track.getBoundingClientRect(), pct = (x - r.left) / r.width * 100, best = null, bd = 1e9, bw = 1e9;
    track.querySelectorAll(".seg").forEach(function (s) {
      var l = +s.dataset.l, w = +s.dataset.w;
      var d = pct < l ? l - pct : pct > l + w ? pct - (l + w) : 0;
      if (d < bd || (d === bd && w < bw)) { best = s; bd = d; bw = w; }
    });
    return best;
  }
  function trackMove(e) {
    var t = e.target.closest && e.target.closest(".track");
    if (!t) return;
    var s = partAt(t, e.clientX);
    setPart(t.closest(".prog, .nprog"), s ? s.dataset.i : null);
  }
  document.addEventListener("pointermove", trackMove);
  document.addEventListener("pointerdown", function (e) {
    document.querySelectorAll(".prog.open, .nprog.open").forEach(function (b) { if (!b.contains(e.target)) setPart(b, null); });
    trackMove(e);
  });
  document.addEventListener("pointerout", function (e) {
    var t = e.target.closest && e.target.closest(".track");
    if (t && e.pointerType !== "touch" && !t.contains(e.relatedTarget)) setPart(t.closest(".prog, .nprog"), null);
  });
  document.addEventListener("focusin", function (e) {
    var s = e.target.closest && e.target.closest(".seg");
    if (s) setPart(s.closest(".prog, .nprog"), s.dataset.i);
  });
  document.addEventListener("focusout", function (e) {
    var s = e.target.closest && e.target.closest(".seg");
    if (s && !(e.relatedTarget && e.relatedTarget.closest && e.relatedTarget.closest(".seg"))) setPart(s.closest(".prog, .nprog"), null);
  });
  document.addEventListener("click", async function (e) {
    var b = e.target.closest("button.stop");
    if (!b || !confirm("Stop " + b.dataset.what + "?")) return;
    b.disabled = true; b.textContent = "Stopping…";
    try {
      var res = await fetch("/plex/stop?session=" + encodeURIComponent(b.dataset.session), { method: "POST" });
      if (res.ok || res.status === 404) { // 404: it had already ended
        var card = b.closest(".nrow");
        if (card) {
          var box = card.closest(".nowbox");
          card.remove();
          if (box && !box.querySelector(".nrow")) box.remove();
          return;
        }
        b.textContent = "Stopped";
        return;
      }
      b.textContent = "Failed"; b.title = await res.text(); b.disabled = false;
    } catch (err) { b.textContent = "Failed"; b.disabled = false; }
  });
  // Every 15s while something is playing (so pause/position keep up), else 60s.
  var lastRefresh = Date.now();
  setInterval(async function () {
    var wait = document.querySelector(".nowbox") ? 15000 : 60000;
    if (Date.now() - lastRefresh < wait - 500) return;
    lastRefresh = Date.now();
    var a = document.activeElement;
    if (a && (a.form || a.closest(".prog, .nprog")) || document.querySelector(".prog:hover, .nprog:hover, .prog.open, .nprog.open")) return;
    try {
      var my = seq, res = await fetch(window.location.href);
      if (!res.ok) return;
      var doc = new DOMParser().parseFromString(await res.text(), "text/html");
      var next = doc.getElementById("content");
      if (next && !late(my)) document.getElementById("content").replaceWith(next);
    } catch (e) { /* keep trying */ }
  }, 5000);
})();
</script>
` + tabbarHTML("/history") + `</body>
</html>`))
