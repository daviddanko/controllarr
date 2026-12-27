package main

import (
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
// Nothing is polled: Plex says what happens (plex_events.go), and an episode's
// tracks are read when it starts, near its end and when it stops. One
// goroutine does all the work, so nothing here is locked. Kept in tracks.json,
// per user and show.

const (
	tracksSettle    = 5 * time.Second  // after a choice, before the other episodes are set (trying out several)
	tracksNewSettle = 30 * time.Second // after a new or changed episode, for the rest of the import
	tracksRetry     = 5 * time.Minute
	tracksFullEvery = 24 * time.Hour  // every show checked again, for anything missed
	tracksBatch     = 50              // episodes read per request
	tracksQuiet     = 2 * time.Minute // a stream nothing was heard of for this long is looked at once: it may have ended without a word
	tracksNearEnd   = 90              // % of the episode: looked at then, so the next one is ready if it follows by itself
	tracksForget    = 24 * time.Hour  // streams never heard of again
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
	LangName string `json:"language"` // in the language itself: "magyar"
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
	Duration  int64  `json:"duration"` // ms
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

// label is the track as Plex shows it, with the language in English.
func (s tkStream) label() string {
	for _, l := range []string{s.Extended, s.Display, s.Title} {
		if l != "" {
			if en := langByCode[s.Lang]; en != "" && s.LangName != "" {
				l = strings.ReplaceAll(l, s.LangName, en)
			}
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
	duration  int64              // ms
	heard     time.Time          // the last word from Plex about it
	nearEnd   bool               // looked at near the end
	quiet     bool               // looked at since it went quiet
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
		logError("Plex: ERROR reading %s — %v (starting it afresh)", path, err)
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
		logError("Plex: ERROR writing %s — %v", k.path, err)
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

// ── Watching ──────────────────────────────────────────────────────────────────

// onPlaying gets a word on a stream every ~10 seconds, but only looks at its
// tracks when it matters: at the start, near the end and at the stop.
func (k *trackKeeper) onPlaying(p plexPlaying, now time.Time) {
	key := string(p.SessionKey)
	s := k.streams[key]
	if s == nil || s.ratingKey != string(p.RatingKey) {
		if p.State == "stopped" {
			delete(k.streams, key)
			return
		}
		s = &playing{ratingKey: string(p.RatingKey)}
		k.streams[key] = s
	}
	s.heard, s.quiet = now, false
	if s.user == "" {
		live, found, err := streamInfo(key, s.ratingKey)
		if err != nil || !found || live.User.ID == "" {
			logPlexDebug("Plex: don't know yet who stream %s is — %v", key, err)
			return // the next word on it tries again
		}
		s.user, s.name, s.other = string(live.User.ID), live.User.Title, live.Type != "episode"
		k.names[s.user] = s.name
	}
	nearEnd := !s.nearEnd && s.duration > 0 && p.ViewOffset*100 >= s.duration*tracksNearEnd
	if !s.other && (s.tracks == nil || nearEnd || p.State == "stopped") {
		if k.checkStream(s) && nearEnd {
			s.nearEnd = true
		}
	}
	if p.State == "stopped" {
		delete(k.streams, key)
		for job := range k.due { // the next episode may be about to start
			if job.user == s.user {
				k.due[job] = time.Time{}
			}
		}
	}
}

// checkQuiet looks once at streams Plex went quiet about: a player that
// drops off the network doesn't always say it stopped.
func (k *trackKeeper) checkQuiet(now time.Time) {
	for key, s := range k.streams {
		switch silent := now.Sub(s.heard); {
		case silent >= tracksForget:
			delete(k.streams, key)
		case silent >= tracksQuiet && !s.quiet:
			s.quiet = true
			if s.user != "" && !s.other && s.tracks != nil {
				k.checkStream(s)
			}
		}
	}
}

// checkStream sees whether the user changed a track since the last look, and
// if so remembers it. False: Plex didn't say.
func (k *trackKeeper) checkStream(s *playing) bool {
	eps, err := k.items(s.user, "/library/metadata/"+s.ratingKey)
	if err != nil || len(eps) == 0 {
		logPlexDebug("Plex: couldn't read what %s is playing — %v", s.name, err)
		return false
	}
	e := eps[0]
	s.duration = e.Duration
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
			logPlexDebug("Plex: following %s — %s S%02dE%02d", s.name, e.Show, e.Season, e.Episode)
		}
		return true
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
	logPlex("Plex: %s chose %s in %s S%02dE%02d", s.name, strings.Join(chose, " and "), e.Show, e.Season, e.Episode)
	k.due[syncJob{s.user, e.showID()}] = time.Now().Add(k.settle)
	return true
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
		logPlexDebug("Plex: %s isn't there for %s now", t.Show, k.name(job.user))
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
	var changed []string // S01E03
	before := len(t.Set)
	given := map[int]string{} // the tracks set, by kind, for the log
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
					if *d.cur != id {
						moved = true
						l := p.pickOf(d.kind, id).Label
						if was, ok := given[d.kind]; ok && was != l {
							l = d.want.Label + " or the closest to it"
						}
						given[d.kind] = l
					}
					*d.set = id
				}
				if set != old {
					t.Set[p.ID], touched = set, true
				}
			}
			if moved {
				changed = append(changed, fmt.Sprintf("S%02dE%02d", e.Season, e.Episode))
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
	if len(changed) > 0 {
		var to []string
		if l, ok := given[streamAudio]; ok {
			to = append(to, "audio "+l)
		}
		if l, ok := given[streamSub]; ok {
			to = append(to, "subtitles "+l)
		}
		which := changed[0]
		if n := len(changed); n > 1 {
			which = fmt.Sprintf("%s to %s (%s)", changed[0], changed[n-1], plural(n, "episode"))
		}
		logPlex("Plex: %s %s — default track for %s set to %s", t.Show, which, k.name(job.user), strings.Join(to, " and "))
	} else {
		logPlexDebug("Plex: %s — nothing to change for %s", t.Show, k.name(job.user))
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
			logPlexDebug("Plex: couldn't read episode %s — %v", id, err)
			k.changed[id] = now.Add(tracksRetry)
		}
	}
	for job, at := range k.due {
		if at.After(now) {
			continue
		}
		delete(k.due, job)
		if err := k.syncShow(job); err != nil {
			logPlex("Plex: couldn't set %s for %s — %v. Trying again in %s", k.shows[job.user][job.show].Show, k.name(job.user), err, formatDuration(tracksRetry))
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
	for _, s := range k.streams {
		at := s.heard.Add(tracksQuiet)
		if s.quiet {
			at = s.heard.Add(tracksForget)
		}
		if at.Before(next) {
			next = at
		}
	}
	return max(time.Until(next), 0)
}

func (k *trackKeeper) onEvent(e plexEvent) {
	switch {
	case e.play != nil:
		k.onPlaying(*e.play, time.Now())
	case e.episode != "" && len(k.shows) > 0:
		if _, ok := k.changed[e.episode]; !ok {
			k.changed[e.episode] = time.Now().Add(tracksNewSettle)
		}
	case e.up && time.Since(k.fullAt) > time.Hour, e.lost:
		k.queueAll()
	}
}

// work does everything that's due now.
func (k *trackKeeper) work(now time.Time) {
	if now.Sub(k.fullAt) >= tracksFullEvery {
		k.queueAll()
	}
	k.checkQuiet(now)
	k.runDue(now)
}

// startTrackKeeper works while plex.remember_tracks is on.
func startTrackKeeper(events <-chan plexEvent) {
	path := filepath.Join("config", "tracks.json")
	if logFilePath != "" {
		path = filepath.Join(filepath.Dir(logFilePath), "tracks.json")
	}
	var k *trackKeeper
	for {
		saved := settingsChanged()
		if !conf().PlexTracks {
			if k != nil {
				logPlex("Plex: remember_tracks disabled")
				k = nil
			}
			select {
			case <-saved:
			case <-events:
			}
			continue
		}
		if k == nil {
			k = newTrackKeeper(path)
			shows := map[string]bool{} // each once, however many users
			for _, u := range k.shows {
				for id := range u {
					shows[id] = true
				}
			}
			logPlex("Plex: remember_tracks enabled — %s loaded from %s", plural(len(shows), "saved show"), path)
		}
		var due <-chan time.Time
		if plexLive.Load() { // without Plex there's nothing to do
			due = time.After(k.nextDue())
		}
		select {
		case e := <-events:
			k.onEvent(e)
		case <-due:
			k.work(time.Now())
		case <-saved:
		}
	}
}
