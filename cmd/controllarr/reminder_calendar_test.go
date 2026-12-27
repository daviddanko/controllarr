package main

import (
	"reflect"
	"testing"
	"time"
)

func TestGroupReminders(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.Local)
	day := func(d int) time.Time { return time.Date(2026, 12, d, 12, 0, 0, 0, time.Local) }
	show := remindTitle{Name: "Show", TV: true, What: "S03E05–E06"}
	movie := remindTitle{Name: "Movie", What: "Movie"}
	got := groupReminders([]comingReminder{{day(27), "Ann", movie}, {day(31), "Ann", show}, {day(31), "Bob", movie}, {day(31), "Bob", show}, {day(29), "Bob", movie}}, now)
	want := map[string]*reminderDay{
		"2026-12-29": {When: "Tue 29 Dec, 12:00", Movie: true, Rows: []reminderRow{{Name: "Movie", Users: "Bob"}}},
		"2026-12-31": {When: "Thu 31 Dec, 12:00", TV: true, Movie: true, Rows: []reminderRow{
			{Name: "Movie", Users: "Bob"}, {TV: true, Name: "Show", What: "S03E05–E06", Users: "Ann, Bob"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// downloaded this afternoon: the midday after the week, within the 8 days looked at
	if at := reminderNext(now, now); !at.Equal(time.Date(2027, 1, 4, 12, 0, 0, 0, time.Local)) || at.After(now.AddDate(0, 0, 8)) {
		t.Errorf("next: %v", at)
	}
}
