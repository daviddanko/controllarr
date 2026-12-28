package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

type PlexSessions struct {
	MediaContainer struct {
		Metadata []PlexSession `json:"Metadata"`
		Size     int           `json:"size"`
	} `json:"MediaContainer"`
}

// plexID is an id Plex sends as a string or a number, depending on where.
type plexID string

func (id *plexID) UnmarshalJSON(b []byte) error {
	if s := strings.Trim(string(b), `"`); s != "null" {
		*id = plexID(s)
	}
	return nil
}

type PlexSession struct {
	SessionKey       string `json:"sessionKey"`
	RatingKey        string `json:"ratingKey"` // the movie or episode being played
	Type             string `json:"type"`      // movie, episode, track, ...
	Title            string `json:"title"`
	GrandparentTitle string `json:"grandparentTitle"` // show name for episodes
	GrandparentKey   string `json:"grandparentRatingKey"`
	ParentIndex      int    `json:"parentIndex"` // season
	Index            int    `json:"index"`       // episode
	Year             int    `json:"year"`
	ViewOffset       int64  `json:"viewOffset"` // ms
	Duration         int64  `json:"duration"`   // ms
	Library          string `json:"librarySectionTitle"`
	User             struct {
		ID    plexID `json:"id"` // 1 = the owner
		Title string `json:"title"`
	} `json:"User"`
	Player struct {
		MachineIdentifier string `json:"machineIdentifier"`
		Title             string `json:"title"`   // device name, e.g. "Living Room"
		Product           string `json:"product"` // e.g. "Plex for Apple TV"
		Platform          string `json:"platform"`
		State             string `json:"state"` // playing, paused, buffering
		Address           string `json:"address"`
	} `json:"Player"`
	Session struct {
		ID       string `json:"id"`
		Location string `json:"location"` // lan, wan
	} `json:"Session"`
	Media []struct {
		VideoResolution string `json:"videoResolution"` // 1080, 4k, sd, ...
		VideoCodec      string `json:"videoCodec"`
	} `json:"Media"`
	TranscodeSession *PlexTranscode `json:"TranscodeSession"` // nil = direct play
}

func plexRequest(method, path string) (*http.Response, error) {
	req, err := http.NewRequest(method, conf().PlexURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	req.Header.Set("X-Plex-Product", "controllarr")
	req.Header.Set("Accept", "application/json")
	return http.DefaultClient.Do(req)
}

func getPlexSessions() ([]PlexSession, error) {
	resp, err := plexRequest("GET", "/status/sessions")
	if err != nil {
		return nil, fmt.Errorf("fetch sessions: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Plex returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read sessions response: %w", err)
	}
	var sessions PlexSessions
	if err := json.Unmarshal(body, &sessions); err != nil {
		logError("Plex: ERROR decoding sessions — %v", err)
		return nil, fmt.Errorf("decode sessions: %w", err)
	}
	// Oldest first: a quality change can leave the dead session listed for a
	// while next to the new one, and whoever goes over them ends on the newest.
	l := sessions.MediaContainer.Metadata
	slices.SortStableFunc(l, func(a, b PlexSession) int { return sessionKeyNum(a) - sessionKeyNum(b) })
	return l, nil
}

// stopPlexSession kills a stream via /status/sessions/terminate, which needs
// the Session.id. Some clients show up without a Session element; for those
// fall back to telling the player itself to stop through the server.
func stopPlexSession(s PlexSession, reason string) error {
	if s.Session.ID == "" {
		return stopPlexPlayer(s.Player.MachineIdentifier)
	}
	path := fmt.Sprintf("/status/sessions/terminate?sessionId=%s&reason=%s&X-Plex-Token=%s",
		url.QueryEscape(s.Session.ID), url.QueryEscape(reason), url.QueryEscape(conf().PlexToken))
	resp, err := plexRequest("GET", path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("terminate failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func stopPlexPlayer(machineID string) error {
	if machineID == "" {
		return fmt.Errorf("no Session.id and no player machineIdentifier — cannot stop")
	}
	req, err := http.NewRequest("GET", conf().PlexURL+"/player/playback/stop?type=video&commandID=1", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	req.Header.Set("X-Plex-Product", "controllarr")
	req.Header.Set("X-Plex-Target-Client-Identifier", machineID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("no Session.id; player stop failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// findPlexSession re-reads sessions so retries use fresh data (Session.id can
// appear late). found=false means the stream is gone.
func findPlexSession(sessionKey string) (PlexSession, bool, error) {
	sessions, err := getPlexSessions()
	if err != nil {
		return PlexSession{}, false, err
	}
	for _, s := range sessions {
		if s.SessionKey == sessionKey {
			return s, true, nil
		}
	}
	return PlexSession{}, false, nil
}

func shouldStopUser(username string) bool {
	for _, u := range conf().PlexStopUsers {
		if strings.EqualFold(u, username) {
			return true
		}
	}
	return false
}

func stopPlexSessions() {
	sessions, err := getPlexSessions()
	if err != nil {
		logError("Plex: ERROR fetching sessions — %v", err)
		return
	}
	if len(sessions) == 0 {
		return
	}
	var stopped, skipped, errored []string
	for _, s := range sessions {
		if !shouldStopUser(s.User.Title) {
			skipped = append(skipped, s.User.Title)
			continue
		}
		var stopErr error
		attempt := 0
		withRetryBackoff(fmt.Sprintf("Plex: stop session for %s", s.User.Title), logPlex,
			[]time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second},
			func() error {
				if attempt++; attempt > 1 {
					fresh, found, err := findPlexSession(s.SessionKey)
					if err != nil {
						stopErr = err
						return err
					}
					if !found {
						stopErr = nil
						return nil
					}
					s = fresh
				}
				stopErr = stopPlexSession(s, conf().PlexStopMsg)
				return stopErr
			})
		if stopErr != nil {
			errored = append(errored, s.User.Title)
			logError("Plex: ERROR stopping session for %s (sessionKey=%s sessionId=%q player=%s) — %v",
				s.User.Title, s.SessionKey, s.Session.ID, s.Player.MachineIdentifier, stopErr)
		} else {
			stopped = append(stopped, s.User.Title)
		}
	}
	if len(skipped) > 0 {
		logPlexDebug("Plex: skipped %s: %s", plural(len(skipped), "untargeted session"), strings.Join(skipped, ", "))
	}
	switch len(stopped) {
	case 0:
		if len(errored) == 0 {
			logPlexDebug("Plex: nothing to stop")
		}
	case 1:
		logPlex("Plex: stopped %s's stream", stopped[0])
	default:
		logPlex("Plex: stopped %d streams — %s", len(stopped), strings.Join(stopped, ", "))
	}
}

func startPlexScheduler() {
	for {
		if len(conf().PlexStopTimes) == 0 {
			<-settingsChanged() // no stop times: nothing to wait for until some are set
			continue
		}
		next := nextStopTime()
		logPlexDebug("Plex: next session stop at %s (in %s)", next.Format("15:04"), time.Until(next).Round(time.Second))
		select {
		case <-time.After(time.Until(next)):
		case <-settingsChanged(): // new stop times on /settings
			continue
		}
		logPlexDebug("Plex: stop time reached — checking sessions for: %s", strings.Join(conf().PlexStopUsers, ", "))
		stopPlexSessions()
		time.Sleep(61 * time.Second)
	}
}

func nextStopTime() time.Time {
	now := time.Now()
	var earliest time.Time
	for _, t := range conf().PlexStopTimes {
		candidate := time.Date(now.Year(), now.Month(), now.Day(), t.hour, t.min, 0, 0, now.Location())
		if !candidate.After(now) {
			// next calendar day, not +24h — days are 23h/25h across DST changes
			candidate = time.Date(now.Year(), now.Month(), now.Day()+1, t.hour, t.min, 0, 0, now.Location())
		}
		if earliest.IsZero() || candidate.Before(earliest) {
			earliest = candidate
		}
	}
	return earliest
}

func startPlexReconnect() {
	failCount := 1 // the failure that triggered this loop
	alerted := false
	for attempt := 0; ; attempt++ {
		wait := reconnectDelay(attempt)
		logPlexDebug("Plex: retrying in %s...", formatDuration(wait))
		time.Sleep(wait)
		if sessions, err := getPlexSessions(); err != nil {
			failCount++
			logPlex("Plex: retry failed — %v", err)
			if !alerted && failCount >= alertAfterFailures {
				alerted = true
				notifyError(fmt.Sprintf("Plex: failed — %s: %v", conf().PlexURL, err))
			}
		} else {
			logPlex("Plex: connected — %s | users: %s | schedule: %s",
				plural(len(sessions), "active session"),
				strings.Join(conf().PlexStopUsers, ", "),
				func() string {
					var ts []string
					for _, t := range conf().PlexStopTimes {
						ts = append(ts, fmt.Sprintf("%02d:%02d", t.hour, t.min))
					}
					return strings.Join(ts, ", ")
				}())
			if alerted {
				notifyRecovered(fmt.Sprintf("Plex: connected — %s", conf().PlexURL))
			}
			go startPlexScheduler()
			return
		}
	}
}

// ── On-demand stop (Dispatch picker) ──────────────────────────────────────────

const plexManualStopMsg = "Stream stopped remotely."

// mediaLabel is what the stream is playing, e.g. "The Office · S03E05"
// or "Heat (1995)".
func (s PlexSession) mediaLabel() string {
	switch {
	case s.Type == "episode" && s.GrandparentTitle != "":
		return fmt.Sprintf("%s · S%02dE%02d", s.GrandparentTitle, s.ParentIndex, s.Index)
	case s.Year > 0:
		return fmt.Sprintf("%s (%d)", s.Title, s.Year)
	case s.Title != "":
		return s.Title
	}
	return "Unknown media"
}

// playerLabel is where the stream is playing, e.g. "Living Room (Plex for Apple TV)".
func (s PlexSession) playerLabel() string {
	name, product := s.Player.Title, s.Player.Product
	if product == "" {
		product = s.Player.Platform
	}
	switch {
	case name != "" && product != "" && !strings.EqualFold(name, product):
		return name + " (" + product + ")"
	case name != "":
		return name
	case product != "":
		return product
	}
	return "Unknown player"
}

func fmtPlayTime(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	h, m, sec := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%d:%02d", m, sec)
}

// fmtRuntime is a time the short way: 2h 8m, 48m.
func fmtRuntime(ms int64) string {
	m := int((time.Duration(ms) * time.Millisecond).Minutes())
	if m >= 60 {
		return fmt.Sprintf("%dh %dm", m/60, m%60)
	}
	return fmt.Sprintf("%dm", m)
}

type plexSessionOption struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

func plexConfigured(w http.ResponseWriter) bool {
	if conf().PlexURL == "" || conf().PlexToken == "" {
		http.Error(w, "Plex is not configured", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// matchUsers reports whether username is in the comma-separated ?user= list
// (an empty list matches everyone).
func matchUsers(usersParam, username string) bool {
	if strings.TrimSpace(usersParam) == "" {
		return true
	}
	for _, u := range strings.Split(usersParam, ",") {
		if strings.EqualFold(strings.TrimSpace(u), username) {
			return true
		}
	}
	return false
}

// handlePlexSessions lists active streams as picker options:
// GET /plex/sessions[?user=a,b] → [{"id","label","detail"}].
func handlePlexSessions(w http.ResponseWriter, r *http.Request) {
	if !plexConfigured(w) {
		return
	}
	sessions, err := getPlexSessions()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	users := r.URL.Query().Get("user")
	opts := []plexSessionOption{}
	for _, s := range sessions {
		if !matchUsers(users, s.User.Title) {
			continue
		}
		detail := s.playerLabel()
		if s.Duration > 0 {
			detail += " · " + fmtPlayTime(s.ViewOffset) + " / " + fmtPlayTime(s.Duration)
		}
		if s.Player.State != "" && s.Player.State != "playing" {
			detail += " · " + s.Player.State
		}
		if users == "" || strings.Contains(users, ",") {
			detail = s.User.Title + " · " + detail
		}
		opts = append(opts, plexSessionOption{ID: s.SessionKey, Label: s.mediaLabel(), Detail: detail})
	}
	who := users
	if who == "" {
		who = "all users"
	}
	logPlexDebug("Plex: manual stop — listed %s for %s", plural(len(opts), "stream"), who)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(opts)
}

// handlePlexStop stops one stream: POST /plex/stop?session=<sessionKey>.
func handlePlexStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !plexConfigured(w) {
		return
	}
	key := r.URL.Query().Get("session")
	if key == "" {
		http.Error(w, "missing ?session=", http.StatusBadRequest)
		return
	}
	s, found, err := findPlexSession(key)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if !found {
		what := stoppedLive(key)
		if what == "" {
			what = "stream " + key
		}
		logPlex("Plex: manual stop — %s is no longer playing", what)
		http.Error(w, "That stream is no longer playing", http.StatusNotFound)
		return
	}
	if err := stopPlexSession(s, plexManualStopMsg); err != nil {
		logError("Plex: manual stop — ERROR stopping %s's stream (%s on %s) — %v",
			s.User.Title, s.mediaLabel(), s.playerLabel(), err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	stoppedLive(key)
	logPlex("Plex: manual stop — stopped %s's stream: %s on %s", s.User.Title, s.mediaLabel(), s.playerLabel())
	fmt.Fprintf(w, "Stopped %s on %s", s.mediaLabel(), s.playerLabel())
}
