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
	"sync"
	"sync/atomic"
	"time"
)

// ── Tautulli history import ───────────────────────────────────────────────────
//
// POST /history/import-tautulli pulls every session from Tautulli's
// get_history API (TAUTULLI_URL + TAUTULLI_API_KEY, ungrouped) plus each
// session's get_stream_data for the video-only decision and quality, and
// merges them into plex-history.jsonl. Plays imported earlier are replaced, so
// it can be re-run; a session controllarr recorded itself (same user and item,
// started within 5 minutes) wins over Tautulli's copy.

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
	RowID            flexInt `json:"row_id"`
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
		"apikey": {key}, "cmd": {"get_history"}, "grouping": {"0"},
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

type tautulliStream struct {
	Response struct {
		Result string `json:"result"`
		Data   struct {
			VideoDecision       string `json:"video_decision"` // direct play, copy, transcode
			AudioDecision       string `json:"audio_decision"`
			VideoFullResolution string `json:"video_full_resolution"`
			VideoResolution     string `json:"video_resolution"`
			VideoCodec          string `json:"video_codec"`
		} `json:"data"`
	} `json:"response"`
}

// fetchTautulliStream returns one session's video decision and source
// quality; ok=false when Tautulli has no stream data for it.
func fetchTautulliStream(client *http.Client, base, key string, rowID int64) (decision, quality string, audioTC, ok bool) {
	q := url.Values{"apikey": {key}, "cmd": {"get_stream_data"}, "row_id": {strconv.FormatInt(rowID, 10)}}
	resp, err := client.Get(base + "/api/v2?" + q.Encode())
	if err != nil {
		return "", "", false, false
	}
	defer resp.Body.Close()
	var ts tautulliStream
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&ts) != nil || ts.Response.Result != "success" {
		return "", "", false, false
	}
	d := ts.Response.Data
	switch d.VideoDecision {
	case "transcode":
		decision = decisionTranscode
	case "copy":
		decision = decisionDirectStream
	case "":
		return "", "", false, false
	default:
		decision = decisionDirectPlay
	}
	res := d.VideoFullResolution
	if res == "" && d.VideoResolution != "" {
		res = d.VideoResolution
		if isAllDigits(res) {
			res += "p"
		}
	}
	if strings.EqualFold(res, "4k") || strings.EqualFold(res, "sd") {
		res = strings.ToUpper(res)
	}
	return decision, strings.TrimSpace(res + " " + strings.ToUpper(d.VideoCodec)), d.AudioDecision == "transcode", true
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

	imported := make([]playRecord, 0, len(rows))
	rowIDs := make([]int64, 0, len(rows))
	for _, row := range rows {
		if row.Started > 0 {
			imported = append(imported, row.toRecord())
			rowIDs = append(rowIDs, int64(row.RowID))
		}
	}
	logPlex("Plex: history — fetched %d session(s) from Tautulli, reading stream details...", len(imported))

	// get_stream_data has the video-only decision (transcode_decision also
	// counts audio) and the source quality. One call per session, 8 at once.
	client := &http.Client{Timeout: 30 * time.Second}
	jobs := make(chan int)
	var wg sync.WaitGroup
	var missing atomic.Int64
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if d, q, atc, ok := fetchTautulliStream(client, cfg.TautulliURL, cfg.TautulliAPIKey, rowIDs[i]); ok {
					imported[i].Decision, imported[i].Quality, imported[i].AudioTC = d, q, atc
				} else {
					missing.Add(1)
				}
			}
		}()
	}
	for i := range imported {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if n := missing.Load(); n > 0 {
		logPlex("Plex: history — no stream details for %d session(s); kept Tautulli's overall decision", n)
	}

	// Ungrouped sessions only say where each one stopped. A session that
	// resumes the previous one started where that one stopped.
	sort.SliceStable(imported, func(i, j int) bool { return imported[i].Start.Before(imported[j].Start) })
	lastOf := map[string]int{} // user → index of their previous session
	for i := range imported {
		r := &imported[i]
		u := strings.ToLower(r.User)
		if j, ok := lastOf[u]; ok {
			prev := imported[j]
			if playItemKey(prev) == playItemKey(*r) && prev.Progress < playFinishedPct &&
				r.Start.Sub(prev.Stop) < playResumeWithin && prev.Progress <= r.Progress {
				r.From = prev.Progress
			}
		}
		lastOf[u] = i
	}

	historyMu.Lock()
	defer historyMu.Unlock()
	all, err := readHistory()
	if err != nil {
		return 0, 0, err
	}
	// Drop what an earlier import brought in; keep controllarr's own plays.
	var recs []playRecord
	for _, r := range all {
		if r.Source != "tautulli" {
			recs = append(recs, r)
		}
	}
	// Only controllarr's own sessions count as duplicates: two Tautulli
	// sessions minutes apart (a quality restart) are both real.
	seen := map[string][]time.Time{}
	key := func(r playRecord) string { return strings.ToLower(r.User) + "|" + r.RatingKey + "|" + r.Media }
	for _, r := range recs {
		seen[key(r)] = append(seen[key(r)], r.Start)
	}
	for _, r := range imported {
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
		recs = append(recs, r)
		added++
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
	logPlex("Plex: history — imported %d session(s) from Tautulli (%d already recorded by controllarr)", added, skipped)
	fmt.Fprintf(w, "Imported %d sessions from Tautulli (%d already recorded by controllarr)\n", added, skipped)
}
