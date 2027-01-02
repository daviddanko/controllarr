package main

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ── Cleanup: reading Plex, Seerr and Sonarr ───────────────────────────────────
//
// One run reads everything up front: each library's items and its whole watch
// history, every Seerr request, every Sonarr series. Any read that fails stops
// the run (nothing is added to or dropped from a collection on partial data).

type cleanupItem struct {
	Key       string // Plex ratingKey (the season's, for seasons)
	Kind      string // movie | season
	Title     string // "Dune" / "The Wire"
	Year      int
	Season    int // seasons only
	ShowKey   string
	Size      int64
	TMDB      int // the movie's, or the show's
	TVDB      int
	Facts     itemFacts
	PosterKey string
}

// withYear adds " (year)" unless the title already ends with it, as Plex
// titles of remakes often do ("Scrubs (2026)").
func withYear(title string, year int) string {
	if year <= 0 {
		return title
	}
	y := fmt.Sprintf(" (%d)", year)
	if strings.HasSuffix(title, y) {
		return title
	}
	return title + y
}

func (it *cleanupItem) Label() string {
	if it.Kind == "season" {
		if it.Season == 0 {
			return it.Title + " — Specials"
		}
		return fmt.Sprintf("%s — Season %d", it.Title, it.Season)
	}
	return withYear(it.Title, it.Year)
}

type plexGuid struct {
	ID string `json:"id"`
}

type plexLibItem struct {
	RatingKey       string     `json:"ratingKey"`
	ParentRatingKey string     `json:"parentRatingKey"`
	Type            string     `json:"type"`
	Title           string     `json:"title"`
	ParentTitle     string     `json:"parentTitle"`
	Year            int        `json:"year"`
	Index           int        `json:"index"`
	AddedAt         int64      `json:"addedAt"`
	LastViewedAt    int64      `json:"lastViewedAt"`
	ViewCount       int        `json:"viewCount"`
	Guid            []plexGuid `json:"Guid"`
	PlexGUID        string     `json:"guid"` // plex://… (kept apart so it never lands in Guid)
	Media           []struct {
		Part []struct {
			Size int64 `json:"size"`
		} `json:"Part"`
	} `json:"Media"`
}

func (p plexLibItem) size() int64 {
	var n int64
	for _, m := range p.Media {
		for _, pt := range m.Part {
			n += pt.Size
		}
	}
	return n
}

func guidID(gs []plexGuid, scheme string) int {
	for _, g := range gs {
		if v, ok := strings.CutPrefix(g.ID, scheme+"://"); ok {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return 0
}

type plexHistoryRow struct {
	RatingKey string `json:"ratingKey"`
	ParentKey string `json:"parentKey"` // /library/metadata/<season>
	AccountID int64  `json:"accountID"`
	ViewedAt  int64  `json:"viewedAt"`
}

func plexGetJSON(path string, out interface{}) error {
	resp, err := plexRequest("GET", path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Plex %s: status %d", strings.SplitN(path, "?", 2)[0], resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// plexPaged reads every page of a Plex list.
func plexPaged[T any](path string) ([]T, error) {
	var all []T
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	const size = 1000
	for start := 0; ; start += size {
		var page struct {
			MediaContainer struct {
				Size      int `json:"size"`
				TotalSize int `json:"totalSize"`
				Metadata  []T `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		if err := plexGetJSON(fmt.Sprintf("%s%sX-Plex-Container-Start=%d&X-Plex-Container-Size=%d", path, sep, start, size), &page); err != nil {
			return nil, err
		}
		all = append(all, page.MediaContainer.Metadata...)
		if len(page.MediaContainer.Metadata) < size || (page.MediaContainer.TotalSize > 0 && len(all) >= page.MediaContainer.TotalSize) {
			return all, nil
		}
	}
}

// plexUserNames maps history accountIDs to the names Maintainerr uses: the
// plex.tv username (which is what Seerr stores), else the server's local name.
// The owner is account 1 on the server.
func plexUserNames() (map[int64]string, []int64, error) {
	var accts struct {
		MediaContainer struct {
			Account []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"Account"`
		} `json:"MediaContainer"`
	}
	if err := plexGetJSON("/accounts", &accts); err != nil {
		return nil, nil, err
	}

	req, _ := http.NewRequest("GET", "https://plex.tv/api/users", nil)
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	body, err := fetchBytes(req)
	if err != nil {
		return nil, nil, fmt.Errorf("plex.tv users: %w", err)
	}
	var tv struct {
		Users []struct {
			ID       int64  `xml:"id,attr"`
			Username string `xml:"username,attr"`
		} `xml:"User"`
	}
	if err := xml.Unmarshal(body, &tv); err != nil {
		return nil, nil, fmt.Errorf("plex.tv users: %w", err)
	}

	req, _ = http.NewRequest("GET", "https://plex.tv/api/v2/user", nil)
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	req.Header.Set("Accept", "application/json")
	body, err = fetchBytes(req)
	if err != nil {
		return nil, nil, fmt.Errorf("plex.tv owner: %w", err)
	}
	var owner struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(body, &owner); err != nil || owner.Username == "" {
		return nil, nil, fmt.Errorf("plex.tv owner: %v", err)
	}

	names := map[int64]string{}
	var order []int64
	for _, a := range accts.MediaContainer.Account {
		if a.ID == 0 {
			continue
		}
		name := a.Name
		if a.Name == owner.Username {
			name = owner.Username
		} else {
			for _, u := range tv.Users {
				if u.ID == a.ID && u.Username != "" {
					name = u.Username
				}
			}
		}
		names[a.ID] = name
		order = append(order, a.ID)
	}
	return names, order, nil
}

// ── Seerr ─────────────────────────────────────────────────────────────────────

type seerrRequest struct {
	ID        int    `json:"id"`
	Type      string `json:"type"`   // movie | tv
	Status    int    `json:"status"` // 1 pending, 2 approved, 3 declined, 4 failed, 5 completed
	CreatedAt string `json:"createdAt"`
	Media     struct {
		TmdbID int `json:"tmdbId"`
	} `json:"media"`
	RequestedBy struct {
		ID               int    `json:"id"`
		PlexUsername     string `json:"plexUsername"`
		JellyfinUsername string `json:"jellyfinUsername"`
		Username         string `json:"username"`
	} `json:"requestedBy"`
	Seasons []struct {
		SeasonNumber int `json:"seasonNumber"`
	} `json:"seasons"`

	created time.Time
}

func (r seerrRequest) user() string {
	switch {
	case r.RequestedBy.PlexUsername != "":
		return r.RequestedBy.PlexUsername
	case r.RequestedBy.JellyfinUsername != "":
		return r.RequestedBy.JellyfinUsername
	}
	return r.RequestedBy.Username
}

func (r seerrRequest) hasSeason(n int) bool {
	for _, s := range r.Seasons {
		if s.SeasonNumber == n {
			return true
		}
	}
	return false
}

func seerrGet(path string, out interface{}) error {
	req, err := http.NewRequest("GET", conf().SeerrURL+"/api/v1"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Api-Key", conf().SeerrAPIKey)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Seerr %s: status %d", strings.SplitN(path, "?", 2)[0], resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// seerrRequests returns every request, keyed "movie:<tmdb>" / "tv:<tmdb>",
// oldest first.
func seerrRequests() (map[string][]seerrRequest, error) {
	var all []seerrRequest
	const take = 100
	for skip := 0; ; skip += take {
		var page struct {
			PageInfo *struct {
				Pages int `json:"pages"`
				Page  int `json:"page"`
			} `json:"pageInfo"`
			Results []seerrRequest `json:"results"`
		}
		if err := seerrGet(fmt.Sprintf("/request?take=%d&skip=%d&filter=all", take, skip), &page); err != nil {
			return nil, err
		}
		if page.PageInfo == nil {
			return nil, fmt.Errorf("Seerr /request: no pageInfo")
		}
		all = append(all, page.Results...)
		if page.PageInfo.Page >= page.PageInfo.Pages {
			break
		}
	}
	for i := range all {
		all[i].created, _ = time.Parse(time.RFC3339, all[i].CreatedAt)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].created.Equal(all[j].created) {
			return all[i].created.Before(all[j].created)
		}
		return all[i].ID < all[j].ID
	})
	idx := map[string][]seerrRequest{}
	for _, r := range all {
		if r.Media.TmdbID == 0 {
			continue
		}
		k := fmt.Sprintf("%s:%d", r.Type, r.Media.TmdbID)
		idx[k] = append(idx[k], r)
	}
	return idx, nil
}

// ── Sonarr ────────────────────────────────────────────────────────────────────

type sonarrSeries struct {
	ID      int    `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	TvdbID  int    `json:"tvdbId"`
	TmdbID  int    `json:"tmdbId"`
	Seasons []struct {
		SeasonNumber int  `json:"seasonNumber"`
		Monitored    bool `json:"monitored"`
		Statistics   *struct {
			NextAiring     string `json:"nextAiring"`
			EpisodeFileCnt int    `json:"episodeFileCount"`
		} `json:"statistics"`
	} `json:"seasons"`
}

func sonarrAllSeries() ([]sonarrSeries, error) {
	resp, err := arrRequest(conf().SonarrURL, conf().SonarrAPIKey, "/api/v3/series")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Sonarr /series: status %d", resp.StatusCode)
	}
	var out []sonarrSeries
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// ── Snapshot ──────────────────────────────────────────────────────────────────

type cleanupSnapshot struct {
	Taken   time.Time
	Movies  []*cleanupItem // every movie library
	Seasons []*cleanupItem // every show library
}

type plexSection struct{ Key, Type, Title string }

func plexSections() ([]plexSection, error) {
	var secs struct {
		MediaContainer struct {
			Directory []struct {
				Key   string `json:"key"`
				Type  string `json:"type"`
				Title string `json:"title"`
			} `json:"Directory"`
		} `json:"MediaContainer"`
	}
	if err := plexGetJSON("/library/sections", &secs); err != nil {
		return nil, err
	}
	var out []plexSection
	for _, d := range secs.MediaContainer.Directory {
		out = append(out, plexSection{d.Key, d.Type, d.Title})
	}
	return out, nil
}

func takeCleanupSnapshot(now time.Time) (*cleanupSnapshot, error) {
	if conf().PlexURL == "" || conf().PlexToken == "" {
		return nil, fmt.Errorf("plex.url or PLEX_TOKEN not set")
	}
	if conf().SonarrURL == "" {
		return nil, fmt.Errorf("sonarr.url not set")
	}
	names, _, err := plexUserNames()
	if err != nil {
		return nil, err
	}
	sections, err := plexSections()
	if err != nil {
		return nil, err
	}
	requests, err := seerrRequests()
	if err != nil {
		return nil, err
	}
	series, err := sonarrAllSeries()
	if err != nil {
		return nil, err
	}
	snap := &cleanupSnapshot{Taken: now}
	for _, sec := range sections {
		switch sec.Type {
		case "movie":
			items, err := snapshotMovies(sec.Key, names, requests, true)
			if err != nil {
				return nil, err
			}
			snap.Movies = append(snap.Movies, items...)
		case "show":
			items, err := snapshotSeasons(sec.Key, names, requests, series, true)
			if err != nil {
				return nil, err
			}
			snap.Seasons = append(snap.Seasons, items...)
		}
	}
	return snap, nil
}

func libraryHistory(secKey string) ([]plexHistoryRow, error) {
	return plexPaged[plexHistoryRow]("/status/sessions/history/all?sort=viewedAt:desc&librarySectionID=" + secKey)
}

// viewerNames turns a set of account ids into names, in a stable order.
func viewerNames(ids map[int64]bool, names map[int64]string) []string {
	set := map[string]bool{}
	for id := range ids {
		if n, ok := names[id]; ok {
			set[n] = true
		}
	}
	return sortedNames(set)
}

func unixTime(s int64) time.Time {
	if s <= 0 {
		return time.Time{}
	}
	return time.Unix(s, 0)
}

func snapshotMovies(secKey string, names map[int64]string, requests map[string][]seerrRequest, seerr bool) ([]*cleanupItem, error) {
	movies, err := plexPaged[plexLibItem]("/library/sections/" + secKey + "/all?type=1&includeGuids=1")
	if err != nil {
		return nil, err
	}
	hist, err := libraryHistory(secKey)
	if err != nil {
		return nil, err
	}
	byKey := map[string][]plexHistoryRow{}
	for _, h := range hist {
		if h.RatingKey != "" {
			byKey[h.RatingKey] = append(byKey[h.RatingKey], h)
		}
	}
	var out []*cleanupItem
	for _, m := range movies {
		it := &cleanupItem{Key: m.RatingKey, Kind: "movie", Title: m.Title, Year: m.Year, Size: m.size(),
			TMDB: guidID(m.Guid, "tmdb"), TVDB: guidID(m.Guid, "tvdb"), PosterKey: m.RatingKey}
		f := &it.Facts
		f.AddDate = unixTime(m.AddedAt)
		rows := byKey[m.RatingKey]
		viewers := map[int64]bool{}
		last := m.LastViewedAt
		for _, h := range rows {
			viewers[h.AccountID] = true
			last = max(last, h.ViewedAt)
		}
		f.SeenBy = viewerNames(viewers, names)
		f.LastViewedAt = unixTime(last)
		f.ViewCount = max(len(rows), m.ViewCount)
		fillSeerr(f, requests, "movie", it.TMDB, -1, seerr)
		out = append(out, it)
	}
	return out, nil
}

// fillSeerr sets the request facts. season < 0 means "any" (movies). Only the
// newest request counts (Maintainerr takes them all, and the oldest one's
// date): Seerr keeps requests after a delete, and whoever asked for an earlier
// copy won't watch it again. A declined request only counts if there's no other.
func fillSeerr(f *itemFacts, requests map[string][]seerrRequest, typ string, tmdb, season int, seerr bool) {
	if !seerr || tmdb == 0 {
		f.SeerrUnknown = true
		return
	}
	var newest *seerrRequest
	reqs := requests[fmt.Sprintf("%s:%d", typ, tmdb)] // oldest first
	for i := range reqs {
		r := &reqs[i]
		if season >= 0 && !r.hasSeason(season) {
			continue
		}
		if newest == nil || r.Status != seerrDeclined || newest.Status == seerrDeclined {
			newest = r
		}
	}
	if newest == nil {
		return
	}
	f.RequestDate = newest.created
	if u := newest.user(); u != "" {
		f.Requesters = []string{u}
	}
}

// fillFollowed gives a season nobody requested to the listed user (see
// cleanup.new_seasons_for) who requested an earlier one. Seerr refuses to
// request a season it has already seen Sonarr monitoring, so not every new
// season of theirs gets a request of its own. A show nobody ever requested
// goes to the first one listed (see listedShow).
func fillFollowed(f *itemFacts, reqs []seerrRequest, season int, keepers []string) {
	if f.SeerrUnknown || len(f.Requesters) > 0 || season <= 0 {
		return
	}
	if len(reqs) == 0 {
		if len(keepers) > 0 {
			// no request, so any watch comes after it
			f.Requesters, f.RequestDate, f.Followed = []string{keepers[0]}, time.Unix(0, 0), true
		}
		return
	}
	for _, r := range reqs { // oldest first: the newest one stays
		if !listedShow(keepers, []seerrRequest{r}) {
			continue
		}
		for _, s := range r.Seasons {
			if s.SeasonNumber > 0 && s.SeasonNumber < season {
				f.Requesters, f.RequestDate, f.Followed = []string{r.user()}, r.created, true
				break
			}
		}
	}
}

// reAddedGrace is how long before a season was added its watches still count.
const reAddedGrace = 15 * 24 * time.Hour

// watchesCountFrom is when watches of a season start to count as watching this
// copy of it. Older ones are from before it was deleted and downloaded again to
// be rewatched. Plex also gives a season a new date when its files are swapped
// halfway through, so a requested one gets some days back, but never to before
// the request.
func watchesCountFrom(addedAt int64, f *itemFacts) int64 {
	if len(f.Requesters) == 0 || f.Followed {
		return addedAt
	}
	return min(addedAt, max(addedAt-int64(reAddedGrace/time.Second), f.RequestDate.Unix()))
}

func snapshotSeasons(secKey string, names map[int64]string, requests map[string][]seerrRequest, series []sonarrSeries, seerr bool) ([]*cleanupItem, error) {
	shows, err := plexPaged[plexLibItem]("/library/sections/" + secKey + "/all?type=2&includeGuids=1")
	if err != nil {
		return nil, err
	}
	seasons, err := plexPaged[plexLibItem]("/library/sections/" + secKey + "/all?type=3")
	if err != nil {
		return nil, err
	}
	episodes, err := plexPaged[plexLibItem]("/library/sections/" + secKey + "/all?type=4")
	if err != nil {
		return nil, err
	}
	hist, err := libraryHistory(secKey)
	if err != nil {
		return nil, err
	}

	showByKey := map[string]plexLibItem{}
	for _, s := range shows {
		showByKey[s.RatingKey] = s
	}
	epsBySeason := map[string][]plexLibItem{}
	for _, e := range episodes {
		epsBySeason[e.ParentRatingKey] = append(epsBySeason[e.ParentRatingKey], e)
	}
	histByEp := map[string][]plexHistoryRow{}
	histBySeason := map[string][]plexHistoryRow{}
	for _, h := range hist {
		if h.RatingKey != "" {
			histByEp[h.RatingKey] = append(histByEp[h.RatingKey], h)
		}
		if k, ok := strings.CutPrefix(h.ParentKey, "/library/metadata/"); ok {
			histBySeason[k] = append(histBySeason[k], h)
		}
	}
	sonarrByTvdb := map[int]*sonarrSeries{}
	sonarrByTmdb := map[int]*sonarrSeries{}
	for i := range series {
		if series[i].TvdbID != 0 {
			sonarrByTvdb[series[i].TvdbID] = &series[i]
		}
		if series[i].TmdbID != 0 {
			sonarrByTmdb[series[i].TmdbID] = &series[i]
		}
	}
	allIDs := map[int64]bool{}
	for id := range names {
		allIDs[id] = true
	}

	var out []*cleanupItem
	for _, s := range seasons {
		show := showByKey[s.ParentRatingKey]
		it := &cleanupItem{Key: s.RatingKey, Kind: "season", Title: show.Title, Year: show.Year, Season: s.Index,
			ShowKey: s.ParentRatingKey, TMDB: guidID(show.Guid, "tmdb"), TVDB: guidID(show.Guid, "tvdb"), PosterKey: s.RatingKey}
		if it.Title == "" {
			it.Title = s.ParentTitle
		}
		f := &it.Facts
		f.AddDate = unixTime(s.AddedAt)

		// The season's own history (Plex rolls episode views up to it).
		viewers := map[int64]bool{}
		last := s.LastViewedAt
		for _, h := range histBySeason[s.RatingKey] {
			viewers[h.AccountID] = true
			last = max(last, h.ViewedAt)
		}
		f.SeenBy = viewerNames(viewers, names)
		f.LastViewedAt = unixTime(last)
		f.ViewCount = max(len(histBySeason[s.RatingKey]), s.ViewCount)

		fillSeerr(f, requests, "tv", it.TMDB, s.Index, seerr)
		fillFollowed(f, requests[fmt.Sprintf("tv:%d", it.TMDB)], s.Index, conf().CleanupNewSeasonsFor)

		eps := epsBySeason[s.RatingKey]
		sort.Slice(eps, func(i, j int) bool { return eps[i].Index < eps[j].Index })
		f.Episodes = len(eps)
		if len(eps) > 0 {
			f.LastEpisodeAddedAt = unixTime(eps[len(eps)-1].AddedAt)
		}
		from := watchesCountFrom(s.AddedAt, f)
		every, everySince := map[int64]bool{}, map[int64]bool{}
		for id := range allIDs {
			every[id], everySince[id] = true, true
		}
		for _, e := range eps {
			it.Size += e.size()
			rows := histByEp[e.RatingKey]
			if len(rows) > 0 {
				f.ViewedEpisodes++
			}
			seen, seenSince := map[int64]bool{}, map[int64]bool{}
			for _, h := range rows {
				seen[h.AccountID] = true
				if h.ViewedAt > from {
					seenSince[h.AccountID] = true
				}
			}
			for id := range every {
				if !seen[id] {
					delete(every, id)
				}
			}
			for id := range everySince {
				if !seenSince[id] {
					delete(everySince, id)
				}
			}
		}
		if len(eps) > 0 {
			f.AllEpisodesSeenBy = viewerNames(every, names)
			f.AllEpisodesSeenBySinceAdded = viewerNames(everySince, names)
		}

		ser := sonarrByTvdb[it.TVDB]
		if ser == nil && it.TMDB != 0 {
			ser = sonarrByTmdb[it.TMDB]
		}
		if ser != nil {
			f.SonarrSeries = true
			f.SonarrStatus = ser.Status
			for _, ss := range ser.Seasons {
				if ss.SeasonNumber == s.Index {
					f.SonarrSeasonListed = true
					f.Unaired = ss.Statistics != nil && ss.Statistics.NextAiring != ""
				}
			}
		}
		out = append(out, it)
	}
	return out, nil
}

// splitYear splits the trailing " (year)" that withYear adds off a title.
func splitYear(s string) (name, year string) {
	if n := len(s); n > 7 && s[n-1] == ')' && s[n-7:n-5] == " (" {
		if _, err := strconv.Atoi(s[n-5 : n-1]); err == nil {
			return s[:n-7], s[n-5 : n-1]
		}
	}
	return s, ""
}

// titleHTML renders a title for the one-line picker lists: the name in its own
// span (so only it truncates) and the year as a muted suffix.
func titleHTML(s string) template.HTML {
	n, y := splitYear(s)
	if y == "" {
		return template.HTML(`<span class="tn">` + template.HTMLEscapeString(n) + `</span>`)
	}
	return template.HTML(`<span class="tn">` + template.HTMLEscapeString(n) + ` </span><span class="yr">` + y + `</span>`)
}
