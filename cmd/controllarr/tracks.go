package main

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ── Remembered audio and subtitles ────────────────────────────────────────────
//
// Pick another audio or subtitle track in an episode and the later episodes of
// that show get the same, for that Plex user. In place of
// Plex-Auto-Languages, with one difference: that one copies whatever an
// episode happens to play with, so one episode without the wanted subtitle
// changes the choice for the whole show. Here only a change made by the user
// is a choice; an episode without the wanted track gets the closest one, and
// the right one once it turns up.
//
// Plex pushes what happens over one open connection (its event stream), so
// nothing is polled. One goroutine does all the work, so nothing here is
// locked. Kept in tracks.json, per user and show.

const (
	tracksSettle    = 5 * time.Second  // after a choice, before the other episodes are set (trying out several)
	tracksNewSettle = 30 * time.Second // after a new or changed episode, for the rest of the import
	tracksRetry     = 5 * time.Minute
	tracksFullEvery = 24 * time.Hour  // every show checked again, for anything missed
	tracksBatch     = 50              // episodes read per request
	tracksQuiet     = 2 * time.Minute // Plex pings every ~15s: silent this long, the connection is dead
	tracksMaxWait   = 5 * time.Minute // between tries while Plex is down
)

// trackPick is a chosen track, described so it can be found in other episodes.
type trackPick struct {
	Off      bool   `json:"off,omitempty"` // subtitles off
	Lang     string `json:"lang,omitempty"`
	External bool   `json:"external,omitempty"` // a subtitle file of its own
	Forced   bool   `json:"forced,omitempty"`
	SDH      bool   `json:"sdh,omitempty"`
	Aside    bool   `json:"commentary,omitempty"` // commentary or audio description
	Codec    string `json:"codec,omitempty"`
	Channels int    `json:"channels,omitempty"`
	Title    string `json:"title,omitempty"`
	Nth      int    `json:"nth,omitempty"` // which one of those just like it
	Label    string `json:"label"`         // as Plex shows it
	Season   int    `json:"season"`        // chosen in this episode: it goes for the later ones
	Episode  int    `json:"episode"`
}

// trackSet are a file's audio and subtitle stream ids. 0: subtitles off;
// noTrack: not set by controllarr.
type trackSet struct {
	Audio int64 `json:"audio"`
	Sub   int64 `json:"sub"`
	File  int64 `json:"file"` // the file they were read from (see tkPart.file)
}

const noTrack = -1

type showTracks struct {
	Show      string             `json:"show"`
	RatingKey string             `json:"ratingKey"`
	Audio     *trackPick         `json:"audio,omitempty"`
	Sub       *trackPick         `json:"subtitles,omitempty"`
	Set       map[int64]trackSet `json:"set"` // what controllarr set, by file (Plex part id)
}

type tkStream struct {
	ID       int64  `json:"id"`
	Type     int    `json:"streamType"` // 1 video, 2 audio, 3 subtitles
	Selected bool   `json:"selected"`
	Codec    string `json:"codec"`
	Lang     string `json:"languageCode"`
	Title    string `json:"title"`
	Display  string `json:"displayTitle"`
	Extended string `json:"extendedDisplayTitle"`
	Key      string `json:"key"` // external subtitles only
	Forced   bool   `json:"forced"`
	SDH      bool   `json:"hearingImpaired"`
	VI       bool   `json:"visualImpaired"`
	Channels int    `json:"channels"`
}

type tkPart struct {
	ID      int64      `json:"id"`
	Streams []tkStream `json:"Stream"`
}

type tkEpisode struct {
	RatingKey string `json:"ratingKey"`
	Type      string `json:"type"`
	Show      string `json:"grandparentTitle"`
	ShowKey   string `json:"grandparentRatingKey"`
	ShowGUID  string `json:"grandparentGuid"`
	Season    int    `json:"parentIndex"`
	Episode   int    `json:"index"`
	Media     []struct {
		Parts []tkPart `json:"Part"`
	} `json:"Media"`
}

func (e tkEpisode) parts() []tkPart {
	var all []tkPart
	for _, m := range e.Media {
		all = append(all, m.Parts...)
	}
	return all
}

// showID outlives a show that's deleted and added again.
func (e tkEpisode) showID() string {
	if e.ShowGUID != "" {
		return e.ShowGUID
	}
	return e.ShowKey
}

// ── Finding the track ─────────────────────────────────────────────────────────

const (
	streamAudio = 2
	streamSub   = 3
)

func (s tkStream) label() string {
	for _, l := range []string{s.Extended, s.Display, s.Title} {
		if l != "" {
			return l
		}
	}
	return "unknown"
}

func (s tkStream) text() string {
	return strings.ToLower(s.Title + " " + s.Display + " " + s.Extended)
}

func (s tkStream) forced() bool { return s.Forced || strings.Contains(s.text(), "forced") }
func (s tkStream) sdh() bool    { return s.SDH || strings.Contains(s.text(), "sdh") }

func (s tkStream) aside() bool {
	if s.VI {
		return true
	}
	for _, w := range []string{"commentary", "descri", "narrat"} {
		if strings.Contains(s.text(), w) {
			return true
		}
	}
	return false
}

func (s tkStream) pick() trackPick {
	return trackPick{Lang: s.Lang, External: s.Key != "", Forced: s.Type == streamSub && s.forced(), SDH: s.Type == streamSub && s.sdh(),
		Aside: s.aside(), Codec: s.Codec, Channels: s.Channels, Title: s.Title, Label: s.label()}
}

func (p tkPart) stream(id int64) (tkStream, bool) {
	for _, s := range p.Streams {
		if s.ID == id {
			return s, true
		}
	}
	return tkStream{}, false
}

// selected are the tracks the file plays with now.
func (p tkPart) selected() trackSet {
	t := trackSet{File: p.file()}
	for _, s := range p.Streams {
		if s.Selected && s.Type == streamAudio {
			t.Audio = s.ID
		}
		if s.Selected && s.Type == streamSub {
			t.Sub = s.ID
		}
	}
	return t
}

// file tells one file from the next in the same place: Plex numbers the
// tracks of a replaced file (or one it read again) anew, which is not
// somebody choosing a track.
func (p tkPart) file() int64 {
	for _, s := range p.Streams {
		if s.Type == streamAudio {
			return s.ID
		}
	}
	return 0
}

// has says whether id can still be played (a subtitle file can go).
func (p tkPart) has(id int64) bool {
	_, ok := p.stream(id)
	return id == 0 || ok
}

// pickOf describes the track id of the file.
func (p tkPart) pickOf(kind int, id int64) trackPick {
	s, ok := p.stream(id)
	if !ok {
		return trackPick{Off: true, Label: "off"}
	}
	k := s.pick()
	for _, o := range p.Streams {
		if o.ID == id {
			break
		}
		if o.Type == kind && sameKind(o.pick(), k) {
			k.Nth++
		}
	}
	return k
}

func sameKind(a, b trackPick) bool {
	a.Nth, b.Nth, a.Label, b.Label = 0, 0, "", ""
	a.Season, b.Season, a.Episode, b.Episode = 0, 0, 0, 0
	return a == b
}

// find is the file's track closest to the pick. The language, forced or not,
// and commentary or not have to be right; with nothing left, ok is false and
// the file stays as it is. Of the rest, a separate file or not counts most.
func (p tkPart) find(kind int, want trackPick) (id int64, ok bool) {
	if want.Off {
		return 0, true
	}
	best, nth := -1, 0
	for _, s := range p.Streams {
		if s.Type != kind || s.Lang != want.Lang {
			continue
		}
		k := s.pick()
		if k.Forced != want.Forced || k.Aside != want.Aside {
			continue
		}
		score := 0
		if k.External == want.External {
			score += 16
		}
		if k.SDH == want.SDH {
			score += 8
		}
		if k.Title == want.Title {
			score += 4
		}
		if k.Codec == want.Codec {
			score += 2
		}
		if k.Channels == want.Channels {
			score++
		}
		switch {
		case score > best:
			best, nth, id = score, 0, s.ID
		case score == best && nth < want.Nth: // look-alikes: the same one in line
			nth++
			id = s.ID
		}
	}
	if best < 0 && kind == streamSub && want.Forced {
		return 0, true // no forced subtitles here: none, not the full ones
	}
	return id, best >= 0
}

// ── State ─────────────────────────────────────────────────────────────────────

// playing is one stream being watched.
type playing struct {
	user      string // Plex user id; "" = not known yet
	name      string
	other     bool // not an episode
	ratingKey string
	tracks    map[int64]trackSet // what it plays with, by file; nil = not read yet
}

type syncJob struct{ user, show string }

type trackKeeper struct {
	path     string
	shows    map[string]map[string]*showTracks // by user id, then show
	names    map[string]string
	tokens   map[string]string // shared users' own tokens: each has their own selection
	tokensAt time.Time
	streams  map[string]*playing // by session key
	due      map[syncJob]time.Time
	changed  map[string]time.Time // new or changed episodes to look at
	fullAt   time.Time            // when every show was last queued
	settle   time.Duration
	plexTV   string
}

func newTrackKeeper(path string) *trackKeeper {
	k := &trackKeeper{path: path, shows: map[string]map[string]*showTracks{}, names: map[string]string{}, tokens: map[string]string{},
		streams: map[string]*playing{}, due: map[syncJob]time.Time{}, changed: map[string]time.Time{}, settle: tracksSettle, plexTV: "https://plex.tv"}
	raw, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(raw, &k.shows)
	}
	if err != nil && !os.IsNotExist(err) {
		logError("Plex tracks: ERROR reading %s — %v (starting it afresh)", path, err)
		k.shows = nil
	}
	if k.shows == nil {
		k.shows = map[string]map[string]*showTracks{}
	}
	for _, shows := range k.shows {
		for id, t := range shows {
			if t == nil {
				delete(shows, id)
			} else if t.Set == nil {
				t.Set = map[int64]trackSet{}
			}
		}
	}
	return k
}

func (k *trackKeeper) save() {
	raw, _ := json.MarshalIndent(k.shows, "", "  ")
	tmp := k.path + ".tmp"
	err := os.WriteFile(tmp, raw, 0644)
	if err == nil {
		err = os.Rename(tmp, k.path)
	}
	if err != nil {
		logError("Plex tracks: ERROR writing %s — %v", k.path, err)
	}
}

// ── Plex, as one of its users ─────────────────────────────────────────────────

const plexOwnerID = "1" // the owner's id on their own server

type plexStatusError int

func (e plexStatusError) Error() string { return fmt.Sprintf("Plex returned status %d", int(e)) }

// token is the user's own token for this server.
func (k *trackKeeper) token(user string) (string, error) {
	if user == plexOwnerID {
		return conf().PlexToken, nil
	}
	if t := k.tokens[user]; t != "" {
		return t, nil
	}
	if time.Since(k.tokensAt) < 10*time.Minute {
		return "", fmt.Errorf("no access token for user %s", user)
	}
	k.tokensAt = time.Now()
	var id struct {
		MediaContainer struct {
			Machine string `json:"machineIdentifier"`
		} `json:"MediaContainer"`
	}
	if err := plexGetJSON("/identity", &id); err != nil {
		return "", err
	}
	req, err := http.NewRequest("GET", k.plexTV+"/api/servers/"+id.MediaContainer.Machine+"/shared_servers", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	body, err := fetchBytes(req)
	if err != nil {
		return "", fmt.Errorf("plex.tv shared users: %w", err)
	}
	var shared struct {
		Servers []struct {
			UserID string `xml:"userID,attr"`
			Token  string `xml:"accessToken,attr"`
		} `xml:"SharedServer"`
	}
	if err := xml.Unmarshal(body, &shared); err != nil {
		return "", fmt.Errorf("plex.tv shared users: %w", err)
	}
	k.tokens = map[string]string{}
	for _, s := range shared.Servers {
		k.tokens[s.UserID] = s.Token
	}
	if t := k.tokens[user]; t != "" {
		return t, nil
	}
	return "", fmt.Errorf("no access token for user %s", user)
}

func (k *trackKeeper) request(method, user, path string, out any) error {
	token, err := k.token(user)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(method, conf().PlexURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Plex-Token", token)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	req.Header.Set("X-Plex-Product", "controllarr")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			delete(k.tokens, user) // an old one: fetched again next time
		}
		return plexStatusError(resp.StatusCode)
	}
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (k *trackKeeper) items(user, path string) ([]tkEpisode, error) {
	var page struct {
		MediaContainer struct {
			Metadata []tkEpisode `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	err := k.request("GET", user, path, &page)
	return page.MediaContainer.Metadata, err
}

// gone: Plex answered, and this user can't have the item.
func gone(err error) bool {
	var s plexStatusError
	return errors.As(err, &s) && (s == http.StatusNotFound || s == http.StatusForbidden)
}

func (k *trackKeeper) setTrack(user string, part int64, kind int, id int64) error {
	param := "audioStreamID"
	if kind == streamSub {
		param = "subtitleStreamID"
	}
	return k.request("PUT", user, fmt.Sprintf("/library/parts/%d?%s=%d&allParts=1", part, param, id), nil)
}

// ── What Plex says happened ───────────────────────────────────────────────────

type plexPlaying struct {
	SessionKey plexID `json:"sessionKey"`
	RatingKey  plexID `json:"ratingKey"`
	State      string `json:"state"`
}

// plexEvent is one thing to act on: a stream's progress (every ~10 seconds
// while it plays), or an episode that's new or changed.
type plexEvent struct {
	play    *plexPlaying
	episode string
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

func parsePlexEvent(data []byte) []plexEvent {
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

// readPlexEvents sends what happens to events until the connection ends.
func readPlexEvents(ctx context.Context, connected func(), events chan<- plexEvent) error {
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
	connected()
	quiet := time.AfterFunc(tracksQuiet, cancel)
	defer quiet.Stop()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 16<<10), 4<<20)
	for sc.Scan() {
		quiet.Reset(tracksQuiet)
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		for _, e := range parsePlexEvent([]byte(data)) {
			select {
			case events <- e:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}

// ── Watching ──────────────────────────────────────────────────────────────────

func (k *trackKeeper) onPlaying(p plexPlaying) {
	s := k.streams[string(p.SessionKey)]
	if s == nil || s.ratingKey != string(p.RatingKey) {
		if p.State == "stopped" {
			delete(k.streams, string(p.SessionKey))
			return
		}
		s = &playing{ratingKey: string(p.RatingKey)}
		k.streams[string(p.SessionKey)] = s
	}
	if s.user == "" {
		live, found, err := findPlexSession(string(p.SessionKey))
		if err != nil || !found || live.User.ID == "" {
			logPlexDebug("Plex tracks: don't know yet who stream %s is — %v", p.SessionKey, err)
			return // the next event tries again
		}
		s.user, s.name, s.other = string(live.User.ID), live.User.Title, live.Type != "episode"
		k.names[s.user] = s.name
	}
	if !s.other {
		k.checkStream(s)
	}
	if p.State == "stopped" {
		delete(k.streams, string(p.SessionKey))
		for job := range k.due { // the next episode may be about to start
			if job.user == s.user {
				k.due[job] = time.Time{}
			}
		}
	}
}

// checkStream sees whether the user changed a track since the last look, and
// if so remembers it.
func (k *trackKeeper) checkStream(s *playing) {
	eps, err := k.items(s.user, "/library/metadata/"+s.ratingKey)
	if err != nil || len(eps) == 0 {
		logPlexDebug("Plex tracks: couldn't read what %s is playing — %v", s.name, err)
		return
	}
	e := eps[0]
	known := k.shows[s.user][e.showID()]
	now := map[int64]trackSet{}
	audio, sub := false, false
	var from tkPart
	for _, p := range e.parts() {
		cur := p.selected()
		now[p.ID] = cur
		// at the start the tracks are compared with what controllarr set, so
		// a choice made on the episode's page before playing counts too
		was, ok := s.tracks[p.ID]
		if s.tracks == nil && known != nil {
			was, ok = known.Set[p.ID]
		}
		if !ok || was.File != cur.File || audio || sub {
			continue
		}
		audio = was.Audio != noTrack && was.Audio != cur.Audio && p.has(was.Audio) && cur.Audio != 0
		sub = was.Sub != noTrack && was.Sub != cur.Sub && p.has(was.Sub)
		from = p
	}
	first := s.tracks == nil
	s.tracks = now
	if e.Season == 0 || (!audio && !sub) { // specials are on their own
		if first {
			logPlexDebug("Plex tracks: following %s — %s S%02dE%02d", s.name, e.Show, e.Season, e.Episode)
		}
		return
	}

	if known == nil {
		known = &showTracks{Set: map[int64]trackSet{}}
		if k.shows[s.user] == nil {
			k.shows[s.user] = map[string]*showTracks{}
		}
		k.shows[s.user][e.showID()] = known
	}
	known.Show, known.RatingKey = e.Show, e.ShowKey
	cur := now[from.ID]
	var chose []string
	// what was set before no longer counts, except here, where it's their own
	for id, set := range known.Set {
		if audio {
			set.Audio = noTrack
		}
		if sub {
			set.Sub = noTrack
		}
		known.Set[id] = set
	}
	here, ok := known.Set[from.ID]
	if !ok {
		here = trackSet{Audio: noTrack, Sub: noTrack}
	}
	if audio {
		p := from.pickOf(streamAudio, cur.Audio)
		p.Season, p.Episode = e.Season, e.Episode
		known.Audio, here.Audio = &p, cur.Audio
		chose = append(chose, "audio "+p.Label)
	}
	if sub {
		p := from.pickOf(streamSub, cur.Sub)
		p.Season, p.Episode = e.Season, e.Episode
		known.Sub, here.Sub = &p, cur.Sub
		chose = append(chose, "subtitles "+p.Label)
	}
	here.File = cur.File
	known.Set[from.ID] = here
	k.save()
	logPlex("Plex tracks: %s chose %s in %s S%02dE%02d", s.name, strings.Join(chose, " and "), e.Show, e.Season, e.Episode)
	k.due[syncJob{s.user, e.showID()}] = time.Now().Add(k.settle)
}

// ── Setting the later episodes ────────────────────────────────────────────────

func (p *trackPick) goesFor(e tkEpisode) bool {
	return p != nil && e.Season > 0 && (e.Season > p.Season || e.Season == p.Season && e.Episode > p.Episode)
}

// syncShow gives the later episodes of a show the user's tracks. A track the
// user changed by hand in one of them stays: it counts once they play it.
func (k *trackKeeper) syncShow(job syncJob) error {
	t := k.shows[job.user][job.show]
	if t == nil {
		return nil
	}
	all, err := k.items(job.user, "/library/metadata/"+t.RatingKey+"/allLeaves")
	if gone(err) {
		logPlexDebug("Plex tracks: %s isn't there for %s now", t.Show, k.name(job.user))
		return nil
	}
	if err != nil {
		return err
	}
	var keys []string
	for _, e := range all {
		if t.Audio.goesFor(e) || t.Sub.goesFor(e) {
			keys = append(keys, e.RatingKey)
		}
	}
	changed, before := 0, len(t.Set)
	touched := false
	seen := map[int64]bool{}
	defer func() {
		if touched || len(t.Set) != before {
			k.save()
		}
	}()
	for batch := range slices.Chunk(keys, tracksBatch) {
		eps, err := k.items(job.user, "/library/metadata/"+strings.Join(batch, ","))
		if err != nil && !gone(err) {
			return err
		}
		for _, e := range eps {
			moved := false
			for _, p := range e.parts() {
				seen[p.ID] = true
				cur := p.selected()
				set, ok := t.Set[p.ID]
				if !ok || set.File != cur.File {
					set = trackSet{Audio: noTrack, Sub: noTrack, File: cur.File}
				}
				old := set
				for _, d := range []struct {
					kind     int
					want     *trackPick
					cur, set *int64
				}{{streamAudio, t.Audio, &cur.Audio, &set.Audio}, {streamSub, t.Sub, &cur.Sub, &set.Sub}} {
					if !d.want.goesFor(e) {
						continue
					}
					id, ok := p.find(d.kind, *d.want)
					if !ok || *d.set == id {
						continue // nothing like it here, or done before
					}
					if *d.set != noTrack && *d.set != *d.cur && p.has(*d.set) {
						continue // changed by hand
					}
					// also when it's already playing with it: Plex then keeps it
					if err := k.setTrack(job.user, p.ID, d.kind, id); err != nil {
						if gone(err) {
							continue
						}
						if set != old {
							t.Set[p.ID], touched = set, true
						}
						return err
					}
					moved = moved || *d.cur != id
					*d.set = id
				}
				if set != old {
					t.Set[p.ID], touched = set, true
				}
			}
			if moved {
				changed++
				for _, s := range k.streams { // not a choice of theirs
					if s.user == job.user && s.ratingKey == e.RatingKey {
						s.tracks = nil
					}
				}
			}
		}
	}
	// files that are gone. Only with a full list: earlier episodes keep theirs
	if len(all) > 0 {
		alive := map[int64]bool{}
		for _, e := range all {
			for _, p := range e.parts() {
				alive[p.ID] = true
			}
		}
		if len(alive) > 0 {
			for id := range t.Set {
				if !seen[id] && !alive[id] {
					delete(t.Set, id)
				}
			}
		}
	}
	if changed > 0 {
		logPlex("Plex tracks: %s — set %s for %s", t.Show, plural(changed, "later episode"), k.name(job.user))
	} else {
		logPlexDebug("Plex tracks: %s — nothing to change for %s", t.Show, k.name(job.user))
	}
	return nil
}

func (k *trackKeeper) name(user string) string {
	if n := k.names[user]; n != "" {
		return n
	}
	return "user " + user
}

// onChanged queues the show of a new or changed episode, for everyone with a
// choice in it.
func (k *trackKeeper) onChanged(ratingKey string) error {
	eps, err := k.items(plexOwnerID, "/library/metadata/"+ratingKey)
	if gone(err) || (err == nil && len(eps) == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	for user, shows := range k.shows {
		if t := shows[eps[0].showID()]; t != nil {
			t.RatingKey = eps[0].ShowKey // a new one if the show was added again
			job := syncJob{user, eps[0].showID()}
			if _, ok := k.due[job]; !ok {
				k.due[job] = time.Now()
			}
		}
	}
	return nil
}

func (k *trackKeeper) queueAll() {
	k.fullAt = time.Now()
	for user, shows := range k.shows {
		for show := range shows {
			if job := (syncJob{user, show}); k.due[job].IsZero() {
				k.due[job] = time.Now()
			}
		}
	}
}

// runDue does what's due. Something that fails waits tracksRetry.
func (k *trackKeeper) runDue(now time.Time) {
	for id, at := range k.changed {
		if at.After(now) {
			continue
		}
		delete(k.changed, id)
		if err := k.onChanged(id); err != nil {
			logPlexDebug("Plex tracks: couldn't read episode %s — %v", id, err)
			k.changed[id] = now.Add(tracksRetry)
		}
	}
	for job, at := range k.due {
		if at.After(now) {
			continue
		}
		delete(k.due, job)
		if err := k.syncShow(job); err != nil {
			logPlex("Plex tracks: couldn't set %s for %s — %v. Trying again in %s", k.shows[job.user][job.show].Show, k.name(job.user), err, formatDuration(tracksRetry))
			k.due[job] = now.Add(tracksRetry)
		}
	}
}

// nextDue is how long until something is.
func (k *trackKeeper) nextDue() time.Duration {
	next := k.fullAt.Add(tracksFullEvery)
	for _, at := range k.changed {
		if at.Before(next) {
			next = at
		}
	}
	for _, at := range k.due {
		if at.Before(next) {
			next = at
		}
	}
	return max(time.Until(next), 0)
}

func (k *trackKeeper) onEvent(e plexEvent) {
	if e.play != nil {
		k.onPlaying(*e.play)
		return
	}
	if len(k.shows) > 0 {
		if _, ok := k.changed[e.episode]; !ok {
			k.changed[e.episode] = time.Now().Add(tracksNewSettle)
		}
	}
}

// follow works through one connection to Plex, until it ends.
func (k *trackKeeper) follow(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan plexEvent, 256)
	up, ended := make(chan struct{}), make(chan error, 1)
	go func() { ended <- readPlexEvents(ctx, func() { close(up) }, events) }()
	select {
	case <-up:
	case err := <-ended:
		return err
	}
	k.streams = map[string]*playing{} // a restarted Plex counts its streams from 1 again
	if time.Since(k.fullAt) > time.Hour {
		k.queueAll()
	}
	logPlex("Plex tracks: on — listening for audio and subtitle changes")
	for {
		wait := time.NewTimer(k.nextDue())
		select {
		case e := <-events:
			k.onEvent(e)
		case <-wait.C:
			if time.Since(k.fullAt) >= tracksFullEvery {
				k.queueAll()
			}
			k.runDue(time.Now())
		case err := <-ended:
			wait.Stop()
			return err
		}
		wait.Stop()
	}
}

// startTrackKeeper runs while plex.remember_tracks is on.
func startTrackKeeper() {
	path := filepath.Join("config", "tracks.json")
	if logFilePath != "" {
		path = filepath.Join(filepath.Dir(logFilePath), "tracks.json")
	}
	var k *trackKeeper
	fails := 0
	for {
		saved := settingsChanged()
		if !conf().PlexTracks {
			if k != nil {
				logPlex("Plex tracks: off")
				k = nil
			}
			fails = 0
			<-saved
			continue
		}
		if k == nil {
			k = newTrackKeeper(path)
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() { // switched off on /settings
			defer cancel()
			for conf().PlexTracks {
				select {
				case <-saved:
					saved = settingsChanged()
				case <-ctx.Done():
					return
				}
			}
		}()
		began := time.Now()
		err := k.follow(ctx)
		cancel()
		if !conf().PlexTracks {
			continue
		}
		if time.Since(began) > time.Minute {
			fails = 0 // it had been up
		}
		wait := min(reconnectDelay(fails), tracksMaxWait)
		log := logPlex
		if fails > 0 {
			log = logPlexDebug // said once
		}
		fails++
		log("Plex tracks: no connection — %v. Trying again in %s", err, formatDuration(wait))
		select {
		case <-time.After(wait):
		case <-settingsChanged():
		}
	}
}
