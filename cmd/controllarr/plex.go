package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type PlexSessions struct {
	MediaContainer struct {
		Metadata []PlexSession `json:"Metadata"`
		Size     int           `json:"size"`
	} `json:"MediaContainer"`
}

type PlexSession struct {
	SessionKey string `json:"sessionKey"`
	User       struct {
		Title string `json:"title"`
	} `json:"User"`
	Player struct {
		MachineIdentifier string `json:"machineIdentifier"`
	} `json:"Player"`
	Session struct {
		ID string `json:"id"`
	} `json:"Session"`
}

func plexRequest(method, path string) (*http.Response, error) {
	req, err := http.NewRequest(method, cfg.PlexURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Plex-Token", cfg.PlexToken)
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
		logError("Plex: ERROR decoding sessions: %v", err)
		return nil, fmt.Errorf("decode sessions: %w", err)
	}
	return sessions.MediaContainer.Metadata, nil
}

// stopPlexSession kills a stream via /status/sessions/terminate, which needs
// the Session.id. Some clients show up without a Session element; for those
// fall back to telling the player itself to stop through the server.
func stopPlexSession(s PlexSession, reason string) error {
	if s.Session.ID == "" {
		return stopPlexPlayer(s.Player.MachineIdentifier)
	}
	path := fmt.Sprintf("/status/sessions/terminate?sessionId=%s&reason=%s&X-Plex-Token=%s",
		url.QueryEscape(s.Session.ID), url.QueryEscape(reason), url.QueryEscape(cfg.PlexToken))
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
	req, err := http.NewRequest("GET", cfg.PlexURL+"/player/playback/stop?type=video&commandID=1", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Plex-Token", cfg.PlexToken)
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
	for _, u := range cfg.PlexStopUsers {
		if strings.EqualFold(u, username) {
			return true
		}
	}
	return false
}

func stopPlexSessions() {
	sessions, err := getPlexSessions()
	if err != nil {
		logError("Plex: ERROR fetching sessions: %v", err)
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
				stopErr = stopPlexSession(s, cfg.PlexStopMsg)
				return stopErr
			})
		if stopErr != nil {
			errored = append(errored, s.User.Title)
			logError("Plex: ERROR stopping session for %s (sessionKey=%s sessionId=%q player=%s): %v",
				s.User.Title, s.SessionKey, s.Session.ID, s.Player.MachineIdentifier, stopErr)
		} else {
			stopped = append(stopped, s.User.Title)
		}
	}
	if len(skipped) > 0 {
		logPlexDebug("Plex: skipped %d untargeted session(s): %s", len(skipped), strings.Join(skipped, ", "))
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
		next := nextStopTime()
		logPlexDebug("Plex: next session stop at %s (in %s)", next.Format("15:04"), time.Until(next).Round(time.Second))
		time.Sleep(time.Until(next))
		logPlexDebug("Plex: stop time reached — checking sessions for: %s", strings.Join(cfg.PlexStopUsers, ", "))
		stopPlexSessions()
		time.Sleep(61 * time.Second)
	}
}

func nextStopTime() time.Time {
	now := time.Now()
	var earliest time.Time
	for _, t := range cfg.PlexStopTimes {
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
		logPlex("Plex: retrying in %s...", formatDuration(wait))
		time.Sleep(wait)
		if sessions, err := getPlexSessions(); err != nil {
			failCount++
			logPlex("Plex: retry failed — %v", err)
			if !alerted && failCount >= alertAfterFailures {
				alerted = true
				notifyError(fmt.Sprintf("Plex: connection to %s FAILED — %v", cfg.PlexURL, err))
			}
		} else {
			logPlex("Plex: connected — %d active session(s) | users: %s | schedule: %s",
				len(sessions),
				strings.Join(cfg.PlexStopUsers, ", "),
				func() string {
					var ts []string
					for _, t := range cfg.PlexStopTimes {
						ts = append(ts, fmt.Sprintf("%02d:%02d", t.hour, t.min))
					}
					return strings.Join(ts, ", ")
				}())
			if alerted {
				notifyRecovered(fmt.Sprintf("Plex: connection to %s restored", cfg.PlexURL))
			}
			go startPlexScheduler()
			return
		}
	}
}
