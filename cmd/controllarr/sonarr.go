package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

type SonarrWebhookPayload struct {
	EventType string `json:"eventType"`
	IsUpgrade bool   `json:"isUpgrade"`
	Series    struct {
		ID     int    `json:"id"`
		Title  string `json:"title"`
		TvdbID int    `json:"tvdbId"`
		TmdbID int    `json:"tmdbId"`
	} `json:"series"`
	Episodes []struct {
		SeasonNumber  int    `json:"seasonNumber"`
		EpisodeNumber int    `json:"episodeNumber"`
		Title         string `json:"title"`
	} `json:"episodes"`
	EpisodeFile struct {
		Quality   string           `json:"quality"`
		Languages []RadarrLanguage `json:"languages"`
	} `json:"episodeFile"`
	DeletedFiles []struct {
		Quality   string           `json:"quality"`
		Languages []RadarrLanguage `json:"languages"`
	} `json:"deletedFiles"`
}

func describeEpisodes(payload SonarrWebhookPayload) string {
	if len(payload.Episodes) == 0 {
		return ""
	}
	season := payload.Episodes[0].SeasonNumber
	first := payload.Episodes[0].EpisodeNumber
	last := payload.Episodes[len(payload.Episodes)-1].EpisodeNumber
	if first == last {
		return fmt.Sprintf("S%02dE%02d", season, first)
	}
	return fmt.Sprintf("S%02dE%02d-E%02d", season, first, last)
}

func handleSonarrWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var payload SonarrWebhookPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !payload.IsUpgrade {
		if payload.EventType == "Download" {
			queueEpisodeEmails(payload)
		}
		logArrDebug("Sonarr: webhook %s for %s — not an upgrade, nothing to send", payload.EventType, payload.Series.Title)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	newDesc := describeMovieFile(payload.EpisodeFile.Quality, payload.EpisodeFile.Languages)
	msg := fmt.Sprintf("%s %s: %s", payload.Series.Title, describeEpisodes(payload), newDesc)
	if len(payload.DeletedFiles) > 0 {
		oldDesc := describeMovieFile(payload.DeletedFiles[0].Quality, payload.DeletedFiles[0].Languages)
		msg = fmt.Sprintf("%s %s: %s → %s", payload.Series.Title, describeEpisodes(payload), oldDesc, newDesc)
	}

	logSonarr("Sonarr: upgrade detected — %s", msg)
	if !conf().NotifyEpisodes {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if conf().NtfyURL == "" {
		logError("Sonarr: ntfy.url not set — skipping notification")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := sendNtfy("Episode upgraded", msg); err != nil {
		logError("Sonarr: ERROR sending ntfy notification — %v", err)
		http.Error(w, "notification failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ── Calendar ──────────────────────────────────────────────────────────────────

type sonarrCalEpisode struct {
	ID            int    `json:"id"`
	Title         string `json:"title"`
	SeasonNumber  int    `json:"seasonNumber"`
	EpisodeNumber int    `json:"episodeNumber"`
	AirDateUtc    string `json:"airDateUtc"`
	HasFile       bool   `json:"hasFile"`
	FinaleType    string `json:"finaleType"` // "series" | "season" | "midseason" (empty if not a finale)
	Series        struct {
		ID        int    `json:"id"`
		Title     string `json:"title"`
		TitleSlug string `json:"titleSlug"`
		TmdbID    int    `json:"tmdbId"`
	} `json:"series"`
}

// sonarrBadge returns a short label for notable episodes (premieres / finales)
// and a kind used for styling: "premiere", "finale", or "".
func sonarrBadge(e sonarrCalEpisode) (label, kind string) {
	switch e.FinaleType {
	case "series":
		return "Series finale", "finale"
	case "season":
		return "Season finale", "finale"
	case "midseason":
		return "Midseason finale", "finale"
	}
	if e.EpisodeNumber == 1 && e.SeasonNumber >= 1 {
		if e.SeasonNumber == 1 {
			return "Series premiere", "premiere"
		}
		return "Season premiere", "premiere"
	}
	return "", ""
}

func fetchSonarrCalendar(start, end time.Time) ([]sonarrCalEpisode, error) {
	q := url.Values{}
	q.Set("start", start.UTC().Format(time.RFC3339))
	q.Set("end", end.UTC().Format(time.RFC3339))
	q.Set("unmonitored", "false")
	q.Set("includeSeries", "true")

	resp, err := arrRequest(conf().SonarrURL, conf().SonarrAPIKey, "/api/v3/calendar?"+q.Encode())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Sonarr returned status %d", resp.StatusCode)
	}
	var episodes []sonarrCalEpisode
	if err := json.NewDecoder(resp.Body).Decode(&episodes); err != nil {
		return nil, fmt.Errorf("decode calendar: %w", err)
	}
	return episodes, nil
}
