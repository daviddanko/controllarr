package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type RadarrWebhookPayload struct {
	EventType string `json:"eventType"`
	IsUpgrade bool   `json:"isUpgrade"`
	Movie     struct {
		Title  string `json:"title"`
		Year   int    `json:"year"`
		TmdbID int    `json:"tmdbId"`
	} `json:"movie"`
	MovieFile struct {
		Quality   string           `json:"quality"`
		Languages []RadarrLanguage `json:"languages"`
	} `json:"movieFile"`
	DeletedFiles []struct {
		Quality   string           `json:"quality"`
		Languages []RadarrLanguage `json:"languages"`
	} `json:"deletedFiles"`
}

type RadarrLanguage struct {
	Name string `json:"name"`
}

func describeMovieFile(quality string, languages []RadarrLanguage) string {
	var langs []string
	for _, l := range languages {
		if l.Name != "" {
			langs = append(langs, l.Name)
		}
	}
	if len(langs) == 0 {
		return quality
	}
	return fmt.Sprintf("%s [%s]", quality, strings.Join(langs, ", "))
}

func handleRadarrWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var payload RadarrWebhookPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !payload.IsUpgrade {
		if payload.EventType == "Download" {
			queueMovieEmails(payload)
		}
		logArrDebug("Radarr: webhook %s for %s — not an upgrade, nothing to send", payload.EventType, payload.Movie.Title)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	newDesc := describeMovieFile(payload.MovieFile.Quality, payload.MovieFile.Languages)
	msg := fmt.Sprintf("%s (%d): %s", payload.Movie.Title, payload.Movie.Year, newDesc)
	if len(payload.DeletedFiles) > 0 {
		oldDesc := describeMovieFile(payload.DeletedFiles[0].Quality, payload.DeletedFiles[0].Languages)
		msg = fmt.Sprintf("%s (%d): %s → %s", payload.Movie.Title, payload.Movie.Year, oldDesc, newDesc)
	}

	logRadarr("Radarr: upgrade detected — %s", msg)
	if !conf().NotifyMovies {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if conf().NtfyURL == "" {
		logError("Radarr: ntfy.url not set — skipping notification")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := sendNtfy("Movie upgraded", msg); err != nil {
		logError("Radarr: ERROR sending ntfy notification — %v", err)
		http.Error(w, "notification failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ── Calendar ──────────────────────────────────────────────────────────────────

type radarrCalMovie struct {
	ID             int    `json:"id"`
	Title          string `json:"title"`
	Year           int    `json:"year"`
	DigitalRelease string `json:"digitalRelease"`
	HasFile        bool   `json:"hasFile"`
	TitleSlug      string `json:"titleSlug"`
}

func fetchRadarrCalendar(start, end time.Time) ([]radarrCalMovie, error) {
	q := url.Values{}
	q.Set("start", start.UTC().Format(time.RFC3339))
	q.Set("end", end.UTC().Format(time.RFC3339))
	q.Set("unmonitored", "false")

	resp, err := arrRequest(conf().RadarrURL, conf().RadarrAPIKey, "/api/v3/calendar?"+q.Encode())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Radarr returned status %d", resp.StatusCode)
	}
	var movies []radarrCalMovie
	if err := json.NewDecoder(resp.Body).Decode(&movies); err != nil {
		return nil, fmt.Errorf("decode calendar: %w", err)
	}
	return movies, nil
}
