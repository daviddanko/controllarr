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
	show := remindTitle{Name: "Show", TV: true, What: "S03E05–E06"}
	codes := []reminderCode{{First: "3x05", Last: "3x06", LastKind: "finale"}}
	movie := remindTitle{Name: "Movie", What: "Movie"}
	got := groupReminders([]comingReminder{{At: day(27), User: "Ann", Title: movie}, {At: day(31), User: "Ann", Title: show, Codes: codes}, {At: day(31), User: "Bob", Title: movie}, {At: day(31), User: "Bob", Title: show, Codes: codes}, {At: day(29), User: "Bob", Title: movie}},
		[]comingReminder{{At: day(24), User: "Ann", Title: movie}}, now)
	want := map[string]*reminderDay{
		"2026-12-24": {When: "Thu 24 Dec, 12:00", Sent: true, Movie: true, Rows: []reminderRow{{Name: "Movie", Users: "Ann"}}},
		"2026-12-29": {When: "Tue 29 Dec, 12:00", Movie: true, Rows: []reminderRow{{Name: "Movie", Users: "Bob"}}},
		"2026-12-31": {When: "Thu 31 Dec, 12:00", TV: true, Movie: true, Rows: []reminderRow{
			{Name: "Movie", Users: "Bob"}, {TV: true, Name: "Show", What: "S03E05–E06", Codes: codes, Users: "Ann, Bob"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// downloaded this afternoon: the midday after the week, within the 8 days looked at
	if at := reminderNext(now, now); !at.Equal(time.Date(2027, 1, 4, 12, 0, 0, 0, time.Local)) || at.After(now.AddDate(0, 0, 8)) {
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
	if len(d) != 1 || day == nil || !day.Sent || len(day.Rows) != 2 || day.Rows[1].Codes[0].First != "3x05" {
		t.Errorf("got %+v", day)
	}
	// something still to come that day: not green yet
	later := []comingReminder{{At: now.Add(time.Second), User: "Bob", Title: remindTitle{Name: "Film"}}}
	if day := groupReminders(later, sentReminders, now)[later[0].At.Format("2006-01-02")]; day.Sent {
		t.Error("green with one still to come")
	}
	var b strings.Builder
	if err := template.Must(template.New("").Parse(reminderHTML)).Execute(&b, day); err != nil || !strings.Contains(b.String(), `class="rem sent"`) || strings.Contains(b.String(), "mc-t") {
		t.Errorf("%v: %s", err, b.String())
	}
}
