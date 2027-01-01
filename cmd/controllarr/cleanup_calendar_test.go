package main

import (
	"html/template"
	"strings"
	"testing"
	"time"
)

func TestDeletionsByDay(t *testing.T) {
	setupDeleteTest(t, &fakeArrs{})
	oldOn, oldLast, oldCols := cleanupOn, cleanupLast, cleanupCols
	t.Cleanup(func() { cleanupOn, cleanupLast, cleanupCols = oldOn, oldLast, oldCols })
	c := *conf()
	c.CleanupTime, c.CleanupDelete = timeOfDay{1, 0}, true
	setConf(c)
	at := func(d, h, s int) time.Time { return time.Date(2026, 6, d, h, 0, s, 0, time.Local) }
	now := at(10, 15, 0)
	dune := &cleanupItem{Key: "42", Kind: "movie", Title: "Dune", Year: 2021, Size: 3 << 30}
	wire := func(key string, n int) *cleanupItem {
		return &cleanupItem{Key: key, Kind: "season", Title: "The Wire", Season: n, ShowKey: "500", Size: 1 << 30}
	}
	cleanupOn = true
	cleanupCols = []*cleanupCollection{{ID: "movies", DeleteAfterDays: 5}, {ID: "tv", DeleteAfterDays: 5, Seasons: true}}
	cleanupLast = &cleanupRun{Snap: &cleanupSnapshot{Movies: []*cleanupItem{dune}, Seasons: []*cleanupItem{wire("501", 1), wire("502", 2), wire("503", 3)}}}
	cleanupState.Collections["movies"] = map[string]*cleanupEntry{"42": {Added: at(7, 1, 3)}} // queued by a run: goes with the 12th's
	cleanupState.Collections["tv"] = map[string]*cleanupEntry{
		"501": {Added: at(7, 14, 0)}, // by hand in the afternoon: the run after it's due
		"502": {Added: at(1, 1, 0)},  // overdue: the next run
	}
	keepDeletion(wire("503", 3), at(9, 1, 0))
	cleanupSaveState()
	cleanupState = cleanupStateFile{}
	cleanupLoadState() // a restart

	days := deletionsByDay(now)
	got := map[string]string{}
	for k, d := range days {
		for _, r := range d.Rows {
			got[k] += r.Name + " " + r.What + " " + r.Size
			if r.Done {
				got[k] += " done"
			}
		}
	}
	want := map[string]string{"2026-06-09": "The Wire Season 3 1.0 GB done", "2026-06-11": "The Wire Season 2 1.0 GB",
		"2026-06-12": "Dune Movie 3.0 GB", "2026-06-13": "The Wire Season 1 1.0 GB"}
	if len(got) != len(want) {
		t.Errorf("got %v", got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %q, want %q", k, got[k], w)
		}
	}
	tmpl := template.Must(template.New("").Parse(deletionHTML))
	for day, deleted := range map[string]bool{"2026-06-09": true, "2026-06-12": false} {
		var b strings.Builder
		if err := tmpl.Execute(&b, days[day]); err != nil || strings.Contains(b.String(), `>DELETED<`) != deleted || strings.Contains(b.String(), `fill="currentColor"`) != deleted {
			t.Errorf("%s: %v %s", day, err, b.String())
		}
	}

	c.CleanupDelete = false // shadow mode: only what was deleted
	setConf(c)
	if days = deletionsByDay(now); len(days) != 1 || days["2026-06-09"] == nil {
		t.Errorf("shadow mode: %v", days)
	}
}

// Off on /settings: the icons go, and come back.
func TestCalendarIconSettings(t *testing.T) {
	dir := testSettingsEnv(t)
	oldOn := cleanupOn
	t.Cleanup(func() { cleanupOn = oldOn })
	cleanupOn = true
	c := *conf()
	if !c.CalendarReminders || !c.CalendarCleanup {
		t.Fatal("not on by default")
	}
	c.SeerrURL = "http://seerr"
	setConf(c)
	errs, changed := saveSettings(func(key string) (string, bool) { return "false", strings.HasPrefix(key, "calendar.") })
	if f := readSaved(t, dir); len(errs) > 0 || len(changed) != 2 || f.Calendar.ReminderIcons || f.Calendar.CleanupIcons || conf().CalendarReminders || conf().CalendarCleanup {
		t.Errorf("errs %v, changed %v, file %+v", errs, changed, f.Calendar)
	}
}
