package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// watcherPlex serves /status/sessions and counts how often it's read.
func watcherPlex(t *testing.T) (list *string, reads *int) {
	t.Helper()
	list, reads = new(string), new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status/sessions" {
			*reads++
			fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[%s]}}`, *list)
		}
	}))
	oldCfg, oldPath, oldActive, oldTC := *conf(), historyPath, historyActive, transcodeStates
	t.Cleanup(func() {
		srv.Close()
		setConf(oldCfg)
		historyPath, historyActive, transcodeStates = oldPath, oldActive, oldTC
	})
	c := *conf()
	c.PlexURL, c.PlexToken, c.PlexHistory, c.NtfyURL = srv.URL, "x", true, ""
	setConf(c)
	historyActive, transcodeStates = map[string]*activePlay{}, map[string]*transcodeState{}
	historyPath = filepath.Join(t.TempDir(), "plays.jsonl")
	return list, reads
}

func streamJSON(key string, offset int64, extra string) string {
	return fmt.Sprintf(`{"sessionKey":%q,"ratingKey":"7","type":"movie","title":"Heat","year":1995,"duration":3600000,"viewOffset":%d,"User":{"id":"1","title":"me"},"Player":{"machineIdentifier":"tv","title":"TV","state":"playing"},"Session":{"id":"a"}%s}`, key, offset, extra)
}

// run plays out time a second at a time, doing what's due.
func (w *streamWatcher) run(from time.Time, secs int, each func(sec int, now time.Time)) time.Time {
	now := from
	for i := range secs {
		now = from.Add(time.Duration(i) * time.Second)
		each(i, now)
		if at, ok := w.next(true); ok && !now.Before(at) {
			w.tick(now, true)
		}
	}
	return now
}

func TestWatcherAsksPlexOnlyWhenNeeded(t *testing.T) {
	list, reads := watcherPlex(t)
	w := newStreamWatcher()
	at := time.Date(2026, 12, 27, 20, 0, 0, 0, time.Local)
	quiet := func(int, time.Time) {}

	// nothing playing: one look at the start, then none
	w.onEvent(plexEvent{up: true}, at)
	at = w.run(at, 3600, quiet)
	if *reads != 1 {
		t.Fatalf("idle: read %d times", *reads)
	}

	// a 50-minute sitting with a 10-minute pause in it
	*reads = 0
	*list = streamJSON("1", 0, "")
	pos := int64(0)
	at = w.run(at, 3000, func(sec int, now time.Time) {
		state := "playing"
		if sec >= 1000 && sec < 1600 {
			state = "paused"
		} else {
			pos++
		}
		if sec%10 == 0 {
			*list = streamJSON("1", pos*1000, "")
			w.onEvent(plexEvent{play: &plexPlaying{SessionKey: "1", RatingKey: "7", State: state, ViewOffset: pos * 1000}}, now)
		}
	})
	if *reads > 11 { // the start, and every 5 minutes; it was 100
		t.Errorf("playing: read %d times", *reads)
	}
	n := *reads
	*list = ""
	w.onEvent(plexEvent{play: &plexPlaying{SessionKey: "1", RatingKey: "7", State: "stopped", ViewOffset: pos * 1000}}, at)
	w.run(at, 600, quiet)
	if *reads != n {
		t.Errorf("after the stop: read %d more times", *reads-n)
	}
	recs, _ := readHistory()
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	if r := recs[0]; r.PlayedSec < 2340 || r.PlayedSec > 2400 || r.Progress != 66 || !r.Stop.Equal(at) {
		t.Errorf("record: played %ds, %d%%, stop %v (want %v)", r.PlayedSec, r.Progress, r.Stop, at)
	}
	if w.busy() {
		t.Error("still busy")
	}
}

// A player that's gone without a word still ends its play, and a transcode
// that starts midway is noticed.
func TestWatcherQuietStreamAndTranscode(t *testing.T) {
	list, _ := watcherPlex(t)
	w := newStreamWatcher()
	at := time.Date(2026, 12, 27, 20, 0, 0, 0, time.Local)
	play := func(sec int, now time.Time, tc plexID) {
		w.onEvent(plexEvent{play: &plexPlaying{SessionKey: "1", RatingKey: "7", State: "playing", ViewOffset: int64(sec) * 1000, Transcode: tc}}, now)
	}
	at = w.run(at, 600, func(sec int, now time.Time) {
		tc, extra := plexID(""), ""
		if sec >= 300 {
			tc, extra = "abc", `,"TranscodeSession":{"videoDecision":"transcode"}`
		}
		*list = streamJSON("1", int64(sec)*1000, extra)
		if sec%10 == 0 {
			play(sec, now, tc)
		}
		if sec == 310 {
			for _, ap := range historyActive {
				if ap.rec.Decision != decisionTranscode {
					t.Errorf("transcode not noticed after 10s: %s", ap.rec.Decision)
				}
			}
		}
	})
	*list = ""
	w.run(at, 300, func(int, time.Time) {})
	recs, _ := readHistory()
	if len(recs) != 1 || recs[0].Decision != decisionTranscode {
		t.Fatalf("records: %+v", recs)
	}
	if late := recs[0].Stop.Sub(at); late > streamQuiet {
		t.Errorf("stop is %s late", late)
	}
}

// Without the event stream the list is read every 30 seconds, as before.
func TestWatcherWithoutEvents(t *testing.T) {
	_, reads := watcherPlex(t)
	w := newStreamWatcher()
	now := time.Now()
	for range 10 {
		at, ok := w.next(false)
		if !ok {
			t.Fatal("nothing due")
		}
		if at.After(now) {
			now = at
		}
		w.tick(now, false)
	}
	if *reads != 10 || now.Sub(w.readAt) != 0 {
		t.Fatalf("read %d times", *reads)
	}
}

// A transcode that ends midway leaves Now playing, but the saved play still
// says there was one.
func TestTranscodeEndsWhileLive(t *testing.T) {
	list, _ := watcherPlex(t)
	w := newStreamWatcher()
	at := time.Date(2026, 12, 28, 18, 0, 0, 0, time.Local)
	pill := func() (video, audio bool) {
		rec := httptest.NewRecorder()
		liveRefreshed = time.Now() // go by what the watcher saw
		handleHistory(rec, httptest.NewRequest("GET", "/history", nil))
		body := rec.Body.String()
		return strings.Contains(body, `">video transcode</span>`), strings.Contains(body, `">audio transcode</span>`)
	}
	*list = streamJSON("1", 0, `,"TranscodeSession":{"videoDecision":"transcode","audioDecision":"transcode"}`)
	w.read(at)
	if v, _ := pill(); !v {
		t.Error("video transcode not shown while it runs")
	}
	*list = streamJSON("1", 80000, `,"TranscodeSession":{"videoDecision":"copy","audioDecision":"transcode"}`)
	w.read(at.Add(80 * time.Second))
	if v, a := pill(); v || !a {
		t.Errorf("after the video transcode: video %v, audio %v", v, a)
	}
	*list = streamJSON("1", 160000, "")
	w.read(at.Add(160 * time.Second))
	if v, a := pill(); v || a {
		t.Errorf("on direct play: video %v, audio %v", v, a)
	}
	// the old session still listed, after the new one
	*list = streamJSON("10", 170000, "") + "," + streamJSON("9", 160000, `,"TranscodeSession":{"videoDecision":"transcode"}`)
	w.read(at.Add(170 * time.Second))
	if v, _ := pill(); v {
		t.Error("the dead session's transcode is shown")
	}
	for _, ap := range historyActive {
		if ap.rec.Decision != decisionTranscode || !ap.rec.AudioTC {
			t.Errorf("record forgot the transcode: %+v", ap.rec)
		}
	}
}
