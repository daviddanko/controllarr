package main

import (
	"slices"
	"strings"
	"time"
)

// ── Cleanup on the calendar ───────────────────────────────────────────────────
//
// A small bin on the day something is deleted, next to the reminders'
// envelope: what Cleanup will delete, and what it did (kept in state.json).
// In shadow mode nothing will be, so only past deletions show.

// cleanupDeletion is one movie or season that was deleted.
type cleanupDeletion struct {
	At    time.Time `json:"at"`
	Key   string    `json:"key"` // Plex key of the movie or the show, for the poster
	Title string    `json:"title"`
	Year  int       `json:"year,omitempty"`
	What  string    `json:"what,omitempty"` // "Season 2"; nothing for a movie
	Size  int64     `json:"size,omitempty"`
}

func deletionOf(it *cleanupItem, at time.Time) cleanupDeletion {
	d := cleanupDeletion{At: at, Key: it.Key, Title: it.Title, Year: it.Year, What: seasonTag(it), Size: it.Size}
	if it.Kind == "season" {
		d.Key = it.ShowKey
	}
	return d
}

// keepDeletion remembers a deletion; the caller holds cleanupMu and saves.
func keepDeletion(it *cleanupItem, at time.Time) {
	kept := slices.DeleteFunc(cleanupState.Deleted, func(d cleanupDeletion) bool { return at.Sub(d.At) > epSentKeepFor })
	cleanupState.Deleted = append(kept, deletionOf(it, at))
}

// deletionDay is what one day's bin tells.
type deletionDay struct {
	When      string // "Thu 31 Dec"
	TV, Movie bool   // for the Shows/Movies filter
	Rows      []deletionRow
}

type deletionRow struct {
	TV                       bool
	Name, What, Size, Poster string
	Done                     bool
}

// AllDone: everything that day is deleted, nothing is still to come.
func (d *deletionDay) AllDone() bool {
	return !slices.ContainsFunc(d.Rows, func(r deletionRow) bool { return !r.Done })
}

// cleanupRunFor is the daily run that deletes something due at due. An item is
// queued by a run, a moment after the time set, hence the minute's slack.
func cleanupRunFor(due, now time.Time) time.Time {
	if due = due.Add(-time.Minute); due.Before(now) {
		due = now
	}
	return cleanupNext(due.In(now.Location()))
}

// deletionsByDay are the deletions done and still to come, by day ("2006-01-02").
func deletionsByDay(now time.Time) map[string]*deletionDay {
	days := map[string]*deletionDay{}
	if !cleanupOn {
		return days
	}
	add := func(d cleanupDeletion, done bool) {
		at := d.At.In(now.Location())
		key := at.Format("2006-01-02")
		day := days[key]
		if day == nil {
			day = &deletionDay{When: at.Format("Mon 2 Jan")}
			days[key] = day
		}
		row := deletionRow{TV: d.What != "", Name: d.Title, What: d.What, Done: done,
			Poster: reminderPoster(remindTitle{Name: d.Title, TV: d.What != "", Key: d.Key, Year: d.Year})}
		if row.TV {
			day.TV = true
		} else {
			day.Movie, row.What = true, "Movie"
		}
		if d.Size > 0 {
			row.Size = humanSize(d.Size)
		}
		day.Rows = append(day.Rows, row)
	}

	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	for _, d := range cleanupState.Deleted {
		add(d, true)
	}
	if conf().CleanupDelete && cleanupLast != nil && cleanupLast.Snap != nil {
		for _, col := range cleanupCols {
			for key, e := range cleanupState.Collections[col.ID] {
				if it := cleanupLast.Snap.find(key); it != nil {
					add(deletionOf(it, cleanupRunFor(dueAt(e, col), now)), false)
				}
			}
		}
	}
	for _, d := range days {
		slices.SortFunc(d.Rows, func(a, b deletionRow) int {
			return strings.Compare(a.Name+"\x00"+a.What, b.Name+"\x00"+b.What)
		})
	}
	return days
}

// deletionHTML sits in the day's heading like the envelope, filled in once all
// of it is deleted, with the same card.
const deletionHTML = `<button type="button" class="rem{{if .TV}} r-tv{{end}}{{if .Movie}} r-movie{{end}}" aria-label="Cleanup, {{.When}}{{if .AllDone}}, deleted{{end}}"><svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">{{if .AllDone}}<path fill="currentColor" d="M6.3 7.5l.9 10.6a2.6 2.6 0 0 0 2.6 2.4h4.4a2.6 2.6 0 0 0 2.6-2.4l.9-10.6z"/><path d="M4.5 5.5h15M9.5 5V3.5h5V5"/>{{else}}<path d="M4.5 6.5h15M9 6.5V5.2a1.7 1.7 0 0 1 1.7-1.7h2.6A1.7 1.7 0 0 1 15 5.2v1.3M6.3 6.5l.9 11.6a2.6 2.6 0 0 0 2.6 2.4h4.4a2.6 2.6 0 0 0 2.6-2.4l.9-11.6"/>{{end}}</svg><template><div class="rm-l">{{range .Rows}}<div class="{{if .TV}}tv{{else}}movie{{end}}"><span class="rm-p">{{if .Poster}}<img src="{{.Poster}}" alt="">{{end}}</span><div><b>{{.Name}}</b>
<div class="rm-w">{{if .TV}}<span class="rm-c">{{.What}}</span>{{else}}{{.What}}{{end}}</div>
<div class="rm-u rm-d"><span class="nw">{{.Size}}</span>{{if .Done}}<span class="rm-del">DELETED</span>{{end}}</div></div></div>{{end}}</div></template></button>`
