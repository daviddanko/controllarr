package main

import (
	"strconv"
	"time"
)

// ── Plex transcode notifications ──────────────────────────────────────────────
//
// Polls /status/sessions (the same call the Plex dashboard makes) and sends an
// ntfy message whenever a stream switches into video transcoding and again
// when it stops. Audio transcoding is deliberately ignored.

const transcodePollInterval = 15 * time.Second

// transcodeForgetAfter is how many polls a stream may be missing before its
// state is dropped (~3 minutes). Changing quality can restart the stream, so
// it may vanish for a while; keeping the state lets the switch back still be
// reported.
const transcodeForgetAfter = 12

type PlexTranscode struct {
	VideoDecision string `json:"videoDecision"` // transcode, copy, directplay
	AudioDecision string `json:"audioDecision"` // parsed but ignored
}

// transcoding reports whether the video stream is being transcoded.
// Audio transcoding is intentionally not considered.
func (t *PlexTranscode) transcoding() bool {
	return t != nil && t.VideoDecision == "transcode"
}

type transcodeState struct {
	transcoding bool
	missed      int
}

// transcodeStates is keyed by user + player rather than sessionKey, because a
// quality change can give the stream a new sessionKey. Only the watcher
// goroutine touches it.
var transcodeStates = map[string]*transcodeState{}

func transcodeKey(s PlexSession) string {
	if s.Player.MachineIdentifier == "" {
		return "session:" + s.SessionKey
	}
	return s.User.Title + "|" + s.Player.MachineIdentifier
}

func notifyTranscode(s PlexSession, transcoding bool) {
	title := s.User.Title + " is transcoding"
	if !transcoding {
		title = s.User.Title + " is no longer transcoding"
	}
	msg := s.mediaLabel() + " on " + s.playerLabel()
	logPlex("Plex: %s — %s", title, msg)
	if err := sendNtfy(title, msg); err != nil {
		logError("Plex: ERROR sending transcode notification: %v", err)
	}
}

func checkTranscodes() {
	sessions, err := getPlexSessions()
	if err != nil {
		// Connectivity problems are alerted by the Plex reconnect loop.
		logPlexDebug("Plex: transcode check failed — %v", err)
		return
	}
	// Quitting and reopening a player (e.g. Plex for Mac) leaves the dead
	// session listed for a while next to the new one, both under the same
	// user + player key. Only the newest (highest sessionKey) counts, or the
	// state would flip twice in one poll.
	newest := map[string]PlexSession{}
	for _, s := range sessions {
		key := transcodeKey(s)
		if cur, ok := newest[key]; !ok || sessionKeyNum(s) > sessionKeyNum(cur) {
			newest[key] = s
		}
	}
	live := map[string]bool{}
	for key, s := range newest {
		live[key] = true
		now := s.TranscodeSession.transcoding()
		st, known := transcodeStates[key]
		switch {
		case !known:
			// A stream that starts in original quality isn't news.
			transcodeStates[key] = &transcodeState{transcoding: now}
			if now {
				notifyTranscode(s, true)
			}
		case st.transcoding != now:
			st.transcoding, st.missed = now, 0
			notifyTranscode(s, now)
		default:
			st.missed = 0
		}
	}
	for k, st := range transcodeStates {
		if live[k] {
			continue
		}
		if st.missed++; st.missed >= transcodeForgetAfter {
			delete(transcodeStates, k)
		}
	}
}

func sessionKeyNum(s PlexSession) int {
	n, _ := strconv.Atoi(s.SessionKey)
	return n
}

func startTranscodeWatcher() {
	for {
		checkTranscodes()
		time.Sleep(transcodePollInterval)
	}
}
