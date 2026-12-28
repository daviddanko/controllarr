package main

import (
	"reflect"
	"testing"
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
