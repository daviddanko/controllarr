package main

import (
	"fmt"
	"testing"
	"time"
)

func testCols() []*cleanupCollection {
	return cleanupCollections(cleanupRuleSettings{Owner: "owner", SharedUser: "Partner", AlwaysUser: "friend",
		MovieAgeDays: 30, MovieDelay: 30, SeasonAgeDays: 15, SeasonDelay: 15})
}

func TestCleanupMovieRules(t *testing.T) {
	col := testCols()[0]
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	cases := []struct {
		name string
		f    itemFacts
		want bool
	}{
		{"requester watched it after requesting",
			itemFacts{SeenBy: []string{"bob"}, Requesters: []string{"Bob"}, AddDate: now.Add(-5 * day), RequestDate: now.Add(-6 * day), LastViewedAt: now.Add(-day), ViewCount: 1}, true},
		{"requester watched it, but only before the request (a rewatch request)",
			itemFacts{SeenBy: []string{"bob"}, Requesters: []string{"bob"}, AddDate: now.Add(-5 * day), RequestDate: now.Add(-2 * day), LastViewedAt: now.Add(-3 * day), ViewCount: 1}, false},
		{"not all requesters watched it",
			itemFacts{SeenBy: []string{"bob"}, Requesters: []string{"bob", "amy"}, AddDate: now.Add(-5 * day), RequestDate: now.Add(-6 * day), LastViewedAt: now.Add(-day), ViewCount: 1}, false},
		{"not requested and fresh: no requesters never counts as all watched",
			itemFacts{SeenBy: []string{"bob"}, AddDate: now.Add(-5 * day), LastViewedAt: now.Add(-day), ViewCount: 1}, false},
		{"on the server 31 days, never watched",
			itemFacts{AddDate: now.Add(-31 * day)}, true},
		{"owner watched what Partner requested",
			itemFacts{SeenBy: []string{"owner"}, Requesters: []string{"Partner"}, AddDate: now.Add(-2 * day), RequestDate: now.Add(-3 * day), LastViewedAt: now.Add(-day), ViewCount: 1}, true},
		{"Partner request with a second requester isn't 'equals Partner'",
			itemFacts{SeenBy: []string{"owner"}, Requesters: []string{"Partner", "amy"}, AddDate: now.Add(-2 * day), RequestDate: now.Add(-3 * day), LastViewedAt: now.Add(-day), ViewCount: 1}, false},
		{"friend's request goes whatever else is true",
			itemFacts{Requesters: []string{"friend"}, AddDate: now.Add(-time.Hour)}, true},
		{"Seerr couldn't be asked: no match, transient",
			itemFacts{SeerrUnknown: true, SeenBy: []string{"bob"}, AddDate: now.Add(-2 * day)}, false},
	}
	for _, c := range cases {
		got := evalCollection(col, &c.f, now)
		if got.Match != c.want {
			t.Errorf("%s: match = %v, want %v\n%+v", c.name, got.Match, c.want, got.Sections)
		}
	}
	f := itemFacts{SeerrUnknown: true, AddDate: now.Add(-2 * day)}
	if !evalCollection(col, &f, now).Transient {
		t.Error("unknown Seerr data should mark the item transient")
	}
}

func TestCleanupSeasonRules(t *testing.T) {
	col := testCols()[1] // tv
	now := time.Now()
	base := itemFacts{Episodes: 8, ViewedEpisodes: 8, SonarrSeries: true, SonarrSeasonListed: true, SonarrStatus: "continuing"}
	if !evalCollection(col, &base, now).Match {
		t.Error("unrequested, fully watched, aired, continuing season should match")
	}
	f := base
	f.Requesters = []string{"friend"}
	if evalCollection(col, &f, now).Match {
		t.Error("isRequested is true, so section 0 fails")
	}
	f = base
	f.Unaired = true
	if evalCollection(col, &f, now).Match {
		t.Error("a season still airing must not match")
	}
	f = base
	f.SonarrSeasonListed = false
	if r := evalCollection(col, &f, now); r.Match || !r.Transient {
		t.Errorf("season missing from Sonarr: want no match + transient, got %+v", r)
	}
	f = base
	f.SonarrSeries = false
	if r := evalCollection(col, &f, now); r.Match || r.Transient {
		t.Errorf("series missing from Sonarr: want a plain no match, got %+v", r)
	}
	// NOT_EQUALS against an empty requester list is true (Maintainerr compares
	// [] with ["friend"] by length), so unrequested seasons pass section 2.
	f = base
	f.Requesters = nil
	if !evalCollection(col, &f, now).Match {
		t.Error("[] not_equals friend should be true")
	}
}

func TestRuleActionQuirks(t *testing.T) {
	l := func(s ...string) ruleValue { return rvList_(s) }
	if ruleAction(l("a"), l(), "CONTAINS_ALL") {
		t.Error("CONTAINS_ALL with an empty right side is false")
	}
	if !ruleAction(l("Bob", "amy"), l("AMY"), "CONTAINS_ALL") {
		t.Error("comparisons ignore case")
	}
	if !ruleAction(l("xddankox"), rvString("ddanko"), "CONTAINS_PARTIAL") {
		t.Error("CONTAINS_PARTIAL matches substrings")
	}
	if !ruleAction(l("monika"), rvString("Monika"), "EQUALS") || ruleAction(l("monika", "x"), rvString("Monika"), "EQUALS") {
		t.Error("list EQUALS a single value only when it holds just that value")
	}
	d1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if !ruleAction(rvTime(d1), rvTime(d1), "BEFORE") || !ruleAction(rvTime(d1), rvTime(d1), "AFTER") {
		t.Error("BEFORE/AFTER include the same instant")
	}
	if ruleAction(rvTime(d1), ruleValue{}, "AFTER") {
		t.Error("a date is never after null")
	}
}

// Ended and running shows share one collection; only removing the empty
// show afterwards differs, and the always-user's shows go as ended ones.
func TestCleanupShowRemoval(t *testing.T) {
	tv := testCols()[1]
	now := time.Now()
	f := itemFacts{Episodes: 8, ViewedEpisodes: 8, SonarrSeries: true, SonarrSeasonListed: true, SonarrStatus: "continuing",
		Requesters: []string{"friend"}, RequestDate: now.Add(-40 * 24 * time.Hour), LastViewedAt: now.Add(-20 * 24 * time.Hour)}
	if !evalCollection(tv, &f, now).Match || !tv.removesShow(&f) {
		t.Error("a running show the always-user requested queues up and leaves Sonarr when empty")
	}
	f.Requesters = []string{"bob"}
	if !evalCollection(tv, &f, now).Match || tv.removesShow(&f) {
		t.Error("anyone else's running show queues up and stays in Sonarr")
	}
	f.SonarrStatus = "ended"
	if !evalCollection(tv, &f, now).Match || !tv.removesShow(&f) {
		t.Error("an ended show queues up and leaves Sonarr when empty")
	}
	f.SonarrStatus = "upcoming"
	if evalCollection(tv, &f, now).Match {
		t.Error("an upcoming show doesn't queue up")
	}
}

// Seasons queued under the old Ended / Continuing collections move to TV
// shows with their dates.
func TestCleanupMergeShowCollections(t *testing.T) {
	d1 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	cols := map[string]map[string]*cleanupEntry{
		"movies":     {"1": {Added: d2}},
		"ended":      {"10": {Added: d1, Title: "The Wire S1"}, "12": {Added: d2}},
		"continuing": {"11": {Added: d2, Title: "Scrubs S2", Manual: true}, "12": {Added: d1}},
	}
	if n := cleanupMergeShowCollections(cols); n != 3 {
		t.Errorf("moved %d, want 3", n)
	}
	tv := cols["tv"]
	if len(cols) != 2 || cols["ended"] != nil || cols["continuing"] != nil || len(tv) != 3 {
		t.Fatalf("collections: %v", cols)
	}
	if !tv["10"].Added.Equal(d1) || !tv["11"].Added.Equal(d2) || !tv["11"].Manual || !tv["12"].Added.Equal(d1) {
		t.Errorf("dates or flags not kept: %+v %+v %+v", tv["10"], tv["11"], tv["12"])
	}
	if n := cleanupMergeShowCollections(cols); n != 0 {
		t.Errorf("second pass moved %d", n)
	}
}

func TestCleanupWithoutNames(t *testing.T) {
	cols := cleanupCollections(cleanupRuleSettings{MovieAgeDays: 30, MovieDelay: 30, SeasonAgeDays: 15, SeasonDelay: 15})
	if n := len(cols[0].sections); n != 3 {
		t.Errorf("movies without names: %d sections, want 3", n)
	}
	now := time.Now()
	f := itemFacts{AddDate: now.Add(-40 * 24 * time.Hour)}
	if !evalCollection(cols[0], &f, now).Match {
		t.Error("an old movie still qualifies without any names set")
	}
}

func TestCuRuleGroups(t *testing.T) {
	g := cuRuleGroups([]cuCheck{{Label: "a"}, {Op: "or", Label: "b"}, {Op: "and", Label: "c"}, {Op: "and", Label: "d"}, {Op: "or", Label: "e"}})
	want := []cuRuleGroup{{"Any of", []string{"a", "b"}}, {"And all of", []string{"c", "d"}}, {"Or", []string{"e"}}}
	if fmt.Sprint(g) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", g, want)
	}
	if g := cuRuleGroups([]cuCheck{{Label: "a"}, {Op: "and", Label: "b"}}); g[0].Head != "" || g[1].Head != "And all of" {
		t.Fatalf("single first rule: %v", g)
	}
}

// Seerr keeps requests after a delete: only the newest one counts.
func TestFillSeerrNewestRequest(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 1, n, 0, 0, 0, 0, time.UTC) }
	req := func(user string, status, d int, seasons ...int) seerrRequest {
		r := seerrRequest{Status: status, created: day(d)}
		r.RequestedBy.PlexUsername = user
		for _, n := range seasons {
			r.Seasons = append(r.Seasons, struct {
				SeasonNumber int `json:"seasonNumber"`
			}{n})
		}
		return r
	}
	reqs := map[string][]seerrRequest{
		"movie:1": {req("bob", 5, 1), req("amy", 5, 9)},
		"movie:2": {req("bob", 5, 1), req("amy", seerrDeclined, 9)},
		"movie:3": {req("bob", seerrDeclined, 1)},
		"tv:4":    {req("bob", 5, 1, 1), req("amy", 5, 9, 2)},
	}
	for _, c := range []struct {
		typ          string
		tmdb, season int
		user         string
		date         time.Time
	}{
		{"movie", 1, -1, "amy", day(9)},
		{"movie", 2, -1, "bob", day(1)},
		{"movie", 3, -1, "bob", day(1)},
		{"tv", 4, 1, "bob", day(1)},
		{"tv", 4, 2, "amy", day(9)},
		{"tv", 4, 3, "", time.Time{}},
	} {
		var f itemFacts
		fillSeerr(&f, reqs, c.typ, c.tmdb, c.season, true)
		if got := fmt.Sprint(f.Requesters); got != fmt.Sprintf("[%s]", c.user) || !f.RequestDate.Equal(c.date) {
			t.Errorf("%s %d season %d: got %s %v, want %s %v", c.typ, c.tmdb, c.season, got, f.RequestDate, c.user, c.date)
		}
	}
}
