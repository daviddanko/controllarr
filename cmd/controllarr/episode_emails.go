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
//   - the email is Seerr's own "available" email (same template, sender and
//     SMTP server, all read from Seerr when it's sent, so no settings or
//     secrets of its own), saying which episodes are new;
//   - it goes only to users whose Seerr notification settings let "Request
//     Available" emails through, as Seerr would check;
//   - the first files of a season the user requested are left out: that's
//     the moment Seerr sends its own email;
//   - each episode is emailed to each user once (kept in episode-emails.json).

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
	Sent    map[string]time.Time `json:"sent"` // "<seerr user id>:<tvdb>:<season>:<episode>"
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
	return len(c.SeerrEpisodeEmails) > 0 && c.SeerrURL != "" && c.SeerrAPIKey != "" && c.SonarrURL != "" && c.SonarrAPIKey != ""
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
	c := conf()
	if len(c.SeerrEpisodeEmails) > 0 {
		if episodeEmailsOn(c) {
			logSeerr("Seerr email: new-episode emails for %s — sent with Seerr's email settings", strings.Join(c.SeerrEpisodeEmails, ", "))
		} else {
			logError("Seerr email: seerr.episode_emails is set but needs seerr.url and sonarr.url (and their API keys) — no new-episode emails")
		}
	}
	epMu.Lock()
	if len(epState.Pending) > 0 {
		epSchedule(time.Minute)
	}
	epMu.Unlock()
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
}

func flushEpisodeEmails() {
	epMu.Lock()
	batch := epState.Pending
	epState.Pending = nil
	sent := map[string]bool{}
	for k := range epState.Sent {
		sent[k] = true
	}
	epMu.Unlock()
	if len(batch) == 0 {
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

	if !episodeEmailsOn(conf()) {
		logSeerrDebug("Seerr email: new-episode emails are off now — %s dropped", plural(len(batch), "queued episode"))
	} else if err := sendEpisodeEmails(batch, sent, done, again); err != nil {
		logError("Seerr email: ERROR sending new-episode emails — %v (trying again in %s)", err, formatDuration(epEmailRetry))
		again(batch, err.Error())
	}

	epMu.Lock()
	for k, t := range done {
		epState.Sent[k] = t
	}
	epState.Pending = append(retry, epState.Pending...)
	if len(retry) > 0 && (epTimer == nil || len(epState.Pending) == len(retry)) {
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
		if len(recips) == 0 {
			logSeerrDebug("Seerr email: %s %s — nobody in seerr.episode_emails requested it", name, epCodes(eps))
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
				logSeerr("Seerr email: not sent to %s — %s %s: the first episodes of a season they requested, Seerr sends its own email for those", u.Name, name, epCodes(eps))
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
	Status int  `json:"status"`
	Is4k   bool `json:"is4k"`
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

func seerrTVRequests() ([]seerrTVReq, error) {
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
		if err := seerrGet(fmt.Sprintf("/request?take=%d&skip=%d&filter=all&mediaType=tv", take, skip), &page); err != nil {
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
	s := &seerrShow{Name: tv.Name, TmdbID: tmdb}
	if len(tv.FirstAirDate) >= 4 {
		s.Year = tv.FirstAirDate[:4]
	}
	if tv.PosterPath != "" {
		s.Poster = "https://image.tmdb.org/t/p/w600_and_h900_bestv2" + tv.PosterPath
		s.PosterJPEG = fetchEmailPoster("https://image.tmdb.org/t/p/w342" + tv.PosterPath)
	}
	return s, nil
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

func (s *seerrShow) title() string {
	if s.Year != "" {
		return fmt.Sprintf("%s (%s)", s.Name, s.Year)
	}
	return s.Name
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
	UsePublicLogo   bool   `json:"usePublicLogo"`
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

const seerrPublicLogo = "https://raw.githubusercontent.com/seerr-team/seerr/develop/public/logo_full.png"

// Seerr's templates/email/media-request/html.pug, as it renders, trimmed:
// no "Requested By" (it's the reader) and no timestamp, and the poster is
// attached to the email rather than linked, so it shows where remote images
// are blocked.
var episodeEmailTmpl = template.Must(template.New("email").Parse(`<!DOCTYPE html><head><meta charset="utf-8"><meta name="x-apple-disable-message-reformatting"><meta http-equiv="x-ua-compatible" content="ie=edge"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="format-detection" content="telephone=no, date=no, address=no, email=no"><meta name="color-scheme" content="light only"><meta name="supported-color-schemes" content="light only"><style>.title:hover * {
text-decoration: underline;
}
@media only screen and (max-width:600px) {
table {
font-size: 20px !important;
width: 100% !important;
}
}</style></head><div bgcolor="#111827" style="display: block; background-color: #111827; padding: 2.5rem 0;"><table bgcolor="#111827" style="margin: 0 auto; font-family: Inter, system-ui, -apple-system, BlinkMacSystemFont, &quot;Segoe UI&quot;, Roboto, Oxygen, Ubuntu, Cantarell, &quot;Helvetica Neue&quot;, Arial, sans-serif; color: #fff; font-size: 16px; width: 26rem;"><tr><td style="text-align: center;">{{if .LogoURL}}{{if .AppURL}}<a href="{{.AppURL}}" style="margin: 0 1rem;"><img src="{{.LogoURL}}" style="width: 26rem; image-rendering: crisp-edges; image-rendering: -webkit-optimize-contrast;"></a>{{else}}<img src="{{.LogoURL}}" style="margin: 0 1rem; width: 26rem; image-rendering: crisp-edges; image-rendering: -webkit-optimize-contrast;">{{end}}{{else}}<div style="margin: 0 1rem 2.5rem; font-size: 3em; font-weight: 700;">{{.AppTitle}}</div>{{end}}</td></tr>{{if .Greeting}}<tr><td style="text-align: center;"><div style="margin: 1rem 0 0; font-size: 1.25em;">Hi, {{.Greeting}}!</div></td></tr>{{end}}<tr><td style="text-align: center;"><div style="margin: 1rem 0 0; font-size: 1.25em;">{{.Body}}</div></td></tr><tr><td><div bgcolor="#111827" style="box-sizing: border-box; margin: 1.5rem 0 0; width: 100%; color: #fff; border-radius: .75rem; padding: 1rem; border: 1px solid rgb(100,100,100); background-color: #111827;"><table bgcolor="#111827" style="color: #fff; width: 100%; background-color: #111827;"><tr><td style="vertical-align: top;">{{if .ActionURL}}<a href="{{.ActionURL}}" style="display: block; max-width: 20rem; color: #fff; font-weight: 700; text-decoration: none; margin: 0 1rem 0.25rem 0; font-size: 1.3em; line-height: 1.25em; margin-bottom: 5px;" class="title">{{.MediaName}}</a>{{else}}<div style="max-width: 20rem; color: #fff; font-weight: 700; margin: 0 1rem 0.25rem 0; font-size: 1.3em; line-height: 1.25em; margin-bottom: 5px;">{{.MediaName}}</div>{{end}}<div style="color: #d1d5db; font-size: .975em; line-height: 1.45em; padding-top: .25rem; padding-bottom: .25rem; margin-right: 1rem;">{{range .Extra}}<span style="display: block;"><b style="color: #9ca3af; font-weight: 700;">{{.Name}}&nbsp;</b>{{.Value}}</span>{{end}}</div></td>{{if .ImageURL}}<td style="width: 7rem; vertical-align: top;"><div style="display: block; width: 7rem; overflow: hidden; border-radius: .375rem;"><img alt="" src="{{.ImageURL}}" width="112" style="box-sizing: border-box; padding: 0px; border: none; margin: auto; display: block; width: 7rem; max-width: 100%; height: auto; border-radius: .375rem;"></div></td>{{end}}</tr></table></div></td></tr>{{if .ActionURL}}<tr><td><a href="{{.ActionURL}}" style="display: block; margin: 1.5rem 3rem 0; text-decoration: none; font-size: 1.0em; line-height: 2.25em;"><span style="padding: 0.2rem; font-weight: 500; text-align: center; border-radius: 10px; background-color: rgb(99,102,241); color: #fff; display: block; border: 1px solid rgba(255,255,255,0.2);">View Media in {{.AppTitle}}</span></a></td></tr>{{end}}</table></div>`))

type epEmailExtra struct{ Name, Value string }

type epEmailView struct {
	AppTitle, AppURL, LogoURL, Greeting, Body, MediaName, ActionURL string
	ImageURL                                                        template.URL // cid: isn't a scheme html/template lets through by itself
	Extra                                                           []epEmailExtra
}

// unlink is Seerr's .replace(/\.|@/g, x => x + '\ufeff'): no auto-links in
// names that look like addresses.
func unlink(s string) string {
	return strings.NewReplacer(".", ".\ufeff", "@", "@\ufeff").Replace(s)
}

type epEmail struct {
	Subject, HTML, Text string
	Poster              []byte // JPEG, attached inline as cid:epPosterCID
}

const epPosterCID = "poster@controllarr"

func buildEpisodeEmail(m *seerrMail, show *seerrShow, u epRecipient, eps []epImport) epEmail {
	event, body := "New Episode Now Available", "A new episode of the following series you requested is now available:"
	if len(eps) > 1 {
		event, body = "New Episodes Now Available", "New episodes of the following series you requested are now available:"
	}
	v := epEmailView{AppTitle: m.appTitle, AppURL: m.appURL, Body: body, MediaName: show.title()}
	switch {
	case m.opt.UsePublicLogo:
		v.LogoURL = seerrPublicLogo
	case m.appURL != "":
		v.LogoURL = m.appURL + "/logo_full.svg"
	}
	if u.Name != u.Email {
		v.Greeting = unlink(u.Name)
	}
	var inline []byte
	switch {
	case !m.embedPoster:
	case len(show.PosterJPEG) > 0:
		v.ImageURL, inline = template.URL("cid:"+epPosterCID), show.PosterJPEG
	default:
		v.ImageURL = template.URL(show.Poster)
	}
	if m.appURL != "" && show.TmdbID != 0 {
		v.ActionURL = fmt.Sprintf("%s/tv/%d", m.appURL, show.TmdbID)
	}
	for i, e := range eps {
		if i == epEmailMaxShown && len(eps) > epEmailMaxShown+1 {
			v.Extra = append(v.Extra, epEmailExtra{"…", fmt.Sprintf("and %d more", len(eps)-i)})
			break
		}
		t := strings.TrimSpace(e.Title)
		if t == "" || strings.EqualFold(t, "TBA") {
			t = fmt.Sprintf("Episode %d", e.Episode)
		}
		v.Extra = append(v.Extra, epEmailExtra{e.code(), t})
	}
	var html bytes.Buffer
	episodeEmailTmpl.Execute(&html, v)

	var text strings.Builder
	if v.Greeting != "" {
		fmt.Fprintf(&text, "Hi, %s!\n\n", u.Name)
	}
	fmt.Fprintf(&text, "%s\n\n%s\n", body, v.MediaName)
	for _, x := range v.Extra {
		fmt.Fprintf(&text, "%s %s\n", x.Name, x.Value)
	}
	if v.ActionURL != "" {
		fmt.Fprintf(&text, "\nView Media in %s: %s\n", m.appTitle, v.ActionURL)
	}
	return epEmail{Subject: fmt.Sprintf("%s - %s [%s]", event, v.MediaName, m.appTitle), HTML: html.String(), Text: text.String(), Poster: inline}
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
	if len(e.Poster) == 0 {
		qp("text/html", e.HTML)
	} else {
		// the HTML with its poster: multipart/related, the image by Content-ID
		rel := randHex(12)
		fmt.Fprintf(&b, "Content-Type: multipart/related; boundary=\"%s\"\r\n\r\n--%s\r\n", rel, rel)
		qp("text/html", e.HTML)
		fmt.Fprintf(&b, "--%s\r\nContent-Type: image/jpeg; name=\"poster.jpg\"\r\nContent-Transfer-Encoding: base64\r\nContent-ID: <%s>\r\nContent-Disposition: inline; filename=\"poster.jpg\"\r\n\r\n", rel, epPosterCID)
		enc := base64.StdEncoding.EncodeToString(e.Poster)
		for len(enc) > 76 {
			b.WriteString(enc[:76] + "\r\n")
			enc = enc[76:]
		}
		b.WriteString(enc + "\r\n")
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
	Value string `json:"value"` // what the setting keeps: the name the cleanup lists match too
	Name  string `json:"name"`  // Seerr's display name
	Sub   string `json:"sub"`   // the username, when it isn't the display name
	Note  string `json:"note"`  // why they'd get no email, if so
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
		c := seerrUserChoice{Name: u.name()}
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
				c.Note = "Request Available emails are off in their Seerr settings"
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
