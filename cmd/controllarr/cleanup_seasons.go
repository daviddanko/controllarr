package main

import (
	"fmt"
	"sort"
	"strings"
)

// New seasons of a show that only other people requested in Seerr aren't
// downloaded by themselves: they ask for each one (they may not keep
// watching). Shows requested by someone in cleanup.new_seasons_for keep
// Sonarr's monitorNewItems=all, and a season Sonarr adds is requested in Seerr
// in their name, so the "all watched by the requester" rule goes by their
// views (with no request, a watched season waits for season_age_days). A show with no request is left
// as Sonarr has it. Once someone on the list requests a season of another person's
// show, it counts as theirs. With the list empty nothing is changed.

const seerrDeclined = 3

// newSeasonsPlan says what to change on one Sonarr series.
type newSeasonsPlan struct {
	others      []string // requesters, when none of them is on the list
	setNewItems string   // "" leaves monitorNewItems alone
	unmonitor   []int    // seasons Sonarr added by itself
	request     []int    // the same, on a listed user's show: to request in Seerr
	requestAs   int      // their Seerr user id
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
	declined := map[int]bool{}
	mine, mineID := false, 0
	for _, r := range reqs {
		if r.Status == seerrDeclined {
			for _, s := range r.Seasons {
				declined[s.SeasonNumber] = true
			}
			continue
		}
		u := r.user()
		for _, k := range keepers {
			if strings.EqualFold(u, k) {
				mine, mineID = true, r.RequestedBy.ID // the newest one's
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
		// Once files are there Seerr counts the season as available and takes
		// no request. One declined in Seerr isn't requested again.
		for _, s := range seasons {
			if s.Monitored && s.Number > 0 && s.Number > maxReq && !declined[s.Number] && s.Files == 0 && mineID != 0 {
				p.request, p.requestAs = append(p.request, s.Number), mineID
			}
		}
		sort.Ints(p.request)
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

// listedShow says whether someone on the list requested the show (a declined
// request doesn't count). Only such a show stays in Sonarr while it's running
// and empty; anyone else's comes back when its next season is requested.
// A show nobody ever requested was added in Sonarr by hand: it's theirs too.
func listedShow(keepers []string, reqs []seerrRequest) bool {
	if len(reqs) == 0 {
		return len(keepers) > 0
	}
	for _, r := range reqs {
		if r.Status == seerrDeclined {
			continue
		}
		for _, k := range keepers {
			if strings.EqualFold(r.user(), k) {
				return true
			}
		}
	}
	return false
}

// requestSeason requests one season in Seerr as that user. False without an
// error: Seerr won't take it, as it already saw Sonarr monitoring the season
// or knows no episodes of it yet. Cleanup counts it as theirs all the same
// (fillFollowed), and the next daily check tries again.
func requestSeason(tmdb, season, user int) (bool, error) {
	var out struct {
		ID int `json:"id"`
	}
	err := arrCall("POST", conf().SeerrURL+"/api/v1", conf().SeerrAPIKey, "/request",
		map[string]interface{}{"mediaType": "tv", "mediaId": tmdb, "seasons": []int{season}, "userId": user}, &out)
	return out.ID != 0, err
}

func requestSeasons(title string, tmdb int, p newSeasonsPlan) {
	for _, n := range p.request {
		if ok, err := requestSeason(tmdb, n, p.requestAs); err != nil {
			logError("Cleanup: ERROR requesting %s season %d in Seerr — %v (tried again at the next check)", title, n, err)
		} else if ok {
			logCleanup("Cleanup: requested %s season %d in Seerr (Automatic new seasons)", title, n)
		} else {
			logCleanupDebug("Cleanup: %s season %d can't be requested in Seerr yet", title, n)
		}
	}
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
	var later []func()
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
		if series["monitored"] == true { // off in Sonarr: they're done with it
			// at the end, after the change below: Seerr edits the same series
			later = append(later, func() { requestSeasons(title, tmdb, p) })
		}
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
	for _, request := range later {
		request()
	}
}

func jsonNum(v interface{}) float64 {
	f, _ := v.(float64)
	return f
}
