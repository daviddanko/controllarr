package main

import (
	"fmt"
	"sort"
	"strings"
)

// New seasons of a show that only other people requested in Seerr aren't
// downloaded by themselves: they ask for each one (they may not keep
// watching). Shows requested by someone in cleanup.new_seasons_for keep
// Sonarr's monitorNewItems=all. A show with no request is left as Sonarr
// has it. Once someone on the list requests a season of another person's
// show, it counts as theirs. With the list empty nothing is changed.

const seerrDeclined = 3

// newSeasonsPlan says what to change on one Sonarr series.
type newSeasonsPlan struct {
	others      []string // requesters, when none of them is on the list
	setNewItems string   // "" leaves monitorNewItems alone
	unmonitor   []int    // seasons Sonarr added by itself
}

type planSeason struct {
	Number    int
	Monitored bool
	Files     int
}

func planNewSeasons(keepers []string, newItems string, reqs []seerrRequest, seasons []planSeason) newSeasonsPlan {
	var p newSeasonsPlan
	requested := map[int]bool{}
	maxReq := -1
	seen := map[string]bool{}
	mine := false
	for _, r := range reqs {
		if r.Status == seerrDeclined {
			continue
		}
		u := r.user()
		for _, k := range keepers {
			if strings.EqualFold(u, k) {
				mine = true
			}
		}
		if !seen[u] {
			seen[u] = true
			p.others = append(p.others, u)
		}
		for _, s := range r.Seasons {
			requested[s.SeasonNumber] = true
			if s.SeasonNumber > maxReq {
				maxReq = s.SeasonNumber
			}
		}
	}
	if len(p.others) == 0 {
		// No request (or only declined ones): Sonarr's own setting says
		// whose it is, so it's left as it is.
		return newSeasonsPlan{}
	}
	if mine {
		p.others = nil
		if newItems == "none" {
			p.setNewItems = "all"
		}
		return p
	}
	if newItems != "none" {
		p.setNewItems = "none"
	}
	// A season past every requested one, monitored, nobody asked for it
	// and nothing downloaded yet: Sonarr picked it up on its own.
	for _, s := range seasons {
		if s.Monitored && s.Number > maxReq && !requested[s.Number] && s.Files == 0 {
			p.unmonitor = append(p.unmonitor, s.Number)
		}
	}
	sort.Ints(p.unmonitor)
	return p
}

// othersShow says whether a show was requested, and only by people who aren't
// on the list: they request each season, which adds the show to Sonarr again,
// so a running one needn't stay once it's empty. No request, a requester
// without a name or an empty list: no, the show stays.
func othersShow(keepers []string, reqs []seerrRequest) bool {
	if len(keepers) == 0 {
		return false
	}
	others := false
	for _, r := range reqs {
		if r.Status == seerrDeclined {
			continue
		}
		u := r.user()
		if u == "" {
			return false
		}
		for _, k := range keepers {
			if strings.EqualFold(u, k) {
				return false
			}
		}
		others = true
	}
	return others
}

// syncNewSeasons applies planNewSeasons to every Sonarr series.
func syncNewSeasons() {
	c := conf()
	keepers := c.CleanupNewSeasonsFor
	if len(keepers) == 0 || c.SeerrURL == "" || c.SonarrURL == "" {
		return
	}
	requests, err := seerrRequests()
	if err != nil {
		logCleanup("Cleanup: new seasons not checked — %v", err)
		return
	}
	var all []map[string]interface{}
	if err := sonarrCall("GET", "/api/v3/series", nil, &all); err != nil {
		logCleanup("Cleanup: new seasons not checked — Sonarr: %v", err)
		return
	}
	for _, series := range all {
		tmdb := int(jsonNum(series["tmdbId"]))
		if tmdb == 0 {
			continue
		}
		title, _ := series["title"].(string)
		newItems, _ := series["monitorNewItems"].(string)
		raw, _ := series["seasons"].([]interface{})
		var seasons []planSeason
		for _, s := range raw {
			m, _ := s.(map[string]interface{})
			if m == nil {
				continue
			}
			ps := planSeason{Number: int(jsonNum(m["seasonNumber"])), Monitored: m["monitored"] == true}
			if st, ok := m["statistics"].(map[string]interface{}); ok {
				ps.Files = int(jsonNum(st["episodeFileCount"]))
			}
			seasons = append(seasons, ps)
		}
		p := planNewSeasons(keepers, newItems, requests[fmt.Sprintf("tv:%d", tmdb)], seasons)
		if p.setNewItems == "" && len(p.unmonitor) == 0 {
			continue
		}
		if p.setNewItems != "" {
			series["monitorNewItems"] = p.setNewItems
		}
		off := map[int]bool{}
		for _, n := range p.unmonitor {
			off[n] = true
		}
		for _, s := range raw {
			if m, _ := s.(map[string]interface{}); m != nil && off[int(jsonNum(m["seasonNumber"]))] {
				m["monitored"] = false
			}
		}
		// The series goes back whole, so every other field stays as it is.
		if err := sonarrCall("PUT", fmt.Sprintf("/api/v3/series/%d", int(jsonNum(series["id"]))), series, nil); err != nil {
			logCleanup("Cleanup: %s — couldn't change new-season monitoring: %v", title, err)
			continue
		}
	}
}

func jsonNum(v interface{}) float64 {
	f, _ := v.(float64)
	return f
}
