package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ── Also interested ───────────────────────────────────────────────────────────
//
// Seerr keeps one requester per title (or season) and tells nobody else. On a
// title's card in the calendar, other Seerr users can be ticked as interested
// too: they're emailed when the movie arrives, or about every new episode of
// the show, through the same queue as the new-episode emails (see
// episode_emails.go). With weekly reminders on, they're reminded of what arrived
// since they were ticked. It's about emails only: Cleanup doesn't look at it, so
// it never waits for them to watch anything.

type interestEntry struct {
	Title string `json:"title"`
	Users []int  `json:"users"` // Seerr user ids
	// when each was ticked: reminders leave out what was there before
	Since map[int]time.Time `json:"since,omitempty"`
}

var (
	interestMu   sync.Mutex
	interest     = map[string]*interestEntry{} // by interestShow / interestMovie; kept in interested.json
	interestPath string
)

func interestShow(tvdb int) string  { return "tv:" + strconv.Itoa(tvdb) }
func interestMovie(tmdb int) string { return "movie:" + strconv.Itoa(tmdb) }

func setupInterest() {
	interestPath = filepath.Join("config", "interested.json")
	if logFilePath != "" {
		interestPath = filepath.Join(filepath.Dir(logFilePath), "interested.json")
	}
	raw, err := os.ReadFile(interestPath)
	if err != nil {
		if !os.IsNotExist(err) {
			logError("Seerr email: ERROR reading %s — %v", interestPath, err)
		}
		return
	}
	m := map[string]*interestEntry{}
	if err := json.Unmarshal(raw, &m); err != nil {
		logError("Seerr email: ERROR reading %s — %v (starting it afresh)", interestPath, err)
		return
	}
	undated := false
	for k, e := range m {
		if e == nil {
			delete(m, k)
			continue
		}
		for _, id := range e.Users {
			if e.Since[id].IsZero() { // ticked before this was kept: from now on
				if e.Since == nil {
					e.Since = map[int]time.Time{}
				}
				e.Since[id], undated = time.Now(), true
			}
		}
	}
	interestMu.Lock()
	defer interestMu.Unlock()
	interest = m
	if undated {
		if err := saveInterest(); err != nil {
			logError("Seerr email: ERROR writing %s — %v", interestPath, err)
		}
	}
}

// saveInterest writes the file; call with interestMu held.
func saveInterest() error {
	raw, _ := json.MarshalIndent(interest, "", "  ")
	tmp := interestPath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, interestPath)
}

// interestsOf are the titles a user is ticked for, and since when.
func interestsOf(user int) map[string]time.Time {
	interestMu.Lock()
	defer interestMu.Unlock()
	out := map[string]time.Time{}
	for k, e := range interest {
		if slices.Contains(e.Users, user) {
			out[k] = e.Since[user]
		}
	}
	return out
}

// interestedIn are the Seerr user ids ticked for a title.
func interestedIn(key string) []int {
	interestMu.Lock()
	defer interestMu.Unlock()
	if e := interest[key]; e != nil {
		return slices.Clone(e.Users)
	}
	return nil
}

func anyInterested() bool {
	interestMu.Lock()
	defer interestMu.Unlock()
	return len(interest) > 0
}

// setInterested ticks or unticks a user. Nothing changes if it can't be saved.
func setInterested(key, title string, user int, on bool) error {
	interestMu.Lock()
	defer interestMu.Unlock()
	var users []int
	since := map[int]time.Time{}
	old := interest[key]
	if old != nil {
		maps.Copy(since, old.Since)
		users = slices.DeleteFunc(slices.Clone(old.Users), func(id int) bool { return id == user })
	}
	if on {
		users = append(users, user)
		if since[user].IsZero() {
			since[user] = time.Now()
		}
	} else {
		delete(since, user)
	}
	if len(users) == 0 {
		delete(interest, key)
	} else {
		interest[key] = &interestEntry{Title: title, Users: users, Since: since}
	}
	err := saveInterest()
	if err != nil {
		if delete(interest, key); old != nil {
			interest[key] = old
		}
	}
	return err
}

// ── On the card ───────────────────────────────────────────────────────────────

const interestUsersTTL = 5 * time.Minute

var (
	interestUsersMu  sync.Mutex
	interestUsers    []seerrUserChoice
	interestUsersAt  time.Time
	interestFetching chan struct{} // closed when the fetch under way is done
)

// cardUsers are Seerr's users. Reading them takes a request per user, so an
// old list is shown while a new one is fetched, and a card that opens before
// there is any waits no longer than extrasWait.
func cardUsers() []seerrUserChoice {
	if conf().SeerrURL == "" || conf().SeerrAPIKey == "" {
		return nil
	}
	interestUsersMu.Lock()
	users := interestUsers
	if time.Since(interestUsersAt) > interestUsersTTL && interestFetching == nil {
		done := make(chan struct{})
		interestFetching = done
		go func() {
			got, err := seerrUserChoices()
			interestUsersMu.Lock()
			if err != nil {
				logCalendarDebug("Calendar: no users from Seerr — %v", err)
			} else {
				interestUsers, interestUsersAt = got, time.Now()
			}
			interestFetching = nil
			interestUsersMu.Unlock()
			close(done)
		}()
	}
	wait := interestFetching
	interestUsersMu.Unlock()
	if users != nil || wait == nil {
		return users
	}
	select {
	case <-wait:
	case <-time.After(extrasWait):
	}
	interestUsersMu.Lock()
	defer interestUsersMu.Unlock()
	return interestUsers
}

type cardPerson struct {
	ID         int
	Name, Note string // Note: why they'd get no email, if so
	On         bool
}

// addInterest puts the names to tick on a card.
func (c *detailsCard) addInterest(key string) {
	on := interestedIn(key)
	for _, u := range cardUsers() {
		c.People = append(c.People, cardPerson{u.ID, u.Name, u.Note, slices.Contains(on, u.ID)})
	}
	c.Key = key
}

// handleInterested ticks (on=1) or unticks a user for a title.
func handleInterested(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	key, title := r.FormValue("key"), strings.TrimSpace(r.FormValue("title"))
	kind, id, _ := strings.Cut(key, ":")
	user, err := strconv.Atoi(r.FormValue("user"))
	if (kind != "tv" && kind != "movie") || !isAllDigits(id) || err != nil || len(title) > 500 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	users := cardUsers()
	i := slices.IndexFunc(users, func(u seerrUserChoice) bool { return u.ID == user })
	if i < 0 {
		http.Error(w, "no such Seerr user", http.StatusBadRequest)
		return
	}
	on := r.FormValue("on") == "1"
	if err := setInterested(key, title, user, on); err != nil {
		logError("Seerr email: ERROR writing %s — %v", interestPath, err)
		http.Error(w, "couldn't save it", http.StatusInternalServerError)
		return
	}
	if on {
		logSeerr("Seerr email: %s is also interested in %s", users[i].Name, title)
	} else {
		logSeerr("Seerr email: %s is no longer interested in %s", users[i].Name, title)
	}
	w.WriteHeader(http.StatusNoContent)
}

// ── Who gets the email ────────────────────────────────────────────────────────

func seerrUsersByID() (map[int]seerrUser, error) {
	var page struct {
		Results []seerrUser `json:"results"`
	}
	if err := seerrGet("/user?take=500&sort=displayname", &page); err != nil {
		return nil, err
	}
	out := map[int]seerrUser{}
	for _, u := range page.Results {
		out[u.ID] = u
	}
	return out, nil
}

// addInterested adds the users ticked for the show to recips, those already
// in it aside. One who requested a season themselves comes with it, as Seerr
// emails them about its first episodes.
func addInterested(recips []epRecipient, requests []seerrTVReq, tvdb, tmdb int) ([]epRecipient, error) {
	ids := slices.DeleteFunc(interestedIn(interestShow(tvdb)), func(id int) bool {
		return slices.ContainsFunc(recips, func(r epRecipient) bool { return r.ID == id })
	})
	if len(ids) == 0 {
		return recips, nil
	}
	users, err := seerrUsersByID()
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		u, ok := users[id]
		if !ok {
			continue // no longer in Seerr
		}
		r := epRecipient{ID: id, Name: u.name(), Email: u.Email, Interested: true}
		for _, q := range epRecipients(requests, tvdb, tmdb, []string{u.name()}) {
			if q.ID == id {
				r.Seasons = q.Seasons
			}
		}
		recips = append(recips, r)
	}
	return recips, nil
}

// ── Movies ────────────────────────────────────────────────────────────────────

type movieImport struct {
	TmdbID int    `json:"tmdb_id"`
	Title  string `json:"title"`
	Tries  int    `json:"tries,omitempty"`
}

func movieSentKey(userID, tmdb int) string { return fmt.Sprintf("%d:movie:%d", userID, tmdb) }

// queueMovieEmails takes a Radarr import (not an upgrade).
func queueMovieEmails(p RadarrWebhookPayload) {
	c, id := conf(), p.Movie.TmdbID
	if c.SeerrURL == "" || c.SeerrAPIKey == "" || id == 0 || len(interestedIn(interestMovie(id))) == 0 {
		return
	}
	epMu.Lock()
	defer epMu.Unlock()
	if !slices.ContainsFunc(epState.Movies, func(m movieImport) bool { return m.TmdbID == id }) {
		epState.Movies = append(epState.Movies, movieImport{TmdbID: id, Title: p.Movie.Title})
	}
	logSeerrDebug("Seerr email: %s imported — emailing who is interested in %s", p.Movie.Title, formatDuration(epEmailDelay))
	epSave()
	epSchedule(epEmailDelay)
}

// sendMovieEmails emails the users ticked for each movie and returns the
// movies to try again.
func sendMovieEmails(batch []movieImport, sent map[string]bool, done map[string]time.Time) (retry []movieImport) {
	again := func(m movieImport, err error) {
		if m.Tries++; m.Tries < epEmailMaxTries {
			logError("Seerr email: ERROR sending the email for %s — %v (trying again in %s)", m.Title, err, formatDuration(epEmailRetry))
			retry = append(retry, m)
		} else {
			logError("Seerr email: gave up on the email for %s — %v", m.Title, err)
		}
	}
	mailer, err := seerrMailer()
	var users map[int]seerrUser
	if err == nil && mailer != nil {
		users, err = seerrUsersByID()
	}
	if err != nil {
		for _, m := range batch {
			again(m, err)
		}
		return retry
	}
	if mailer == nil {
		logSeerr("Seerr email: not sent — the email agent is off in Seerr (%s dropped)", plural(len(batch), "movie"))
		return nil
	}
	for _, m := range batch {
		show, requesters, err := seerrMovie(m.TmdbID)
		if err != nil {
			again(m, err)
			continue
		}
		var failed error
		for _, id := range interestedIn(interestMovie(m.TmdbID)) {
			u, ok := users[id]
			if !ok || sent[movieSentKey(id, m.TmdbID)] {
				continue
			}
			if requesters[id] {
				logSeerrDebug("Seerr email: not sent to %s — %s: they requested it, Seerr sends its own email", u.name(), m.Title)
				continue
			}
			if ok, err := seerrWantsAvailableEmails(id); err != nil {
				failed = err
				continue
			} else if !ok {
				logSeerr("Seerr email: not sent to %s — %s: they have Request Available emails off in Seerr", u.name(), m.Title)
				continue
			}
			if _, err := mail.ParseAddress(u.Email); err != nil {
				logError("Seerr email: not sent to %s — %s: no valid email address in Seerr", u.name(), m.Title)
				continue
			}
			msg := buildMovieEmail(mailer, show, epRecipient{ID: id, Name: u.name(), Email: u.Email, Interested: true})
			if err := epSendMail(mailer, u.Email, msg); err != nil {
				failed = fmt.Errorf("to %s: %w", u.name(), err)
				continue
			}
			sent[movieSentKey(id, m.TmdbID)], done[movieSentKey(id, m.TmdbID)] = true, time.Now()
			logSeerr("Seerr email: sent to %s <%s> — %q", u.name(), u.Email, msg.Subject)
		}
		if failed != nil {
			again(m, failed)
		}
	}
	return retry
}

// seerrMovie is the movie as Seerr names it, and who requested it.
func seerrMovie(tmdb int) (*seerrShow, map[int]bool, error) {
	var d struct {
		Title       string `json:"title"`
		ReleaseDate string `json:"releaseDate"`
		PosterPath  string `json:"posterPath"`
		MediaInfo   struct {
			Requests []struct {
				Status      int       `json:"status"`
				Is4k        bool      `json:"is4k"`
				RequestedBy seerrUser `json:"requestedBy"`
			} `json:"requests"`
		} `json:"mediaInfo"`
	}
	if err := seerrGet(fmt.Sprintf("/movie/%d", tmdb), &d); err != nil {
		return nil, nil, err
	}
	requesters := map[int]bool{}
	for _, r := range d.MediaInfo.Requests {
		if !r.Is4k && r.Status != 1 && r.Status != 3 { // pending, declined
			requesters[r.RequestedBy.ID] = true
		}
	}
	return newSeerrShow(tmdb, d.Title, d.ReleaseDate, d.PosterPath), requesters, nil
}

func buildMovieEmail(m *seerrMail, movie *seerrShow, u epRecipient) epEmail {
	return finishEmail(m, movie, u, epEmailView{Label: "New movie",
		Intro:   fmt.Sprintf("%s is ready to watch.", movie.Name),
		Subject: fmt.Sprintf("%s is ready to watch", movie.Name)})
}
