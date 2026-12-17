package main

import (
	"testing"
	"time"
)

func TestDurationsAreSpaced(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                          "0s",
		30 * time.Second:           "30s",
		5 * time.Minute:            "5m",
		150 * time.Second:          "2m 30s",
		24 * time.Hour:             "24h",
		101 * time.Minute:          "1h 41m",
		time.Hour + 61*time.Second: "1h 1m 1s",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", d, got, want)
		}
	}
	for m, want := range map[int64]string{0: "0m", 48: "48m", 60: "1h 0m", 101: "1h 41m"} {
		if got := fmtRuntime(m * 60000); got != want {
			t.Errorf("fmtRuntime(%d min) = %q, want %q", m, got, want)
		}
	}
}
