package main

import (
	"fmt"
	"strings"
	"time"
)

func formatDuration(d time.Duration) string {
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 && m == 0 && s == 0 {
		return fmt.Sprintf("%dh", h)
	}
	if h > 0 && m > 0 && s == 0 {
		return fmt.Sprintf("%dh%dm", h, m)
	}
	if h == 0 && m > 0 && s == 0 {
		return fmt.Sprintf("%dm", m)
	}
	if h == 0 && m == 0 {
		return fmt.Sprintf("%ds", s)
	}
	return d.String()
}

func joinOrNone(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}

func withRetry(name string, logFn func(string, ...interface{}), fn func() error) {
	withRetryBackoff(name, logFn, []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second}, fn)
}

func withRetryBackoff(name string, logFn func(string, ...interface{}), backoff []time.Duration, fn func() error) {
	if err := fn(); err == nil {
		return
	}
	for i, wait := range backoff {
		if i < len(backoff)-1 {
			logFn("%s: retrying in %s...", name, formatDuration(wait))
		}
		time.Sleep(wait)
		if err := fn(); err == nil {
			logFn("%s: succeeded on retry %d", name, i+1)
			return
		} else if i == len(backoff)-1 {
			logFn("%s: gave up after %d retries: %v", name, len(backoff), err)
		}
	}
}

// ── Reconnect backoff ─────────────────────────────────────────────────────────

var reconnectBackoff = []time.Duration{
	30 * time.Second,
	1 * time.Minute,
	2 * time.Minute,
	5 * time.Minute,
	10 * time.Minute,
	30 * time.Minute,
	60 * time.Minute,
}

func reconnectDelay(attempt int) time.Duration {
	if attempt < len(reconnectBackoff) {
		return reconnectBackoff[attempt]
	}
	return reconnectBackoff[len(reconnectBackoff)-1]
}

// alertAfterFailures is how many consecutive failures (the initial detection
// plus retries) are required before an ntfy alert fires. A single blip that
// clears on the first retry stays silent; only a failure that survives one
// retry (~30s later, per reconnectBackoff) gets paged.
const alertAfterFailures = 2

// startupRetryDelays are the silent waits between startup connection attempts.
// After a host reboot controllarr often comes up before its neighbours are
// listening, so a first "connection refused" is expected and not worth
// logging. Only a failure that survives all of these is reported (and then
// handed to the normal reconnect loop).
var startupRetryDelays = []time.Duration{15 * time.Second, 30 * time.Second}

// startupProbe runs fn, retrying silently per startupRetryDelays. It returns
// nil on the first success, or the last error once every attempt failed.
func startupProbe(fn func() error) error {
	err := fn()
	for _, wait := range startupRetryDelays {
		if err == nil {
			return nil
		}
		time.Sleep(wait)
		err = fn()
	}
	return err
}
