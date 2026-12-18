package main

import (
	"testing"
	"time"
)

func TestCuDaysLeftCountsCalendarDays(t *testing.T) {
	loc := time.Local
	added := time.Date(2026, 12, 17, 8, 2, 0, 0, loc)
	due := added.Add(30 * 24 * time.Hour) // Sat 16 Jan 08:02
	cases := []struct {
		now  time.Time
		want int
	}{
		{time.Date(2026, 12, 17, 9, 0, 0, 0, loc), 30},
		{time.Date(2026, 12, 18, 7, 5, 0, 0, loc), 29}, // under a day in, but a new day
		{time.Date(2027, 1, 15, 23, 59, 0, 0, loc), 1},
		{time.Date(2027, 1, 16, 7, 0, 0, 0, loc), 0},
	}
	for _, c := range cases {
		if got := cuDaysLeft(due, c.now); got != c.want {
			t.Errorf("now %s: got %d, want %d", c.now, got, c.want)
		}
	}
}

func TestCleanupLastRunSurvivesRestart(t *testing.T) {
	oldDir, oldLast := cleanupDir, cleanupLast
	t.Cleanup(func() { cleanupDir, cleanupLast = oldDir, oldLast })
	cleanupDir = t.TempDir()
	at := time.Now().Add(-time.Hour).Round(time.Second)
	run := &cleanupRun{
		At:       at,
		Duration: 1001 * time.Millisecond,
		Snap:     &cleanupSnapshot{Taken: at, Movies: []*cleanupItem{{Key: "42", Kind: "movie", Title: "Dune", Size: 5 << 30}}},
		Evals: map[string]map[string]evalResult{"movies": {"42": {Match: true, Sections: []sectionTrace{{Label: "x", Result: true,
			Rules: []ruleTrace{{Text: "a", Result: true}}}}}}},
		Maint: map[string]*maintainerrCollection{"movies": {Keys: map[string]time.Time{"42": at}}},
	}
	cleanupSaveLast(run)
	cleanupLast = nil
	cleanupLoadLast()
	got := cleanupLast
	if got == nil || got.Snap == nil || len(got.Snap.Movies) != 1 || got.Snap.Movies[0].Size != 5<<30 {
		t.Fatalf("snapshot not restored: %+v", got)
	}
	if !got.At.Equal(at) || got.Duration != run.Duration {
		t.Errorf("times not restored: %v %v", got.At, got.Duration)
	}
	if !got.Evals["movies"]["42"].Match || len(got.Evals["movies"]["42"].Sections[0].Rules) != 1 {
		t.Errorf("evals not restored: %+v", got.Evals)
	}
	if _, ok := got.Maint["movies"].Keys["42"]; !ok {
		t.Errorf("maintainerr not restored")
	}
}
