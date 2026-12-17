package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── Cleanup: Maintainerr-style collections ────────────────────────────────────
//
// Every CLEANUP_INTERVAL_HOURS the rules in cleanup.yaml are run against Plex,
// Seerr and Sonarr. An item that matches enters its collection with today's
// date; one that stops matching leaves it (unless it was added by hand, or a
// value couldn't be read this run). Once an item has sat in a collection for
// deleteAfterDays it is due.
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
	Collections map[string]map[string]*cleanupEntry `json:"collections"`
	Excluded    map[string]*cleanupExclusion        `json:"excluded"`
}

type cleanupRun struct {
	At          time.Time
	Err         string
	Conf        *cleanupConfig
	Snap        *cleanupSnapshot
	Evals       map[string]map[string]evalResult // collection → key → result
	Maint       map[string]*maintainerrCollection
	MaintErr    string
	Duration    time.Duration
	NextRunAt   time.Time
	ConfigError string
}

var (
	cleanupMu      sync.Mutex // guards cleanupState and cleanupLast
	cleanupRunMu   sync.Mutex // one run at a time
	cleanupState   = cleanupStateFile{}
	cleanupLast    *cleanupRun
	cleanupDir     string
	cleanupConfigP string
	cleanupKick    = make(chan struct{}, 1)
)

func cleanupStatePath() string { return filepath.Join(cleanupDir, "cleanup.json") }

func setupCleanup() {
	cleanupDir = "logs"
	if logFilePath != "" {
		cleanupDir = filepath.Dir(logFilePath)
	}
	cleanupConfigP = cfg.CleanupConfig
	if cleanupConfigP == "" {
		cleanupConfigP = filepath.Join(cleanupDir, "cleanup.yaml")
	}
	if _, err := os.Stat(cleanupConfigP); err != nil {
		logInfo("Cleanup: no %s — off", cleanupConfigP)
		return
	}
	if err := os.MkdirAll(cleanupDir, 0755); err != nil {
		logError("Cleanup: ERROR — can't create %s: %v", cleanupDir, err)
		return
	}
	conf, err := loadCleanupConfig(cleanupConfigP)
	if err != nil {
		logError("Cleanup: ERROR in %s — %v", cleanupConfigP, err)
		return
	}
	cleanupLoadState()
	var names []string
	for _, c := range conf.Collections {
		names = append(names, c.Name)
	}
	logInfo("Cleanup: shadow mode, nothing is deleted | collections: %s | every %s", strings.Join(names, ", "), formatDuration(cfg.CleanupInterval))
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
	time.Sleep(time.Minute) // let Plex & co come up after a host reboot
	for {
		runCleanup()
		next := time.Now().Add(cfg.CleanupInterval)
		cleanupMu.Lock()
		if cleanupLast != nil {
			cleanupLast.NextRunAt = next
		}
		cleanupMu.Unlock()
		select {
		case <-time.After(time.Until(next)):
		case <-cleanupKick:
		}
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
			prev.Err, prev.ConfigError, prev.At = run.Err, run.ConfigError, run.At
			run = &prev
		}
		cleanupLast = run
		cleanupMu.Unlock()
	}()

	conf, err := loadCleanupConfig(cleanupConfigP)
	if err != nil {
		run.ConfigError = err.Error()
		run.Err = "cleanup.yaml: " + err.Error()
		logError("Cleanup: ERROR in %s — %v", cleanupConfigP, err)
		return
	}
	run.Conf = conf
	snap, err := takeCleanupSnapshot(conf, start)
	if err != nil {
		run.Err = err.Error()
		logError("Cleanup: run FAILED, collections left as they were — %v", err)
		return
	}
	run.Snap = snap

	if cfg.MaintainerrURL != "" {
		if run.Maint, err = maintainerrCollections(); err != nil {
			run.MaintErr = err.Error()
			logInfo("Cleanup: couldn't read Maintainerr for the comparison — %v", err)
		}
	}

	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	added, removed := 0, 0
	for _, col := range conf.Collections {
		items := snap.items(col)
		evals := map[string]evalResult{}
		run.Evals[col.Name] = evals
		entries := cleanupState.Collections[col.Name]
		if entries == nil {
			entries = map[string]*cleanupEntry{}
			cleanupState.Collections[col.Name] = entries
		}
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
				logInfo("Cleanup: + %s → %s (due in %d days)", it.Label(), col.Name, col.DeleteAfterDays)
			case !ev.Match && e != nil && !e.Manual && !ev.Transient:
				delete(entries, it.Key)
				removed++
				logInfo("Cleanup: − %s left %s (no longer matches)", it.Label(), col.Name)
			}
			if e := entries[it.Key]; e != nil {
				e.Title = it.Label()
				if !e.Due && !start.Before(dueAt(e, col)) {
					e.Due = true
					logInfo("Cleanup: %s in %s is due — shadow mode, not deleted", it.Label(), col.Name)
				}
			}
		}
		for k, e := range entries {
			if !present[k] {
				delete(entries, k)
				removed++
				logInfo("Cleanup: − %s left %s (gone from Plex)", e.Title, col.Name)
			}
		}
	}
	// a collection removed from cleanup.yaml takes its state with it
	for name := range cleanupState.Collections {
		found := false
		for _, col := range conf.Collections {
			found = found || col.Name == name
		}
		if !found {
			delete(cleanupState.Collections, name)
		}
	}
	cleanupSaveState()
	logInfo("Cleanup: run done in %s — %d added, %d removed", formatDuration(time.Since(start).Round(time.Second)), added, removed)
}

func (s *cleanupSnapshot) items(col *cleanupCollection) []*cleanupItem {
	if col.seasons() {
		return s.Seasons[col.Library]
	}
	return s.Movies[col.Library]
}

func dueAt(e *cleanupEntry, col *cleanupCollection) time.Time {
	return e.Added.Add(time.Duration(col.DeleteAfterDays) * 24 * time.Hour)
}

// ── Handlers ──────────────────────────────────────────────────────────────────

func handleCleanupAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	key, colName := r.FormValue("key"), r.FormValue("c")
	if key != "" && !isAllDigits(key) {
		http.Error(w, "bad key", http.StatusBadRequest)
		return
	}
	back := "/cleanup"
	switch strings.TrimPrefix(r.URL.Path, "/cleanup/") {
	case "run":
		select {
		case cleanupKick <- struct{}{}:
			logInfo("Cleanup: run requested from the page")
		default:
		}
		// give a quick run the chance to land before the page reloads
		time.Sleep(1500 * time.Millisecond)
	case "keep":
		cleanupMu.Lock()
		title := cleanupTitle(key)
		cleanupState.Excluded[key] = &cleanupExclusion{Title: title, At: time.Now()}
		for _, entries := range cleanupState.Collections {
			delete(entries, key)
		}
		cleanupSaveState()
		cleanupMu.Unlock()
		logInfo("Cleanup: keep %s — excluded from every collection", title)
	case "unkeep":
		cleanupMu.Lock()
		if ex := cleanupState.Excluded[key]; ex != nil {
			delete(cleanupState.Excluded, key)
			cleanupSaveState()
			logInfo("Cleanup: %s is no longer excluded (back on the next run if it matches)", ex.Title)
		}
		cleanupMu.Unlock()
		back += "#kept"
	case "add":
		cleanupMu.Lock()
		if entries := cleanupState.Collections[colName]; entries != nil && entries[key] == nil {
			title := cleanupTitle(key)
			entries[key] = &cleanupEntry{Added: time.Now(), Title: title, Manual: true}
			delete(cleanupState.Excluded, key)
			cleanupSaveState()
			logInfo("Cleanup: + %s → %s (added by hand)", title, colName)
		}
		cleanupMu.Unlock()
		back += "#" + anchorID(colName)
	case "drop":
		cleanupMu.Lock()
		if entries := cleanupState.Collections[colName]; entries != nil && entries[key] != nil && entries[key].Manual {
			logInfo("Cleanup: − %s taken out of %s by hand", entries[key].Title, colName)
			delete(entries, key)
			cleanupSaveState()
		}
		cleanupMu.Unlock()
		back += "#" + anchorID(colName)
	default:
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// cleanupTitle finds an item's label in the last run; the caller holds cleanupMu.
func cleanupTitle(key string) string {
	if cleanupLast != nil && cleanupLast.Snap != nil {
		for _, m := range []map[string][]*cleanupItem{cleanupLast.Snap.Movies, cleanupLast.Snap.Seasons} {
			for _, items := range m {
				for _, it := range items {
					if it.Key == key {
						return it.Label()
					}
				}
			}
		}
	}
	for _, entries := range cleanupState.Collections {
		if e := entries[key]; e != nil {
			return e.Title
		}
	}
	return "item " + key
}

func anchorID(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	return "c-" + strings.TrimSuffix(b.String(), "-")
}

// ── Page ──────────────────────────────────────────────────────────────────────

type cleanupItemView struct {
	Key       string
	Label     string
	Added     string
	DaysLeft  int
	Due       bool
	Size      string
	Manual    bool
	Match     bool
	Transient bool
	Sections  []sectionTrace
	Note      string // diff: why it's only on one side
	InOther   string // diff: the other side's added date
}

type cleanupColView struct {
	Name, Anchor, Description, Library, MediaType, Action string
	DeleteAfter                                           int
	Count                                                 int
	Size                                                  string
	Items                                                 []cleanupItemView
	Candidates                                            []cleanupItemView
	Backdrop                                              string
	HasMaint                                              bool
	MaintFound                                            bool
	OnlyHere, OnlyMaint                                   []cleanupItemView
}

type cleanupPage struct {
	Off        bool
	ConfigPath string
	Ran        bool
	LastRun    string
	NextRun    string
	Duration   string
	Err        string
	MaintErr   string
	MaintURL   string
	Cols       []cleanupColView
	Kept       []cleanupItemView
	Agree      bool
	DiffCount  int
	Shadow     bool
}

func humanSize(b int64) string {
	switch {
	case b >= 1<<40:
		return fmt.Sprintf("%.1f TB", float64(b)/(1<<40))
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%d KB", b>>10)
}

func shortDate(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("2 Jan 15:04")
}

func handleCleanup(w http.ResponseWriter, r *http.Request) {
	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	pg := cleanupPage{ConfigPath: cleanupConfigP, MaintURL: cfg.MaintainerrURL, Shadow: true}
	run := cleanupLast
	if cleanupConfigP == "" {
		pg.Off = true
	} else if _, err := os.Stat(cleanupConfigP); err != nil {
		pg.Off = true
	}
	now := time.Now()
	if run != nil {
		pg.Ran = true
		pg.LastRun = shortDate(run.At)
		pg.Duration = formatDuration(run.Duration.Round(time.Second))
		if !run.NextRunAt.IsZero() {
			pg.NextRun = shortDate(run.NextRunAt)
		}
		pg.Err, pg.MaintErr = run.Err, run.MaintErr
	}
	pg.Agree = true
	if run != nil && run.Conf != nil && run.Snap != nil {
		for _, col := range run.Conf.Collections {
			cv := cleanupColView{Name: col.Name, Anchor: anchorID(col.Name), Description: col.Description,
				Library: col.Library, MediaType: map[bool]string{true: "Seasons", false: "Movies"}[col.seasons()],
				Action: col.Action, DeleteAfter: col.DeleteAfterDays}
			items := run.Snap.items(col)
			byKey := map[string]*cleanupItem{}
			for _, it := range items {
				byKey[it.Key] = it
			}
			entries := cleanupState.Collections[col.Name]
			var total int64
			for k, e := range entries {
				it := byKey[k]
				iv := cleanupItemView{Key: k, Label: e.Title, Added: shortDate(e.Added), Manual: e.Manual}
				left := dueAt(e, col).Sub(now)
				iv.DaysLeft = int(math.Ceil(left.Hours() / 24))
				iv.Due = left <= 0
				if it != nil {
					total += it.Size
					iv.Size = humanSize(it.Size)
					ev := run.Evals[col.Name][k]
					iv.Match, iv.Transient, iv.Sections = ev.Match, ev.Transient, ev.Sections
				}
				cv.Items = append(cv.Items, iv)
			}
			sort.Slice(cv.Items, func(i, j int) bool {
				if cv.Items[i].DaysLeft != cv.Items[j].DaysLeft {
					return cv.Items[i].DaysLeft < cv.Items[j].DaysLeft
				}
				return cv.Items[i].Label < cv.Items[j].Label
			})
			cv.Count, cv.Size = len(cv.Items), humanSize(total)
			if len(cv.Items) > 0 {
				cv.Backdrop = cv.Items[0].Key
			}
			for _, it := range items {
				if entries[it.Key] == nil && cleanupState.Excluded[it.Key] == nil {
					cv.Candidates = append(cv.Candidates, cleanupItemView{Key: it.Key, Label: it.Label()})
				}
			}
			sort.Slice(cv.Candidates, func(i, j int) bool { return cv.Candidates[i].Label < cv.Candidates[j].Label })

			// Shadow comparison with Maintainerr's collection of the same name.
			if run.Maint != nil {
				cv.HasMaint = true
				if mc := run.Maint[col.Name]; mc != nil {
					cv.MaintFound = true
					for _, iv := range cv.Items {
						if _, ok := mc.Keys[iv.Key]; !ok {
							d := iv
							d.Note = "In controllarr's collection, not in Maintainerr's"
							cv.OnlyHere = append(cv.OnlyHere, d)
						}
					}
					for k, added := range mc.Keys {
						if entries[k] != nil {
							continue
						}
						d := cleanupItemView{Key: k, Label: "Plex item " + k, InOther: shortDate(added)}
						if it := byKey[k]; it != nil {
							d.Label = it.Label()
							ev := run.Evals[col.Name][k]
							d.Match, d.Transient, d.Sections = ev.Match, ev.Transient, ev.Sections
						}
						switch {
						case cleanupState.Excluded[k] != nil:
							d.Note = "You kept it here"
						case byKey[k] == nil:
							d.Note = "Not in this Plex library any more"
						case d.Match:
							d.Note = "Matches here too — joins on the next run"
						default:
							d.Note = "Doesn't match the rules here"
						}
						cv.OnlyMaint = append(cv.OnlyMaint, d)
					}
					sort.Slice(cv.OnlyMaint, func(i, j int) bool { return cv.OnlyMaint[i].Label < cv.OnlyMaint[j].Label })
					pg.DiffCount += len(cv.OnlyHere) + len(cv.OnlyMaint)
				} else {
					pg.DiffCount++
				}
			}
			pg.Cols = append(pg.Cols, cv)
		}
	}
	pg.Agree = pg.DiffCount == 0
	for k, ex := range cleanupState.Excluded {
		pg.Kept = append(pg.Kept, cleanupItemView{Key: k, Label: ex.Title, Added: shortDate(ex.At)})
	}
	sort.Slice(pg.Kept, func(i, j int) bool { return pg.Kept[i].Label < pg.Kept[j].Label })

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := cleanupTmpl.Execute(w, pg); err != nil {
		logError("Cleanup: ERROR rendering page — %v", err)
	}
}

var cleanupTmpl = template.Must(template.New("cleanup").Funcs(template.FuncMap{
	"plural": func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	},
}).Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#14161c">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="black">
<meta name="apple-mobile-web-app-title" content="Cleanup">
<link rel="manifest" href="/manifest.webmanifest">
<title>Cleanup</title>
<link rel="icon" type="image/png" sizes="256x256" href="/favicon.png">
<style>
:root {
  color-scheme: dark;
  --bg:        #14161c;
  --surface:   #1c1f27;
  --surface-2: #262a35;
  --line-soft: #262a35;
  --text:      #e8eaef;
  --text-dim:  #9aa1af;
  --text-faint:#6b7280;
  --accent:    #f5a524;
  --ok:        #43d492;
  --err:       #ff6b6b;
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 0 1.25rem calc(4rem + env(safe-area-inset-bottom));
  background: var(--bg); color: var(--text);
  font: 15px/1.5 ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
a { color: inherit; }
main { max-width: 1200px; margin: 0 auto; }
.topbar {
  margin: 0 -1.25rem 1.25rem; padding: 1.1rem 0 .9rem;
  background: rgba(20, 22, 28, .6);
  backdrop-filter: blur(18px) saturate(140%);
  -webkit-backdrop-filter: blur(18px) saturate(140%);
  border-bottom: 1px solid var(--line-soft);
}
.bar {
  display: flex; align-items: center; gap: .85rem; flex-wrap: wrap;
  max-width: calc(1200px + 2.5rem); margin: 0 auto; padding: 0 1.25rem;
}
.titles { display: flex; flex-direction: column; gap: .12rem; margin-right: auto; position: relative; }
.subs { display: flex; gap: .8rem; }
.swap { display: none; }
h1 { margin: 0; font-size: 1.05rem; font-weight: 650; letter-spacing: -.01em; }
h1 a { color: inherit; text-decoration: none; }
.sub { font-size: .72rem; font-weight: 600; letter-spacing: .02em; color: var(--text-faint); text-decoration: none; width: max-content; }
.sub:hover { color: var(--accent); }
.stat { color: var(--text-faint); font-size: .8rem; text-align: right; }
button, .btn {
  background: var(--surface); border: 1px solid var(--line-soft); border-radius: 9px;
  color: var(--text-dim); padding: .32rem .7rem; font-size: .82rem; cursor: pointer; font-family: inherit;
}
button:hover { color: var(--accent); border-color: var(--accent); }
form.inline { display: inline; margin: 0; }

.banner {
  border: 1px solid var(--line-soft); border-radius: 12px; padding: .75rem 1rem; margin-bottom: 1rem;
  background: var(--surface); font-size: .88rem; color: var(--text-dim);
}
.banner b { color: var(--text); }
.banner.err { border-color: rgba(255,107,107,.4); color: var(--err); }
.banner.ok b { color: var(--ok); }
.banner.warn b { color: var(--accent); }

h2 { font-size: 1.15rem; margin: 0 0 .8rem; font-weight: 650; }
.cards { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 30rem), 1fr)); gap: 1.1rem; margin-bottom: 2rem; }
.card {
  position: relative; overflow: hidden; display: block; text-decoration: none;
  border: 1px solid #343846; border-radius: 16px; padding: 1.5rem 1.6rem 1.3rem;
  background: var(--surface); min-height: 13rem;
}
.card .bg {
  position: absolute; inset: -20px; background-size: cover; background-position: center;
  filter: blur(14px) saturate(120%); opacity: .22; transform: scale(1.05);
}
.card > *:not(.bg) { position: relative; }
.card h3 { margin: 0 0 .35rem; font-size: 1.35rem; font-weight: 700; color: #fff; }
.card .desc { color: var(--text-dim); font-size: .95rem; margin: 0 0 1.2rem;
  display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
.card .grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: .7rem 1rem; }
.card .grid > div:nth-child(3n+2) { text-align: center; }
.card .grid > div:nth-child(3n) { text-align: right; }
.card .k { font-size: .7rem; font-weight: 700; letter-spacing: .09em; text-transform: uppercase; color: var(--text-faint); }
.card .v { font-size: 1.15rem; color: var(--accent); }
.card .v.shadow { color: var(--text-dim); }

section.col { margin-bottom: 2.2rem; scroll-margin-top: 1rem; }
.colhead { display: flex; align-items: baseline; gap: .7rem; flex-wrap: wrap; margin-bottom: .7rem; }
.colhead h2 { margin: 0; }
.colhead .meta { color: var(--text-faint); font-size: .82rem; }
.rows { border: 1px solid var(--line-soft); border-radius: 12px; overflow: hidden; }
.row { display: flex; gap: .85rem; align-items: center; padding: .6rem .8rem; background: var(--surface); }
.row + .row { border-top: 1px solid var(--line-soft); }
.row img { width: 40px; height: 60px; border-radius: 5px; object-fit: cover; background: var(--surface-2); flex: none; }
.row .main { flex: 1; min-width: 0; }
.row .t { font-weight: 600; }
.row .s { font-size: .8rem; color: var(--text-faint); }
.row .left { font-weight: 700; color: var(--accent); white-space: nowrap; font-size: .85rem; text-align: right; }
.row .left.due { color: var(--err); }
.tag { display: inline-block; font-size: .7rem; padding: 0 .4rem; border-radius: 5px; border: 1px solid var(--line-soft); color: var(--text-dim); margin-left: .3rem; vertical-align: 1px; }
.empty { color: var(--text-faint); padding: 1.2rem; text-align: center; border: 1px dashed var(--line-soft); border-radius: 12px; font-size: .9rem; }
details.why { margin-top: .25rem; font-size: .78rem; color: var(--text-dim); }
details.why summary { cursor: pointer; color: var(--text-faint); list-style: none; }
details.why summary::-webkit-details-marker { display: none; }
details.why summary:hover { color: var(--accent); }
.pill { display: inline-block; min-width: 1.4rem; text-align: center; border-radius: 6px; padding: 0 .3rem; margin-right: .2rem; font-weight: 700; font-size: .72rem; }
.pill.y { background: rgba(67,212,146,.15); color: var(--ok); }
.pill.n { background: rgba(255,107,107,.12); color: var(--err); }
.sec { margin: .45rem 0 0; padding-left: .6rem; border-left: 2px solid var(--line-soft); }
.sec .op { font-weight: 700; color: var(--text-faint); margin-right: .3rem; }
.rule { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: .72rem; word-break: break-word; }
.rule.y::before { content: "✓ "; color: var(--ok); }
.rule.n::before { content: "✗ "; color: var(--err); }
.rule.skip { opacity: .45; }
.rule.skip::before { content: "· "; }
.rule .note { color: var(--accent); }
.diff { margin-top: .9rem; }
.diff h4 { margin: 0 0 .4rem; font-size: .85rem; color: var(--text-dim); font-weight: 600; }
.addform { display: flex; gap: .5rem; margin-top: .7rem; flex-wrap: wrap; }
.addform select { background: var(--surface); color: var(--text); border: 1px solid var(--line-soft); border-radius: 9px; padding: .3rem .5rem; font-size: .82rem; max-width: 100%; }
@media (max-width: 760px) {
  .sub + .sub { display: none; }
  .swap { display: block; position: absolute; inset: -.4rem -.6rem; -webkit-tap-highlight-color: transparent; }
  .card { padding: 1.2rem 1.2rem 1.1rem; }
  .card .v { font-size: 1.05rem; }
  .stat { display: none; }
  .row { flex-wrap: wrap; }
  .row .main { flex-basis: calc(100% - 3.5rem); }
  .row .left { margin-left: calc(40px + .85rem); margin-right: auto; }
}
` + tabbarCSS + `</style>
</head>
<body>
<div class="topbar"><div class="bar">
<div class="titles">
<h1><a href="/cleanup">Cleanup</a></h1>
<div class="subs"><a class="sub" href="/calendar">Calendar</a><a class="sub" href="/history">History</a><a class="sub" href="/logs">Logs</a></div>
<a class="swap" href="/calendar" aria-hidden="true" tabindex="-1"></a>
</div>
{{if .Ran}}<div class="stat">Last run {{.LastRun}} ({{.Duration}}){{if .NextRun}} · next {{.NextRun}}{{end}}</div>{{end}}
{{if not .Off}}<form class="inline" method="post" action="/cleanup/run"><button type="submit">Run now</button></form>{{end}}
</div></div>
<main>
{{if .Off}}
<div class="empty">Cleanup is off: there is no <code>{{.ConfigPath}}</code>. See the README for its format.</div>
{{else}}
<div class="banner"><b>Shadow mode.</b> Collections are built and kept up to date, but nothing is deleted — items that are due just say so.</div>
{{if .Err}}<div class="banner err">Last run failed: {{.Err}}{{if .Cols}} — showing the run before it.{{end}}</div>{{end}}
{{if .MaintURL}}
  {{if .MaintErr}}<div class="banner err">Couldn't read Maintainerr for the comparison: {{.MaintErr}}</div>
  {{else if .Cols}}{{if .Agree}}<div class="banner ok"><b>Same as Maintainerr.</b> Every collection holds exactly what Maintainerr's does.</div>
  {{else}}<div class="banner warn"><b>{{.DiffCount}} {{plural .DiffCount "difference" "differences"}} from Maintainerr</b> — listed under each collection below.</div>{{end}}{{end}}
{{end}}
{{if not .Ran}}<div class="empty">The first run starts a minute after controllarr does.</div>{{end}}

{{if .Cols}}
<h2>Collections</h2>
<div class="cards">
{{range .Cols}}
<a class="card" href="#{{.Anchor}}">
  {{if .Backdrop}}<div class="bg" style="background-image:url('/history/poster?key={{.Backdrop}}')"></div>{{end}}
  <h3>{{.Name}}</h3>
  <p class="desc">{{.Description}}</p>
  <div class="grid">
    <div><div class="k">Library</div><div class="v">{{.Library}}</div></div>
    <div><div class="k">Media type</div><div class="v">{{.MediaType}}</div></div>
    <div><div class="k">Items</div><div class="v">{{.Count}}</div></div>
    <div><div class="k">Size</div><div class="v">{{.Size}}</div></div>
    <div><div class="k">Delete</div><div class="v">After {{.DeleteAfter}}d</div></div>
    <div><div class="k">Status</div><div class="v shadow">Shadow</div></div>
  </div>
</a>
{{end}}
</div>
{{end}}


{{range $c := .Cols}}
<section class="col" id="{{.Anchor}}">
<div class="colhead"><h2>{{.Name}}</h2><span class="meta">{{.Count}} {{plural .Count "item" "items"}} · {{.Size}} · {{if eq .Action "delete-show-if-empty"}}deletes the season, then the show once it's empty{{else if eq .MediaType "Seasons"}}deletes the season, keeps the show{{else}}deletes the movie{{end}} after {{.DeleteAfter}} days</span></div>
{{if .Items}}<div class="rows">
{{range .Items}}<div class="row">
  <img src="/history/poster?key={{.Key}}" alt="" loading="lazy">
  <div class="main">
    <div class="t">{{.Label}}{{if .Manual}}<span class="tag">added by hand</span>{{end}}{{if and (not .Match) (not .Manual)}}{{if .Transient}}<span class="tag">couldn't check this run</span>{{end}}{{end}}</div>
    <div class="s">In since {{.Added}}{{if .Size}} · {{.Size}}{{end}}</div>
    {{template "why" .}}
  </div>
  <div class="left {{if .Due}}due{{end}}">{{if .Due}}Due{{else}}{{.DaysLeft}} {{plural .DaysLeft "day" "days"}} left{{end}}</div>
  {{if .Manual}}<form class="inline" method="post" action="/cleanup/drop"><input type="hidden" name="key" value="{{.Key}}"><input type="hidden" name="c" value="{{$c.Name}}"><button>Take out</button></form>
  {{else}}<form class="inline" method="post" action="/cleanup/keep"><input type="hidden" name="key" value="{{.Key}}"><button title="Exclude from every collection, for good">Keep</button></form>{{end}}
</div>{{end}}
</div>{{else}}<div class="empty">Nothing in this collection.</div>{{end}}
{{if .Candidates}}<form class="addform" method="post" action="/cleanup/add"><input type="hidden" name="c" value="{{.Name}}">
<select name="key">{{range .Candidates}}<option value="{{.Key}}">{{.Label}}</option>{{end}}</select><button>Add by hand</button></form>{{end}}

{{if .HasMaint}}<div class="diff">
{{if not .MaintFound}}<h4>Maintainerr has no collection called “{{.Name}}”.</h4>
{{else if or .OnlyHere .OnlyMaint}}
{{if .OnlyHere}}<h4>Only here, not in Maintainerr</h4><div class="rows">{{range .OnlyHere}}<div class="row"><img src="/history/poster?key={{.Key}}" alt="" loading="lazy"><div class="main"><div class="t">{{.Label}}</div><div class="s">{{.Note}}</div>{{template "why" .}}</div></div>{{end}}</div>{{end}}
{{if .OnlyMaint}}<h4 style="margin-top:.8rem">Only in Maintainerr</h4><div class="rows">{{range .OnlyMaint}}<div class="row"><img src="/history/poster?key={{.Key}}" alt="" loading="lazy"><div class="main"><div class="t">{{.Label}}</div><div class="s">{{.Note}} · in Maintainerr since {{.InOther}}</div>{{template "why" .}}</div></div>{{end}}</div>{{end}}
{{end}}
</div>{{end}}
</section>
{{end}}

<section class="col" id="kept">
<div class="colhead"><h2>Kept</h2><span class="meta">never added to a collection</span></div>
{{if .Kept}}<div class="rows">{{range .Kept}}<div class="row"><img src="/history/poster?key={{.Key}}" alt="" loading="lazy"><div class="main"><div class="t">{{.Label}}</div><div class="s">Kept since {{.Added}}</div></div>
<form class="inline" method="post" action="/cleanup/unkeep"><input type="hidden" name="key" value="{{.Key}}"><button>Undo</button></form></div>{{end}}</div>
{{else}}<div class="empty">Nothing kept. “Keep” on an item takes it out of every collection for good.</div>{{end}}
</section>
{{end}}
</main>
` + tabbarHTML("/cleanup") + `</body>
</html>
{{define "why"}}{{if .Sections}}<details class="why"><summary>{{range $i, $s := .Sections}}<span class="pill {{if $s.Result}}y{{else}}n{{end}}">{{$i}}</span>{{end}} why</summary>
{{range $i, $s := .Sections}}<div class="sec"><span class="op">{{if $i}}{{$s.Op}}{{end}} §{{$i}}</span>{{if $s.Result}}true{{else}}false{{end}}
{{range $s.Rules}}<div class="rule {{if eq .Note "skipped"}}skip{{else if .Result}}y{{else}}n{{end}}">{{if .Op}}{{.Op}} {{end}}{{.Text}}{{if and .Note (ne .Note "skipped")}} <span class="note">({{.Note}})</span>{{end}}</div>{{end}}</div>{{end}}
</details>{{end}}{{end}}`))
