package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ── Tautulli history import ───────────────────────────────────────────────────
//
// POST /history/import-tautulli pulls every play from Tautulli's get_history
// API (TAUTULLI_URL + TAUTULLI_API_KEY) and merges it into plex-history.jsonl.
// Safe to run more than once: a play already on file (same user and item,
// started within 5 minutes) is skipped, so it also tolerates running while
// both Tautulli and controllarr are recording.

const tautulliPage = 1000

// flexInt accepts a JSON number, a numeric string, "" or null — Tautulli
// mixes them, depending on version and field.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(bytes.TrimSpace(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*f = 0
		return nil
	}
	*f = flexInt(n)
	return nil
}

type tautulliRow struct {
	Started          flexInt `json:"started"`
	Stopped          flexInt `json:"stopped"`
	Duration         flexInt `json:"duration"`
	PlayDuration     flexInt `json:"play_duration"`
	PausedCounter    flexInt `json:"paused_counter"`
	User             string  `json:"user"`
	FriendlyName     string  `json:"friendly_name"`
	Player           string  `json:"player"`
	Product          string  `json:"product"`
	Platform         string  `json:"platform"`
	IPAddress        string  `json:"ip_address"`
	Location         string  `json:"location"`
	MediaType        string  `json:"media_type"`
	RatingKey        flexInt `json:"rating_key"`
	Title            string  `json:"title"`
	FullTitle        string  `json:"full_title"`
	GrandparentTitle string  `json:"grandparent_title"`
	ParentMediaIndex flexInt `json:"parent_media_index"`
	MediaIndex       flexInt `json:"media_index"`
	Year             flexInt `json:"year"`
	TranscodeDecis   string  `json:"transcode_decision"` // direct play, copy, transcode
	PercentComplete  flexInt `json:"percent_complete"`
}

type tautulliResp struct {
	Response struct {
		Result  string `json:"result"`
		Message string `json:"message"`
		Data    struct {
			RecordsFiltered int           `json:"recordsFiltered"`
			Data            []tautulliRow `json:"data"`
		} `json:"data"`
	} `json:"response"`
}

func fetchTautulliPage(base, key string, start int) ([]tautulliRow, int, error) {
	q := url.Values{
		"apikey": {key}, "cmd": {"get_history"}, "grouping": {"1"},
		"order_column": {"date"}, "order_dir": {"asc"},
		"start": {strconv.Itoa(start)}, "length": {strconv.Itoa(tautulliPage)},
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(base + "/api/v2?" + q.Encode())
	if err != nil {
		return nil, 0, fmt.Errorf("Tautulli unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("Tautulli returned status %d", resp.StatusCode)
	}
	var tr tautulliResp
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return nil, 0, fmt.Errorf("decode Tautulli history: %w", err)
	}
	if tr.Response.Result != "success" {
		return nil, 0, fmt.Errorf("Tautulli: %s", tr.Response.Message)
	}
	return tr.Response.Data.Data, tr.Response.Data.RecordsFiltered, nil
}

func (t tautulliRow) toRecord() playRecord {
	r := playRecord{
		Start: time.Unix(int64(t.Started), 0), Stop: time.Unix(int64(t.Stopped), 0),
		User: t.User, Title: t.Title, Type: t.MediaType, IP: t.IPAddress,
		Location: t.Location, Progress: int(t.PercentComplete), Source: "tautulli",
	}
	if r.User == "" {
		r.User = t.FriendlyName
	}
	if t.RatingKey > 0 {
		r.RatingKey = strconv.FormatInt(int64(t.RatingKey), 10)
	}
	switch {
	case t.MediaType == "episode" && t.GrandparentTitle != "":
		r.Show = t.GrandparentTitle
		r.Media = fmt.Sprintf("%s · S%02dE%02d", t.GrandparentTitle, t.ParentMediaIndex, t.MediaIndex)
	case t.MediaType == "movie" && t.Year > 0:
		r.Media = fmt.Sprintf("%s (%d)", t.Title, t.Year)
	case t.FullTitle != "":
		r.Media = t.FullTitle
	default:
		r.Media = t.Title
	}
	// Same "Living Room (Plex for Apple TV)" shape as live plays.
	var s PlexSession
	s.Player.Title, s.Player.Product, s.Player.Platform = t.Player, t.Product, t.Platform
	r.Player = s.playerLabel()

	switch t.TranscodeDecis {
	case "transcode":
		r.Decision = decisionTranscode
	case "copy":
		r.Decision = decisionDirectStream
	default:
		r.Decision = decisionDirectPlay
	}
	switch {
	case t.PlayDuration > 0:
		r.PlayedSec = int64(t.PlayDuration)
	case t.Duration > 0:
		r.PlayedSec = int64(t.Duration)
	default:
		r.PlayedSec = max(int64(t.Stopped-t.Started-t.PausedCounter), 0)
	}
	return r
}

// importTautulli merges Tautulli's history into the file and returns how many
// plays were added and how many were already present.
func importTautulli() (added, skipped int, err error) {
	if historyPath == "" {
		return 0, 0, fmt.Errorf("history is not being saved (no log directory, or PLEX_HISTORY=false)")
	}
	if cfg.TautulliURL == "" || cfg.TautulliAPIKey == "" {
		return 0, 0, fmt.Errorf("set TAUTULLI_URL and TAUTULLI_API_KEY first")
	}
	var rows []tautulliRow
	for start := 0; ; start += tautulliPage {
		page, total, err := fetchTautulliPage(cfg.TautulliURL, cfg.TautulliAPIKey, start)
		if err != nil {
			return 0, 0, err
		}
		rows = append(rows, page...)
		if len(page) < tautulliPage || len(rows) >= total {
			break
		}
	}

	historyMu.Lock()
	defer historyMu.Unlock()
	recs, err := readHistory()
	if err != nil {
		return 0, 0, err
	}
	seen := map[string][]time.Time{}
	key := func(r playRecord) string { return strings.ToLower(r.User) + "|" + r.RatingKey + "|" + r.Media }
	for _, r := range recs {
		seen[key(r)] = append(seen[key(r)], r.Start)
	}
	for _, row := range rows {
		if row.Started == 0 {
			continue
		}
		r := row.toRecord()
		dup := false
		for _, t := range seen[key(r)] {
			if d := t.Sub(r.Start); d > -5*time.Minute && d < 5*time.Minute {
				dup = true
				break
			}
		}
		if dup {
			skipped++
			continue
		}
		seen[key(r)] = append(seen[key(r)], r.Start)
		recs = append(recs, r)
		added++
	}
	if added == 0 {
		return 0, skipped, nil
	}
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].Start.Before(recs[j].Start) })

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, r := range recs {
		enc.Encode(r)
	}
	tmp := historyPath + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0644); err != nil {
		return 0, 0, err
	}
	return added, skipped, os.Rename(tmp, historyPath)
}

func handleTautulliImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed — use POST", http.StatusMethodNotAllowed)
		return
	}
	logPlex("Plex: history — importing from Tautulli at %s...", cfg.TautulliURL)
	added, skipped, err := importTautulli()
	if err != nil {
		logError("Plex: history — ERROR importing from Tautulli: %v", err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	logPlex("Plex: history — imported %d play(s) from Tautulli (%d already present)", added, skipped)
	fmt.Fprintf(w, "Imported %d plays from Tautulli (%d already present)\n", added, skipped)
}
