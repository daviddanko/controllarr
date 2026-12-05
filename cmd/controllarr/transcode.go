package main

import (
	"time"
)

// ── Plex transcode notifications ──────────────────────────────────────────────
//
// Polls /status/sessions (the same call the Plex dashboard makes) and sends an
// ntfy message whenever a stream switches into video transcoding and again
// when it stops. Audio transcoding is deliberately ignored.

const transcodePollInterval = 60 * time.Second

// transcodeForgetAfter is how many polls a stream may be missing before its
// state is dropped. Changing quality can restart the stream, so it may vanish
// for a poll; keeping the state lets the switch back still be reported.
const transcodeForgetAfter = 3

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
	title := s.User.Title + " is transcoding video"
	if !transcoding {
		title = s.User.Title + " is no longer transcoding video"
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
	live := map[string]bool{}
	for _, s := range sessions {
		key := transcodeKey(s)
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

func startTranscodeWatcher() {
	for {
		checkTranscodes()
		time.Sleep(transcodePollInterval)
	}
}
