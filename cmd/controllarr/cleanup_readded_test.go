package main

import (
	"testing"
	"time"
)

func TestWatchesCountFrom(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 12, 0, 0, 0, time.UTC) }
	by := []string{"friend"}
	for _, c := range []struct {
		name  string
		added time.Time
		f     itemFacts
		want  time.Time
	}{
		{"requested long before", day(20), itemFacts{Requesters: by, RequestDate: day(1)}, day(5)},
		{"requested within the 15 days", day(17), itemFacts{Requesters: by, RequestDate: day(10)}, day(10)},
		{"requested after it was added", day(17), itemFacts{Requesters: by, RequestDate: day(20)}, day(17)},
		{"not requested", day(17), itemFacts{}, day(17)},
		{"followed, no request of its own", day(17), itemFacts{Requesters: by, RequestDate: time.Unix(0, 0), Followed: true}, day(17)},
	} {
		if got := watchesCountFrom(c.added.Unix(), &c.f); got != c.want.Unix() {
			t.Errorf("%s: counts from %s, want %s", c.name, time.Unix(got, 0).UTC(), c.want)
		}
	}
}
