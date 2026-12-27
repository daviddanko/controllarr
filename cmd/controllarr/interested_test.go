package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// interestSetup serves Seerr (Ann, 2, requested show 100 season 1 and movie
// 50; Bob, 3, nothing; Cat, 4, has Request Available emails off) and Sonarr
// (S01E01 has a file), and collects the emails as "address: subject".
func interestSetup(t *testing.T) *[]epEmail {
	seerr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/settings/notifications/email":
			fmt.Fprint(w, `{"enabled":true,"options":{"emailFrom":"s@x.test","smtpHost":"smtp.x.test"}}`)
		case "/api/v1/settings/main":
			fmt.Fprint(w, `{"applicationTitle":"Seerr"}`)
		case "/api/v1/request":
			fmt.Fprint(w, `{"pageInfo":{"pages":1,"page":1},"results":[{"status":2,"media":{"tmdbId":900,"tvdbId":100},"requestedBy":{"id":2,"displayName":"Ann","email":"ann@x.test"},"seasons":[{"seasonNumber":1}]}]}`)
		case "/api/v1/user":
			fmt.Fprint(w, `{"results":[{"id":2,"displayName":"Ann","email":"ann@x.test"},{"id":3,"displayName":"Bob","email":"bob@x.test"},{"id":4,"displayName":"Cat","email":"cat@x.test"}]}`)
		case "/api/v1/user/2", "/api/v1/user/3":
			fmt.Fprint(w, `{}`)
		case "/api/v1/user/4":
			fmt.Fprint(w, `{"settings":{"id":1,"notificationTypes":{"email":4196}}}`)
		case "/api/v1/tv/900":
			fmt.Fprint(w, `{"name":"The Show","firstAirDate":"2026-12-01"}`)
		case "/api/v1/movie/50":
			fmt.Fprint(w, `{"title":"The Movie","releaseDate":"2026-11-01","mediaInfo":{"requests":[{"status":2,"requestedBy":{"id":2}}]}}`)
		default:
			t.Errorf("Seerr: unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	sonarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"seasonNumber":1,"episodeNumber":1,"hasFile":true},{"seasonNumber":1,"episodeNumber":2}]`)
	}))
	old := *conf()
	c := old
	c.SeerrURL, c.SeerrAPIKey, c.SonarrURL, c.SonarrAPIKey = seerr.URL, "k", sonarr.URL, "k"
	c.SeerrEpisodeEmails = nil
	setConf(c)
	oldPath, oldState, oldInterest, oldIPath, oldSend := epPath, epState, interest, interestPath, epSendMail
	dir := t.TempDir()
	epPath, interestPath = filepath.Join(dir, "e.json"), filepath.Join(dir, "i.json")
	epState, interest = epEmailState{Sent: map[string]time.Time{}}, map[string]*interestEntry{}
	interestUsers, interestUsersAt = nil, time.Time{}
	got := &[]epEmail{}
	epSendMail = func(_ *seerrMail, to string, e epEmail) error {
		e.Subject = to + ": " + e.Subject
		*got = append(*got, e)
		return nil
	}
	t.Cleanup(func() {
		epMu.Lock()
		if epTimer != nil {
			epTimer.Stop()
		}
		epMu.Unlock()
		seerr.Close()
		sonarr.Close()
		setConf(old)
		epPath, epState, interest, interestPath, epSendMail = oldPath, oldState, oldInterest, oldIPath, oldSend
		interestUsers, interestUsersAt = nil, time.Time{}
	})
	return got
}

func tick(t *testing.T, key, user, on string) int {
	t.Helper()
	r := httptest.NewRequest("POST", "/calendar/interested", strings.NewReader(url.Values{"key": {key}, "title": {"T"}, "user": {user}, "on": {on}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	handleInterested(w, r)
	return w.Code
}

func TestInterestedEmails(t *testing.T) {
	got := interestSetup(t)
	for _, key := range []string{"tv:100", "movie:50"} {
		for _, u := range []string{"2", "3", "4"} {
			if code := tick(t, key, u, "1"); code != http.StatusNoContent {
				t.Fatalf("tick %s %s: %d", key, u, code)
			}
		}
	}
	import1 := func() {
		w := httptest.NewRecorder()
		handleSonarrWebhook(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"eventType":"Download","series":{"id":7,"title":"The Show","tvdbId":100,"tmdbId":900},"episodes":[{"seasonNumber":1,"episodeNumber":1,"title":"Pilot"}]}`)))
		handleRadarrWebhook(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"eventType":"Download","movie":{"title":"The Movie","year":2026,"tmdbId":50}}`)))
		flushEpisodeEmails()
	}
	import1()
	// Ann requested both, so Seerr tells her; Cat has these emails off
	var subj []string
	for _, e := range *got {
		subj = append(subj, e.Subject)
		if !strings.Contains(e.Text, "marked as interested in The ") {
			t.Errorf("footer: %s", e.Text)
		}
	}
	want := []string{"bob@x.test: New episode of The Show: S01E01 Pilot", "bob@x.test: The Movie is ready to watch"}
	if !slices.Equal(subj, want) {
		t.Fatalf("got %q, want %q", subj, want)
	}
	if import1(); len(*got) != 2 {
		t.Errorf("sent again: %d emails", len(*got))
	}
	if len(epState.Pending)+len(epState.Movies) != 0 {
		t.Errorf("still queued: %+v", epState)
	}
}

func TestInterestedMovieRetries(t *testing.T) {
	got := interestSetup(t)
	tick(t, "movie:50", "3", "1")
	send := epSendMail
	epSendMail = func(*seerrMail, string, epEmail) error { return fmt.Errorf("down") }
	queueMovieEmails(func() (p RadarrWebhookPayload) { p.Movie.TmdbID, p.Movie.Title = 50, "The Movie"; return }())
	flushEpisodeEmails()
	if len(epState.Movies) != 1 || epState.Movies[0].Tries != 1 {
		t.Fatalf("not queued again: %+v", epState.Movies)
	}
	epSendMail = send
	if flushEpisodeEmails(); len(*got) != 1 || len(epState.Movies) != 0 {
		t.Errorf("%d emails, queue %+v", len(*got), epState.Movies)
	}
}

func TestInterestedSaved(t *testing.T) {
	interestSetup(t)
	tick(t, "tv:100", "3", "1")
	tick(t, "tv:100", "3", "1") // twice is once
	if got := interestedIn("tv:100"); !slices.Equal(got, []int{3}) {
		t.Fatalf("got %v", got)
	}
	var c detailsCard
	c.Title = "The Show"
	c.addInterest("tv:100")
	var b strings.Builder
	if err := cardTmpl.Execute(&b, c); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-key="tv:100"`, `data-user="3" aria-pressed="true"`, `data-user="2" aria-pressed="false"`, `data-note="Cat: Request Available`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("card lacks %s:\n%s", want, b.String())
		}
	}
	if tick(t, "tv:100", "3", "0"); anyInterested() {
		t.Error("still ticked")
	}
	for _, bad := range [][2]string{{"tv:x", "3"}, {"book:1", "3"}, {"tv:100", "99"}, {"tv:100", ""}} {
		if code := tick(t, bad[0], bad[1], "1"); code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, code)
		}
	}
}

func TestInterestedSince(t *testing.T) {
	interestSetup(t)
	oldLog := logFilePath
	logFilePath = filepath.Join(t.TempDir(), "x.log")
	defer func() { logFilePath = oldLog }()
	path := filepath.Join(filepath.Dir(logFilePath), "interested.json")
	// saved before the dates were kept
	if err := os.WriteFile(path, []byte(`{"tv:100": {"title": "T", "users": [3]}}`), 0644); err != nil {
		t.Fatal(err)
	}
	setupInterest()
	first := interestsOf(3)["tv:100"]
	if first.IsZero() {
		t.Fatal("no date for an old tick")
	}
	setupInterest() // a restart
	tick(t, "tv:100", "3", "1")
	tick(t, "tv:100", "2", "1")
	if got := interestsOf(3)["tv:100"]; !got.Equal(first) {
		t.Errorf("date moved: %v, was %v", got, first)
	}
	tick(t, "tv:100", "3", "0")
	if got := interestsOf(3); len(got) != 0 {
		t.Errorf("unticked: %v", got)
	}
}
