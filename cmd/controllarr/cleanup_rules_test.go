package main

import (
	"fmt"
	"testing"
	"time"
)

func testCols() []*cleanupCollection {
	return cleanupCollections(cleanupRuleSettings{Owner: "owner", SharedUser: "Partner", AlwaysUser: "friend",
		MovieAgeDays: 30, MovieDelay: 30, WatchedDays: 15, UnwatchedDays: 20, SeasonDelay: 15})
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
	col := testCols()[2] // continuing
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

func TestCleanupEndedVsContinuing(t *testing.T) {
	cols := testCols()
	ended, continuing := cols[1], cols[2]
	now := time.Now()
	f := itemFacts{Episodes: 8, ViewedEpisodes: 8, SonarrSeries: true, SonarrSeasonListed: true, SonarrStatus: "continuing",
		Requesters: []string{"friend"}, RequestDate: now.Add(-40 * 24 * time.Hour), LastViewedAt: now.Add(-20 * 24 * time.Hour)}
	if !evalCollection(ended, &f, now).Match || evalCollection(continuing, &f, now).Match {
		t.Error("a continuing show the always-user requested is handled as ended")
	}
	f.Requesters = []string{"bob"}
	if evalCollection(ended, &f, now).Match || !evalCollection(continuing, &f, now).Match {
		t.Error("anyone else's continuing show stays continuing")
	}
}

func TestCleanupWithoutNames(t *testing.T) {
	cols := cleanupCollections(cleanupRuleSettings{MovieAgeDays: 30, MovieDelay: 30, WatchedDays: 15, UnwatchedDays: 20, SeasonDelay: 15})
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
