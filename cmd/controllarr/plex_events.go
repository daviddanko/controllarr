package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// ── Plex's event stream ───────────────────────────────────────────────────────
//
// One open connection over which Plex says what happens, shared by the watcher
// (history, transcode alerts) and the remembered tracks. It's open while one
// of them is on.

const (
	plexRetry = 30 * time.Second // between tries while Plex is down
	plexQuiet = 2 * time.Minute  // Plex pings every ~15s: silent this long, the connection is dead
)

// plexLive: the connection is up.
var plexLive atomic.Bool

// plexPlaying is a word on a stream: when it starts, pauses or stops, and
// every ~10 seconds in between.
type plexPlaying struct {
	SessionKey plexID `json:"sessionKey"`
	RatingKey  plexID `json:"ratingKey"`
	State      string `json:"state"`
	ViewOffset int64  `json:"viewOffset"`       // ms
	Transcode  plexID `json:"transcodeSession"` // "" = direct play
}

// plexEvent is one thing to act on.
type plexEvent struct {
	play      *plexPlaying
	episode   string // rating key of one that's new or changed
	transcode bool   // a transcode started or ended
	up, down  bool   // the connection
	lost      bool   // events were dropped: a reader was too far behind
}

type plexReader struct {
	c    chan plexEvent
	lost bool
}

// plexReaders only changes before startPlexEvents starts.
var plexReaders []*plexReader

// plexEvents is a new reader's own channel of events.
func plexEvents() <-chan plexEvent {
	r := &plexReader{c: make(chan plexEvent, 1024)}
	plexReaders = append(plexReaders, r)
	return r.c
}

// tellPlexReaders never waits: one slow reader mustn't hold up the other.
func tellPlexReaders(e plexEvent) {
	for _, r := range plexReaders {
		if r.lost {
			select {
			case r.c <- plexEvent{lost: true}:
				r.lost = false
			default:
				continue
			}
		}
		select {
		case r.c <- e:
		default:
			r.lost = true
		}
	}
}

// oneOrMany reads a JSON object or a list of them: Plex has sent both.
func oneOrMany[T any](raw json.RawMessage) []T {
	var many []T
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	var one T
	if len(raw) > 0 && json.Unmarshal(raw, &one) == nil {
		return []T{one}
	}
	return nil
}

func parsePlexEvent(name string, data []byte) []plexEvent {
	// .update comes every second or so, and says nothing that's needed
	if name == "transcodeSession.start" || name == "transcodeSession.end" {
		return []plexEvent{{transcode: true}}
	}
	type body struct {
		Playing  json.RawMessage `json:"PlaySessionStateNotification"`
		Timeline json.RawMessage `json:"TimelineEntry"`
	}
	var msg struct {
		body
		Container *body `json:"NotificationContainer"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return nil
	}
	b := msg.body
	if msg.Container != nil {
		b = *msg.Container
	}
	var out []plexEvent
	for _, p := range oneOrMany[plexPlaying](b.Playing) {
		if p.SessionKey != "" && p.RatingKey != "" {
			out = append(out, plexEvent{play: &p})
		}
	}
	for _, t := range oneOrMany[struct {
		Identifier string `json:"identifier"`
		ItemID     plexID `json:"itemID"`
		Type       int    `json:"type"`
		State      int    `json:"state"`
	}](b.Timeline) {
		// 4: an episode; 5: Plex is done with it
		if t.Identifier == "com.plexapp.plugins.library" && t.Type == 4 && t.State == 5 && t.ItemID != "" {
			out = append(out, plexEvent{episode: string(t.ItemID)})
		}
	}
	return out
}

// readPlexEvents tells what happens until the connection ends.
func readPlexEvents(ctx context.Context, tell func(plexEvent)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", conf().PlexURL+"/:/eventsource/notifications", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	req.Header.Set("Accept", "text/event-stream")
	// not the default client: its timeout would end the stream
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 30 * time.Second
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return plexStatusError(resp.StatusCode)
	}
	plexLive.Store(true)
	tell(plexEvent{up: true})
	defer func() {
		plexLive.Store(false)
		tell(plexEvent{down: true})
	}()
	quiet := time.AfterFunc(plexQuiet, cancel)
	defer quiet.Stop()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 16<<10), 4<<20)
	name := ""
	for sc.Scan() {
		quiet.Reset(plexQuiet)
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "event:"); ok {
			name = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "data:"); ok {
			for _, e := range parsePlexEvent(name, []byte(v)) {
				tell(e)
			}
		} else if line == "" {
			name = ""
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}

func plexEventsWanted() bool { return conf().PlexTracks || watcherWanted() }

// startPlexEvents keeps the connection open while something needs it.
func startPlexEvents() {
	failed := false
	for {
		saved := settingsChanged()
		if !plexEventsWanted() {
			<-saved
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() { // no longer needed: switched off on /settings
			defer cancel()
			for plexEventsWanted() {
				select {
				case <-saved:
					saved = settingsChanged()
				case <-ctx.Done():
					return
				}
			}
		}()
		err := readPlexEvents(ctx, func(e plexEvent) {
			if e.up {
				if failed {
					logPlex("Plex: live events are back")
				}
				failed = false
			}
			tellPlexReaders(e)
		})
		cancel()
		if !plexEventsWanted() {
			continue
		}
		if !failed { // said once
			logPlex("Plex: live events stopped — %v. Trying again every %s", err, formatDuration(plexRetry))
		}
		failed = true
		time.Sleep(plexRetry)
	}
}
