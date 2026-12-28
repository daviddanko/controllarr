package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// qbitRunMu keeps an on-demand run from overlapping a scheduled one.
var qbitRunMu sync.Mutex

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

	Trackers *[]QbitTrackerEntry `json:"trackers"` // nil: not in the list
}

func (t QbitTorrent) hasTag(name string) bool {
	if name == "" {
		return false
	}
	for _, tag := range strings.Split(t.Tags, ",") {
		if strings.EqualFold(strings.TrimSpace(tag), name) {
			return true
		}
	}
	return false
}

// limits returns the seed-time (days) and ratio limits for the torrent:
// the short-tag limits when it carries qbittorrent.short.tag, the long-tag limits
// when it carries qbittorrent.long.tag, else the defaults. A negative value means
// no limit.
func (t QbitTorrent) limits() (seedDays, ratio float64) {
	if t.hasTag(conf().QbitShortTag) {
		if conf().QbitShortHours < 0 {
			return -1, conf().QbitShortRatio
		}
		return conf().QbitShortHours / 24, conf().QbitShortRatio
	}
	if t.hasTag(conf().QbitLongTag) {
		return conf().QbitLongDays, conf().QbitLongRatio
	}
	return conf().QbitMaxSeedDays, conf().QbitMaxRatio
}

type QbitTrackerEntry struct {
	URL     string `json:"url"`
	Status  int    `json:"status"`
	Message string `json:"msg"`
}

func qbitRequest(path string) ([]byte, error) {
	req, err := http.NewRequest("GET", conf().QbitURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+conf().QbitAPIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("qBittorrent rejected API key (status %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("qBittorrent returned status %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func qbitDelete(hash string) error {
	data := url.Values{}
	data.Set("hashes", hash)
	data.Set("deleteFiles", "true")

	req, err := http.NewRequest("POST", conf().QbitURL+"/api/v2/torrents/delete", strings.NewReader(data.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+conf().QbitAPIKey)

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
	type limitKey struct {
		seedMins int64
		ratio    float64
	}
	groups := map[limitKey][]string{}
	var taggedNames []string
	for _, t := range torrents {
		days, ratio := t.limits()
		k := limitKey{-1, -1}
		if days > 0 {
			k.seedMins = int64(days * 24 * 60)
		}
		if ratio > 0 {
			k.ratio = ratio
		}
		if t.MaxRatio != k.ratio || t.MaxSeedingTime != k.seedMins {
			groups[k] = append(groups[k], t.Hash)
			taggedNames = append(taggedNames, t.Name)
		}
	}
	if len(taggedNames) == 0 {
		return 0, nil
	}

	// Send in batches of 100 to avoid request size limits
	const batchSize = 100
	for k, hashes := range groups {
		for i := 0; i < len(hashes); i += batchSize {
			end := i + batchSize
			if end > len(hashes) {
				end = len(hashes)
			}
			data := url.Values{}
			data.Set("hashes", strings.Join(hashes[i:end], "|"))
			data.Set("ratioLimit", fmt.Sprintf("%.2f", k.ratio))
			data.Set("seedingTimeLimit", fmt.Sprintf("%d", k.seedMins))
			data.Set("inactiveSeedingTimeLimit", "-2")
			data.Set("shareLimitAction", "RemoveWithContent")
			data.Set("shareLimitsMode", "MatchAny")

			req, err := http.NewRequest("POST", conf().QbitURL+"/api/v2/torrents/setShareLimits", strings.NewReader(data.Encode()))
			if err != nil {
				return 0, err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Authorization", "Bearer "+conf().QbitAPIKey)
			req.Header.Set("Referer", conf().QbitURL)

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
	}

	// a changed limit retags everything: one line then, the names in debug
	logName := logQbit
	if len(taggedNames) > 3 {
		logQbit("qBit: tagged %s", plural(len(taggedNames), "torrent"))
		logName = logQbitDebug
	}
	for _, name := range taggedNames {
		logName("qBit: tagged %q", name)
	}
	return len(taggedNames), nil
}

// torrentTrackers are the torrent's trackers: from the list, or asked for when
// qBittorrent (before 5.1) doesn't put them there.
func torrentTrackers(t QbitTorrent) []QbitTrackerEntry {
	if t.Trackers != nil {
		return *t.Trackers
	}
	body, err := qbitRequest("/api/v2/torrents/trackers?hash=" + t.Hash)
	if err != nil {
		return nil
	}
	var entries []QbitTrackerEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil
	}
	return entries
}

// isUnregistered: a tracker says it doesn't know the torrent, and no other
// tracker still does or hasn't been heard yet.
func isUnregistered(trackers []QbitTrackerEntry) bool {
	unknown := false
	for _, e := range trackers {
		if strings.HasPrefix(e.URL, "** [") { // DHT, PeX and LSD are listed too
			continue
		}
		switch e.Status {
		case 0: // switched off
			continue
		case 1, 2, 3: // not contacted yet, working, updating
			return false
		}
		lower := strings.ToLower(e.Message)
		for _, s := range []string{"unregistered", "not registered", "torrent not found", "torrent is not found", "unknown torrent"} {
			unknown = unknown || strings.Contains(lower, s)
		}
	}
	return unknown
}

// A tracker having a bad moment can call every torrent unregistered, so one
// only goes when a later run, at least this long after, finds the same.
const qbitUnregisteredWait = 30 * time.Minute

// qbitUnregistered is when each torrent was first found unregistered, by hash.
// Only used under qbitRunMu; a restart starts it over.
var qbitUnregistered = map[string]time.Time{}

// confirmUnregistered notes what this run found, and says whether it's sure.
func confirmUnregistered(t QbitTorrent, unregistered bool, now time.Time) bool {
	if !unregistered {
		delete(qbitUnregistered, t.Hash)
		return false
	}
	since, seen := qbitUnregistered[t.Hash]
	if !seen {
		qbitUnregistered[t.Hash] = now
		logQbit("qBit: the tracker says %q is unregistered — removed if the next run finds the same", t.Name)
		return false
	}
	return now.Sub(since) >= qbitUnregisteredWait
}

// qbitRunResult summarises one maintenance run.
type qbitRunResult struct {
	Tagged  int
	TagErr  error
	Removed []string
	Errored []string
}

func (r qbitRunResult) String() string {
	var parts []string
	if r.Tagged > 0 {
		parts = append(parts, fmt.Sprintf("tagged %d", r.Tagged))
	}
	if len(r.Removed) > 0 {
		parts = append(parts, fmt.Sprintf("removed %d", len(r.Removed)))
	}
	if r.TagErr != nil {
		parts = append(parts, "tagging FAILED")
	}
	if len(r.Errored) > 0 {
		parts = append(parts, fmt.Sprintf("FAILED to remove %d", len(r.Errored)))
	}
	if len(parts) == 0 {
		return "Nothing to tag or remove"
	}
	out := strings.Join(parts, ", ")
	return strings.ToUpper(out[:1]) + out[1:]
}

func runQbitCleanupOnce() error {
	_, err := runQbitMaintenance()
	return err
}

// runQbitMaintenance applies tags/limits, then removes torrents that hit
// their ratio or seed-time limit or whose tracker reports them unregistered
// (twice, see confirmUnregistered).
func runQbitMaintenance() (qbitRunResult, error) {
	qbitRunMu.Lock()
	defer qbitRunMu.Unlock()
	var res qbitRunResult
	logQbitDebug("qBit: starting maintenance")

	body, err := qbitRequest("/api/v2/torrents/info?includeTrackers=true")
	if err != nil {
		return res, fmt.Errorf("fetch torrents: %w", err)
	}

	var torrents []QbitTorrent
	if err := json.Unmarshal(body, &torrents); err != nil {
		return res, fmt.Errorf("decode torrents: %w", err)
	}

	tagged, err := qbitApplyLimits(torrents)
	if err != nil {
		logError("qBit: ERROR applying limits — %v", err)
		res.TagErr = err
	}
	res.Tagged = tagged

	var removed []string
	var errored []string

	now := time.Now()
	listed := map[string]bool{}
	for _, t := range torrents {
		listed[t.Hash] = true
		seedDays := float64(t.SeedingTime) / 86400.0
		maxDays, maxRatio := t.limits()
		ratioHit := maxRatio > 0 && t.Ratio >= maxRatio
		seedTimeHit := maxDays > 0 && seedDays >= maxDays
		unregistered := confirmUnregistered(t, isUnregistered(torrentTrackers(t)), now)

		if !unregistered && !ratioHit && !seedTimeHit {
			continue
		}

		var reasons []string
		if unregistered {
			reasons = append(reasons, "unregistered")
		}
		if ratioHit {
			reasons = append(reasons, fmt.Sprintf("ratio %.2f >= %.2f", t.Ratio, maxRatio))
		}
		if seedTimeHit {
			reasons = append(reasons, fmt.Sprintf("seed time %.1fd >= %gd", seedDays, maxDays))
		}

		if err := qbitDelete(t.Hash); err != nil {
			logError("qBit: ERROR removing %q — %v", t.Name, err)
			errored = append(errored, t.Name)
		} else {
			logQbit("qBit: removed %q (%s)", t.Name, strings.Join(reasons, ", "))
			removed = append(removed, t.Name)
		}
	}

	for hash := range qbitUnregistered {
		if !listed[hash] {
			delete(qbitUnregistered, hash)
		}
	}

	res.Removed, res.Errored = removed, errored
	if tagged == 0 && len(removed) == 0 && len(errored) == 0 {
		logQbitDebug("qBit: nothing to tag or remove")
		return res, nil
	}
	return res, nil
}

func startQbitScheduler() {
	for {
		withRetry("qBit", logQbit, func() error {
			return runQbitCleanupOnce()
		})
		done := time.Now()
		for {
			// a new interval on /settings counts from the last run
			next := done.Add(conf().QbitInterval)
			logQbitDebug("qBit: next run at %s (in %s)", next.Format("15:04"), formatDuration(conf().QbitInterval))
			select {
			case <-time.After(time.Until(next)):
			case <-settingsChanged():
				continue
			}
			break
		}
	}
}

var qbitService = service{
	name: "qBit", log: logQbit, debug: logQbitDebug,
	url: func() string { return conf().QbitURL },
	check: func() error {
		_, err := qbitRequest("/api/v2/app/version")
		return err
	},
	connect: func() (string, error) {
		body, err := qbitRequest("/api/v2/torrents/info")
		if err != nil {
			return "", err
		}
		var torrents []QbitTorrent
		json.Unmarshal(body, &torrents)
		return fmt.Sprintf("%s | cleanup interval: %s | max seed time: %.0fd | max ratio: %.1f",
			plural(len(torrents), "torrent"), formatDuration(conf().QbitInterval), conf().QbitMaxSeedDays, conf().QbitMaxRatio), nil
	},
	started: startQbitScheduler,
}

// handleQbitTag runs a full maintenance pass immediately instead of waiting
// for the next scheduled run: tags/limits, then removes torrents that hit
// their limits. POST /qbit/tag.
func handleQbitTag(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if conf().QbitURL == "" {
		http.Error(w, "qBittorrent is not configured", http.StatusServiceUnavailable)
		return
	}
	res, err := runQbitMaintenance()
	if err != nil {
		logError("qBit: ERROR during manual run — %v", err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	logQbit("qBit: manual run — %s", res.String())
	if res.TagErr != nil || len(res.Errored) > 0 {
		http.Error(w, res.String(), http.StatusBadGateway)
		return
	}
	fmt.Fprint(w, res.String())
}
