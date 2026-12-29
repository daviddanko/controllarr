package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func tvReq(user string, status int, seasons ...int) seerrRequest {
	r := seerrRequest{Type: "tv", Status: status}
	r.RequestedBy.PlexUsername = user
	for _, n := range seasons {
		r.Seasons = append(r.Seasons, struct {
			SeasonNumber int `json:"seasonNumber"`
		}{n})
	}
	return r
}

func TestPlanNewSeasons(t *testing.T) {
	seasons := []planSeason{{0, false, 0}, {1, false, 0}, {2, true, 8}, {3, true, 0}, {4, true, 0}}
	cases := []struct {
		name     string
		newItems string
		reqs     []seerrRequest
		want     newSeasonsPlan
	}{
		{"no request: left as Sonarr has it", "all", nil, newSeasonsPlan{}},
		{"no request, set to none by hand: stays", "none", nil, newSeasonsPlan{}},
		{"owner requested", "all", []seerrRequest{tvReq("Owner", 5, 2)}, newSeasonsPlan{}},
		{"owner and someone else", "all", []seerrRequest{tvReq("Partner", 5, 1), tvReq("owner", 2, 2)}, newSeasonsPlan{}},
		{"owner took it over: back to all", "none", []seerrRequest{tvReq("Partner", 5, 2), tvReq("owner", 2, 3)},
			newSeasonsPlan{setNewItems: "all"}},
		{"someone else: none, later seasons off", "all", []seerrRequest{tvReq("Partner", 5, 2)},
			newSeasonsPlan{others: []string{"Partner"}, setNewItems: "none", unmonitor: []int{3, 4}}},
		{"requested season not out yet stays", "none", []seerrRequest{tvReq("Partner", 5, 2), tvReq("friend", 2, 3)},
			newSeasonsPlan{others: []string{"Partner", "friend"}, unmonitor: []int{4}}},
		{"declined request doesn't count", "all", []seerrRequest{tvReq("Partner", 5, 2), tvReq("Partner", seerrDeclined, 3)},
			newSeasonsPlan{others: []string{"Partner"}, setNewItems: "none", unmonitor: []int{3, 4}}},
		{"only declined: left alone", "none", []seerrRequest{tvReq("Partner", seerrDeclined, 2)}, newSeasonsPlan{}},
	}
	for _, c := range cases {
		got := planNewSeasons([]string{"owner"}, c.newItems, c.reqs, seasons)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	// a downloaded season past the request is never touched
	got := planNewSeasons([]string{"owner"}, "none", []seerrRequest{tvReq("Partner", 5, 1)}, seasons)
	if !reflect.DeepEqual(got.unmonitor, []int{3, 4}) {
		t.Errorf("season with files unmonitored: %v", got.unmonitor)
	}
}

func TestPlanNewSeasonsSeveralUsers(t *testing.T) {
	seasons := []planSeason{{1, false, 0}, {2, true, 0}}
	keep := []string{"owner", "Partner"}
	if p := planNewSeasons(keep, "all", []seerrRequest{tvReq("partner", 5, 1)}, seasons); !reflect.DeepEqual(p, newSeasonsPlan{}) {
		t.Errorf("listed user's show changed: %+v", p)
	}
	if p := planNewSeasons(keep, "all", []seerrRequest{tvReq("friend", 5, 1)}, seasons); p.setNewItems != "none" || !reflect.DeepEqual(p.unmonitor, []int{2}) {
		t.Errorf("unlisted user's show: %+v", p)
	}
}

// Someone off the list requested and finished seasons 1 and 2 (deleted since);
// season 3 comes out later: it waits until they request it.
func TestPlanNewSeasonsLaterSeason(t *testing.T) {
	seasons := []planSeason{{1, false, 0}, {2, false, 0}, {3, true, 0}}
	reqs := []seerrRequest{tvReq("friend", 5, 1, 2)}
	if p := planNewSeasons([]string{"owner"}, "all", reqs, seasons); p.setNewItems != "none" || !reflect.DeepEqual(p.unmonitor, []int{3}) {
		t.Errorf("season 3 should wait for a request: %+v", p)
	}
	if p := planNewSeasons([]string{"owner"}, "none", append(reqs, tvReq("friend", 2, 3)), seasons); p.setNewItems != "" || p.unmonitor != nil {
		t.Errorf("season 3 was requested, so it's left on: %+v", p)
	}
	if p := planNewSeasons([]string{"owner"}, "all", []seerrRequest{tvReq("owner", 5, 1, 2)}, seasons); !reflect.DeepEqual(p, newSeasonsPlan{}) {
		t.Errorf("the owner's season 3 should download by itself: %+v", p)
	}
}

// A new season of a listed user's show is requested in Seerr as them.
func TestSyncNewSeasonsRequests(t *testing.T) {
	old := *conf()
	defer setConf(old)
	var posts []map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/request":
			w.Write([]byte(`{"pageInfo":{"pages":1,"page":1},"results":[
				{"id":1,"type":"tv","status":5,"media":{"tmdbId":10},"requestedBy":{"id":4,"plexUsername":"Owner"},"seasons":[{"seasonNumber":1}]},
				{"id":2,"type":"tv","status":5,"media":{"tmdbId":20},"requestedBy":{"id":4,"plexUsername":"Owner"},"seasons":[{"seasonNumber":1}]},
				{"id":3,"type":"tv","status":5,"media":{"tmdbId":30},"requestedBy":{"id":7,"plexUsername":"friend"},"seasons":[{"seasonNumber":1}]}]}`))
		case "GET /api/v3/series":
			w.Write([]byte(`[
				{"id":1,"tmdbId":10,"title":"Mine","monitored":true,"monitorNewItems":"all","seasons":[{"seasonNumber":0,"monitored":true},{"seasonNumber":1},{"seasonNumber":2,"monitored":true},{"seasonNumber":3,"monitored":true}]},
				{"id":2,"tmdbId":20,"title":"Bored of it","monitored":false,"monitorNewItems":"all","seasons":[{"seasonNumber":2,"monitored":true}]},
				{"id":3,"tmdbId":30,"title":"Theirs","monitored":true,"monitorNewItems":"none","seasons":[{"seasonNumber":1}]}]`))
		case "POST /api/v1/request":
			var b map[string]interface{}
			json.NewDecoder(r.Body).Decode(&b)
			posts = append(posts, b)
			if len(posts) == 1 {
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"id":99}`))
			} else { // season 3 has no episodes yet
				w.WriteHeader(http.StatusAccepted)
				w.Write([]byte(`{"message":"No seasons available to request"}`))
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := old
	c.SeerrURL, c.SeerrAPIKey, c.SonarrURL, c.SonarrAPIKey, c.CleanupNewSeasonsFor = srv.URL, "k", srv.URL, "k", []string{"owner"}
	setConf(c)
	syncNewSeasons()
	want := []map[string]interface{}{
		{"mediaType": "tv", "mediaId": 10.0, "seasons": []interface{}{2.0}, "userId": 4.0},
		{"mediaType": "tv", "mediaId": 10.0, "seasons": []interface{}{3.0}, "userId": 4.0},
	}
	if !reflect.DeepEqual(posts, want) {
		t.Errorf("requests: %v, want %v", posts, want)
	}
}

func TestPlanNewSeasonsRequest(t *testing.T) {
	seasons := []planSeason{{1, false, 0}, {2, true, 0}, {3, true, 4}, {4, true, 0}, {5, false, 0}}
	mine := tvReq("owner", 5, 1)
	mine.RequestedBy.ID = 4
	p := planNewSeasons([]string{"owner"}, "all", []seerrRequest{mine, tvReq("owner", seerrDeclined, 2)}, seasons)
	// not 2 (declined), 3 (already here) or 5 (not monitored)
	if !reflect.DeepEqual(p, newSeasonsPlan{request: []int{4}, requestAs: 4}) {
		t.Errorf("%+v", p)
	}
}

// A new season Seerr took no request for still counts as the listed user's.
func TestFillFollowed(t *testing.T) {
	reqs := []seerrRequest{tvReq("friend", 5, 1), tvReq("Owner", 5, 2)}
	for _, c := range []struct {
		name    string
		season  int
		keepers []string
		want    []string
	}{
		{"later season", 3, []string{"owner"}, []string{"Owner"}},
		{"earlier season", 1, []string{"owner"}, nil},
		{"specials", 0, []string{"owner"}, nil},
		{"nobody listed", 3, nil, nil},
		{"only the listed user's request counts", 2, []string{"owner"}, nil},
	} {
		f := itemFacts{}
		fillFollowed(&f, reqs, c.season, c.keepers)
		if !reflect.DeepEqual(f.Requesters, c.want) || f.Followed != (c.want != nil) {
			t.Errorf("%s: %+v", c.name, f)
		}
	}
	// someone else watching all of it doesn't queue it; the user doing so does
	now := time.Now()
	f := itemFacts{Episodes: 8, ViewedEpisodes: 8, SonarrSeries: true, SonarrSeasonListed: true, SonarrStatus: "continuing",
		LastViewedAt: now.Add(-time.Hour), AllEpisodesSeenBySinceAdded: []string{"friend"}}
	reqs[1].created = now.Add(-100 * 24 * time.Hour)
	fillFollowed(&f, reqs, 3, []string{"owner"})
	if evalCollection(testCols()[1], &f, now).Match {
		t.Error("queued though the listed user hasn't watched it")
	}
	f.AllEpisodesSeenBySinceAdded = []string{"friend", "Owner"}
	if !evalCollection(testCols()[1], &f, now).Match {
		t.Error("not queued though the listed user watched it all")
	}
}

// A show nobody requested counts as the first listed user's.
func TestFillFollowedUnrequested(t *testing.T) {
	now := time.Now()
	base := itemFacts{Episodes: 8, ViewedEpisodes: 8, SonarrSeries: true, SonarrSeasonListed: true, SonarrStatus: "continuing", LastViewedAt: now.Add(-time.Hour)}
	for _, c := range []struct {
		seen, keepers []string
		want          bool
	}{
		{[]string{"friend"}, []string{"owner", "Partner"}, false},
		{[]string{"Partner"}, []string{"owner", "Partner"}, false},
		{[]string{"owner"}, []string{"owner", "Partner"}, true},
		{[]string{"friend"}, nil, true}, // nobody listed: anyone's views, as before
	} {
		f := base
		f.AllEpisodesSeenBySinceAdded = c.seen
		fillFollowed(&f, nil, 2, c.keepers)
		if got := evalCollection(testCols()[1], &f, now).Match; got != c.want {
			t.Errorf("seen by %v, listed %v: match %v, want %v", c.seen, c.keepers, got, c.want)
		}
	}
}
