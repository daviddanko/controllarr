package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSeerrHasType(t *testing.T) {
	// masks the household's Seerr users have
	for mask, want := range map[int]bool{4606: true, 4598: false, 4196: false, 0: false} {
		if got := seerrHasType(mask, seerrNotifyMediaAvailable); got != want {
			t.Errorf("mask %d: got %v, want %v", mask, got, want)
		}
	}
}

func TestEpCodes(t *testing.T) {
	eps := []epImport{{Season: 2, Episode: 5}, {Season: 2, Episode: 6}, {Season: 2, Episode: 7}, {Season: 2, Episode: 9}, {Season: 3, Episode: 1}}
	if got, want := epCodes(eps), "S02E05–E07, S02E09, S03E01"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEpRecipients(t *testing.T) {
	req := func(status, uid int, display, plex string, tvdb int, seasons ...int) seerrTVReq {
		r := seerrTVReq{Status: status, RequestedBy: seerrUser{ID: uid, DisplayName: display, PlexUsername: plex, Email: display + "@x.test"}}
		r.Media.TvdbID = tvdb
		for _, s := range seasons {
			r.Seasons = append(r.Seasons, struct {
				SeasonNumber int `json:"seasonNumber"`
			}{s})
		}
		return r
	}
	requests := []seerrTVReq{
		req(5, 2, "Monika", "", 100, 1),
		req(2, 2, "Monika", "", 100, 2),
		req(5, 5, "Imre", "laka77", 100, 1),
		req(3, 4, "Didi", "dominikdrobk", 100, 1), // declined
		req(5, 1, "David", "ddanko", 100, 1),      // not listed
		req(5, 3, "Other", "", 200, 1),            // another show
	}
	got := epRecipients(requests, 100, 0, []string{"monika", "LAKA77", "Didi"})
	if len(got) != 2 {
		t.Fatalf("got %d recipients, want 2: %+v", len(got), got)
	}
	if got[0].Name != "Monika" || !got[0].Seasons[1] || !got[0].Seasons[2] {
		t.Errorf("Monika: %+v", got[0])
	}
	if got[1].Name != "Imre" || got[1].Seasons[2] {
		t.Errorf("Imre: %+v", got[1])
	}
}

// fakeEpArrs serves Seerr and Sonarr for one show (tvdb 100, tmdb 900): Monika
// requested season 1, Sonarr has S01E01–E03.
func fakeEpArrs(t *testing.T, haveFiles []int, monikaMask int) (*httptest.Server, *httptest.Server) {
	seerr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/settings/notifications/email":
			fmt.Fprint(w, `{"enabled":true,"embedPoster":true,"options":{"emailFrom":"seerr@x.test","senderName":"Seerr","smtpHost":"smtp.x.test","smtpPort":587,"authUser":"u","authPass":"p"}}`)
		case r.URL.Path == "/api/v1/settings/main":
			fmt.Fprint(w, `{"applicationTitle":"Seerr","applicationUrl":""}`)
		case r.URL.Path == "/api/v1/request":
			fmt.Fprint(w, `{"pageInfo":{"pages":1,"page":1},"results":[
				{"status":5,"media":{"tmdbId":900,"tvdbId":100},"requestedBy":{"id":2,"displayName":"Monika","email":"monika@x.test"},"seasons":[{"seasonNumber":1}]}]}`)
		case r.URL.Path == "/api/v1/user/2":
			if monikaMask < 0 { // never saved her notification settings
				fmt.Fprint(w, `{"id":2,"settings":{}}`)
				return
			}
			fmt.Fprintf(w, `{"id":2,"settings":{"id":5,"notificationTypes":{"email":%d}}}`, monikaMask)
		case r.URL.Path == "/api/v1/tv/900":
			fmt.Fprint(w, `{"name":"The Show","firstAirDate":"2026-12-01","posterPath":"/p.jpg"}`)
		default:
			t.Errorf("Seerr: unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	sonarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var eps []map[string]any
		for ep := 1; ep <= 8; ep++ {
			has := false
			for _, h := range haveFiles {
				has = has || h == ep
			}
			eps = append(eps, map[string]any{"seasonNumber": 1, "episodeNumber": ep, "hasFile": has})
		}
		json.NewEncoder(w).Encode(eps)
	}))
	t.Cleanup(seerr.Close)
	t.Cleanup(sonarr.Close)
	return seerr, sonarr
}

func runEpisodeFlow(t *testing.T, haveFiles []int, mask int, imports ...int) []epEmail {
	seerr, sonarr := fakeEpArrs(t, haveFiles, mask)
	old := *conf()
	t.Cleanup(func() { setConf(old) })
	c := old
	c.SeerrURL, c.SeerrAPIKey, c.SonarrURL, c.SonarrAPIKey = seerr.URL, "k", sonarr.URL, "k"
	c.SeerrEpisodeEmails = []string{"Monika"}
	setConf(c)

	oldPath, oldState := epPath, epState
	epPath = filepath.Join(t.TempDir(), "episode-emails.json")
	epState = epEmailState{Sent: map[string]time.Time{}}
	t.Cleanup(func() { epPath, epState = oldPath, oldState })

	var got []epEmail
	var p SonarrWebhookPayload
	p.EventType = "Download"
	p.Series.ID, p.Series.TvdbID, p.Series.TmdbID, p.Series.Title = 7, 100, 900, "The Show"
	for _, ep := range imports {
		p.Episodes = append(p.Episodes, struct {
			SeasonNumber  int    `json:"seasonNumber"`
			EpisodeNumber int    `json:"episodeNumber"`
			Title         string `json:"title"`
		}{1, ep, fmt.Sprintf("Part %d", ep)})
	}
	queueEpisodeEmails(p)
	epMu.Lock()
	epTimer.Stop()
	epMu.Unlock()

	// send through a stub instead of SMTP
	oldSend := epSendMail
	t.Cleanup(func() { epSendMail = oldSend })
	epSendMail = func(_ *seerrMail, to string, e epEmail) error {
		if to != "monika@x.test" {
			t.Errorf("sent to %q", to)
		}
		got = append(got, e)
		return nil
	}
	epMu.Lock()
	batch := epState.Pending
	epState.Pending = nil
	epMu.Unlock()
	var again []epImport
	err := sendEpisodeEmails(batch, map[string]bool{}, map[string]time.Time{}, func(e []epImport, _ string) { again = append(again, e...) })
	if err != nil {
		t.Fatal(err)
	}
	if len(again) > 0 {
		t.Fatalf("retries: %+v", again)
	}
	return got
}

func TestEpisodeEmailWeekTwo(t *testing.T) {
	got := runEpisodeFlow(t, []int{1, 2, 3}, 4606, 3)
	if len(got) != 1 {
		t.Fatalf("got %d emails, want 1", len(got))
	}
	e := got[0]
	if e.Subject != "New episode of The Show: S01E03 Part 3" {
		t.Errorf("subject %q", e.Subject)
	}
	for _, bad := range []string{"Requested By", "GMT"} {
		if strings.Contains(e.HTML, bad) {
			t.Errorf("HTML still has %q", bad)
		}
	}
	for _, want := range []string{"Hi Monika,", "S01E03", "Part 3", "The Show", "2026", "w600_and_h900_bestv2/p.jpg", "requested The Show on Seerr"} {
		if !strings.Contains(e.HTML, want) {
			t.Errorf("HTML lacks %q", want)
		}
	}
}

func TestEpisodeEmailSkipsSeerrsOwn(t *testing.T) {
	// the season's first files: Seerr sends its own email
	if got := runEpisodeFlow(t, []int{1, 2}, 4606, 1, 2); len(got) != 0 {
		t.Errorf("got %d emails, want none", len(got))
	}
}

func TestEpisodeEmailRespectsSeerrSettings(t *testing.T) {
	if got := runEpisodeFlow(t, []int{1, 2, 3}, 4196, 3); len(got) != 0 {
		t.Errorf("got %d emails, want none (Request Available off)", len(got))
	}
}

func TestEpisodeEmailNoSeerrSettings(t *testing.T) {
	// like nikuci: no notification settings saved in Seerr, so Seerr sends everything
	if got := runEpisodeFlow(t, []int{1, 2, 3}, -1, 3); len(got) != 1 {
		t.Errorf("got %d emails, want 1", len(got))
	}
}

// After a server reboot the proxy in front of Seerr answers 530 for a while.
func TestEpStartupMailerWaitsForSeerr(t *testing.T) {
	old, oldWaits := *conf(), epStartupWaits
	t.Cleanup(func() { setConf(old); epStartupWaits = oldWaits })
	epStartupWaits = []time.Duration{time.Millisecond, time.Millisecond}

	for _, tc := range []struct {
		fails  int
		wantOK bool
	}{{0, true}, {2, true}, {3, false}} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls++; calls <= tc.fails {
				w.WriteHeader(530)
				return
			}
			w.Write([]byte(`{"enabled":true,"options":{"smtpHost":"mail","emailFrom":"a@example.com"}}`))
		}))
		c := old
		c.SeerrURL, c.SeerrAPIKey = srv.URL, "k"
		setConf(c)
		m, err := epStartupMailer()
		srv.Close()
		if (err == nil && m != nil) != tc.wantOK {
			t.Errorf("%d failures: mailer %v, err %v", tc.fails, m, err)
		}
	}
}
