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

type QbitTorrent struct {
	Hash           string  `json:"hash"`
	Name           string  `json:"name"`
	Ratio          float64 `json:"ratio"`
	SeedingTime    int64   `json:"seeding_time"` // seconds
	MaxRatio       float64 `json:"max_ratio"`
	MaxSeedingTime int64   `json:"max_seeding_time"` // minutes
	State          string  `json:"state"`
	Tracker        string  `json:"tracker"`
	Tags           string  `json:"tags"` // comma-separated
}

// hasKeepTag reports whether the torrent carries the configured "keep" tag,
// which exempts it from share-limit enforcement and from ratio/seed-time
// removal (unregistered torrents are still cleaned up).
func (t QbitTorrent) hasKeepTag() bool {
	if cfg.QbitKeepTag == "" {
		return false
	}
	for _, tag := range strings.Split(t.Tags, ",") {
		if strings.EqualFold(strings.TrimSpace(tag), cfg.QbitKeepTag) {
			return true
		}
	}
	return false
}

type QbitTrackerEntry struct {
	Message string `json:"msg"`
}

func qbitRequest(path string) ([]byte, error) {
	req, err := http.NewRequest("GET", cfg.QbitURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.QbitAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("qBittorrent rejected API key (status %d)", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func qbitDelete(hash string) error {
	data := url.Values{}
	data.Set("hashes", hash)
	data.Set("deleteFiles", "true")

	req, err := http.NewRequest("POST", cfg.QbitURL+"/api/v2/torrents/delete", strings.NewReader(data.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+cfg.QbitAPIKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("delete returned status %d", resp.StatusCode)
	}
	return nil
}

func qbitApplyLimits(torrents []QbitTorrent) (int, error) {
	wantSeedMins := int64(cfg.QbitMaxSeedDays * 24 * 60)
	wantRatio := cfg.QbitMaxRatio

	var toTag []string
	var taggedNames []string
	for _, t := range torrents {
		if t.hasKeepTag() {
			continue
		}
		if t.MaxRatio != wantRatio || t.MaxSeedingTime != wantSeedMins {
			toTag = append(toTag, t.Hash)
			taggedNames = append(taggedNames, t.Name)
		}
	}
	if len(toTag) == 0 {
		return 0, nil
	}

	// Send in batches of 100 to avoid request size limits
	const batchSize = 100
	for i := 0; i < len(toTag); i += batchSize {
		end := i + batchSize
		if end > len(toTag) {
			end = len(toTag)
		}
		data := url.Values{}
		data.Set("hashes", strings.Join(toTag[i:end], "|"))
		data.Set("ratioLimit", fmt.Sprintf("%.2f", wantRatio))
		data.Set("seedingTimeLimit", fmt.Sprintf("%d", wantSeedMins))
		data.Set("inactiveSeedingTimeLimit", "-2")
		data.Set("shareLimitAction", "RemoveWithContent")

		req, err := http.NewRequest("POST", cfg.QbitURL+"/api/v2/torrents/setShareLimits", strings.NewReader(data.Encode()))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", "Bearer "+cfg.QbitAPIKey)
		req.Header.Set("Referer", cfg.QbitURL)

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("setShareLimits returned status %d body=%s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		}
	}

	for _, name := range taggedNames {
		logQbit("qBit: tagged %q", name)
	}
	return len(taggedNames), nil
}

func qbitTrackerMessages(hash string) []string {
	body, err := qbitRequest("/api/v2/torrents/trackers?hash=" + hash)
	if err != nil {
		return nil
	}
	var entries []QbitTrackerEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil
	}
	var msgs []string
	for _, e := range entries {
		if e.Message != "" {
			msgs = append(msgs, e.Message)
		}
	}
	return msgs
}

func isUnregistered(msgs []string) bool {
	for _, m := range msgs {
		lower := strings.ToLower(m)
		if strings.Contains(lower, "unregistered") ||
			strings.Contains(lower, "not registered") ||
			strings.Contains(lower, "torrent not found") ||
			strings.Contains(lower, "torrent is not found") ||
			strings.Contains(lower, "unknown torrent") {
			return true
		}
	}
	return false
}

func runQbitCleanupOnce() error {
	logQbitDebug("qBit: starting maintenance")

	body, err := qbitRequest("/api/v2/torrents/info")
	if err != nil {
		return fmt.Errorf("fetch torrents: %w", err)
	}

	var torrents []QbitTorrent
	if err := json.Unmarshal(body, &torrents); err != nil {
		return fmt.Errorf("decode torrents: %w", err)
	}

	tagged, err := qbitApplyLimits(torrents)
	if err != nil {
		logError("qBit: ERROR applying limits: %v", err)
	}

	var removed []string
	var errored []string

	for _, t := range torrents {
		seedDays := float64(t.SeedingTime) / 86400.0
		keep := t.hasKeepTag()
		ratioHit := !keep && t.Ratio >= cfg.QbitMaxRatio
		seedTimeHit := !keep && seedDays >= cfg.QbitMaxSeedDays
		unregistered := isUnregistered(qbitTrackerMessages(t.Hash))

		if !unregistered && !ratioHit && !seedTimeHit {
			continue
		}

		var reasons []string
		if unregistered {
			reasons = append(reasons, "unregistered")
		}
		if ratioHit {
			reasons = append(reasons, fmt.Sprintf("ratio %.2f >= %.2f", t.Ratio, cfg.QbitMaxRatio))
		}
		if seedTimeHit {
			reasons = append(reasons, fmt.Sprintf("seed time %.1fd >= %.0fd", seedDays, cfg.QbitMaxSeedDays))
		}

		if err := qbitDelete(t.Hash); err != nil {
			logError("qBit: ERROR removing %q: %v", t.Name, err)
			errored = append(errored, t.Name)
		} else {
			logQbit("qBit: removed %q (%s)", t.Name, strings.Join(reasons, ", "))
			removed = append(removed, t.Name)
		}
	}

	if tagged == 0 && len(removed) == 0 && len(errored) == 0 {
		logQbitDebug("qBit: nothing to tag or remove")
		return nil
	}
	if len(errored) > 0 {
		logQbit("qBit: FAILED to remove: %s", strings.Join(errored, ", "))
	}
	return nil
}

func startQbitScheduler() {
	for {
		withRetry("qBit", logQbit, func() error {
			return runQbitCleanupOnce()
		})
		next := time.Now().Add(cfg.QbitInterval)
		logQbitDebug("qBit: next run at %s (in %s)", next.Format("15:04"), formatDuration(cfg.QbitInterval))
		time.Sleep(cfg.QbitInterval)
	}
}

func startQbitReconnect() {
	failCount := 1 // the failure that triggered this loop
	alerted := false
	for attempt := 0; ; attempt++ {
		wait := reconnectDelay(attempt)
		logQbit("qBit: retrying in %s...", formatDuration(wait))
		time.Sleep(wait)
		if body, err := qbitRequest("/api/v2/torrents/info"); err != nil {
			failCount++
			logQbit("qBit: retry failed — %v", err)
			if !alerted && failCount >= alertAfterFailures {
				alerted = true
				notifyError(fmt.Sprintf("qBit: connection to %s FAILED — %v", cfg.QbitURL, err))
			}
		} else {
			var torrents []QbitTorrent
			json.Unmarshal(body, &torrents)
			logQbit("qBit: connected — %d torrent(s) | cleanup interval: %s | max seed time: %.0fd | max ratio: %.1f",
				len(torrents), formatDuration(cfg.QbitInterval), cfg.QbitMaxSeedDays, cfg.QbitMaxRatio)
			if alerted {
				notifyRecovered(fmt.Sprintf("qBit: connection to %s restored", cfg.QbitURL))
			}
			go startQbitScheduler()
			return
		}
	}
}
