package main

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReminderSlotAndDue(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// 2027-01-01 is a Friday
	for now, want := range map[string]string{
		"2027-01-01 16:59": "2026-12-25 17:00", "2027-01-01 17:00": "2027-01-01 17:00",
		"2027-01-02 09:00": "2027-01-01 17:00", "2026-12-31 23:00": "2026-12-25 17:00"} {
		if got := reminderSlot(at(now)); !got.Equal(at(want)) {
			t.Errorf("%s: slot %s, want %s", now, got, want)
		}
	}
	st := reminderState{"gone": at("2026-12-25 17:00")}
	if due := st.due([]string{"Ann"}, at("2026-12-26 10:00")); len(due) != 0 || len(st) != 1 {
		t.Errorf("just added: due %v, state %v", due, st)
	}
	if due := st.due([]string{"Ann"}, at("2027-01-01 17:00")); !slices.Equal(due, []string{"Ann"}) {
		t.Errorf("at the slot: due %v", due)
	}
	if due := st.due([]string{"Ann"}, at("2027-01-03 10:00")); len(due) != 0 { // down all along: skipped
		t.Errorf("long after: due %v", due)
	}
	if due := st.due([]string{"Ann"}, at("2027-01-08 17:30")); len(due) != 1 {
		t.Errorf("the next week: due %v", due)
	}
}

func TestWaitingSeasons(t *testing.T) {
	now := time.Now()
	ago := func(days int) int64 { return now.AddDate(0, 0, -days).Unix() }
	both := map[int]bool{1: true, 2: true}
	for name, c := range map[string]struct {
		eps  []remindItem
		want []int
	}{
		"untouched":         {[]remindItem{{Season: 1, AddedAt: ago(20)}, {Season: 2, AddedAt: ago(20)}, {Season: 3, AddedAt: ago(20)}}, []int{1, 2}},
		"five minutes in":   {[]remindItem{{Season: 1, AddedAt: ago(20), ViewOffset: 300000, LastViewedAt: ago(3)}, {Season: 2, AddedAt: ago(20)}}, nil},
		"on the season 1":   {[]remindItem{{Season: 1, AddedAt: ago(20), ViewCount: 1, LastViewedAt: ago(9)}, {Season: 2, AddedAt: ago(20)}}, nil},
		"season 1 long ago": {[]remindItem{{Season: 1, AddedAt: ago(400), ViewCount: 1, LastViewedAt: ago(300)}, {Season: 2, AddedAt: ago(20)}}, []int{2}},
		"arrived this week": {[]remindItem{{Season: 1, AddedAt: ago(3)}}, nil},
		"weekly episodes":   {[]remindItem{{Season: 1, AddedAt: ago(15)}, {Season: 1, AddedAt: ago(1)}}, []int{1}},
	} {
		if got, _ := waitingSeasons(c.eps, both, now); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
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
			return []remindItem{{Season: 1, AddedAt: old + 60}}, nil
		}
		t.Errorf("unexpected %s", path)
		return nil, nil
	}
	titles, err := waitingTitles(requests, 2, lib, get, now)
	if err != nil || len(titles) != 2 || !titles[0].TV || titles[1].Tmdb != 1 {
		t.Fatalf("%+v, %v", titles, err)
	}
	if _, err := waitingTitles(requests, 2, lib, func(string) ([]remindItem, error) { return nil, fmt.Errorf("down") }, now); err == nil {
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
