package main

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"time"
)

// formatDuration spells out the parts that aren't zero: 1h 41m, 2m 30s, 24h, 0s.
func formatDuration(d time.Duration) string {
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	var parts []string
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	if s > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
	}
	return strings.Join(parts, " ")
}

// plural spells out a count with its noun: 1 indexer, 3 indexers.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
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
			logFn("%s: gave up after %d retries — %v", name, len(backoff), err)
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
// tried again until it clears, see service.go).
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

// orNone is s, or "none" when it's empty (for log lines).
func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// clientGone says a write failed only because the browser hung up mid-page
// (closed tab, reload, a script reading part of it): nothing to log.
func clientGone(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}
