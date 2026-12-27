package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePlex keeps each user's selection, as Plex does.
type fakePlex struct {
	*httptest.Server
	mu       sync.Mutex
	eps      []tkEpisode
	sel      map[string]map[int64]trackSet // by token, part
	puts     int
	reads    int // of an episode
	fail     bool
	sessions string
	events   chan string
}

func emb(id int64) tkStream {
	return tkStream{ID: id, Type: streamSub, Codec: "srt", Lang: "eng", Display: "English", Extended: "English (SRT)"}
}
func ext(id int64) tkStream {
	return tkStream{ID: id, Type: streamSub, Codec: "srt", Lang: "eng", Display: "English", Extended: "English (SRT External)", Key: "/library/streams/x"}
}
func aud(id int64, lang string) tkStream {
	return tkStream{ID: id, Type: streamAudio, Codec: "ac3", Lang: lang, Channels: 6, Display: lang, Extended: lang + " (AC3 5.1)"}
}

func episode(season, n int, streams ...tkStream) tkEpisode {
	key := season*100 + n
	e := tkEpisode{RatingKey: strconv.Itoa(key), Type: "episode", Show: "The Wire", ShowKey: "9", ShowGUID: "plex://show/w", Season: season, Episode: n, Duration: 3600_000}
	e.Media = make([]struct {
		Parts []tkPart `json:"Part"`
	}, 1)
	e.Media[0].Parts = []tkPart{{ID: int64(key), Streams: streams}}
	return e
}

func newFakePlex(t *testing.T, eps ...tkEpisode) (*fakePlex, *trackKeeper) {
	t.Helper()
	f := &fakePlex{eps: eps, sel: map[string]map[int64]trackSet{"owner": {}, "kid": {}}, events: make(chan string, 10)}
	reply := func(w http.ResponseWriter, eps []tkEpisode) {
		json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"Metadata": eps}})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/identity", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"m"}}`)
	})
	mux.HandleFunc("/api/servers/m/shared_servers", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<MediaContainer><SharedServer id="5" userID="77" accessToken="kid"/></MediaContainer>`)
	})
	mux.HandleFunc("/status/sessions", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		fmt.Fprint(w, f.sessions)
	})
	mux.HandleFunc("/:/eventsource/notifications", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: ping\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		for {
			select {
			case e, ok := <-f.events:
				if !ok {
					return
				}
				fmt.Fprint(w, e)
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/library/metadata/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		sel := f.sel[r.Header.Get("X-Plex-Token")]
		if sel == nil {
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		ids := strings.TrimPrefix(r.URL.Path, "/library/metadata/")
		f.reads++
		var out []tkEpisode
		for _, e := range f.eps {
			leaves := ids == "9/allLeaves"
			if !leaves && !strings.Contains(","+ids+",", ","+e.RatingKey+",") {
				continue
			}
			p := e.Media[0].Parts[0]
			c := episode(e.Season, e.Episode, append([]tkStream{}, p.Streams...)...)
			c.Media[0].Parts[0].ID = p.ID
			for i := range c.Media[0].Parts[0].Streams {
				s := &c.Media[0].Parts[0].Streams[i]
				s.Selected = s.ID == sel[p.ID].Audio || s.ID == sel[p.ID].Sub
			}
			if leaves {
				c.Media[0].Parts[0].Streams = nil
			}
			out = append(out, c)
		}
		if out == nil {
			http.NotFound(w, r)
			return
		}
		reply(w, out)
	})
	mux.HandleFunc("PUT /library/parts/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.fail {
			http.Error(w, "", http.StatusInternalServerError)
			return
		}
		f.puts++
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		sel := f.sel[r.Header.Get("X-Plex-Token")]
		c := sel[id]
		if v := r.URL.Query().Get("audioStreamID"); v != "" {
			c.Audio, _ = strconv.ParseInt(v, 10, 64)
		}
		if v := r.URL.Query().Get("subtitleStreamID"); v != "" {
			c.Sub, _ = strconv.ParseInt(v, 10, 64)
		}
		sel[id] = c
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	old := *conf()
	t.Cleanup(func() { setConf(old) })
	c := old
	c.PlexURL, c.PlexToken, c.PlexTracks = f.URL, "owner", true
	setConf(c)
	k := newTrackKeeper(filepath.Join(t.TempDir(), "tracks.json"))
	k.plexTV = f.URL
	return f, k
}

func (f *fakePlex) choose(token string, part, audio, sub int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sel[token][part] = trackSet{Audio: audio, Sub: sub}
}

func (f *fakePlex) want(t *testing.T, token string, part, audio, sub int64) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := f.sel[token][part]; got != (trackSet{Audio: audio, Sub: sub}) {
		t.Fatalf("%s part %d: %+v, want audio %d sub %d", token, part, got, audio, sub)
	}
}

func (f *fakePlex) watch(user, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var l []string
	for _, e := range f.eps {
		l = append(l, fmt.Sprintf(`{"sessionKey":"1","ratingKey":%q,"type":"episode","User":{"id":%q,"title":%q}}`, e.RatingKey, user, name))
	}
	f.sessions = `{"MediaContainer":{"Metadata":[` + strings.Join(l, ",") + `]}}`
	sessionListMu.Lock()
	sessionListAt = time.Time{} // from the test before
	sessionListMu.Unlock()
}

func wire() []tkEpisode {
	return []tkEpisode{
		episode(0, 1, aud(1, "eng"), emb(2), ext(3)), // a special
		episode(5, 1, aud(11, "eng"), emb(12), ext(13)),
		episode(5, 2, aud(21, "eng"), emb(22), ext(23)),
		episode(5, 3, aud(31, "eng"), emb(32)), // no external one yet
		episode(6, 1, aud(41, "eng"), emb(42), ext(43)),
	}
}

func startOn(f *fakePlex, token string) {
	for _, e := range f.eps {
		p := e.Media[0].Parts[0]
		f.choose(token, p.ID, p.Streams[0].ID, p.Streams[1].ID)
	}
}

func later() time.Time { return time.Now().Add(time.Hour) }

func TestTracksRememberTheChoiceNotTheFallback(t *testing.T) {
	f, k := newFakePlex(t, wire()...)
	startOn(f, "owner")
	startOn(f, "kid")
	f.watch("1", "me")
	play := func(ep, state string) {
		k.onPlaying(plexPlaying{SessionKey: "1", RatingKey: plexID(ep), State: state}, time.Now())
	}

	// only playing changes nothing
	play("501", "playing")
	play("501", "paused")
	k.runDue(later())
	if f.puts != 0 || len(k.shows) != 0 {
		t.Fatalf("just playing set tracks: %d puts", f.puts)
	}

	// the external subtitles, picked while it plays, and seen at the stop
	f.choose("owner", 501, 11, 13)
	play("501", "stopped")
	k.runDue(time.Now())
	f.want(t, "owner", 502, 21, 23)
	f.want(t, "owner", 503, 31, 32) // the closest
	f.want(t, "owner", 601, 41, 43)
	f.want(t, "owner", 1, 1, 2)   // specials stay
	f.want(t, "kid", 502, 21, 22) // so does everyone else
	if a := k.shows["1"]["plex://show/w"].Audio; a != nil {
		t.Fatalf("audio wasn't chosen: %+v", a)
	}

	// the episode with only the embedded ones doesn't become the choice
	play("503", "playing")
	play("503", "stopped")
	k.runDue(later())
	f.want(t, "owner", 601, 41, 43)

	// its external ones arrive: it gets them. After a restart, too
	k2 := newTrackKeeper(k.path)
	f.mu.Lock()
	f.eps[3] = episode(5, 3, aud(31, "eng"), emb(32), ext(33))
	f.eps = append(f.eps, episode(6, 2, aud(51, "eng"), emb(52), ext(53)))
	f.mu.Unlock()
	f.choose("owner", 602, 51, 52)
	k2.onEvent(plexEvent{episode: "602"})
	k2.runDue(later())
	k2.runDue(later())
	f.want(t, "owner", 503, 31, 33)
	f.want(t, "owner", 602, 51, 53)

	// nothing left to do: no more requests to set anything
	n := f.puts
	k2.queueAll()
	k2.runDue(later())
	if f.puts != n {
		t.Fatalf("set again: %d → %d", n, f.puts)
	}
}

func TestTracksChosenBeforePlayingAndReplacedFiles(t *testing.T) {
	f, k := newFakePlex(t, wire()...)
	startOn(f, "kid")
	f.watch("77", "kid")
	play := func(ep, state string) {
		k.onPlaying(plexPlaying{SessionKey: "1", RatingKey: plexID(ep), State: state}, time.Now())
	}
	play("501", "playing")
	f.choose("kid", 501, 11, 13)
	play("501", "stopped")
	k.runDue(time.Now())
	f.want(t, "kid", 502, 21, 23)

	// off, on the episode's page: a sync leaves it, playing it makes it count
	f.choose("kid", 502, 21, 0)
	k.queueAll()
	k.runDue(later())
	f.want(t, "kid", 502, 21, 0)
	f.want(t, "kid", 601, 41, 43)
	play("502", "playing")
	play("502", "stopped")
	k.runDue(time.Now())
	f.want(t, "kid", 503, 31, 0)
	f.want(t, "kid", 601, 41, 0)
	f.want(t, "kid", 501, 11, 13) // earlier ones stay

	// a better file mid-play has new ids: not a choice, and set again
	play("601", "playing")
	f.mu.Lock()
	f.eps[4] = episode(6, 1, aud(61, "eng"), emb(62), ext(63))
	f.mu.Unlock()
	f.choose("kid", 601, 61, 62)
	k.checkQuiet(time.Now().Add(5 * time.Minute))
	if p := k.shows["77"]["plex://show/w"].Sub; !p.Off {
		t.Fatalf("a replaced file became the choice: %+v", p)
	}
	play("601", "stopped")
	k.queueAll()
	k.runDue(later())
	f.want(t, "kid", 601, 61, 0)
}

func TestTracksRetry(t *testing.T) {
	f, k := newFakePlex(t, wire()...)
	startOn(f, "owner")
	f.watch("1", "me")
	k.onPlaying(plexPlaying{SessionKey: "1", RatingKey: "501", State: "playing"}, time.Now())
	f.choose("owner", 501, 11, 13)
	f.fail = true
	k.onPlaying(plexPlaying{SessionKey: "1", RatingKey: "501", State: "stopped"}, time.Now())
	k.runDue(later())
	if len(k.due) != 1 {
		t.Fatalf("not queued again: %v", k.due)
	}
	f.fail = false
	k.runDue(later().Add(time.Hour))
	f.want(t, "owner", 502, 21, 23)
}

func TestTracksFind(t *testing.T) {
	forced := emb(3)
	forced.Forced = true
	sdh := ext(4)
	sdh.SDH = true
	comm := aud(6, "eng")
	comm.Title = "Commentary"
	p := tkPart{Streams: []tkStream{aud(5, "hun"), comm, aud(7, "eng"), forced, sdh, ext(8), ext(9)}}
	for _, c := range []struct {
		name string
		kind int
		want trackPick
		id   int64
		ok   bool
	}{
		{"plain external, not SDH", streamSub, ext(1).pick(), 8, true},
		{"embedded falls back to a full one", streamSub, emb(1).pick(), 8, true},
		{"second look-alike", streamSub, trackPick{Lang: "eng", External: true, Codec: "srt", Nth: 1}, 9, true},
		{"forced", streamSub, forced.pick(), 3, true},
		{"no forced ones: off", streamSub, trackPick{Lang: "hun", Forced: true}, 0, true},
		{"language missing", streamSub, trackPick{Lang: "hun"}, 0, false},
		{"off", streamSub, trackPick{Off: true}, 0, true},
		{"not the commentary", streamAudio, aud(1, "eng").pick(), 7, true},
		{"audio language missing", streamAudio, aud(1, "slo").pick(), 0, false},
	} {
		if id, ok := p.find(c.kind, c.want); ok != c.ok || ok && id != c.id {
			t.Errorf("%s: %d %v, want %d %v", c.name, id, ok, c.id, c.ok)
		}
	}
	if n := p.pickOf(streamSub, 9).Nth; n != 1 {
		t.Errorf("second look-alike is number %d", n)
	}
}

// An episode is looked at when it starts, near its end and at the stop.
func TestTracksLooksAsLittleAsNeeded(t *testing.T) {
	f, k := newFakePlex(t, wire()...)
	startOn(f, "owner")
	f.watch("1", "me")
	looks := func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.reads }
	play := func(sec int64, state string) {
		k.onPlaying(plexPlaying{SessionKey: "1", RatingKey: "501", State: state, ViewOffset: sec * 1000}, time.Now())
	}
	for sec := int64(0); sec < 3000; sec += 10 {
		play(sec, "playing")
	}
	play(1000, "paused")
	if looks() != 1 {
		t.Fatalf("%d looks before the end, want 1", looks())
	}
	f.choose("owner", 501, 11, 13)
	for sec := int64(3240); sec < 3600; sec += 10 {
		play(sec, "playing")
	}
	if looks() != 2 || len(k.due) != 1 {
		t.Fatalf("%d looks near the end, %d to do", looks(), len(k.due))
	}
	play(3600, "stopped")
	if looks() != 3 {
		t.Fatalf("%d looks in all, want 3", looks())
	}
}

func TestTracksOverTheEventStream(t *testing.T) {
	f, k := newFakePlex(t, wire()...)
	startOn(f, "owner")
	f.watch("1", "me")
	got := make(chan plexEvent, 10)
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { done <- readPlexEvents(ctx, func(e plexEvent) { got <- e }) }()
	next := func() plexEvent {
		select {
		case e := <-got:
			return e
		case <-ctx.Done():
			t.Fatal("no event")
			return plexEvent{}
		}
	}
	if e := next(); !e.up || !plexLive.Load() {
		t.Fatalf("not up: %+v", e)
	}
	ev := "event: playing\ndata: {\"PlaySessionStateNotification\":{\"sessionKey\":\"1\",\"ratingKey\":\"501\",\"state\":\"%s\"}}\n\n"
	f.events <- fmt.Sprintf(ev, "playing")
	k.onEvent(next())
	f.choose("owner", 501, 11, 13)
	f.events <- fmt.Sprintf(ev, "stopped")
	k.onEvent(next())
	k.runDue(time.Now())
	f.want(t, "owner", 502, 21, 23)
	f.events <- "event: transcodeSession.start\ndata: {}\n\n"
	if e := next(); !e.transcode {
		t.Fatalf("transcode: %+v", e)
	}
	close(f.events)
	if err := <-done; err == nil {
		t.Fatal("the end of the stream went unnoticed")
	}
	if e := next(); !e.down || plexLive.Load() {
		t.Fatalf("not down: %+v", e)
	}
}

func TestParsePlexEvent(t *testing.T) {
	if got := parsePlexEvent("", []byte(`{"NotificationContainer":{"TimelineEntry":[{"identifier":"com.plexapp.plugins.library","itemID":"5","type":4,"state":5},{"identifier":"com.plexapp.plugins.library","itemID":6,"type":4,"state":5},{"identifier":"com.plexapp.plugins.library","itemID":"7","type":4,"state":3},{"identifier":"com.plexapp.plugins.library","itemID":"8","type":1,"state":5}]}}`)); len(got) != 2 || got[0].episode != "5" || got[1].episode != "6" {
		t.Fatalf("%+v", got)
	}
	if got := parsePlexEvent("", []byte(`{"PlaySessionStateNotification":[{"sessionKey":3,"ratingKey":"4","state":"playing"}]}`)); len(got) != 1 || got[0].play.SessionKey != "3" {
		t.Fatalf("%+v", got)
	}
	if got := parsePlexEvent("", []byte(`{}`)); got != nil {
		t.Fatalf("ping: %+v", got)
	}
}

func TestTrackLabelInEnglish(t *testing.T) {
	for _, c := range []struct {
		s    tkStream
		want string
	}{
		{tkStream{Lang: "hun", LangName: "magyar", Extended: "magyar (EAC3 5.1)"}, "Hungarian (EAC3 5.1)"},
		{tkStream{Lang: "hun", LangName: "magyar", Title: "Forced", Extended: "Forced (magyar SRT)"}, "Forced (Hungarian SRT)"},
		{tkStream{Lang: "eng", LangName: "English", Extended: "English (SRT)"}, "English (SRT)"},
		{tkStream{Lang: "xxx", LangName: "abc", Extended: "abc (SRT)"}, "abc (SRT)"},
	} {
		if got := c.s.label(); got != c.want {
			t.Errorf("label() = %q, want %q", got, c.want)
		}
	}
}
