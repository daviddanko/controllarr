package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A stream that starts transcoding, stops, and is over: two emails, to the
// ticked user whose account it is, without ntfy.
func TestTranscodeEmails(t *testing.T) {
	list, _ := watcherPlex(t)
	seerr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api/v1") {
		case "/user":
			fmt.Fprint(w, `{"results":[{"id":1,"displayName":"Me","plexUsername":"me","email":"me@x.test"},{"id":2,"displayName":"Other","plexUsername":"other","email":"other@x.test"}]}`)
		case "/settings/notifications/email":
			fmt.Fprint(w, `{"enabled":true,"options":{"emailFrom":"s@x.test","smtpHost":"x.test"}}`)
		case "/settings/main":
			fmt.Fprint(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer seerr.Close()
	var got []string
	old := epSendMail
	epSendMail = func(_ *seerrMail, to string, e epEmail) error {
		if !strings.Contains(e.Text, "Playing on TV") || !strings.Contains(e.Text, "transcode emails are on") || !strings.Contains(e.HTML, "Heat") {
			t.Errorf("text: %s", e.Text)
		}
		got = append(got, to+" "+e.Subject)
		return nil
	}
	defer func() { epSendMail = old }()
	c := *conf()
	c.SeerrURL, c.SeerrAPIKey, c.SeerrTranscodeEmails = seerr.URL, "k", []string{"me", "OTHER"}
	setConf(c)

	w := newStreamWatcher()
	at := time.Now()
	for i, x := range []string{"", "transcode", "transcode", "copy", ""} {
		*list = streamJSON("1", 0, "")
		if x != "" {
			*list = streamJSON("1", 0, `,"TranscodeSession":{"videoDecision":"`+x+`"}`)
		}
		w.read(at.Add(time.Duration(i) * time.Minute))
	}
	*list = ""
	w.read(at.Add(9 * time.Minute))
	for len(transcodeMails) > 0 {
		m := <-transcodeMails
		if err := sendTranscodeEmails(m.session, m.on); err != nil {
			t.Fatal(err)
		}
	}
	want := "me@x.test Heat is transcoding|me@x.test Heat is no longer transcoding"
	if s := strings.Join(got, "|"); s != want {
		t.Errorf("sent %q, want %q", s, want)
	}
}

func TestTranscodeRecipients(t *testing.T) {
	users := map[int]seerrUser{1: {ID: 1, PlexUsername: "own"}, 2: {ID: 2, DisplayName: "Shared"}, 3: {ID: 3, PlexUsername: "third"}}
	accounts := map[int64]string{1: "own", 30: "third"}
	rules := cleanupRuleSettings{Owner: "own", SharedUser: "Shared"}
	ids := func(account string, names ...string) string {
		var s PlexSession
		s.User.ID = plexID(account)
		out := ""
		for _, u := range transcodeRecipients(s, users, names, rules, accounts) {
			out += fmt.Sprint(u.ID)
		}
		return out
	}
	for _, c := range []struct{ got, want string }{
		{ids("1", "own", "Shared", "third"), "12"},
		{ids("1", "own"), "1"},
		{ids("30", "own", "Shared", "Third"), "3"},
		{ids("30", "own"), ""},
		{ids("99", "own", "Shared", "third"), ""}, // no Seerr user
		{ids("", "own", "Shared", "third"), ""},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestTranscodeEmailEpisode(t *testing.T) {
	s := PlexSession{Type: "episode", Title: "Pilot", GrandparentTitle: "The Wire", ParentIndex: 1, Index: 2}
	s.Player.Title = "Living Room"
	e := buildTranscodeEmail(&seerrMail{appTitle: "Seerr"}, &seerrShow{Name: "The Wire"}, seerrUser{DisplayName: "Ann"}, s, true)
	if e.Subject != "The Wire S01E02 is transcoding" || !strings.Contains(e.Text, "S01E02 Pilot\nPlaying on Living Room") {
		t.Errorf("%q\n%s", e.Subject, e.Text)
	}
}
