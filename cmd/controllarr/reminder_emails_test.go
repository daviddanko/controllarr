package main

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReminderDue(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		added, from, to string
		want            bool
	}{
		{"2026-12-23 13:51", "2026-12-30 12:00", "2026-12-31 12:00", true}, // afternoon: the next midday
		{"2026-12-23 13:51", "2026-12-29 12:00", "2026-12-30 23:00", false},
		{"2026-12-23 03:00", "2026-12-29 12:00", "2026-12-30 12:00", true}, // at night: that day's
		{"2026-12-23 12:00", "2026-12-29 12:00", "2026-12-30 12:00", true},
		{"2026-12-23 13:51", "2026-12-31 12:00", "2027-01-06 12:00", false}, // sent already
		{"2026-12-23 13:51", "2027-01-06 12:00", "2027-01-07 12:00", true},  // a week on
		{"2026-12-23 13:51", "2026-12-30 12:00", "2027-01-02 09:00", true},  // was down for it
	} {
		if got := !reminderNext(at(c.added), at(c.from), false).After(at(c.to)); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
	st := reminderState{"gone": at("2026-12-25 12:00")}
	if due := st.due([]string{"Ann"}, at("2026-12-26 10:00")); len(due) != 0 || len(st) != 1 {
		t.Errorf("just added: due %v, state %v", due, st)
	}
	if due := st.due([]string{"Ann"}, at("2026-12-26 12:00")); !slices.Equal(due, []string{"Ann"}) {
		t.Errorf("at midday: due %v", due)
	}
}

func TestWaitingEpisodes(t *testing.T) {
	now := time.Now()
	ago := func(days int) int64 { return now.AddDate(0, 0, -days).Unix() }
	ep := func(s, e, added, viewed int) remindItem {
		i := remindItem{Season: s, Episode: e, AddedAt: ago(added)}
		if viewed > 0 {
			i.ViewCount, i.LastViewedAt = 1, ago(viewed)
		}
		return i
	}
	partly := remindItem{Season: 1, Episode: 1, AddedAt: ago(20), ViewOffset: 300000, LastViewedAt: ago(3)}
	for name, c := range map[string]struct {
		eps   []remindItem
		want  string
		added int
	}{
		"untouched":          {[]remindItem{ep(1, 1, 20, 0), ep(2, 1, 20, 0), ep(3, 1, 20, 0)}, "Season 1, Season 2", 20},
		"five minutes in":    {[]remindItem{partly, ep(1, 2, 20, 0), ep(2, 1, 20, 0)}, "", 0},
		"in the middle":      {[]remindItem{ep(1, 1, 20, 9), ep(1, 2, 20, 0), ep(2, 1, 20, 0)}, "", 0},
		"season 1 long ago":  {[]remindItem{ep(1, 1, 400, 300), ep(2, 1, 20, 0)}, "Season 2", 20},
		"up to date, then 2": {[]remindItem{ep(1, 1, 20, 12), ep(1, 4, 20, 11), ep(1, 6, 9, 0), ep(1, 5, 10, 0)}, "S01E05–E06", 10},
	} {
		var got string
		var added time.Time
		if list := seasonReminders(remindTitle{}, waitingEpisodes(c.eps, map[int]bool{1: true, 2: true}, time.Time{}), nil, now); len(list) > 0 {
			got, added = list[0].What, list[0].Added
		}
		if got != c.want || got != "" && added.Unix() != ago(c.added) {
			t.Errorf("%s: %q %v, want %q", name, got, added, c.want)
		}
	}
}

func TestWaitingTitlesAndEmail(t *testing.T) {
	now := time.Now()
	old := now.AddDate(0, 0, -20).Unix()
	req := func(typ string, user, status, tmdb int) seerrTVReq {
		r := seerrTVReq{Type: typ, Status: status, RequestedBy: seerrUser{ID: user}}
		r.Media.TmdbID = tmdb
		if typ == "tv" {
			r.Seasons = append(r.Seasons, struct {
				SeasonNumber int `json:"seasonNumber"`
			}{1})
		}
		return r
	}
	requests := []seerrTVReq{req("movie", 2, 5, 1), req("movie", 2, 5, 2), req("movie", 2, 3, 3), req("movie", 9, 5, 4),
		req("movie", 2, 2, 5), req("movie", 2, 5, 6), req("tv", 2, 5, 1)}
	lib := remindLibrary{"movie:1": {"m1"}, "movie:2": {"m2"}, "movie:3": {"m3"}, "movie:4": {"m4"}, "movie:6": {"hidden"}, "tv:1": {"s1"}}
	get := func(path string) ([]remindItem, error) {
		switch path {
		case "/library/metadata/m1":
			return []remindItem{{AddedAt: old}}, nil
		case "/library/metadata/m2":
			return []remindItem{{AddedAt: old, ViewOffset: 1000}}, nil
		case "/library/metadata/hidden":
			return nil, plexStatusError(404)
		case "/library/metadata/s1/allLeaves":
			return []remindItem{{Season: 1, Episode: 1, AddedAt: old + 60}}, nil
		}
		t.Errorf("unexpected %s", path)
		return nil, nil
	}
	from := now.AddDate(0, 0, -7)
	titles, err := waitingTitles(requests, 2, nil, nil, lib, get, from, now)
	if err != nil || len(titles) != 2 || !titles[0].TV || titles[1].Tmdb != 1 {
		t.Fatalf("%+v, %v", titles, err)
	}
	if _, err := waitingTitles(requests, 2, nil, nil, lib, func(string) ([]remindItem, error) { return nil, fmt.Errorf("down") }, from, now); err == nil {
		t.Error("Plex down: no error")
	}

	m := &seerrMail{appTitle: "Seerr", embedPoster: true}
	e := buildReminderEmail(m, seerrUser{DisplayName: "Ann", Email: "a@x.test"}, append(titles, titles[0]),
		[]*seerrShow{{Name: "The <Show>", Year: "2026", PosterJPEG: []byte("a")}, {Name: "The Movie", PosterJPEG: []byte("b")}})
	for _, want := range []string{"Hi Ann,", "The &lt;Show&gt;", "Season 1", "cid:poster1@controllarr", "cid:poster2@controllarr", "and 1 more"} {
		if !strings.Contains(e.HTML, want) {
			t.Errorf("email lacks %q", want)
		}
	}
	if e.Subject != "Reminder: 3 titles you requested are ready to watch" || len(e.Images) != 2 {
		t.Errorf("%q, %d images", e.Subject, len(e.Images))
	}
	one := buildReminderEmail(m, seerrUser{DisplayName: "Ann"}, []remindTitle{{TV: true, What: "S03E05–E06"}}, []*seerrShow{{Name: "The Show"}})
	if one.Subject != "Reminder: The Show (S03E05–E06) is ready to watch" || !strings.Contains(one.HTML, ">S03E05–E06<") || !strings.Contains(one.Text, "The Show (S03E05–E06)") {
		t.Errorf("one show: %q\n%s", one.Subject, one.Text)
	}
}

func TestRemindAccount(t *testing.T) {
	names := map[int64]string{1: "own", 77: "Bob"}
	rules := cleanupRuleSettings{Owner: "own", SharedUser: "Ann"}
	var got []string
	for _, u := range []seerrUser{{DisplayName: "Ann"}, {PlexUsername: "bob"}, {DisplayName: "Cat"}} {
		got = append(got, remindAccount(u, rules, names))
	}
	if want := []string{"1", "77", ""}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWaitingTitlesTicked(t *testing.T) {
	now := time.Now()
	ago := func(days int) time.Time { return now.AddDate(0, 0, -days) }
	lib := remindLibrary{"movie:1": {"m1"}, "movie:2": {"m2"}, "tv:7": {"s1"}, "tvdb:70": {"s1"}}
	items := map[string][]remindItem{
		"/library/metadata/m1": {{Title: "New", AddedAt: ago(10).Unix()}},
		"/library/metadata/m2": {{Title: "Old", AddedAt: ago(30).Unix()}},
		"/library/metadata/s1/allLeaves": {{Show: "Show", Season: 1, Episode: 1, AddedAt: ago(30).Unix()},
			{Show: "Show", Season: 1, Episode: 2, AddedAt: ago(9).Unix()}, {Show: "Show", Season: 1, Episode: 3, AddedAt: ago(8).Unix()}},
	}
	get := func(path string) ([]remindItem, error) { return items[path], nil }
	ticked := map[string]time.Time{"movie:1": ago(20), "movie:2": ago(20), "movie:3": ago(20), "tv:70": ago(20), "tv:99": ago(20)}
	names := func(requests []seerrTVReq) (out []string) {
		titles, err := waitingTitles(requests, 2, ticked, nil, lib, get, ago(7), now)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range titles {
			out = append(out, fmt.Sprintf("%s %d %s %v", x.Name, x.Tmdb, x.What, x.Interested))
		}
		return out
	}
	if got, want := names(nil), []string{"Show 7 S01E02–E03 true", "New 1 Movie true"}; !slices.Equal(got, want) {
		t.Errorf("ticked: %q, want %q", got, want)
	}
	// requested as well: once, with what was there before the tick
	r := seerrTVReq{Type: "tv", Status: 2, RequestedBy: seerrUser{ID: 2}}
	r.Media.TmdbID, r.Media.TvdbID = 7, 70
	r.Seasons = append(r.Seasons, struct {
		SeasonNumber int `json:"seasonNumber"`
	}{1})
	if got := names([]seerrTVReq{r}); len(got) != 2 || !slices.Contains(got, "Show 7 Season 1 false") {
		t.Errorf("ticked and requested: %q", got)
	}
}
