package main

import (
	"fmt"
	"sort"
	"strings"
)

// New seasons of a show that only other people requested in Seerr aren't
// downloaded by themselves: they ask for each one (they may not keep
// watching). Shows requested by someone in cleanup.new_seasons_for (by
// default the owner) keep Sonarr's monitorNewItems=all. A show
// with no request is left as Sonarr has it (set it to none there for one
// that isn't the owner's). Once the owner requests a season of someone
// else's show, it counts as theirs.
// Needs Seerr and someone in cleanup.new_seasons_for (or the owner).

const seerrDeclined = 3

// newSeasonsPlan says what to change on one Sonarr series.
type newSeasonsPlan struct {
	others      []string // requesters, when none of them is the owner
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

// newSeasonsFor is cleanup.new_seasons_for, or else the owner.
func newSeasonsFor(c *Config) []string {
	if len(c.CleanupNewSeasonsFor) > 0 {
		return c.CleanupNewSeasonsFor
	}
	if c.CleanupRules.Owner != "" {
		return []string{c.CleanupRules.Owner}
	}
	return nil
}

// syncNewSeasons applies planNewSeasons to every Sonarr series.
func syncNewSeasons() {
	c := conf()
	keepers := newSeasonsFor(c)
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
		var did []string
		switch p.setNewItems {
		case "none":
			did = append(did, "requested only by "+strings.Join(p.others, ", ")+", new seasons now wait for a request")
		case "all":
			did = append(did, "requested by "+strings.Join(keepers, " or ")+", new seasons download by themselves again")
		}
		if len(p.unmonitor) > 0 {
			var ns []string
			for _, n := range p.unmonitor {
				ns = append(ns, fmt.Sprintf("S%02d", n))
			}
			did = append(did, "unrequested "+strings.Join(ns, ", ")+" unmonitored")
		}
		logCleanup("Cleanup: %s — %s", title, strings.Join(did, "; "))
	}
}

func jsonNum(v interface{}) float64 {
	f, _ := v.(float64)
	return f
}
