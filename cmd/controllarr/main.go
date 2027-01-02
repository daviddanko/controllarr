package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/controllarr/controllarr/cmd/controllarr/taste"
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
	// everything controllarr keeps (settings.json, the log, cleanup/,
	// history/) is in the /config mount
	setupFileLogging("/config")
	if logFilePath == "" {
		setupFileLogging("config") // local dev fallback
	}
	http.DefaultClient.Timeout = 30 * time.Second
	logSeparator()
	if version == "dev" {
		logInfo("Controllarr: starting")
	} else {
		logInfo("Controllarr: starting — %s", version)
	}

	setConf(loadConfig())
	logSettingsProblems()
	setupHistory()
	setupCleanup()
	setupInterest()
	setupEpisodeEmails()
	setupSentReminders()
	setupTaste()
	go logEmailsOn()
	go startReminders()
	go startTranscodeEmails()
	go startReminderForecast()

	// Startup checks run in the background with a few silent retries (see
	// startupProbe) so a host reboot, where neighbours come up after us, does
	// not log a spurious failure. Only a failure that survives those retries is
	// logged. From then on each is watched (service.go).

	// ── Prowlarr connection check ─────────────────────────────────────────────
	if conf().ProwlarrURL == "" {
		logProwlarr("Prowlarr: not configured — prowlarr.url not set")
	} else {
		go prowlarrService.watch()
	}

	// ── Plex connection check ─────────────────────────────────────────────────
	if conf().PlexURL != "" && conf().PlexToken != "" {
		go plexService.watch()
		go startSessionWatcher(plexEvents())
		go startTrackKeeper(plexEvents())
		go startPlexEvents()
	}

	// ── qBittorrent connection check ──────────────────────────────────────────
	if conf().QbitURL != "" {
		go qbitService.watch()
	}

	if conf().NtfyURL != "" {
		var uses []string
		if conf().NotifyMovies {
			uses = append(uses, "movie upgrades")
		}
		if conf().NotifyEpisodes {
			uses = append(uses, "episode upgrades")
		}
		if conf().PlexURL != "" && conf().PlexToken != "" && conf().PlexTranscodeNotify {
			uses = append(uses, "Plex transcodes")
		}
		if conf().NotifyQueued {
			uses = append(uses, "added to Cleanup")
		}
		if conf().NotifyDeleted {
			uses = append(uses, "deleted by Cleanup")
		}
		if conf().NotifyErrors {
			uses = append(uses, "errors")
		}
		logNtfy("ntfy: on — %s | %s", orNone(strings.Join(uses, ", ")), conf().NtfyURL)
	} else {
		logNtfy("ntfy: not configured — ntfy.url not set")
	}

	logCalendarStartup()

	http.HandleFunc("/health", handleHealth)
	http.HandleFunc("/enable-prowlarr", handleEnableProwlarr)
	http.HandleFunc("/radarr-webhook", handleRadarrWebhook)
	http.HandleFunc("/sonarr-webhook", handleSonarrWebhook)
	http.HandleFunc("/qbit/tag", handleQbitTag)
	http.HandleFunc("/plex/sessions", handlePlexSessions)
	http.HandleFunc("/plex/stop", handlePlexStop)
	http.HandleFunc("/icon.png", handleIcon)
	http.HandleFunc("/favicon.png", handleFavicon)
	http.HandleFunc("/fonts/inter-latin.woff2", handleFont(interLatin))
	http.HandleFunc("/fonts/inter-latin-ext.woff2", handleFont(interLatinExt))
	http.HandleFunc("/apple-touch-icon.png", handleIcon)
	http.HandleFunc("/manifest.webmanifest", handleManifest)
	http.HandleFunc("/calendar/poster", handleCalendarPoster)
	http.HandleFunc("/calendar/card", handleCalendarCard)
	http.HandleFunc("/calendar/interested", handleInterested)
	http.HandleFunc("/calendar", handleCalendar)
	http.HandleFunc("/logs", handleLogs)
	http.HandleFunc("/history", handleHistory)
	http.HandleFunc("/history/poster", handleHistoryPoster)
	http.HandleFunc("/history/rows", handleHistoryRows)
	http.HandleFunc("/settings", handleSettings)
	http.HandleFunc("/settings/choices/", handleSettingsChoices)
	http.HandleFunc("/settings/connections", handleConnections)
	http.HandleFunc("/cleanup", handleCleanup)
	http.HandleFunc("/cleanup/poster", handleCleanupPoster)
	http.HandleFunc("/cleanup/", handleCleanupAction)
	http.HandleFunc("/settings/taste", tasteApp.AccountsHandler("/settings#taste", showTasteAccounts))
	http.HandleFunc(taste.Path, tasteApp.Handler(renderTaste))
	http.HandleFunc("/", handleCalendar)

	logInfo("Controllarr: listening — port %s", triggerPort)
	if err := http.ListenAndServe(":"+triggerPort, logRequests(gzipPages(http.DefaultServeMux))); err != nil {
		log.Fatalf("HTTP server error: %v", err)
	}
}
