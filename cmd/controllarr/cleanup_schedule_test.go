package main

import (
	"testing"
	"time"
)

func TestCleanupSchedule(t *testing.T) {
	c := *conf()
	c.CleanupTime = timeOfDay{1, 0}
	setConf(c)
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.Local) }

	for _, tc := range []struct{ now, want time.Time }{
		{at(18, 0, 30), at(18, 1, 0)},
		{at(18, 1, 0), at(19, 1, 0)},
		{at(18, 15, 0), at(19, 1, 0)},
	} {
		if got := cleanupNext(tc.now); !got.Equal(tc.want) {
			t.Errorf("next after %v = %v, want %v", tc.now, got, tc.want)
		}
	}
	for _, tc := range []struct {
		last, now time.Time
		missed    bool
	}{
		{at(18, 1, 0), at(18, 15, 0), false},  // ran today
		{at(17, 1, 0), at(18, 0, 30), false},  // before today's time, yesterday's ran
		{at(17, 1, 0), at(18, 15, 0), true},   // down at 01:00 today
		{at(16, 1, 0), at(18, 0, 30), true},   // yesterday's missed
		{at(18, 14, 0), at(18, 15, 0), false}, // Run now counts too
	} {
		if got := cleanupMissed(tc.last, tc.now); got != tc.missed {
			t.Errorf("missed(last %v, now %v) = %v, want %v", tc.last, tc.now, got, tc.missed)
		}
	}
}
