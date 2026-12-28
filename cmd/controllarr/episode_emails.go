package main

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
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

// ── New-episode emails ────────────────────────────────────────────────────────
//
// Seerr emails a requester once, when the season they requested first turns
// up. Episodes of a show still airing come week after week and Seerr says
// nothing, so whoever doesn't check Plex misses them. For the Seerr users in
// seerr.episode_emails, controllarr sends that email itself when Sonarr
// imports a new episode of a show they requested:
//
//   - Sonarr's webhook ("On File Import") queues the episode; 10 minutes
//     after the last import the queue is sent, so a season pack is one email
//     and Plex has had time to scan it;
//   - it's sent as Seerr (same sender and SMTP server, read from Seerr when
//     it's sent, so no settings or secrets of its own): a short email with the
//     show's poster and the new episodes;
//   - it goes only to users whose Seerr notification settings let "Request
//     Available" emails through, as Seerr would check;
//   - the first files of a season the user requested are left out: that's
//     the moment Seerr sends its own email;
//   - each episode is emailed to each user once (kept in episode-emails.json).
//
// Users ticked as "Also interested" on a title's card get them too, first
// episodes included, and an email when a movie arrives: see interested.go.

const (
	epEmailDelay    = 10 * time.Minute // after the last import
	epEmailRetry    = 30 * time.Minute // Seerr, Sonarr or the mail server failed
	epEmailMaxTries = 4
	epEmailMaxShown = 10 // episodes listed in one email
	epSentKeepFor   = 400 * 24 * time.Hour

	seerrNotifyMediaAvailable = 8 // Seerr's Notification.MEDIA_AVAILABLE
	seerrNotifyTest           = 32
)

type epImport struct {
	SeriesID int       `json:"series_id"` // Sonarr's
	TvdbID   int       `json:"tvdb_id"`
	TmdbID   int       `json:"tmdb_id"`
	Series   string    `json:"series"`
	Season   int       `json:"season"`
	Episode  int       `json:"episode"`
	Title    string    `json:"title"`
	At       time.Time `json:"at"`
	Tries    int       `json:"tries,omitempty"`
}

func (e epImport) code() string { return fmt.Sprintf("S%02dE%02d", e.Season, e.Episode) }

type epEmailState struct {
	Pending []epImport           `json:"pending"`
	Movies  []movieImport        `json:"movies,omitempty"` // for who is also interested
	Sent    map[string]time.Time `json:"sent"`             // "<seerr user id>:<tvdb>:<season>:<episode>"
}

var (
	epMu    sync.Mutex
	epState = epEmailState{Sent: map[string]time.Time{}}
	epTimer *time.Timer
	epPath  string
)

// epSendMail sends one email; swapped in tests.
var epSendMail = func(m *seerrMail, to string, e epEmail) error { return m.send(to, e) }

func epSentKey(userID int, e epImport) string {
	return fmt.Sprintf("%d:%d:%d:%d", userID, e.TvdbID, e.Season, e.Episode)
}

func episodeEmailsOn(c *Config) bool {
	return (len(c.SeerrEpisodeEmails) > 0 || anyInterested()) && c.SeerrURL != "" && c.SeerrAPIKey != "" && c.SonarrURL != "" && c.SonarrAPIKey != ""
}

// setupEpisodeEmails loads what's queued and sent, and sends the queue that
// a restart interrupted.
func setupEpisodeEmails() {
	epPath = filepath.Join("config", "episode-emails.json")
	if logFilePath != "" {
		epPath = filepath.Join(filepath.Dir(logFilePath), "episode-emails.json")
	}
	if raw, err := os.ReadFile(epPath); err == nil {
		var st epEmailState
		if err := json.Unmarshal(raw, &st); err != nil {
			logError("Seerr email: ERROR reading %s — %v (starting it afresh)", epPath, err)
		} else {
			if st.Sent == nil {
				st.Sent = map[string]time.Time{}
			}
			epMu.Lock()
			epState = st
			epMu.Unlock()
		}
	}
	epMu.Lock()
	if len(epState.Pending)+len(epState.Movies) > 0 {
		epSchedule(time.Minute)
	}
	epMu.Unlock()
}

// logEmailsOn logs once at startup which emails are on, after checking that
// Seerr can send them. One that's missing settings gets its own error.
func logEmailsOn() {
	c := conf()
	var on []string
	add := func(users int, ok bool, name, missing string) {
		switch {
		case users == 0:
		case ok:
			on = append(on, name)
		default:
			logError("Seerr email: not configured — %s", missing)
		}
	}
	add(len(c.SeerrEpisodeEmails), episodeEmailsOn(c), "new episodes",
		"seerr.episode_emails needs seerr.url and sonarr.url (and their API keys), no new-episode emails")
	add(len(c.SeerrReminderEmails), remindersOn(c), "weekly reminders",
		"seerr.reminder_emails needs seerr.url and plex.url (and SEERR_API_KEY and PLEX_TOKEN), no weekly reminders")
	add(len(c.SeerrTranscodeEmails), transcodeEmailsOn(c), "transcodes",
		"seerr.transcode_emails needs seerr.url and plex.url (and SEERR_API_KEY and PLEX_TOKEN), no transcode emails")
	if len(on) == 0 {
		return
	}
	list := strings.Join(on, " | ")
	m, err := epStartupMailer()
	switch {
	case err != nil:
		logError("Seerr email: failed (%s) — %v", list, err)
	case m == nil:
		logError("Seerr email: off (%s) — email is off in Seerr", list)
	default:
		logSeerr("Seerr email: on — %s", list)
	}
}

// epStartupWaits are the pauses between tries of the check at startup: after a
// server reboot, Seerr or the proxy in front of it can come up after
// controllarr. Shortened in tests.
var epStartupWaits = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 2 * time.Minute}

// epStartupMailer is seerrMailer, giving Seerr a few minutes to come up before
// it returns the error.
func epStartupMailer() (*seerrMail, error) {
	m, err := seerrMailer()
	for _, d := range epStartupWaits {
		if err == nil {
			break
		}
		logSeerrDebug("Seerr email: Seerr isn't answering yet — %v (trying again in %s)", err, formatDuration(d))
		time.Sleep(d)
		m, err = seerrMailer()
	}
	return m, err
}

// epSave writes the state; call with epMu held.
func epSave() {
	if epPath == "" {
		return
	}
	cutoff := time.Now().Add(-epSentKeepFor)
	for k, t := range epState.Sent {
		if t.Before(cutoff) {
			delete(epState.Sent, k)
		}
	}
	raw, _ := json.MarshalIndent(epState, "", "  ")
	tmp := epPath + ".tmp"
	err := os.WriteFile(tmp, raw, 0644)
	if err == nil {
		err = os.Rename(tmp, epPath)
	}
	if err != nil {
		logError("Seerr email: ERROR writing %s — %v", epPath, err)
	}
}

// epSchedule (re)starts the timer; call with epMu held.
func epSchedule(d time.Duration) {
	if epTimer != nil {
		epTimer.Stop()
	}
	epTimer = time.AfterFunc(d, flushEpisodeEmails)
}

// queueEpisodeEmails takes a Sonarr import (not an upgrade).
func queueEpisodeEmails(p SonarrWebhookPayload) {
	if !episodeEmailsOn(conf()) || p.Series.TvdbID == 0 {
		return
	}
	epMu.Lock()
	defer epMu.Unlock()
	now := time.Now()
	for _, e := range p.Episodes {
		imp := epImport{SeriesID: p.Series.ID, TvdbID: p.Series.TvdbID, TmdbID: p.Series.TmdbID, Series: p.Series.Title,
			Season: e.SeasonNumber, Episode: e.EpisodeNumber, Title: e.Title, At: now}
		dup := false
		for i, q := range epState.Pending {
			if q.TvdbID == imp.TvdbID && q.Season == imp.Season && q.Episode == imp.Episode {
				epState.Pending[i].At, dup = now, true
			}
		}
		if !dup {
			epState.Pending = append(epState.Pending, imp)
		}
	}
	logSeerrDebug("Seerr email: %s %s imported — checked for new-episode emails in %s", p.Series.Title, describeEpisodes(p), formatDuration(epEmailDelay))
	epSave()
	epSchedule(epEmailDelay)
}

// ── Sending ───────────────────────────────────────────────────────────────────

type epRecipient struct {
	ID          int
	Name, Email string
	Seasons     map[int]bool // the seasons they requested
	Interested  bool         // ticked on the card, not a requester in seerr.episode_emails
}

func flushEpisodeEmails() {
	epMu.Lock()
	batch, movies := epState.Pending, epState.Movies
	epState.Pending, epState.Movies = nil, nil
	sent := map[string]bool{}
	for k := range epState.Sent {
		sent[k] = true
	}
	epMu.Unlock()
	if len(batch)+len(movies) == 0 {
		return
	}

	var retry []epImport
	again := func(eps []epImport, why string) {
		for _, e := range eps {
			if e.Tries++; e.Tries < epEmailMaxTries {
				retry = append(retry, e)
			} else {
				logError("Seerr email: gave up on the new-episode email for %s %s — %s", e.Series, e.code(), why)
			}
		}
	}
	done := map[string]time.Time{}

	if len(batch) == 0 {
		// only movies
	} else if !episodeEmailsOn(conf()) {
		logSeerr("Seerr email: new-episode emails are off now — %s dropped", plural(len(batch), "queued episode"))
	} else if err := sendEpisodeEmails(batch, sent, done, again); err != nil {
		logError("Seerr email: ERROR sending new-episode emails — %v (trying again in %s)", err, formatDuration(epEmailRetry))
		again(batch, err.Error())
	}
	var retryMovies []movieImport
	if len(movies) > 0 && conf().SeerrURL != "" && conf().SeerrAPIKey != "" {
		retryMovies = sendMovieEmails(movies, sent, done)
	}

	epMu.Lock()
	// imports that came in while sending have set the timer already
	idle := len(epState.Pending)+len(epState.Movies) == 0
	for k, t := range done {
		epState.Sent[k] = t
	}
	epState.Pending = append(retry, epState.Pending...)
	for _, m := range retryMovies {
		if !slices.ContainsFunc(epState.Movies, func(n movieImport) bool { return n.TmdbID == m.TmdbID }) {
			epState.Movies = append(epState.Movies, m)
		}
	}
	if len(retry)+len(retryMovies) > 0 && (epTimer == nil || idle) {
		epSchedule(epEmailRetry)
	}
	epSave()
	epMu.Unlock()
}

// sendEpisodeEmails emails batch, a show at a time. An error is one that
// stops the whole batch (Seerr's settings unreadable); a show that fails on its
// own goes to again.
func sendEpisodeEmails(batch []epImport, sent map[string]bool, done map[string]time.Time, again func([]epImport, string)) error {
	mailer, err := seerrMailer()
	if err != nil {
		return err
	}
	if mailer == nil {
		logSeerr("Seerr email: not sent — the email agent is off in Seerr (%s dropped)", plural(len(batch), "episode"))
		return nil
	}
	requests, err := seerrTVRequests()
	if err != nil {
		return err
	}

	bySeries := map[int][]epImport{}
	var order []int
	for _, e := range batch {
		if _, ok := bySeries[e.TvdbID]; !ok {
			order = append(order, e.TvdbID)
		}
		bySeries[e.TvdbID] = append(bySeries[e.TvdbID], e)
	}
	users := conf().SeerrEpisodeEmails
	prefs := map[int]bool{}
	for _, tvdb := range order {
		eps := bySeries[tvdb]
		sort.Slice(eps, func(i, j int) bool {
			if eps[i].Season != eps[j].Season {
				return eps[i].Season < eps[j].Season
			}
			return eps[i].Episode < eps[j].Episode
		})
		name := eps[0].Series
		recips := epRecipients(requests, tvdb, eps[0].TmdbID, users)
		recips, err := addInterested(recips, requests, tvdb, eps[0].TmdbID)
		if err != nil {
			logError("Seerr email: ERROR reading Seerr's users for %s — %v (trying again in %s)", name, err, formatDuration(epEmailRetry))
			again(eps, err.Error())
			continue
		}
		if len(recips) == 0 {
			logSeerrDebug("Seerr email: %s %s — nobody in seerr.episode_emails requested it, nobody else is interested", name, epCodes(eps))
			continue
		}
		// which episodes of each season Sonarr has, to tell the season's first
		// files (Seerr's own email) from the ones after
		haveFile, err := sonarrFilesBySeason(eps[0].SeriesID)
		if err != nil {
			logError("Seerr email: ERROR reading %s's episodes from Sonarr — %v (trying again in %s)", name, err, formatDuration(epEmailRetry))
			again(eps, err.Error())
			continue
		}
		inBatch := map[[2]int]bool{}
		for _, e := range eps {
			inBatch[[2]int{e.Season, e.Episode}] = true
		}
		firstFiles := func(season int) bool {
			for _, ep := range haveFile[season] {
				if !inBatch[[2]int{season, ep}] {
					return false
				}
			}
			return true
		}

		var show *seerrShow
		var failed []epImport
		for _, u := range recips {
			var mine []epImport
			for _, e := range eps {
				if sent[epSentKey(u.ID, e)] {
					continue
				}
				if u.Seasons[e.Season] && firstFiles(e.Season) {
					continue // Seerr's "Series Request Now Available"
				}
				mine = append(mine, e)
			}
			if len(mine) == 0 {
				logSeerrDebug("Seerr email: not sent to %s — %s %s: the first episodes of a season they requested, Seerr sends its own email for those", u.Name, name, epCodes(eps))
				continue
			}
			ok, seen := prefs[u.ID]
			if !seen {
				ok, err = seerrWantsAvailableEmails(u.ID)
				if err != nil {
					logError("Seerr email: ERROR reading %s's notification settings in Seerr — %v", u.Name, err)
					failed = append(failed, mine...)
					continue
				}
				prefs[u.ID] = ok
			}
			if !ok {
				logSeerr("Seerr email: not sent to %s — %s %s: they have Request Available emails off in Seerr", u.Name, name, epCodes(mine))
				continue
			}
			if _, err := mail.ParseAddress(u.Email); err != nil {
				logError("Seerr email: not sent to %s — %s %s: no valid email address in Seerr", u.Name, name, epCodes(mine))
				continue
			}
			if show == nil {
				if show, err = seerrTVShow(eps[0].TmdbID, requests, tvdb); err != nil {
					logSeerrDebug("Seerr email: %s — no TMDB details from Seerr (%v), emailing without a poster", name, err)
					show = &seerrShow{Name: name}
				}
			}
			msg := buildEpisodeEmail(mailer, show, u, mine)
			if err := epSendMail(mailer, u.Email, msg); err != nil {
				logError("Seerr email: ERROR sending to %s <%s> — %s %s: %v", u.Name, u.Email, name, epCodes(mine), err)
				failed = append(failed, mine...)
				continue
			}
			now := time.Now()
			for _, e := range mine {
				done[epSentKey(u.ID, e)] = now
				sent[epSentKey(u.ID, e)] = true
			}
			logSeerr("Seerr email: sent to %s <%s> — %q", u.Name, u.Email, msg.Subject+" ("+epCodes(mine)+")")
		}
		if len(failed) > 0 {
			again(uniqueEps(failed), "couldn't send it")
		}
	}
	return nil
}

func uniqueEps(eps []epImport) []epImport {
	seen := map[[3]int]bool{}
	var out []epImport
	for _, e := range eps {
		k := [3]int{e.TvdbID, e.Season, e.Episode}
		if !seen[k] {
			seen[k] = true
			out = append(out, e)
		}
	}
	return out
}

// epCodes is "S02E05", "S02E05–E07" or "S02E05, S02E09".
func epCodes(eps []epImport) string {
	var parts []string
	for i := 0; i < len(eps); {
		j := i
		for j+1 < len(eps) && eps[j+1].Season == eps[i].Season && eps[j+1].Episode == eps[j].Episode+1 {
			j++
		}
		if j == i {
			parts = append(parts, eps[i].code())
		} else {
			parts = append(parts, fmt.Sprintf("%s–E%02d", eps[i].code(), eps[j].Episode))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

// ── Seerr ─────────────────────────────────────────────────────────────────────

type seerrTVReq struct {
	Type   string `json:"type"` // movie | tv
	Status int    `json:"status"`
	Is4k   bool   `json:"is4k"`
	Media  struct {
		TmdbID int `json:"tmdbId"`
		TvdbID int `json:"tvdbId"`
	} `json:"media"`
	RequestedBy seerrUser `json:"requestedBy"`
	Seasons     []struct {
		SeasonNumber int `json:"seasonNumber"`
	} `json:"seasons"`
}

type seerrUser struct {
	ID               int    `json:"id"`
	Email            string `json:"email"`
	DisplayName      string `json:"displayName"`
	PlexUsername     string `json:"plexUsername"`
	JellyfinUsername string `json:"jellyfinUsername"`
	Username         string `json:"username"`
}

// is says whether name (from seerr.episode_emails) is this user: their
// Seerr display name or any of their usernames, case aside.
func (u seerrUser) is(name string) bool {
	for _, n := range []string{u.DisplayName, u.PlexUsername, u.JellyfinUsername, u.Username} {
		if n != "" && strings.EqualFold(strings.TrimSpace(n), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func (u seerrUser) name() string {
	for _, n := range []string{u.DisplayName, u.PlexUsername, u.JellyfinUsername, u.Username, u.Email} {
		if n != "" {
			return n
		}
	}
	return fmt.Sprintf("user %d", u.ID)
}

func seerrTVRequests() ([]seerrTVReq, error) { return seerrFullRequests("&mediaType=tv") }

// seerrFullRequests is every request, or those the extra query leaves.
func seerrFullRequests(query string) ([]seerrTVReq, error) {
	var all []seerrTVReq
	const take = 100
	for skip := 0; ; skip += take {
		var page struct {
			PageInfo *struct {
				Pages int `json:"pages"`
				Page  int `json:"page"`
			} `json:"pageInfo"`
			Results []seerrTVReq `json:"results"`
		}
		if err := seerrGet(fmt.Sprintf("/request?take=%d&skip=%d&filter=all%s", take, skip, query), &page); err != nil {
			return nil, err
		}
		if page.PageInfo == nil {
			return nil, fmt.Errorf("Seerr /request: no pageInfo")
		}
		all = append(all, page.Results...)
		if page.PageInfo.Page >= page.PageInfo.Pages {
			break
		}
	}
	return all, nil
}

// epRecipients are the users in names who requested the show (pending and
// declined requests aside), with the seasons they requested.
func epRecipients(requests []seerrTVReq, tvdb, tmdb int, names []string) []epRecipient {
	byID := map[int]*epRecipient{}
	var out []*epRecipient
	for _, r := range requests {
		if r.Is4k || r.Status == 1 || r.Status == 3 { // pending, declined
			continue
		}
		if !(tvdb != 0 && r.Media.TvdbID == tvdb) && !(tmdb != 0 && r.Media.TmdbID == tmdb) {
			continue
		}
		listed := false
		for _, n := range names {
			listed = listed || r.RequestedBy.is(n)
		}
		if !listed {
			continue
		}
		u := byID[r.RequestedBy.ID]
		if u == nil {
			u = &epRecipient{ID: r.RequestedBy.ID, Name: r.RequestedBy.name(), Email: r.RequestedBy.Email, Seasons: map[int]bool{}}
			byID[u.ID] = u
			out = append(out, u)
		}
		for _, s := range r.Seasons {
			u.Seasons[s.SeasonNumber] = true
		}
	}
	res := make([]epRecipient, len(out))
	for i, u := range out {
		res[i] = *u
	}
	return res
}

// seerrWantsAvailableEmails is Seerr's own check: a user who never saved
// notification settings (no settings in Seerr) gets every email; one who did
// gets the types ticked for email, and none ticked means none.
func seerrWantsAvailableEmails(userID int) (bool, error) {
	var u struct {
		Settings *struct {
			ID                int            `json:"id"`
			NotificationTypes map[string]int `json:"notificationTypes"`
		} `json:"settings"`
	}
	if err := seerrGet(fmt.Sprintf("/user/%d", userID), &u); err != nil {
		return false, err
	}
	if u.Settings == nil || u.Settings.ID == 0 {
		return true, nil
	}
	return seerrHasType(u.Settings.NotificationTypes["email"], seerrNotifyMediaAvailable), nil
}

// seerrHasType is Seerr's hasNotificationType.
func seerrHasType(value, typ int) bool {
	if value&seerrNotifyTest == 0 {
		value += seerrNotifyTest
	}
	return value&typ != 0
}

type seerrShow struct {
	Name, Year, Poster string
	TmdbID             int
	PosterJPEG         []byte // the poster, small, to attach; nil: link Poster instead
}

// seerrTVShow is the show as Seerr's email names it: TMDB's name, year and
// poster.
func seerrTVShow(tmdb int, requests []seerrTVReq, tvdb int) (*seerrShow, error) {
	if tmdb == 0 {
		for _, r := range requests {
			if r.Media.TvdbID == tvdb && r.Media.TmdbID != 0 {
				tmdb = r.Media.TmdbID
				break
			}
		}
	}
	if tmdb == 0 {
		return nil, errors.New("no TMDB id")
	}
	var tv struct {
		Name         string `json:"name"`
		FirstAirDate string `json:"firstAirDate"`
		PosterPath   string `json:"posterPath"`
	}
	if err := seerrGet(fmt.Sprintf("/tv/%d", tmdb), &tv); err != nil {
		return nil, err
	}
	return newSeerrShow(tmdb, tv.Name, tv.FirstAirDate, tv.PosterPath), nil
}

func newSeerrShow(tmdb int, name, date, poster string) *seerrShow {
	s := &seerrShow{Name: name, TmdbID: tmdb}
	if len(date) >= 4 {
		s.Year = date[:4]
	}
	if poster != "" {
		s.Poster = "https://image.tmdb.org/t/p/w600_and_h900_bestv2" + poster
		s.PosterJPEG = fetchEmailPoster("https://image.tmdb.org/t/p/w342" + poster)
	}
	return s
}

// fetchEmailPoster gets a poster to attach (a JPEG under 1 MB); nil if it can't.
func fetchEmailPoster(u string) []byte {
	resp, err := http.Get(u)
	if err != nil {
		logSeerrDebug("Seerr email: poster %s — %v (linked instead)", u, err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/jpeg") {
		logSeerrDebug("Seerr email: poster %s — status %d, %s (linked instead)", u, resp.StatusCode, resp.Header.Get("Content-Type"))
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil || len(b) > 1<<20 {
		return nil
	}
	return b
}

// ── Sonarr ────────────────────────────────────────────────────────────────────

// sonarrFilesBySeason: season → the episodes that have a file.
func sonarrFilesBySeason(seriesID int) (map[int][]int, error) {
	resp, err := arrRequest(conf().SonarrURL, conf().SonarrAPIKey, "/api/v3/episode?seriesId="+strconv.Itoa(seriesID))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Sonarr returned status %d", resp.StatusCode)
	}
	var eps []struct {
		SeasonNumber  int  `json:"seasonNumber"`
		EpisodeNumber int  `json:"episodeNumber"`
		HasFile       bool `json:"hasFile"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&eps); err != nil {
		return nil, err
	}
	out := map[int][]int{}
	for _, e := range eps {
		if e.HasFile {
			out[e.SeasonNumber] = append(out[e.SeasonNumber], e.EpisodeNumber)
		}
	}
	return out, nil
}

// ── Seerr's email: settings, template, SMTP ───────────────────────────────────

type seerrEmailOptions struct {
	EmailFrom       string `json:"emailFrom"`
	SenderName      string `json:"senderName"`
	SMTPHost        string `json:"smtpHost"`
	SMTPPort        int    `json:"smtpPort"`
	Secure          bool   `json:"secure"`
	IgnoreTLS       bool   `json:"ignoreTls"`
	RequireTLS      bool   `json:"requireTls"`
	AllowSelfSigned bool   `json:"allowSelfSigned"`
	AuthUser        string `json:"authUser"`
	AuthPass        string `json:"authPass"`
}

type seerrMail struct {
	opt         seerrEmailOptions
	embedPoster bool
	appTitle    string
	appURL      string
}

// seerrMailer reads Seerr's email agent and main settings. nil: the email
// agent is off in Seerr.
func seerrMailer() (*seerrMail, error) {
	var agent struct {
		Enabled     bool              `json:"enabled"`
		EmbedPoster bool              `json:"embedPoster"`
		Options     seerrEmailOptions `json:"options"`
	}
	if err := seerrGet("/settings/notifications/email", &agent); err != nil {
		return nil, fmt.Errorf("reading Seerr's email settings — %w", err)
	}
	if !agent.Enabled {
		return nil, nil
	}
	if agent.Options.SMTPHost == "" || agent.Options.EmailFrom == "" {
		return nil, errors.New("Seerr's email settings have no SMTP host or sender address")
	}
	var main struct {
		ApplicationTitle string `json:"applicationTitle"`
		ApplicationURL   string `json:"applicationUrl"`
	}
	if err := seerrGet("/settings/main", &main); err != nil {
		return nil, fmt.Errorf("reading Seerr's main settings — %w", err)
	}
	if main.ApplicationTitle == "" {
		main.ApplicationTitle = "Seerr"
	}
	return &seerrMail{opt: agent.Options, embedPoster: agent.EmbedPoster,
		appTitle: main.ApplicationTitle, appURL: strings.TrimRight(main.ApplicationURL, "/")}, nil
}

// The email: one short line, then a card with the poster, the show and the
// new episodes, and a faint line saying why it came. Tables and inline styles
// only, so Gmail, Apple Mail and Outlook draw it alike; controllarr's dark
// colours with Seerr's purple (the light end of its logo).
var episodeEmailTmpl = template.Must(template.New("email").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="x-apple-disable-message-reformatting"><meta name="format-detection" content="telephone=no, date=no, address=no, email=no"><meta name="color-scheme" content="dark"><meta name="supported-color-schemes" content="dark"><title>{{.Subject}}</title></head>
<body style="margin: 0; padding: 0; background-color: #14161c;">
<div style="display: none; max-height: 0; overflow: hidden; opacity: 0;">{{.Preheader}}</div>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" bgcolor="#14161c" style="background-color: #14161c;"><tr><td align="center" style="padding: 32px 16px;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width: 460px; font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Inter, Roboto, Helvetica, Arial, sans-serif; color: #e8eaef;">
<tr><td style="padding: 0 4px 18px; font-size: 16px; line-height: 1.5; color: #e8eaef;">{{if .Greeting}}Hi {{.Greeting}},<br>{{end}}{{.Intro}}</td></tr>
<tr><td bgcolor="#1c1f27" style="background-color: #1c1f27; border-radius: 16px; padding: 16px;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tr>
{{if .ImageURL}}<td width="108" valign="top" style="width: 108px; padding-right: 16px;"><img src="{{.ImageURL}}" width="108" alt="" style="display: block; width: 108px; height: auto; border: 0; border-radius: 10px;"></td>{{end}}
<td valign="top">
<div style="font-size: 11px; font-weight: 700; letter-spacing: .09em; text-transform: uppercase; color: #c395fc;">{{.Label}}</div>
<div style="margin-top: 6px; font-size: 22px; font-weight: 700; line-height: 1.2; color: #ffffff;">{{.Show}}</div>
{{if .Year}}<div style="margin-top: 2px; font-size: 13px; color: #6b7280;">{{.Year}}</div>{{end}}
<table role="presentation" cellpadding="0" cellspacing="0" border="0" style="margin-top: 14px;">
{{range .Episodes}}<tr><td valign="top" style="padding: 3px 10px 3px 0; white-space: nowrap; font-size: 13px; line-height: 20px; font-weight: 700; color: #c395fc;">{{.Code}}</td><td valign="top" style="padding: 3px 0; font-size: 15px; line-height: 20px; color: #e8eaef;">{{.Title}}</td></tr>
{{end}}</table>
</td></tr></table>
</td></tr>
<tr><td align="center" style="padding: 22px 8px 0; font-size: 12px; line-height: 1.5; color: #6b7280;">{{.Footer}}</td></tr>
</table>
</td></tr></table>
</body></html>`))

type epEmailEpisode struct{ Code, Title string }

type epEmailView struct {
	Subject, Preheader, Greeting, Intro, Label, Show, Year, Footer string
	ImageURL                                                       template.URL // cid: isn't a scheme html/template lets through by itself
	Episodes                                                       []epEmailEpisode
}

type epEmail struct {
	Subject, HTML, Text string
	Images              []emailImage // attached inline
}

type emailImage struct {
	CID  string // the HTML shows it as cid:<CID>
	JPEG []byte
}

const epPosterCID = "poster@controllarr"

func epTitle(e epImport) string {
	if t := strings.TrimSpace(e.Title); t != "" && !strings.EqualFold(t, "TBA") {
		return t
	}
	return fmt.Sprintf("Episode %d", e.Episode)
}

func buildEpisodeEmail(m *seerrMail, show *seerrShow, u epRecipient, eps []epImport) epEmail {
	var v epEmailView
	if len(eps) == 1 {
		v.Label = "New episode"
		v.Intro = fmt.Sprintf("A new episode of %s is ready to watch.", show.Name)
		v.Subject = fmt.Sprintf("New episode of %s: %s %s", show.Name, eps[0].code(), epTitle(eps[0]))
	} else {
		v.Label = fmt.Sprintf("%d new episodes", len(eps))
		v.Intro = fmt.Sprintf("%d new episodes of %s are ready to watch.", len(eps), show.Name)
		v.Subject = fmt.Sprintf("%d new episodes of %s", len(eps), show.Name)
	}
	for i, e := range eps {
		if i == epEmailMaxShown && len(eps) > epEmailMaxShown+1 {
			v.Episodes = append(v.Episodes, epEmailEpisode{"", fmt.Sprintf("and %d more", len(eps)-i)})
			break
		}
		v.Episodes = append(v.Episodes, epEmailEpisode{e.code(), epTitle(e)})
	}
	return finishEmail(m, show, u, v)
}

// finishEmail adds what every email has (greeting, title, poster, footer) and
// draws it.
func finishEmail(m *seerrMail, show *seerrShow, u epRecipient, v epEmailView) epEmail {
	v.Show, v.Year, v.Preheader = show.Name, show.Year, v.Intro
	switch {
	case v.Footer != "":
	case u.Interested:
		v.Footer = fmt.Sprintf("You get this because you're marked as interested in %s.", show.Name)
	default:
		v.Footer = fmt.Sprintf("You get this because you requested %s on %s.", show.Name, m.appTitle)
	}
	if u.Name != "" && u.Name != u.Email {
		v.Greeting = u.Name
	}
	var inline []emailImage
	switch {
	case !m.embedPoster:
	case len(show.PosterJPEG) > 0:
		v.ImageURL, inline = template.URL("cid:"+epPosterCID), []emailImage{{epPosterCID, show.PosterJPEG}}
	default:
		v.ImageURL = template.URL(show.Poster)
	}
	var html bytes.Buffer
	episodeEmailTmpl.Execute(&html, v)

	var text strings.Builder
	if v.Greeting != "" {
		fmt.Fprintf(&text, "Hi %s,\n", v.Greeting)
	}
	fmt.Fprintf(&text, "%s\n\n", v.Intro)
	for _, x := range v.Episodes {
		fmt.Fprintf(&text, "%s %s\n", x.Code, x.Title)
	}
	fmt.Fprintf(&text, "\n%s\n", v.Footer)
	return epEmail{Subject: v.Subject, HTML: html.String(), Text: text.String(), Images: inline}
}

// send builds the MIME message (text and HTML, like Seerr's) and sends it.
func (m *seerrMail) send(to string, e epEmail) error {
	from := (&mail.Address{Name: m.opt.SenderName, Address: m.opt.EmailFrom}).String()
	var b bytes.Buffer
	boundary := randHex(12)
	domain := "controllarr"
	if _, d, ok := strings.Cut(m.opt.EmailFrom, "@"); ok {
		domain = d
	}
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\n",
		from, to, mime.QEncoding.Encode("utf-8", e.Subject), time.Now().Format(time.RFC1123Z), randHex(16), domain)
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", boundary)
	qp := func(typ, body string) {
		fmt.Fprintf(&b, "Content-Type: %s; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", typ)
		w := quotedprintable.NewWriter(&b)
		w.Write([]byte(body))
		w.Close()
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	qp("text/plain", e.Text)
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	if len(e.Images) == 0 {
		qp("text/html", e.HTML)
	} else {
		// the HTML with its posters: multipart/related, each image by Content-ID
		rel := randHex(12)
		fmt.Fprintf(&b, "Content-Type: multipart/related; boundary=\"%s\"\r\n\r\n--%s\r\n", rel, rel)
		qp("text/html", e.HTML)
		for _, img := range e.Images {
			fmt.Fprintf(&b, "--%s\r\nContent-Type: image/jpeg; name=\"poster.jpg\"\r\nContent-Transfer-Encoding: base64\r\nContent-ID: <%s>\r\nContent-Disposition: inline; filename=\"poster.jpg\"\r\n\r\n", rel, img.CID)
			enc := base64.StdEncoding.EncodeToString(img.JPEG)
			for len(enc) > 76 {
				b.WriteString(enc[:76] + "\r\n")
				enc = enc[76:]
			}
			b.WriteString(enc + "\r\n")
		}
		fmt.Fprintf(&b, "--%s--\r\n", rel)
	}
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return smtpSend(m, to, b.Bytes())
}

func randHex(n int) string {
	buf := make([]byte, n)
	rand.Read(buf)
	return hex.EncodeToString(buf)
}

// smtpSend talks SMTP as Seerr's nodemailer transport is set up: implicit
// TLS when secure, else STARTTLS when offered (required with requireTls,
// skipped with ignoreTls), and the login when there is one.
func smtpSend(m *seerrMail, to string, msg []byte) error {
	o := m.opt
	port := o.SMTPPort
	if port == 0 {
		port = 587
	}
	addr := net.JoinHostPort(o.SMTPHost, strconv.Itoa(port))
	tlsConf := &tls.Config{ServerName: o.SMTPHost, InsecureSkipVerify: o.AllowSelfSigned}
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	var err error
	if o.Secure {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsConf)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("connecting to %s — %w", addr, err)
	}
	conn.SetDeadline(time.Now().Add(time.Minute))
	c, err := smtp.NewClient(conn, o.SMTPHost)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if m.appURL != "" {
		if u, err := url.Parse(m.appURL); err == nil && u.Hostname() != "" {
			if err := c.Hello(u.Hostname()); err != nil {
				return err
			}
		}
	}
	if !o.Secure && !o.IgnoreTLS {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsConf); err != nil {
				return fmt.Errorf("STARTTLS — %w", err)
			}
		} else if o.RequireTLS {
			return errors.New("the mail server doesn't offer STARTTLS and Seerr requires TLS")
		}
	}
	if o.AuthUser != "" && o.AuthPass != "" {
		if err := c.Auth(plainAuth{o.AuthUser, o.AuthPass}); err != nil {
			return fmt.Errorf("login — %w", err)
		}
	}
	if err := c.Mail(o.EmailFrom); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// plainAuth is AUTH PLAIN, sent as nodemailer would: also on a connection
// without TLS when Seerr is set up so (net/smtp's PlainAuth refuses that).
type plainAuth struct{ user, pass string }

func (a plainAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.user + "\x00" + a.pass), nil
}

func (a plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge")
	}
	return nil, nil
}

// ── /settings/seerr-users: the picker's list ──────────────────────────────────

type seerrUserChoice struct {
	ID    int    `json:"id"`
	Value string `json:"value"` // what the setting keeps: the name the cleanup lists match too
	Name  string `json:"name"`  // Seerr's display name
	Sub   string `json:"sub"`   // the username, when it isn't the display name
	Note  string `json:"note"`  // why they'd get no email, if so
	// the note is about Request Available emails, which only the new-episode emails need
	ArrivalsOnly bool `json:"arrivals_only"`
}

// seerrUserChoices are Seerr's users, for the picker on /settings.
func seerrUserChoices() ([]seerrUserChoice, error) {
	var page struct {
		Results []seerrUser `json:"results"`
	}
	if err := seerrGet("/user?take=500&sort=displayname", &page); err != nil {
		return nil, err
	}
	agentOn := true
	var agent struct {
		Enabled bool `json:"enabled"`
	}
	if seerrGet("/settings/notifications/email", &agent) == nil {
		agentOn = agent.Enabled
	}
	out := []seerrUserChoice{}
	for _, u := range page.Results {
		c := seerrUserChoice{ID: u.ID, Name: u.name()}
		for _, n := range []string{u.PlexUsername, u.JellyfinUsername, u.Username, u.DisplayName} {
			if n != "" {
				c.Value = n
				break
			}
		}
		if c.Value == "" {
			continue
		}
		if !strings.EqualFold(c.Value, c.Name) {
			c.Sub = c.Value
		}
		switch {
		case !agentOn:
			c.Note = "Email is off in Seerr"
		case u.Email == "":
			c.Note = "No email address in Seerr"
		default:
			if ok, err := seerrWantsAvailableEmails(u.ID); err == nil && !ok {
				c.Note, c.ArrivalsOnly = "Request Available emails are off in their Seerr settings", true
			}
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func handleSeerrUsers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if conf().SeerrURL == "" || conf().SeerrAPIKey == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{"error": "seerr.url isn't set"})
		return
	}
	users, err := seerrUserChoices()
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(users)
}
