package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ── Cleanup: Maintainerr-style collections ────────────────────────────────────
//
// On when SEERR_URL is set. Every CLEANUP_INTERVAL_HOURS the fixed rules
// (cleanup_rules.go) run against Plex, Seerr and Sonarr. An item that matches
// enters its collection with that date; one that stops matching leaves it
// (unless it was added by hand, or a value couldn't be read this run). Once an
// item has sat in a collection for its delay it is due.
//
// Shadow mode (the only mode so far): nothing is deleted. The page shows what
// is due and compares each collection with Maintainerr's, so the two can run
// side by side until they agree.

type cleanupEntry struct {
	Added  time.Time `json:"added"`
	Title  string    `json:"title"`
	Manual bool      `json:"manual,omitempty"`
	Due    bool      `json:"due,omitempty"` // "is due" already logged
}

type cleanupExclusion struct {
	Title string    `json:"title"`
	At    time.Time `json:"at"`
}

type cleanupStateFile struct {
	Collections map[string]map[string]*cleanupEntry `json:"collections"` // collection ID → Plex key
	Excluded    map[string]*cleanupExclusion        `json:"excluded"`
}

type cleanupRun struct {
	At        time.Time
	Err       string
	Snap      *cleanupSnapshot
	Evals     map[string]map[string]evalResult // collection ID → key → result
	Maint     map[string]*maintainerrCollection
	MaintErr  string
	Duration  time.Duration
	NextRunAt time.Time
}

var (
	cleanupMu    sync.Mutex // guards cleanupState and cleanupLast
	cleanupRunMu sync.Mutex // one run at a time
	cleanupState = cleanupStateFile{}
	cleanupLast  *cleanupRun
	cleanupDir   string
	cleanupOn    bool
	cleanupCols  []*cleanupCollection
	cleanupKick  = make(chan struct{}, 1)
)

// Collection names from the first build, when the state was keyed by name.
var cleanupOldNames = map[string]string{
	"Movies":                "movies",
	"TV shows (ended)":      "ended",
	"TV shows (continuing)": "continuing",
}

func cleanupStatePath() string { return filepath.Join(cleanupDir, "cleanup.json") }

// The last good run is kept on disk too, so after a restart the page shows
// sizes, posters, rule checks and the Maintainerr comparison straight away
// instead of waiting for a fresh run.
func cleanupLastPath() string { return filepath.Join(cleanupDir, "cleanup-last-run.json") }

// cleanupSaveLast writes the last run; the caller holds cleanupMu.
func cleanupSaveLast(run *cleanupRun) {
	raw, err := json.Marshal(run)
	if err != nil {
		logError("Cleanup: ERROR saving the last run — %v", err)
		return
	}
	tmp := cleanupLastPath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		logError("Cleanup: ERROR saving the last run — %v", err)
		return
	}
	if err := os.Rename(tmp, cleanupLastPath()); err != nil {
		logError("Cleanup: ERROR saving the last run — %v", err)
	}
}

func cleanupLoadLast() {
	raw, err := os.ReadFile(cleanupLastPath())
	if err != nil {
		return
	}
	var run cleanupRun
	if err := json.Unmarshal(raw, &run); err != nil || run.Snap == nil {
		logError("Cleanup: ERROR reading %s — %v", cleanupLastPath(), err)
		return
	}
	cleanupMu.Lock()
	cleanupLast = &run
	cleanupMu.Unlock()
	logCleanup("Cleanup: showing the run from %s until the next one", run.At.Local().Format("2 Jan 15:04"))
}

func cleanupCol(id string) *cleanupCollection {
	for _, c := range cleanupCols {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func setupCleanup() {
	cleanupCols = cleanupCollections(conf().CleanupRules)
	if conf().SeerrURL == "" {
		logCleanup("Cleanup: SEERR_URL not set — off")
		return
	}
	if conf().PlexURL == "" || conf().PlexToken == "" || conf().SonarrURL == "" {
		logError("Cleanup: needs PLEX_URL, PLEX_TOKEN and SONARR_URL as well as SEERR_URL — off")
		return
	}
	cleanupDir = "logs"
	if logFilePath != "" {
		cleanupDir = filepath.Dir(logFilePath)
	}
	if err := os.MkdirAll(cleanupDir, 0755); err != nil {
		logError("Cleanup: ERROR — can't create %s: %v", cleanupDir, err)
		return
	}
	cleanupLoadState()
	cleanupLoadLast()
	cleanupOn = true
	s := conf().CleanupRules
	logCleanup("Cleanup: shadow mode, nothing is deleted | movies %dd + %dd, seasons %dd/%dd + %dd | every %s",
		s.MovieAgeDays, s.MovieDelay, s.WatchedDays, s.UnwatchedDays, s.SeasonDelay, formatDuration(conf().CleanupInterval))
	go cleanupLoop()
}

func cleanupLoadState() {
	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	cleanupState = cleanupStateFile{}
	if raw, err := os.ReadFile(cleanupStatePath()); err == nil {
		if err := json.Unmarshal(raw, &cleanupState); err != nil {
			logError("Cleanup: ERROR reading %s — %v", cleanupStatePath(), err)
		}
	}
	if cleanupState.Collections == nil {
		cleanupState.Collections = map[string]map[string]*cleanupEntry{}
	}
	if cleanupState.Excluded == nil {
		cleanupState.Excluded = map[string]*cleanupExclusion{}
	}
	for old, id := range cleanupOldNames {
		if entries, ok := cleanupState.Collections[old]; ok {
			if cleanupState.Collections[id] == nil {
				cleanupState.Collections[id] = entries
			}
			delete(cleanupState.Collections, old)
		}
	}
	for _, c := range cleanupCols {
		if cleanupState.Collections[c.ID] == nil {
			cleanupState.Collections[c.ID] = map[string]*cleanupEntry{}
		}
	}
}

// cleanupSaveState writes the state; the caller holds cleanupMu.
func cleanupSaveState() {
	raw, _ := json.MarshalIndent(cleanupState, "", "  ")
	tmp := cleanupStatePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		logError("Cleanup: ERROR saving state — %v", err)
		return
	}
	if err := os.Rename(tmp, cleanupStatePath()); err != nil {
		logError("Cleanup: ERROR saving state — %v", err)
	}
}

func cleanupLoop() {
	// A run from before the restart that is still fresh keeps its schedule;
	// otherwise run a minute in (to let Plex & co come up after a host reboot).
	done := time.Time{}
	cleanupMu.Lock()
	if cleanupLast != nil && time.Since(cleanupLast.At) < conf().CleanupInterval {
		done = cleanupLast.At
	}
	cleanupMu.Unlock()
	if done.IsZero() {
		cleanupMu.Lock()
		if cleanupLast != nil {
			cleanupLast.NextRunAt = time.Now().Add(time.Minute)
		}
		cleanupMu.Unlock()
		time.Sleep(time.Minute)
	}
	for {
		if done.IsZero() {
			runCleanup()
			done = time.Now()
		}
	wait:
		for {
			// a new interval on /settings counts from the last run
			next := done.Add(conf().CleanupInterval)
			cleanupMu.Lock()
			if cleanupLast != nil {
				cleanupLast.NextRunAt = next
			}
			cleanupMu.Unlock()
			select {
			case <-time.After(time.Until(next)):
				break wait
			case <-cleanupKick:
				break wait
			case <-settingsChanged():
			}
		}
		done = time.Time{}
	}
}

// cleanupRulesChanged rebuilds the collections after /settings changed a rule
// setting, and runs the rules again so the collections follow.
func cleanupRulesChanged(s cleanupRuleSettings) {
	if !cleanupOn {
		return
	}
	cleanupMu.Lock()
	cleanupCols = cleanupCollections(s)
	for _, c := range cleanupCols {
		if cleanupState.Collections[c.ID] == nil {
			cleanupState.Collections[c.ID] = map[string]*cleanupEntry{}
		}
	}
	cleanupMu.Unlock()
	select {
	case cleanupKick <- struct{}{}:
	default:
	}
}

func runCleanup() {
	cleanupRunMu.Lock()
	defer cleanupRunMu.Unlock()
	start := time.Now()
	run := &cleanupRun{At: start, Evals: map[string]map[string]evalResult{}}
	defer func() {
		run.Duration = time.Since(start)
		cleanupMu.Lock()
		if run.Snap == nil && cleanupLast != nil {
			// keep showing the last good data, with this run's error on top
			prev := *cleanupLast
			prev.Err, prev.At = run.Err, run.At
			run = &prev
		}
		cleanupLast = run
		if run.Err == "" {
			cleanupSaveLast(run)
		}
		cleanupMu.Unlock()
	}()

	snap, err := takeCleanupSnapshot(start)
	if err != nil {
		run.Err = err.Error()
		logError("Cleanup: run FAILED, collections left as they were — %v", err)
		return
	}
	run.Snap = snap

	if conf().MaintainerrURL != "" {
		if run.Maint, err = maintainerrCollections(); err != nil {
			run.MaintErr = err.Error()
			logCleanup("Cleanup: couldn't read Maintainerr for the comparison — %v", err)
		}
	}

	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	added, removed := 0, 0
	for _, col := range cleanupCols {
		items := snap.items(col)
		evals := map[string]evalResult{}
		run.Evals[col.ID] = evals
		entries := cleanupState.Collections[col.ID]
		present := map[string]bool{}
		for _, it := range items {
			present[it.Key] = true
			ev := evalCollection(col, &it.Facts, start)
			evals[it.Key] = ev
			e := entries[it.Key]
			if cleanupState.Excluded[it.Key] != nil {
				if e != nil {
					delete(entries, it.Key)
				}
				continue
			}
			switch {
			case ev.Match && e == nil:
				entries[it.Key] = &cleanupEntry{Added: start, Title: it.Label()}
				added++
				logCleanup("Cleanup: + %s → %s (due in %d days)", it.Label(), col.Name, col.DeleteAfterDays)
			case !ev.Match && e != nil && !e.Manual && !ev.Transient:
				delete(entries, it.Key)
				removed++
				logCleanup("Cleanup: − %s left %s (no longer matches)", it.Label(), col.Name)
			}
			if e := entries[it.Key]; e != nil {
				e.Title = it.Label()
				if !e.Due && !start.Before(dueAt(e, col)) {
					e.Due = true
					logCleanup("Cleanup: %s in %s is due — shadow mode, not deleted", it.Label(), col.Name)
				}
			}
		}
		for k, e := range entries {
			if !present[k] {
				delete(entries, k)
				removed++
				logCleanup("Cleanup: − %s left %s (gone from Plex)", e.Title, col.Name)
			}
		}
	}
	cleanupSaveState()
	logCleanup("Cleanup: run done in %d ms — %d added, %d removed", time.Since(start).Milliseconds(), added, removed)
}

func (s *cleanupSnapshot) items(col *cleanupCollection) []*cleanupItem {
	if col.Seasons {
		return s.Seasons
	}
	return s.Movies
}

func dueAt(e *cleanupEntry, col *cleanupCollection) time.Time {
	return e.Added.Add(time.Duration(col.DeleteAfterDays) * 24 * time.Hour)
}

// ── Actions ───────────────────────────────────────────────────────────────────

func handleCleanupAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !cleanupOn {
		http.Error(w, "cleanup is off", http.StatusNotFound)
		return
	}
	key, colID := r.FormValue("key"), r.FormValue("c")
	if key != "" && !isAllDigits(key) {
		http.Error(w, "bad key", http.StatusBadRequest)
		return
	}
	back := r.FormValue("back")
	if !strings.HasPrefix(back, "/cleanup") {
		back = "/cleanup"
	}
	switch strings.TrimPrefix(r.URL.Path, "/cleanup/") {
	case "run":
		select {
		case cleanupKick <- struct{}{}:
			logCleanup("Cleanup: run requested from the page")
		default:
		}
		// give a quick run the chance to land before the page reloads
		time.Sleep(2 * time.Second)
	case "keep":
		cleanupMu.Lock()
		title := cleanupTitle(key)
		cleanupState.Excluded[key] = &cleanupExclusion{Title: title, At: time.Now()}
		for _, entries := range cleanupState.Collections {
			delete(entries, key)
		}
		cleanupSaveState()
		cleanupMu.Unlock()
		logCleanup("Cleanup: keep %s — excluded from every collection", title)
	case "unkeep":
		cleanupMu.Lock()
		if ex := cleanupState.Excluded[key]; ex != nil {
			delete(cleanupState.Excluded, key)
			cleanupSaveState()
			logCleanup("Cleanup: %s is no longer kept (back on the next run if it matches)", ex.Title)
		}
		cleanupMu.Unlock()
	case "add":
		cleanupMu.Lock()
		if entries := cleanupState.Collections[colID]; entries != nil && entries[key] == nil && cleanupCol(colID) != nil {
			title := cleanupTitle(key)
			entries[key] = &cleanupEntry{Added: time.Now(), Title: title, Manual: true}
			delete(cleanupState.Excluded, key)
			cleanupSaveState()
			logCleanup("Cleanup: + %s → %s (added by hand)", title, cleanupCol(colID).Name)
		}
		cleanupMu.Unlock()
	case "drop":
		cleanupMu.Lock()
		if entries := cleanupState.Collections[colID]; entries != nil && entries[key] != nil && entries[key].Manual {
			logCleanup("Cleanup: − %s taken out of %s by hand", entries[key].Title, cleanupCol(colID).Name)
			delete(entries, key)
			cleanupSaveState()
		}
		cleanupMu.Unlock()
	default:
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// cleanupTitle finds an item's label in the last run; the caller holds cleanupMu.
func cleanupTitle(key string) string {
	if it := cleanupFind(key); it != nil {
		return it.Label()
	}
	for _, entries := range cleanupState.Collections {
		if e := entries[key]; e != nil {
			return e.Title
		}
	}
	return "item " + key
}

// cleanupFind looks an item up in the last run; the caller holds cleanupMu.
func cleanupFind(key string) *cleanupItem {
	if cleanupLast == nil || cleanupLast.Snap == nil {
		return nil
	}
	for _, items := range [][]*cleanupItem{cleanupLast.Snap.Movies, cleanupLast.Snap.Seasons} {
		for _, it := range items {
			if it.Key == key {
				return it
			}
		}
	}
	return nil
}
