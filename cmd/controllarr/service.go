package main

import (
	"fmt"
	"time"
)

// ── Is it still there? ────────────────────────────────────────────────────────
//
// Prowlarr, Plex and qBittorrent are each watched for as long as controllarr
// runs: at the start until they answer, then every serviceCheckEvery. One that
// stops answering is logged at once, and alerted when it's still gone a few
// tries later; so is its return. (Sonarr and Radarr: calReport in calendar.go.)

const (
	serviceCheckEvery = 5 * time.Minute
	serviceRetryMax   = 5 * time.Minute // while it's down
	// tries that fail before an outage is alerted, the first one included:
	// about 3½ minutes, so an update or a restart stays quiet
	serviceAlertAfter = 4
)

type service struct {
	name       string
	log, debug func(string, ...interface{})
	url        func() string
	check      func() error           // is it there?
	connect    func() (string, error) // the first contact; the string goes in the log
	started    func()                 // once, after the first contact
}

// watch never returns.
func (s service) watch() {
	var about string
	connect := func() (err error) { about, err = s.connect(); return }
	if err := startupProbe(connect); err != nil {
		s.waitUntilBack(err, alertAfterFailures, connect)
	}
	s.log("%s: connected — %s", s.name, about)
	if s.started != nil {
		go s.started()
	}
	for {
		time.Sleep(serviceCheckEvery)
		if err := s.check(); err != nil {
			s.waitUntilBack(err, serviceAlertAfter, s.check)
			s.log("%s: connected again", s.name)
		}
	}
}

// waitUntilBack tries until the service answers. err is the failure that
// brought it here, and counts as the first.
func (s service) waitUntilBack(err error, alertAfter int, try func() error) {
	s.log("%s: failed — %s: %v", s.name, s.url(), err)
	alerted := false
	for failed := 1; ; failed++ {
		if !alerted && failed >= alertAfter {
			alerted = true
			alertDown(fmt.Sprintf("%s: failed — %s: %v", s.name, s.url(), err))
		}
		wait := min(reconnectDelay(failed-1), serviceRetryMax)
		s.debug("%s: retrying in %s...", s.name, formatDuration(wait))
		time.Sleep(wait)
		if err = try(); err == nil {
			break
		}
		s.debug("%s: retry failed — %v", s.name, err)
	}
	if alerted {
		alertBack(fmt.Sprintf("%s: connected — %s", s.name, s.url()))
	}
}

// replaced in tests
var alertDown, alertBack = notifyError, notifyRecovered
