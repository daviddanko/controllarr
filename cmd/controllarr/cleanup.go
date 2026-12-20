package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ── Cleanup: Maintainerr-style collections ────────────────────────────────────
//
// On when seerr.url is set. Once a day at cleanup.time the fixed rules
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
	Handled     map[string]*cleanupHandled          `json:"handled,omitempty"` // deleted; kept out while Plex still lists it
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

func cleanupStatePath() string { return filepath.Join(cleanupDir, "state.json") }

// The last good run is kept on disk too, so after a restart the page shows
// sizes, posters, rule checks and the Maintainerr comparison straight away
// instead of waiting for a fresh run.
func cleanupLastPath() string { return filepath.Join(cleanupDir, "last-run.json") }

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
	cleanupMergeShowEvals(&run)
	cleanupMu.Lock()
	cleanupLast = &run
	cleanupMu.Unlock()
	logCleanupDebug("Cleanup: showing the run from %s until the next one", run.At.Local().Format("2 Jan 15:04"))
}

// The show collections used to be two, "ended" and "continuing". These move
// what was saved under them to "tv": each season keeps the date it was queued
// (the earlier one, if both somehow had it), so its leave day doesn't move.
var cleanupOldShowCols = []string{"ended", "continuing"}

func cleanupMergeShowCollections(cols map[string]map[string]*cleanupEntry) int {
	moved := 0
	for _, old := range cleanupOldShowCols {
		entries, ok := cols[old]
		if !ok {
			continue
		}
		if cols["tv"] == nil {
			cols["tv"] = map[string]*cleanupEntry{}
		}
		for k, e := range entries {
			cur := cols["tv"][k]
			switch {
			case cur == nil:
				cols["tv"][k] = e
				moved++
			default:
				if e.Added.Before(cur.Added) {
					cur.Added, cur.Due = e.Added, e.Due
				}
				cur.Manual = cur.Manual || e.Manual
			}
		}
		delete(cols, old)
	}
	return moved
}

// cleanupMergeShowEvals does the same for a run saved before the merge, so
// the page shows its checks until the next run.
func cleanupMergeShowEvals(run *cleanupRun) {
	for _, old := range cleanupOldShowCols {
		if evs, ok := run.Evals[old]; ok {
			if run.Evals["tv"] == nil {
				run.Evals["tv"] = map[string]evalResult{}
			}
			for k, ev := range evs {
				if cur, ok := run.Evals["tv"][k]; !ok || (!cur.Match && ev.Match) {
					run.Evals["tv"][k] = ev
				}
			}
			delete(run.Evals, old)
		}
		if mc, ok := run.Maint[old]; ok {
			if run.Maint["tv"] == nil {
				run.Maint["tv"] = &maintainerrCollection{Keys: map[string]time.Time{}}
			}
			if mc != nil {
				for k, t := range mc.Keys {
					run.Maint["tv"].Keys[k] = t
				}
			}
			delete(run.Maint, old)
		}
	}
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
		logCleanup("Cleanup: seerr.url not set — off")
		return
	}
	if conf().PlexURL == "" || conf().PlexToken == "" || conf().SonarrURL == "" {
		logError("Cleanup: needs plex.url (and PLEX_TOKEN) and sonarr.url as well as seerr.url — off")
		return
	}
	if conf().CleanupDelete && conf().RadarrURL == "" {
		logError("Cleanup: cleanup.delete is on but radarr.url isn't set, and movies are deleted through Radarr — off")
		return
	}
	// everything Cleanup keeps sits in its own folder in /config
	cleanupDir = filepath.Join("config", "cleanup")
	if logFilePath != "" {
		cleanupDir = filepath.Join(filepath.Dir(logFilePath), "cleanup")
	}
	if err := os.MkdirAll(cleanupDir, 0755); err != nil {
		logError("Cleanup: ERROR creating %s — %v", cleanupDir, err)
		return
	}
	cleanupLoadState()
	cleanupLoadLast()
	cleanupOn = true
	setupOverlays()
	s := conf().CleanupRules
	mode := "shadow mode, nothing is deleted"
	if conf().CleanupDelete {
		mode = "deletes what's due"
	}
	logCleanup("Cleanup: %s | movies %dd + %dd, seasons %dd + %dd | daily at %s",
		mode, s.MovieAgeDays, s.MovieDelay, s.SeasonAgeDays, s.SeasonDelay, fmtTimes([]timeOfDay{conf().CleanupTime}))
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
	if n := cleanupMergeShowCollections(cleanupState.Collections); n > 0 {
		logCleanup("Cleanup: Ended and Continuing shows are one collection now — %s moved to TV shows, dates kept", plural(n, "season"))
		cleanupSaveState()
	}
	if cleanupState.Excluded == nil {
		cleanupState.Excluded = map[string]*cleanupExclusion{}
	}
	if cleanupState.Handled == nil {
		cleanupState.Handled = map[string]*cleanupHandled{}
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

// cleanupSlot is the time the rules run on t's day.
func cleanupSlot(t time.Time) time.Time {
	at := conf().CleanupTime
	y, m, d := t.Date()
	return time.Date(y, m, d, at.hour, at.min, 0, 0, t.Location())
}

// cleanupNext is the first run time after t.
func cleanupNext(t time.Time) time.Time {
	next := cleanupSlot(t)
	if !next.After(t) {
		next = cleanupSlot(next.AddDate(0, 0, 1))
	}
	return next
}

// cleanupMissed: the last run is from before the latest run time (or there
// is none), so the container was down when it should have run.
func cleanupMissed(last, now time.Time) bool {
	slot := cleanupSlot(now)
	if slot.After(now) {
		slot = cleanupSlot(slot.AddDate(0, 0, -1))
	}
	return last.Before(slot)
}

func cleanupLoop() {
	// The rules run once a day at cleanup.time. A run missed while the
	// container was down happens a minute after start (to let Plex & co come
	// up after a host reboot); Run now and rule changes run at once and leave
	// the daily time as it is.
	cleanupMu.Lock()
	missed := cleanupLast == nil || cleanupMissed(cleanupLast.At, time.Now())
	if missed && cleanupLast != nil {
		cleanupLast.NextRunAt = time.Now().Add(time.Minute)
	}
	cleanupMu.Unlock()
	if missed {
		time.Sleep(time.Minute)
		runCleanup()
	}
	for {
	wait:
		for {
			// a new time on /settings counts at once
			next := cleanupNext(time.Now())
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
		runCleanup()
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
		overlayKick() // the days left still go down by one
		return
	}
	run.Snap = snap

	if conf().MaintainerrURL != "" {
		if run.Maint, err = maintainerrCollections(); err != nil {
			run.MaintErr = err.Error()
			logCleanup("Cleanup: couldn't read Maintainerr for the comparison — %v", err)
		}
	}

	if due := cleanupApply(run, start); conf().CleanupDelete && len(due) > 0 {
		cleanupDeleteDue(due)
	}
	syncNewSeasons()
	overlayKick()
}

// cleanupApply files this run's matches into the collections and returns
// what is due. Takes cleanupMu.
func cleanupApply(run *cleanupRun, start time.Time) []cleanupDue {
	snap := run.Snap
	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	// a deleted item is forgotten once Plex drops it, or after a while
	for k, h := range cleanupState.Handled {
		if snap.find(k) == nil || start.Sub(h.At) > cleanupHandledKeep {
			delete(cleanupState.Handled, k)
		}
	}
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
			if cleanupState.Excluded[it.Key] != nil || cleanupState.Handled[it.Key] != nil {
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
			}
		}
		for k, e := range entries {
			if !present[k] {
				delete(entries, k)
				removed++
				logCleanup("Cleanup: − %s left %s (gone from Plex)", e.Title, col.Name)
			}
		}
		// Moving over from Maintainerr: an item both hold keeps Maintainerr's
		// date, so it leaves on the day Maintainerr said it would.
		if mc := run.Maint[col.ID]; mc != nil {
			for k, e := range entries {
				if t, ok := mc.Keys[k]; ok && !t.IsZero() && (t.Sub(e.Added) > time.Minute || e.Added.Sub(t) > time.Minute) {
					logCleanup("Cleanup: %s in %s — date taken from Maintainerr, %s (was %s)", e.Title, col.Name,
						t.Local().Format("2 Jan"), e.Added.Local().Format("2 Jan"))
					e.Added = t
					e.Due = false
				}
			}
		}
		for _, e := range entries {
			if !e.Due && !start.Before(dueAt(e, col)) {
				e.Due = true
				if conf().CleanupDelete {
					logCleanup("Cleanup: %s in %s is due", e.Title, col.Name)
				} else {
					logCleanup("Cleanup: %s in %s is due — shadow mode, not deleted", e.Title, col.Name)
				}
			}
		}
	}
	cleanupSaveState()
	done := logCleanupDebug
	if added+removed > 0 {
		done = logCleanup
	}
	done("Cleanup: run done in %d ms — %d added, %d removed%s", time.Since(start).Milliseconds(), added, removed, cleanupRunDetail(snap, start))
	return cleanupDueItems(run, start)
}

// cleanupRunDetail adds to the run's line, with Debug logging on, what was
// read, how much is queued and what goes next. The caller holds cleanupMu.
func cleanupRunDetail(snap *cleanupSnapshot, now time.Time) string {
	if !conf().Debug {
		return ""
	}
	queued, due := 0, 0
	var next time.Time
	nextTitle := ""
	for _, col := range cleanupCols {
		for _, e := range cleanupState.Collections[col.ID] {
			queued++
			at := dueAt(e, col)
			if !now.Before(at) {
				due++
				continue
			}
			if next.IsZero() || at.Before(next) {
				next, nextTitle = at, e.Title
			}
		}
	}
	s := fmt.Sprintf(" | read %s, %s | %d queued, %d due", plural(len(snap.Movies), "movie"), plural(len(snap.Seasons), "season"), queued, due)
	if nextTitle != "" {
		s += fmt.Sprintf(", next: %s on %s", nextTitle, next.Local().Format("2 Jan"))
	}
	return s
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
			logCleanupDebug("Cleanup: run requested from the page")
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
	case "delete-show":
		msg := cleanupDeleteShow(key)
		sep := "?"
		if strings.Contains(back, "?") {
			sep = "&"
		}
		back += sep + "msg=" + url.QueryEscape(msg)
	case "purge-posters":
		back = "/settings?purged=" + url.QueryEscape(overlayPurge()) + "#cleanup"
	case "delete":
		msg := cleanupDeleteNow(key, colID, r.FormValue("any") == "1")
		sep := "?"
		if strings.Contains(back, "?") {
			sep = "&"
		}
		back += sep + "msg=" + url.QueryEscape(msg)
	default:
		http.NotFound(w, r)
		return
	}
	overlayKick()
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// cleanupDeleteNow deletes one queued item at once, due or not (Delete now on
// its poster), or with any any movie or season the last run saw (Delete in
// Test media), the way colID's collection deletes. It waits for a run in
// progress. Returns a line for the page.
func cleanupDeleteNow(key, colID string, any bool) string {
	if !conf().CleanupDelete {
		return "Deleting is off (Delete when due, on Settings)."
	}
	cleanupRunMu.Lock()
	defer cleanupRunMu.Unlock()
	cleanupMu.Lock()
	col := cleanupCol(colID)
	var it *cleanupItem
	why := "Delete now on the page"
	switch {
	case col == nil:
	case cleanupState.Collections[colID][key] != nil:
		it = cleanupFind(key)
	case any && cleanupState.Handled[key] == nil:
		if it = cleanupFind(key); it != nil && col.Seasons != (it.Kind == "season") {
			it = nil
		}
		why = "Delete in Test media"
	}
	cleanupMu.Unlock()
	if it == nil {
		if any {
			return "That's gone already, or not in Plex as of the last run."
		}
		return "That isn't in the collection any more."
	}
	logCleanupDebug("Cleanup: delete %s now — asked on the page", it.Label())
	if err := cleanupDeleteOne(col, it, why); err != nil {
		logError("Cleanup: ERROR deleting %s from %s — %v", it.Label(), col.Name, err)
		return fmt.Sprintf("Couldn't delete %s: %v", it.Label(), err)
	}
	return fmt.Sprintf("Deleted %s (%s).", it.Label(), humanSize(it.Size))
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
