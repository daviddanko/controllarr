package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

const triggerPort = "5678"

var version = "dev"

func handleHealth(w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, "OK")
}

func main() {
	if tz := os.Getenv("TZ"); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			time.Local = loc
		}
	}
	log.SetFlags(log.Ldate | log.Ltime)
	setupFileLogging("/logs")
	if logFilePath == "" {
		setupFileLogging("logs") // local dev fallback
	}
	http.DefaultClient.Timeout = 30 * time.Second
	logSeparator()
	logInfo("Starting controllarr %s...", version)

	cfg = loadConfig()

	// ── Prowlarr connection check ─────────────────────────────────────────────
	if indexers, err := getIndexers(); err != nil {
		logProwlarr("Prowlarr: connection to %s FAILED — %v", cfg.ProwlarrURL, err)
		go startProwlarrReconnect()
	} else {
		prowlarrOK = true
		logProwlarr("Prowlarr: OK — found %d indexer(s) | default: %s | window: %s",
			len(indexers), strings.Join(cfg.DefaultIndexerNames, ", "), formatDuration(cfg.EnableDuration))
	}

	// ── Plex connection check ─────────────────────────────────────────────────
	if cfg.PlexURL != "" && cfg.PlexToken != "" {
		sessions, err := getPlexSessions()
		if err != nil {
			logPlex("Plex: connection to %s FAILED — %v", cfg.PlexURL, err)
			go startPlexReconnect()
		} else {
			logPlex("Plex: OK — %d active session(s) | users: %s | schedule: %s",
				len(sessions),
				strings.Join(cfg.PlexStopUsers, ", "),
				func() string {
					var ts []string
					for _, t := range cfg.PlexStopTimes {
						ts = append(ts, fmt.Sprintf("%02d:%02d", t.hour, t.min))
					}
					return strings.Join(ts, ", ")
				}())
			go startPlexScheduler()
		}
	}

	// ── qBittorrent connection check ──────────────────────────────────────────
	if cfg.QbitURL != "" {
		if body, err := qbitRequest("/api/v2/torrents/info"); err != nil {
			logQbit("qBit: connection to %s FAILED — %v", cfg.QbitURL, err)
			go startQbitReconnect()
		} else {
			var torrents []QbitTorrent
			json.Unmarshal(body, &torrents)
			logQbit("qBit: OK — %d torrent(s) | cleanup interval: %s | max seed time: %.0fd | max ratio: %.1f",
				len(torrents), formatDuration(cfg.QbitInterval), cfg.QbitMaxSeedDays, cfg.QbitMaxRatio)
			go startQbitScheduler()
		}
	}

	if cfg.NtfyURL != "" {
		logInfo("ntfy: Radarr/Sonarr upgrade notifications enabled → %s", cfg.NtfyURL)
	} else {
		logInfo("ntfy: NTFY_URL not set — Radarr/Sonarr upgrade notifications disabled")
	}

	logCalendarStartup()

	if logFilePath != "" {
		logInfo("Log file: %s — viewable at /logs", logFilePath)
	}

	http.HandleFunc("/health", handleHealth)
	http.HandleFunc("/enable-prowlarr", handleEnableProwlarr)
	http.HandleFunc("/radarr-webhook", handleRadarrWebhook)
	http.HandleFunc("/sonarr-webhook", handleSonarrWebhook)
	http.HandleFunc("/icon.png", handleIcon)
	http.HandleFunc("/favicon.png", handleFavicon)
	http.HandleFunc("/apple-touch-icon.png", handleIcon)
	http.HandleFunc("/manifest.webmanifest", handleManifest)
	http.HandleFunc("/calendar/poster", handleCalendarPoster)
	http.HandleFunc("/calendar", handleCalendar)
	http.HandleFunc("/logs", handleLogs)
	http.HandleFunc("/", handleCalendar)

	logInfo("Listening on port %s", triggerPort)
	if err := http.ListenAndServe(":"+triggerPort, nil); err != nil {
		log.Fatalf("HTTP server error: %v", err)
	}
}
