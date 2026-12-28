package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The desktop grid names a month once: above the first week, and above the
// week its 1st is in.
func TestMonthNamesAboveWeeks(t *testing.T) {
	testSettingsEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("[]")) }))
	defer srv.Close()
	c := *conf()
	c.SonarrURL = srv.URL
	setConf(c)
	now := time.Now()
	comingMu.Lock()
	old := comingReminders
	comingReminders = []comingReminder{{At: now.Add(time.Second), User: "Ann", Title: remindTitle{Name: "Film"}}} // or the page is just "Nothing scheduled"
	comingMu.Unlock()
	defer func() { comingMu.Lock(); comingReminders = old; comingMu.Unlock() }()

	rec := httptest.NewRecorder()
	handleCalendar(rec, httptest.NewRequest("GET", "/calendar?m=0", nil))
	const today = `<a class="now" href="/calendar">Today</a>`
	home := httptest.NewRecorder()
	handleCalendar(home, httptest.NewRequest("GET", "/calendar", nil))
	if !strings.Contains(rec.Body.String(), today) || strings.Contains(home.Body.String(), today) {
		t.Error("Today is a link on a month opened with the arrows, and only there")
	}
	var got []string
	for _, m := range regexp.MustCompile(`<span( class="other-month")? style="grid-column: \d">(\w+)</span>`).FindAllStringSubmatch(rec.Body.String(), -1) {
		got = append(got, m[2])
	}
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	var want []string
	if s := weekStart(first, time.Local); s.Day() != 1 {
		want = append(want, s.Format("January"))
	}
	want = append(want, first.Format("January"))
	if next := first.AddDate(0, 1, 0); next.Weekday() != time.Monday { // its week is still in this month's grid
		want = append(want, next.Format("January"))
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("got %v, want %v", got, want)
		}
	}
}
