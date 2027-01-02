package main

import (
	"html/template"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGroupReminders(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.Local)
	day := func(d int) time.Time { return time.Date(2026, 12, d, 12, 0, 0, 0, time.Local) }
	show := remindTitle{Name: "Show", TV: true, What: "S03E05–E06", Key: "7"}
	sp, mp := "/history/poster?key=7&show=Show&v="+posterVersion, "/history/poster?key=8&movie=Movie&v="+posterVersion+"&year=1966"
	codes := []reminderCode{{First: "3x05", Last: "3x06", LastKind: "finale"}}
	movie := remindTitle{Name: "Movie", What: "Movie", Key: "8", Year: 1966}
	got := groupReminders([]comingReminder{{At: day(27), User: "Ann", Title: movie}, {At: day(31), User: "Ann", Title: show, Codes: codes}, {At: day(31), User: "Bob", Title: movie}, {At: day(31), User: "Bob", Title: show, Codes: codes}, {At: day(29), User: "Bob", Title: movie}},
		[]comingReminder{{At: day(24), User: "Ann", Title: movie}}, now)
	want := map[string]*reminderDay{
		"2026-12-24": {When: "Thu 24 Dec, 12:00", Movie: true, Rows: []reminderRow{{Name: "Movie", Users: []reminderUser{{"Ann", true}}, Poster: mp}}},
		"2026-12-29": {When: "Tue 29 Dec, 12:00", Movie: true, Rows: []reminderRow{{Name: "Movie", Users: []reminderUser{{"Bob", false}}, Poster: mp}}},
		"2026-12-31": {When: "Thu 31 Dec, 12:00", TV: true, Movie: true, Rows: []reminderRow{
			{Name: "Movie", Users: []reminderUser{{"Bob", false}}, Poster: mp}, {TV: true, Name: "Show", What: "S03E05–E06", Codes: codes, Users: []reminderUser{{"Ann", false}, {"Bob", false}}, Poster: sp}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// downloaded this afternoon: the midday after the week, within the 8 days looked at
	if at := reminderNext(now, now, false); !at.Equal(time.Date(2027, 1, 4, 12, 0, 0, 0, time.Local)) || at.After(now.AddDate(0, 0, 8)) {
		t.Errorf("next: %v", at)
	}
}

func TestReminderCodes(t *testing.T) {
	finales := map[[2]int]string{{3, 6}: "season"}
	for what, want := range map[string][]reminderCode{
		"S03E05–E06":         {{First: "3x05", Last: "3x06", LastKind: "finale"}},
		"S03E06":             {{First: "3x06", FirstKind: "finale"}},
		"S03E01, S03E03–E04": {{First: "3x01", FirstKind: "premiere"}, {First: "3x03", Last: "3x04"}},
		"Season 2, S03E05":   {{First: "Season 2"}, {First: "3x05"}},
	} {
		if got := reminderCodes(what, finales); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v", what, got)
		}
	}
}

func TestSentReminders(t *testing.T) {
	oldLog, oldSent, oldPath, oldConf := logFilePath, sentReminders, sentRemindPath, conf()
	defer func() {
		logFilePath, sentReminders, sentRemindPath = oldLog, oldSent, oldPath
		setConf(*oldConf)
	}()
	setConf(Config{})
	logFilePath = filepath.Join(t.TempDir(), "x.log")
	setupSentReminders()
	now := time.Now()
	keepSentReminder("Old", []remindTitle{{Name: "Gone", What: "Movie"}}, now.Add(-epSentKeepFor-time.Hour))
	keepSentReminder("Ann", []remindTitle{{Name: "Show", TV: true, What: "S03E05"}, {Name: "Film", What: "Movie"}}, now)
	setupSentReminders() // a restart
	d := groupReminders(nil, sentReminders, now)
	day := d[now.Format("2006-01-02")]
	if len(d) != 1 || day == nil || len(day.Rows) != 2 || !day.Rows[0].Users[0].Sent || day.Rows[1].Codes[0].First != "3x05" {
		t.Errorf("got %+v", day)
	}
	if !day.AllDone() {
		t.Error("all sent, not marked done")
	}
	// someone else's is still to come that day: only Ann's line says SENT
	later := []comingReminder{{At: now.Add(time.Second), User: "Bob", Title: remindTitle{Name: "Film"}}}
	if day = groupReminders(later, sentReminders, now)[now.Format("2006-01-02")]; !reflect.DeepEqual(day.Rows[0].Users, []reminderUser{{"Ann", true}, {"Bob", false}}) && now.Add(time.Second).Day() == now.Day() {
		t.Errorf("users %+v", day.Rows[0].Users)
	}
	if now.Add(time.Second).Day() == now.Day() && day.AllDone() {
		t.Error("Bob's is still to come, marked done")
	}
	var b strings.Builder
	if err := template.Must(template.New("").Parse(reminderHTML)).Execute(&b, day); err != nil || !strings.Contains(b.String(), `Ann</span></span><span class="rm-sent">SENT<`) || !strings.Contains(b.String(), `Bob</span></span></div>`) {
		t.Errorf("%v: %s", err, b.String())
	}
}
