package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestIsUnregistered(t *testing.T) {
	dht := QbitTrackerEntry{URL: "** [DHT] **", Status: 2}
	gone := QbitTrackerEntry{URL: "https://a", Status: 5, Message: "Unregistered torrent"}
	for name, c := range map[string]struct {
		in   []QbitTrackerEntry
		want bool
	}{
		"none":                  {nil, false},
		"only tracker says so":  {[]QbitTrackerEntry{dht, gone}, true},
		"another works":         {[]QbitTrackerEntry{gone, {URL: "https://b", Status: 2}}, false},
		"another not heard yet": {[]QbitTrackerEntry{gone, {URL: "https://b", Status: 1}}, false},
		"another is down":       {[]QbitTrackerEntry{gone, {URL: "https://b", Status: 6, Message: "timed out"}}, true},
		"just down":             {[]QbitTrackerEntry{{URL: "https://a", Status: 4, Message: "timed out"}}, false},
	} {
		if got := isUnregistered(c.in); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// One bad answer deletes nothing, the same on a later run does; a good one in
// between starts it over. A torrent at its limit goes at once.
func TestQbitMaintenance(t *testing.T) {
	const bad = `[{"url":"https://a","status":5,"msg":"unregistered torrent"}]`
	const good = `[{"url":"https://a","status":2,"msg":""}]`
	for _, inList := range []bool{true, false} { // false: qBittorrent before 5.1
		trackers, ratio := bad, 0.0
		var deleted []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/torrents/info":
				extra := ""
				if inList {
					extra = `,"trackers":` + trackers
				}
				fmt.Fprintf(w, `[{"hash":"h","name":"n","ratio":%g%s}]`, ratio, extra)
			case "/api/v2/torrents/trackers":
				if inList {
					t.Error("asked for trackers it already had")
				}
				fmt.Fprint(w, trackers)
			case "/api/v2/torrents/delete":
				deleted = append(deleted, r.FormValue("hashes"))
			}
		}))
		old := *conf()
		c := old
		c.QbitURL, c.QbitMaxRatio, c.QbitMaxSeedDays = srv.URL, 2, 30
		setConf(c)
		clear(qbitUnregistered)
		run := func(want int, when string) {
			t.Helper()
			if _, err := runQbitMaintenance(); err != nil {
				t.Fatal(err)
			}
			if len(deleted) != want {
				t.Fatalf("in list %v, %s: deleted %v", inList, when, deleted)
			}
		}
		later := func() {
			for h, at := range qbitUnregistered {
				qbitUnregistered[h] = at.Add(-4 * time.Hour)
			}
		}
		run(0, "first time")
		run(0, "right after")
		later()
		trackers = good
		run(0, "fine again")
		trackers = bad
		run(0, "first time again")
		later()
		run(1, "confirmed")
		if !slices.Equal(deleted, []string{"h"}) {
			t.Errorf("deleted %v", deleted)
		}
		trackers, ratio = good, 2.5
		run(2, "ratio reached")
		srv.Close()
		setConf(old)
		clear(qbitUnregistered)
	}
}
