package main

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// A restart stays quiet; a real outage is alerted once, and so is its end.
func TestServiceOutage(t *testing.T) {
	oldDown, oldBack := alertDown, alertBack
	defer func() { alertDown, alertBack = oldDown, oldBack }()
	quiet := func(string, ...interface{}) {}
	for _, c := range []struct {
		outage     time.Duration
		down, back int
	}{{time.Minute, 0, 0}, {2 * time.Hour, 1, 1}} {
		synctest.Test(t, func(t *testing.T) {
			down, back := 0, 0
			alertDown, alertBack = func(string) { down++ }, func(string) { back++ }
			start := time.Now()
			try := func() error {
				if time.Since(start) < c.outage {
					return errors.New("refused")
				}
				return nil
			}
			s := service{name: "x", log: quiet, debug: quiet, url: func() string { return "u" }}
			s.waitUntilBack(try(), serviceAlertAfter, try)
			if down != c.down || back != c.back {
				t.Errorf("%s outage: %d down and %d back alerts, want %d and %d", c.outage, down, back, c.down, c.back)
			}
			if late := time.Since(start) - c.outage; late > serviceRetryMax {
				t.Errorf("%s outage: noticed the return %s late", c.outage, late)
			}
		})
	}
}
