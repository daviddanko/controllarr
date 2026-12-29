package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── Cleanup: deleting what's due ──────────────────────────────────────────────
//
// Off unless cleanup.delete (or the switch on /settings) is on. Each item is
// handled the way Maintainerr handles the same collections:
//
//   - a movie is deleted from Radarr with its files (no import exclusion);
//   - a season is unmonitored in Sonarr and its episode files deleted; a show
//     goes too once it has no files left and Seerr holds no other open
//     request for it. Only a running one requested by someone in
//     cleanup.new_seasons_for, or by nobody, stays for its next season (see
//     listedShow);
//   - then a movie, or a show that's gone whole, is marked Deleted in Seerr:
//     its trash bin badge. Its requests stay, as they did with Maintainerr,
//     and don't stop it being requested again. A single season gets the
//     badge from Seerr's own availability sync;
//   - and Plex is asked to rescan the folder, so it drops the item now rather
//     than at its next scan.
//
// The arr step decides: if it fails, nothing else happens and the item stays
// queued for the next run. Seerr and Plex are best effort.

// cleanupMaxDeletesPerRun caps one run, oldest due first; the rest wait for
// the next run. A bad date or rule then costs a few items, not the library.
const cleanupMaxDeletesPerRun = 10

// A deleted item stays out of the collections while Plex still lists it.
const cleanupHandledKeep = 30 * 24 * time.Hour

type cleanupHandled struct {
	Title string    `json:"title"`
	At    time.Time `json:"at"`
	Size  int64     `json:"size,omitempty"`
}

type cleanupDue struct {
	col *cleanupCollection
	it  *cleanupItem
	at  time.Time // when it became due
}

// cleanupDueItems lists what is due and safe to delete now, oldest first. An
// item the rules no longer back this run (it doesn't match, or a value
// couldn't be read) waits, unless it was added by hand. The caller holds
// cleanupMu.
func cleanupDueItems(run *cleanupRun, now time.Time) []cleanupDue {
	var out []cleanupDue
	for _, col := range cleanupCols {
		for key, e := range cleanupState.Collections[col.ID] {
			at := dueAt(e, col)
			if now.Before(at) {
				continue
			}
			it := run.Snap.find(key)
			if it == nil {
				continue
			}
			if ev, ok := run.Evals[col.ID][key]; !e.Manual && (!ok || !ev.Match || ev.Transient) {
				continue
			}
			out = append(out, cleanupDue{col: col, it: it, at: at})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

func (s *cleanupSnapshot) find(key string) *cleanupItem {
	for _, items := range [][]*cleanupItem{s.Movies, s.Seasons} {
		for _, it := range items {
			if it.Key == key {
				return it
			}
		}
	}
	return nil
}

// cleanupDeleteDue deletes what is due, at most cleanupMaxDeletesPerRun, and
// sends one ntfy message for the lot (if that's on). Called without cleanupMu held.
func cleanupDeleteDue(due []cleanupDue) {
	if len(due) > cleanupMaxDeletesPerRun {
		logCleanup("Cleanup: %d are due — deleting the %d oldest now, the rest on the next run", len(due), cleanupMaxDeletesPerRun)
		due = due[:cleanupMaxDeletesPerRun]
	}
	var names []string
	var freed int64
	for _, d := range due {
		if err := cleanupDeleteOne(d.col, d.it, "due since "+d.at.Local().Format("2 Jan")); err != nil {
			logError("Cleanup: ERROR deleting %s from %s — %v (stays queued, tried again next run)", d.it.Label(), d.col.Name, err)
			continue
		}
		names = append(names, d.it.Label())
		freed += d.it.Size
	}
	if len(names) > 0 && conf().NtfyURL != "" && conf().NotifyDeleted {
		msg := fmt.Sprintf("Deleted %s, %s: %s", plural(len(names), "item"), humanSize(freed), strings.Join(names, ", "))
		notifyCleanup(msg)
	}
}

// cleanupDeleteOne deletes one item and, when that worked, takes it out of
// every collection and remembers it as handled.
//
// The log gets one line for it (why says why it went); each step is a debug
// line, and a step that fails goes through logError, so it reaches ntfy too.
// The caller logs (and alerts) a returned error.
func cleanupDeleteOne(col *cleanupCollection, it *cleanupItem, why string) error {
	name := it.Label()
	logCleanupDebug("Cleanup: deleting %s from %s (%s)", name, col.Name, humanSize(it.Size))
	sec, folder := plexScanTarget(it)
	var err error
	gone := sonarrAfter{showGone: true}
	if it.Kind == "movie" {
		err = deleteMovie(it)
	} else {
		gone, err = deleteSeason(col, it)
	}
	if err != nil {
		return err
	}
	if conf().SeerrURL != "" {
		if what, err := seerrMarkGone(it, gone); err != nil {
			logError("Cleanup: ERROR marking %s deleted in Seerr — %v (Seerr's availability sync marks it later)", name, err)
		} else {
			logCleanupDebug("Cleanup: %s — Seerr: %s", name, what)
		}
	}
	switch {
	case folder == "":
		logError("Cleanup: ERROR finding %s's folder in Plex — it drops the item at its next library scan", name)
	default:
		if err := plexScanFolder(sec, folder); err != nil {
			logError("Cleanup: ERROR asking Plex to rescan %s — %v (it drops the item at its next library scan)", folder, err)
		} else {
			logCleanupDebug("Cleanup: %s — Plex rescanning %s", name, folder)
		}
	}

	cleanupMu.Lock()
	for _, entries := range cleanupState.Collections {
		delete(entries, it.Key)
	}
	now := time.Now()
	cleanupState.Handled[it.Key] = &cleanupHandled{Title: it.Label(), At: now, Size: it.Size}
	keepDeletion(it, now)
	cleanupSaveState()
	cleanupMu.Unlock()
	showToo := ""
	if it.Kind != "movie" && gone.showGone {
		state := "show still running"
		if it.Facts.SonarrStatus == "ended" {
			state = "show ended"
		}
		showToo = " — " + state + ", last season on disk, Sonarr entry deleted"
	}
	logCleanup("Cleanup: deleted %s from %s — %s freed (%s)%s", name, col.Name, humanSize(it.Size), why, showToo)
	plexCleanBundlesSoon()
	return nil
}

// cleanupDeleteShow takes a whole show away at once (Delete show on the page), for
// a show nobody wants any more: the series is deleted from Sonarr with every
// file (so no new season comes either), marked Deleted in Seerr with its
// requests kept, and Plex rescans its folder. Not tied to Delete when due:
// it's asked for by hand, after a confirm. Returns a line for the page.
func cleanupDeleteShow(showKey string) string {
	cleanupRunMu.Lock()
	defer cleanupRunMu.Unlock()
	cleanupMu.Lock()
	var seasons []*cleanupItem
	if cleanupLast != nil && cleanupLast.Snap != nil {
		for _, it := range cleanupLast.Snap.Seasons {
			if it.ShowKey == showKey && cleanupState.Handled[it.Key] == nil {
				seasons = append(seasons, it)
			}
		}
	}
	cleanupMu.Unlock()
	if len(seasons) == 0 {
		return "That show is gone already, or not in Plex as of the last run."
	}
	it := seasons[0]
	name := withYear(it.Title, it.Year)
	var size int64
	for _, s := range seasons {
		size += s.Size
	}
	logCleanupDebug("Cleanup: deleting the whole show %s — asked on the page", name)
	sec, folder := plexScanTarget(it)
	id, err := sonarrFindSeries(it)
	if err == nil {
		err = sonarrCall("DELETE", fmt.Sprintf("/api/v3/series/%d?deleteFiles=true&addImportListExclusion=false", id), nil, nil)
	}
	if err != nil {
		logError("Cleanup: ERROR deleting the whole show %s — %v", name, err)
		return fmt.Sprintf("Couldn't delete %s: %v", name, err)
	}
	logCleanupDebug("Cleanup: %s — deleted from Sonarr with its files", name)
	if conf().SeerrURL != "" {
		if what, err := seerrMarkGone(it, sonarrAfter{showGone: true}); err != nil {
			logError("Cleanup: ERROR marking %s deleted in Seerr — %v (Seerr's availability sync marks it later)", name, err)
		} else {
			logCleanupDebug("Cleanup: %s — Seerr: %s", name, what)
		}
	}
	if folder == "" {
		logError("Cleanup: ERROR finding %s's folder in Plex — it drops the show at its next library scan", name)
	} else if err := plexScanFolder(sec, folder); err != nil {
		logError("Cleanup: ERROR asking Plex to rescan %s — %v (it drops the show at its next library scan)", folder, err)
	} else {
		logCleanupDebug("Cleanup: %s — Plex rescanning %s", name, folder)
	}

	cleanupMu.Lock()
	now := time.Now()
	for _, s := range seasons {
		for _, entries := range cleanupState.Collections {
			delete(entries, s.Key)
		}
		cleanupState.Handled[s.Key] = &cleanupHandled{Title: s.Label(), At: now, Size: s.Size}
		keepDeletion(s, now)
	}
	cleanupSaveState()
	cleanupMu.Unlock()
	logCleanup("Cleanup: deleted the whole show %s — %s, %s freed (Delete show on the page)", name, plural(len(seasons), "season"), humanSize(size))
	if conf().NtfyURL != "" && conf().NotifyDeleted {
		msg := fmt.Sprintf("Deleted the whole show %s: %s, %s", name, plural(len(seasons), "season"), humanSize(size))
		notifyCleanup(msg)
	}
	plexCleanBundlesSoon()
	return fmt.Sprintf("Deleted %s, the whole show (%s).", name, humanSize(size))
}

// Plex keeps a deleted item's metadata folder (with every days-left poster
// uploaded to it) until its weekly "Clean old bundles" task. Asking for that
// a while after the last delete, once the rescans have dropped the items,
// takes the leftovers away the same day.
const plexCleanBundlesDelay = 10 * time.Minute

var (
	plexCleanMu    sync.Mutex
	plexCleanTimer *time.Timer
)

func plexCleanBundlesSoon() {
	plexCleanMu.Lock()
	defer plexCleanMu.Unlock()
	logCleanupDebug("Cleanup: Plex cleans bundles at %s, %s after the last delete",
		time.Now().Add(plexCleanBundlesDelay).Format("15:04"), formatDuration(plexCleanBundlesDelay))
	if plexCleanTimer != nil {
		plexCleanTimer.Reset(plexCleanBundlesDelay)
		return
	}
	plexCleanTimer = time.AfterFunc(plexCleanBundlesDelay, func() {
		plexCleanMu.Lock()
		plexCleanTimer = nil
		plexCleanMu.Unlock()
		if err := plexCleanBundles(); err != nil {
			logError("Cleanup: ERROR asking Plex to clean bundles — %v (its weekly task does it)", err)
			return
		}
		logCleanupDebug("Cleanup: Plex cleaning bundles, so deleted items leave no posters behind")
	})
}

func plexCleanBundles() error {
	resp, err := plexRequest("PUT", "/library/clean/bundles?async=1")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// ── Radarr / Sonarr ───────────────────────────────────────────────────────────

// arrCall sends one request to an arr and decodes a JSON answer into out (if
// given). Any status outside 2xx is an error.
func arrCall(method, baseURL, apiKey, p string, body, out interface{}) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, baseURL+p, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-Api-Key", apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s %s: status %d %s", method, strings.SplitN(p, "?", 2)[0], resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func radarrCall(method, p string, body, out interface{}) error {
	return arrCall(method, conf().RadarrURL, conf().RadarrAPIKey, p, body, out)
}

func sonarrCall(method, p string, body, out interface{}) error {
	return arrCall(method, conf().SonarrURL, conf().SonarrAPIKey, p, body, out)
}

func deleteMovie(it *cleanupItem) error {
	if conf().RadarrURL == "" {
		return fmt.Errorf("radarr.url isn't set")
	}
	if it.TMDB == 0 {
		return fmt.Errorf("no TMDB id in Plex, so it can't be found in Radarr")
	}
	var movies []struct {
		ID    int    `json:"id"`
		Title string `json:"title"`
	}
	if err := radarrCall("GET", fmt.Sprintf("/api/v3/movie?tmdbId=%d", it.TMDB), nil, &movies); err != nil {
		return fmt.Errorf("Radarr: %w", err)
	}
	if len(movies) == 0 {
		return fmt.Errorf("not in Radarr (TMDB %d)", it.TMDB)
	}
	if err := radarrCall("DELETE", fmt.Sprintf("/api/v3/movie/%d?deleteFiles=true&addImportExclusion=false", movies[0].ID), nil, nil); err != nil {
		return fmt.Errorf("Radarr: %w", err)
	}
	logCleanupDebug("Cleanup: %s — deleted from Radarr with its files", it.Label())
	return nil
}

// sonarrFindSeries finds the show by TVDB id, else by TMDB id.
func sonarrFindSeries(it *cleanupItem) (int, error) {
	if it.TVDB != 0 {
		var found []struct {
			ID int `json:"id"`
		}
		if err := sonarrCall("GET", fmt.Sprintf("/api/v3/series?tvdbId=%d", it.TVDB), nil, &found); err != nil {
			return 0, fmt.Errorf("Sonarr: %w", err)
		}
		if len(found) > 0 {
			return found[0].ID, nil
		}
	}
	if it.TMDB != 0 {
		all, err := sonarrAllSeries()
		if err != nil {
			return 0, fmt.Errorf("Sonarr: %w", err)
		}
		for _, s := range all {
			if s.TmdbID == it.TMDB {
				return s.ID, nil
			}
		}
	}
	return 0, fmt.Errorf("not in Sonarr (TVDB %d, TMDB %d)", it.TVDB, it.TMDB)
}

// sonarrAfter says whether the show went too when a season was deleted.
type sonarrAfter struct {
	showGone bool
}

// deleteSeason unmonitors the season and deletes its episode files; when the
// show may go too (see deleteShowIfEmpty) it does once nothing is left.
func deleteSeason(col *cleanupCollection, it *cleanupItem) (sonarrAfter, error) {
	var after sonarrAfter
	id, err := sonarrFindSeries(it)
	if err != nil {
		return after, err
	}
	// The series is sent back whole, so every field Sonarr has stays as it is.
	var series map[string]interface{}
	if err := sonarrCall("GET", fmt.Sprintf("/api/v3/series/%d", id), nil, &series); err != nil {
		return after, fmt.Errorf("Sonarr: %w", err)
	}
	seasons, _ := series["seasons"].([]interface{})
	found := false
	for _, s := range seasons {
		if m, ok := s.(map[string]interface{}); ok {
			if n, ok := m["seasonNumber"].(float64); ok && int(n) == it.Season {
				m["monitored"] = false
				found = true
			}
		}
	}
	if !found {
		return after, fmt.Errorf("Sonarr has no season %d of this show", it.Season)
	}
	if err := sonarrCall("PUT", fmt.Sprintf("/api/v3/series/%d", id), series, nil); err != nil {
		return after, fmt.Errorf("Sonarr unmonitor: %w", err)
	}
	logCleanupDebug("Cleanup: %s — unmonitored in Sonarr", it.Label())

	var files []struct {
		ID           int `json:"id"`
		SeasonNumber int `json:"seasonNumber"`
	}
	if err := sonarrCall("GET", fmt.Sprintf("/api/v3/episodefile?seriesId=%d", id), nil, &files); err != nil {
		return after, fmt.Errorf("Sonarr: %w", err)
	}
	deleted := 0
	for _, f := range files {
		if f.SeasonNumber != it.Season {
			continue
		}
		if err := sonarrCall("DELETE", fmt.Sprintf("/api/v3/episodefile/%d", f.ID), nil, nil); err != nil {
			return after, fmt.Errorf("Sonarr delete file (after %s): %w", plural(deleted, "file"), err)
		}
		deleted++
	}
	logCleanupDebug("Cleanup: %s — %s deleted in Sonarr", it.Label(), plural(deleted, "episode file"))

	if col.Action == "delete-show-if-empty" {
		after.showGone = deleteShowIfEmpty(id, it)
	}
	return after, nil
}

// deleteShowIfEmpty deletes the show once it holds no episode files, unless
// Seerr still has an open request for another of its seasons (or can't say).
// A running show that someone on the list requested, or nobody did, stays (see listedShow). Without
// Seerr or a TMDB id, only an ended show goes.
func deleteShowIfEmpty(id int, it *cleanupItem) bool {
	var s struct {
		Title      string `json:"title"`
		Status     string `json:"status"`
		Statistics *struct {
			EpisodeFileCount int `json:"episodeFileCount"`
		} `json:"statistics"`
	}
	if err := sonarrCall("GET", fmt.Sprintf("/api/v3/series/%d", id), nil, &s); err != nil {
		logError("Cleanup: ERROR checking whether %s is empty now — %v (the show stays in Sonarr)", it.Title, err)
		return false
	}
	if s.Statistics == nil || s.Statistics.EpisodeFileCount > 0 {
		if s.Statistics != nil {
			logCleanupDebug("Cleanup: %s still has %s — the show stays in Sonarr", it.Title, plural(s.Statistics.EpisodeFileCount, "episode file"))
		}
		return false
	}
	if conf().SeerrURL != "" && it.TMDB != 0 {
		open, err := seerrOtherSeasonsOpen(it.TMDB, it.Season)
		if err != nil {
			logError("Cleanup: ERROR asking Seerr whether more of %s is requested — %v (the empty show stays in Sonarr)", it.Title, err)
			return false
		}
		if open {
			logCleanupDebug("Cleanup: %s is empty but another season is still requested in Seerr — the show stays in Sonarr", it.Title)
			return false
		}
	} else if s.Status != "ended" {
		logCleanupDebug("Cleanup: %s is empty but still running — the show stays in Sonarr", it.Title)
		return false
	}
	if keepers := conf().CleanupNewSeasonsFor; s.Status != "ended" && len(keepers) > 0 {
		requests, err := seerrRequests()
		if err != nil {
			logError("Cleanup: ERROR asking Seerr who requested %s — %v (the empty show stays in Sonarr)", it.Title, err)
			return false
		}
		if listedShow(keepers, requests[fmt.Sprintf("tv:%d", it.TMDB)]) {
			logCleanupDebug("Cleanup: %s is empty but still running — the show stays in Sonarr for its next season", it.Title)
			return false
		}
	}
	if err := sonarrCall("DELETE", fmt.Sprintf("/api/v3/series/%d?deleteFiles=true&addImportListExclusion=false", id), nil, nil); err != nil {
		logError("Cleanup: ERROR deleting the empty show %s from Sonarr — %v", it.Title, err)
		return false
	}
	logCleanupDebug("Cleanup: %s — that was its last season with files, so the show is deleted from Sonarr too", it.Title)
	return true
}

// ── Seerr ─────────────────────────────────────────────────────────────────────

const (
	seerrRequestDeclined  = 3
	seerrRequestCompleted = 5
)

type seerrMediaInfo struct {
	ID      int `json:"id"`
	Seasons []struct {
		SeasonNumber int `json:"seasonNumber"`
		Status       int `json:"status"`
		Status4k     int `json:"status4k"`
	} `json:"seasons"`
	Requests []struct {
		ID      int  `json:"id"`
		Status  int  `json:"status"`
		Is4k    bool `json:"is4k"`
		Seasons []struct {
			SeasonNumber int `json:"seasonNumber"`
			Status       int `json:"status"`
		} `json:"seasons"`
	} `json:"requests"`
}

func seerrMedia(typ string, tmdb int) (*seerrMediaInfo, error) {
	var out struct {
		MediaInfo *seerrMediaInfo `json:"mediaInfo"`
	}
	if err := seerrGet(fmt.Sprintf("/%s/%d", typ, tmdb), &out); err != nil {
		return nil, err
	}
	return out.MediaInfo, nil
}

// seerrMarkGone does in Seerr what Maintainerr's deletions led to: a movie,
// or a show with nothing left, is marked Deleted (the trash bin badge) right
// away rather than at Seerr's next availability sync. Its requests stay; a
// done request doesn't stop it being requested again. A season of a show
// that stays gets its badge from that sync, as with Maintainerr.
func seerrMarkGone(it *cleanupItem, after sonarrAfter) (string, error) {
	if !after.showGone {
		return "the season is marked deleted at Seerr's next availability sync", nil
	}
	if it.TMDB == 0 {
		return "", fmt.Errorf("no TMDB id")
	}
	typ := "tv"
	if it.Kind == "movie" {
		typ = "movie"
	}
	mi, err := seerrMedia(typ, it.TMDB)
	if err != nil {
		return "", err
	}
	if mi == nil || mi.ID == 0 {
		return "not in Seerr, nothing to mark", nil
	}
	if err := seerrMarkDeleted(mi.ID); err != nil {
		return "", err
	}
	return "marked deleted", nil
}

// seerrMarkDeleted uses Seerr's "Remove from *arr" call: it asks Sonarr or
// Radarr to drop the item (already gone, so Seerr logs "nothing to remove"),
// then marks the media and every season Deleted and keeps its requests.
// POST /media/{id}/deleted isn't a status Seerr knows: it answers 200 and
// changes nothing.
func seerrMarkDeleted(mediaID int) error {
	return arrCall("DELETE", conf().SeerrURL+"/api/v1", conf().SeerrAPIKey, fmt.Sprintf("/media/%d/file", mediaID), nil, nil)
}

// seerrOtherSeasonsOpen says whether a request that isn't declined or done
// still waits on another season of the show.
func seerrOtherSeasonsOpen(tmdb, removed int) (bool, error) {
	mi, err := seerrMedia("tv", tmdb)
	if err != nil || mi == nil {
		return false, err
	}
	for _, r := range mi.Requests {
		if r.Status == seerrRequestDeclined || r.Status == seerrRequestCompleted {
			continue
		}
		for _, s := range r.Seasons {
			if s.SeasonNumber != removed && s.Status != seerrRequestCompleted {
				return true, nil
			}
		}
	}
	return false, nil
}

// ── Plex ──────────────────────────────────────────────────────────────────────

// plexScanTarget finds the library and folder to rescan once the item is
// gone: a movie's own folder, or its show's for a season. Read before the
// delete, while Plex still has the paths. Empty when it can't be read.
func plexScanTarget(it *cleanupItem) (section, folder string) {
	type meta struct {
		LibrarySectionID json.Number `json:"librarySectionID"`
		Location         []struct {
			Path string `json:"path"`
		} `json:"Location"`
		Media []struct {
			Part []struct {
				File string `json:"file"`
			} `json:"Part"`
		} `json:"Media"`
	}
	read := func(key string) *meta {
		var out struct {
			MediaContainer struct {
				LibrarySectionID json.Number `json:"librarySectionID"`
				Metadata         []meta      `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		if key == "" || plexGetJSON("/library/metadata/"+key, &out) != nil || len(out.MediaContainer.Metadata) == 0 {
			return nil
		}
		m := out.MediaContainer.Metadata[0]
		if m.LibrarySectionID == "" {
			m.LibrarySectionID = out.MediaContainer.LibrarySectionID
		}
		return &m
	}
	if it.Kind == "movie" {
		m := read(it.Key)
		if m == nil || len(m.Media) == 0 || len(m.Media[0].Part) == 0 {
			return "", ""
		}
		f := m.Media[0].Part[0].File
		if i := strings.LastIndexAny(f, `/\`); i > 0 {
			return m.LibrarySectionID.String(), f[:i]
		}
		return "", ""
	}
	m := read(it.ShowKey)
	if m == nil || len(m.Location) == 0 {
		return "", ""
	}
	return m.LibrarySectionID.String(), m.Location[0].Path
}

func plexScanFolder(section, folder string) error {
	resp, err := plexRequest("GET", "/library/sections/"+url.PathEscape(section)+"/refresh?path="+url.QueryEscape(folder))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("Plex refresh: status %d", resp.StatusCode)
	}
	return nil
}
