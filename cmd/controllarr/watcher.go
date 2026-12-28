package main

import (
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"time"
)

// ── Following the streams ─────────────────────────────────────────────────────
//
// Feeds the watch history and the transcode alerts. Plex says when a stream
// starts, moves, pauses and stops (plex_events.go), so its list of streams is
// only read for what it doesn't say: who's watching what, on which player and
// in what quality. With nothing playing, Plex isn't asked anything.
//
// Without the event stream the list is read every sessionInterval instead.

const (
	streamSettle  = 2 * time.Second // after a start or a transcode, before reading the list: Plex fills it in
	streamQuiet   = time.Minute     // nothing heard of a stream for this long: see if it's still there
	streamRecheck = 5 * time.Minute // while something plays, for anything the events missed
)

var (
	sessionListMu sync.Mutex
	sessionList   []PlexSession // as last read
	sessionListAt time.Time
)

// readSessions reads the list, for this and whoever needs it next.
func readSessions() ([]PlexSession, error) {
	sessionListMu.Lock()
	defer sessionListMu.Unlock()
	l, err := getPlexSessions()
	if err == nil {
		sessionList, sessionListAt = l, time.Now()
	}
	return slices.Clone(l), err
}

// streamInfo is a stream from the list if it was read just now, else from a
// new one.
func streamInfo(sessionKey, ratingKey string) (PlexSession, bool, error) {
	find := func(l []PlexSession) (PlexSession, bool) {
		for _, s := range l {
			if s.SessionKey == sessionKey && s.RatingKey == ratingKey {
				return s, true
			}
		}
		return PlexSession{}, false
	}
	sessionListMu.Lock()
	s, ok := find(sessionList)
	fresh := time.Since(sessionListAt) < 10*time.Second
	sessionListMu.Unlock()
	if ok && fresh {
		return s, true, nil
	}
	l, err := readSessions()
	s, ok = find(l)
	return s, ok, err
}

// ntfyTranscodes: transcodes go to ntfy; alertTranscodes: to ntfy, by email or both.
func ntfyTranscodes() bool  { return conf().NtfyURL != "" && conf().PlexTranscodeNotify }
func alertTranscodes() bool { return ntfyTranscodes() || transcodeEmailsOn(conf()) }
func watcherWanted() bool   { return conf().PlexHistory || alertTranscodes() }

type streamWatcher struct {
	sessions  []PlexSession        // playing now, kept up to date by the events
	heard     map[string]time.Time // the last word on each, by session key
	transcode map[string]plexID    // the transcode each is on, as the events have it
	readAt    time.Time
	readDue   time.Time // zero: no need
	goneOver  time.Time
}

func newStreamWatcher() *streamWatcher {
	return &streamWatcher{heard: map[string]time.Time{}, transcode: map[string]plexID{}}
}

func (w *streamWatcher) needRead(at time.Time) {
	if w.readDue.IsZero() || at.Before(w.readDue) {
		w.readDue = at
	}
}

func (w *streamWatcher) onEvent(e plexEvent, now time.Time) {
	switch {
	case e.up, e.down, e.lost:
		w.needRead(now)
	case e.transcode:
		w.needRead(now.Add(streamSettle))
	case e.play != nil:
		p := *e.play
		key := string(p.SessionKey)
		i := slices.IndexFunc(w.sessions, func(s PlexSession) bool {
			return s.SessionKey == key && s.RatingKey == string(p.RatingKey)
		})
		if i < 0 {
			if p.State != "stopped" {
				w.transcode[key] = p.Transcode
				w.needRead(now.Add(streamSettle))
			}
			return
		}
		w.heard[key] = now
		w.sessions[i].ViewOffset, w.sessions[i].Player.State = p.ViewOffset, p.State
		if was, ok := w.transcode[key]; ok && was != p.Transcode {
			w.needRead(now.Add(streamSettle))
		}
		w.transcode[key] = p.Transcode
		if p.State == "stopped" {
			w.goOver(now) // up to where it stopped
			w.sessions = slices.Delete(w.sessions, i, i+1)
			delete(w.heard, key)
			delete(w.transcode, key)
			w.goOver(now) // and off Now playing
		}
	}
}

// read takes Plex's own list, then goes over it.
func (w *streamWatcher) read(now time.Time) {
	w.readDue, w.readAt = time.Time{}, now
	l, err := readSessions()
	if err != nil {
		// Connectivity problems are alerted by the Plex reconnect loop.
		logPlexDebug("Plex: couldn't read the streams — %v", err)
		w.needRead(now.Add(sessionInterval))
		return
	}
	w.sessions = l
	live := map[string]bool{}
	for _, s := range l {
		live[s.SessionKey] = true
		w.heard[s.SessionKey] = now
	}
	for key := range w.heard {
		if !live[key] {
			delete(w.heard, key)
		}
	}
	for key := range w.transcode {
		if !live[key] {
			delete(w.transcode, key)
		}
	}
	w.goOver(now)
}

// goOver brings the history and the alerts up to date. No request to Plex.
func (w *streamWatcher) goOver(now time.Time) {
	w.goneOver = now
	if alertTranscodes() {
		checkTranscodes(w.sessions, now)
	}
	if conf().PlexHistory {
		trackHistory(w.sessions, now)
	}
}

// busy: something is playing, or stopped so recently that it isn't over yet.
func (w *streamWatcher) busy() bool {
	if len(w.sessions) > 0 || alertTranscodes() && len(transcodeStates) > 0 {
		return true
	}
	historyMu.Lock()
	defer historyMu.Unlock()
	return conf().PlexHistory && len(historyActive) > 0
}

// next is when there's something to do. ok = false: not until Plex says so.
func (w *streamWatcher) next(live bool) (at time.Time, ok bool) {
	at = w.readDue
	if live && !w.busy() {
		return at, !at.IsZero()
	}
	if t := w.goneOver.Add(sessionInterval); at.IsZero() || t.Before(at) {
		at = t
	}
	return at, true
}

func (w *streamWatcher) tick(now time.Time, live bool) {
	quiet := len(w.sessions) > 0 && now.Sub(w.readAt) >= streamRecheck
	for _, at := range w.heard {
		quiet = quiet || now.Sub(at) >= streamQuiet
	}
	due := !w.readDue.IsZero() && !now.Before(w.readDue)
	if due || quiet || !live {
		w.goneOver = now
		w.read(now)
		return
	}
	if now.Sub(w.goneOver) >= sessionInterval {
		w.goOver(now)
	}
}

// startSessionWatcher runs while the history or the transcode alerts are on.
func startSessionWatcher(events <-chan plexEvent) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		flushHistory()
		os.Exit(0)
	}()
	w := newStreamWatcher()
	for {
		saved := settingsChanged()
		if !watcherWanted() { // all can be switched on /settings
			w = newStreamWatcher()
			w.needRead(time.Now())
			select {
			case <-saved:
			case <-events:
			}
			continue
		}
		var due <-chan time.Time
		if at, ok := w.next(plexLive.Load()); ok {
			due = time.After(time.Until(at))
		}
		select {
		case e := <-events:
			w.onEvent(e, time.Now())
		case <-due:
			w.tick(time.Now(), plexLive.Load())
		case <-saved:
		}
	}
}
