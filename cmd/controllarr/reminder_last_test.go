package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// every reminder from the download on, looked at each midday like the real thing
func remindersOver(t *testing.T, days int, added time.Time, tv bool, fates map[string]remindFate, items []remindItem) (out []string) {
	t.Helper()
	r := seerrTVReq{Type: "movie", Status: 5, RequestedBy: seerrUser{ID: 2}}
	lib := remindLibrary{"movie:1": {"m"}, "tv:1": {"s"}}
	if tv {
		r.Type = "tv"
		for n := 1; n <= 2; n++ {
			r.Seasons = append(r.Seasons, struct {
				SeasonNumber int `json:"seasonNumber"`
			}{n})
		}
	}
	r.Media.TmdbID = 1
	from := reminderSlot(added)
	for range days {
		to := from.AddDate(0, 0, 1)
		titles, err := waitingTitles([]seerrTVReq{r}, 2, nil, fates, lib, func(string) ([]remindItem, error) { return items, nil }, from, to)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range titles {
			s := fmt.Sprintf("%d %s", int(x.At.Sub(added).Hours()/24), x.What)
			if !x.Leaves.IsZero() {
				s += " last"
			}
			out = append(out, s)
		}
		from = to
	}
	return out
}

func TestRemindersUntilDeleted(t *testing.T) {
	added := time.Date(2027, 1, 1, 9, 0, 0, 0, time.Local)
	goes := func(queued, leaves int) remindFate {
		run := func(n int) time.Time { return time.Date(2027, 1, 1+n, 1, 0, 0, 0, time.Local) }
		return remindFate{Leaves: run(leaves), Last: lastReminder(run(queued), run(leaves))}
	}
	movie := []remindItem{{Key: "m", AddedAt: added.Unix()}}
	show := []remindItem{{Season: 1, Episode: 1, SeasonKey: "a", AddedAt: added.Unix()}, {Season: 2, Episode: 1, SeasonKey: "b", AddedAt: added.Unix()}}
	for _, c := range []struct {
		name  string
		tv    bool
		fates map[string]remindFate
		want  []string
	}{
		{"movie", false, map[string]remindFate{"m": goes(31, 61)}, []string{"7 Movie", "14 Movie", "28 Movie", "57 Movie last"}},
		{"movie that stays", false, nil, []string{"7 Movie", "14 Movie", "28 Movie"}},
		{"kept movie", false, map[string]remindFate{"m": {Kept: true}}, nil},
		{"both seasons", true, map[string]remindFate{"a": goes(16, 31), "b": goes(16, 31)},
			[]string{"7 Season 1, Season 2", "14 Season 1, Season 2", "21 Season 1, Season 2", "27 Season 1, Season 2 last"}},
		{"one kept", true, map[string]remindFate{"a": goes(16, 32), "b": {Kept: true}},
			[]string{"7 Season 1", "14 Season 1", "21 Season 1", "28 Season 1 last"}},
		{"one later", true, map[string]remindFate{"a": goes(16, 31), "b": goes(23, 38)},
			[]string{"7 Season 1, Season 2", "14 Season 1, Season 2", "21 Season 1, Season 2", "27 Season 1 last", "28 Season 2", "34 Season 2 last"}},
	} {
		items := movie
		if c.tv {
			items = show
		}
		if got := remindersOver(t, 70, added, c.tv, c.fates, items); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// a one-day queue: the first midday there is; none if it's gone before
	q := time.Date(2027, 1, 5, 1, 0, 0, 0, time.Local)
	if at := lastReminder(q, q.AddDate(0, 0, 1)); !at.Equal(time.Date(2027, 1, 5, 12, 0, 0, 0, time.Local)) {
		t.Errorf("short queue: %v", at)
	}
	if at := lastReminder(q, q.Add(time.Hour)); !at.IsZero() {
		t.Errorf("no time: %v", at)
	}
	if f := fateOf(map[string]remindFate{"m": goes(31, 61)}, []string{"m", "other"}); !f.Leaves.IsZero() {
		t.Error("a copy stays, yet it's leaving")
	}
}

func TestLastReminderEmail(t *testing.T) {
	m := &seerrMail{appTitle: "Seerr"}
	u := seerrUser{DisplayName: "Ann"}
	last := remindTitle{What: "Movie", Leaves: time.Date(2027, 2, 14, 1, 0, 0, 0, time.Local)}
	film, other := &seerrShow{Name: "Film"}, &seerrShow{Name: "Other"}
	one := buildReminderEmail(m, u, []remindTitle{last}, []*seerrShow{film})
	if one.Subject != "Last chance to watch Film" || !strings.Contains(one.Text, "there until Saturday 13 February:") || strings.Count(one.HTML, "Saturday 13 February") != 2 {
		t.Errorf("one: %q\n%s", one.Subject, one.Text)
	}
	two := buildReminderEmail(m, u, []remindTitle{last, last}, []*seerrShow{film, other})
	if two.Subject != "Last chance to watch 2 titles you requested" {
		t.Errorf("two: %q", two.Subject)
	}
	mixed := buildReminderEmail(m, u, []remindTitle{last, {What: "Movie"}}, []*seerrShow{film, other})
	if mixed.Subject != "Reminder: 2 titles you requested are ready to watch, 1 leaving soon" || strings.Count(mixed.HTML, "Available until ") != 1 {
		t.Errorf("mixed: %q", mixed.Subject)
	}
	if dir := os.Getenv("EMAIL_PREVIEW"); dir != "" {
		for n, e := range map[string]epEmail{"one": one, "two": two, "mixed": mixed} {
			os.WriteFile(dir+"/"+n+".html", []byte(e.HTML), 0644)
		}
	}
}

func TestRemindFates(t *testing.T) {
	oldConf, oldOn, oldCols, oldState := *conf(), cleanupOn, cleanupCols, cleanupState
	defer func() { setConf(oldConf); cleanupOn, cleanupCols, cleanupState = oldOn, oldCols, oldState }()
	queued := time.Date(2027, 1, 16, 1, 0, 6, 0, time.Local)
	cleanupOn = true
	cleanupCols = []*cleanupCollection{{ID: "tv", Seasons: true, DeleteAfterDays: 15}}
	cleanupState = cleanupStateFile{
		Collections: map[string]map[string]*cleanupEntry{"tv": {"a": {Added: queued}}},
		Excluded:    map[string]*cleanupExclusion{"b": {}},
	}
	c := Config{CleanupDelete: true}
	c.CleanupTime.hour = 1
	setConf(c)
	f := remindFates()
	if a := f["a"]; !a.Leaves.Equal(time.Date(2027, 1, 31, 1, 0, 0, 0, time.Local)) || !a.Last.Equal(time.Date(2027, 1, 27, 12, 0, 0, 0, time.Local)) || !f["b"].Kept {
		t.Errorf("%+v", f)
	}
	c.CleanupDelete = false // nothing is deleted: no last ones, kept is still kept
	setConf(c)
	if f := remindFates(); len(f) != 1 || !f["b"].Kept {
		t.Errorf("shadow mode: %+v", f)
	}
}
