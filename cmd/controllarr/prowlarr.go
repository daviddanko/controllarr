package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type IndexerResponse struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Enable bool   `json:"enable"`
}

var (
	mu         sync.Mutex
	timer      *time.Timer
	active     bool
	prowlarrOK atomic.Bool // set by the startup check or the reconnect loop, read by triggers
)

func prowlarrRequest(method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(method, conf().ProwlarrURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", conf().ProwlarrAPIKey)
	req.Header.Set("Content-Type", "application/json")
	return http.DefaultClient.Do(req)
}

func getIndexers() ([]IndexerResponse, error) {
	resp, err := prowlarrRequest("GET", "/api/v1/indexer", nil)
	if err != nil {
		return nil, fmt.Errorf("fetch indexers: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Prowlarr returned status %d", resp.StatusCode)
	}
	var indexers []IndexerResponse
	if err := json.NewDecoder(resp.Body).Decode(&indexers); err != nil {
		return nil, fmt.Errorf("decode indexers: %w", err)
	}
	return indexers, nil
}

func setIndexerEnabled(id int, enable bool) error {
	resp, err := prowlarrRequest("GET", fmt.Sprintf("/api/v1/indexer/%d", id), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET indexer %d: status %d", id, resp.StatusCode)
	}
	var raw map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return err
	}
	raw["enable"] = enable
	data, _ := json.Marshal(raw)

	putResp, err := prowlarrRequest("PUT", fmt.Sprintf("/api/v1/indexer/%d", id), strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK && putResp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("PUT indexer %d: status %d", id, putResp.StatusCode)
	}
	return nil
}

func isDefault(name string) bool {
	for _, d := range conf().DefaultIndexerNames {
		if strings.EqualFold(d, name) {
			return true
		}
	}
	return false
}

func enableAllIndexers() error {
	indexers, err := getIndexers()
	if err != nil {
		logError("Prowlarr: ERROR fetching indexers — %v", err)
		return err
	}

	type result struct {
		name   string
		status string // "enabled", "skipped", "error"
	}

	ch := make(chan result, len(indexers))

	for _, idx := range indexers {
		if idx.Enable {
			ch <- result{idx.Name, "skipped"}
			continue
		}
		go func() {
			warn := time.AfterFunc(20*time.Second, func() {
				logProwlarr("Prowlarr: still waiting for %s...", idx.Name)
			})
			err := setIndexerEnabled(idx.ID, true)
			warn.Stop()
			if err != nil {
				logError("Prowlarr: ERROR enabling %s — %v", idx.Name, err)
				ch <- result{idx.Name, "error"}
			} else {
				ch <- result{idx.Name, "enabled"}
			}
		}()
	}

	var enabled, alreadyOn, errored []string
	for range indexers {
		r := <-ch
		switch r.status {
		case "enabled":
			enabled = append(enabled, r.name)
		case "skipped":
			alreadyOn = append(alreadyOn, r.name)
		case "error":
			errored = append(errored, r.name)
		}
	}

	summary := fmt.Sprintf("Prowlarr: %s on for %s", plural(len(enabled), "indexer"), formatDuration(conf().EnableDuration))
	if len(enabled) > 0 {
		summary += ": " + strings.Join(enabled, ", ")
	}
	if len(alreadyOn) > 0 {
		logProwlarrDebug("Prowlarr: already on: %s", strings.Join(alreadyOn, ", "))
	}
	if len(errored) > 0 {
		summary += fmt.Sprintf(" | FAILED: %s", strings.Join(errored, ", "))
	}
	logProwlarr("%s", summary)
	return nil
}

func restoreDefaultIndexersOnce() error {
	logProwlarrDebug("Prowlarr: restoring default indexers...")
	indexers, err := getIndexers()
	if err != nil {
		return fmt.Errorf("fetch indexers: %w", err)
	}
	for _, name := range conf().DefaultIndexerNames {
		found := false
		for _, idx := range indexers {
			if strings.EqualFold(idx.Name, name) {
				found = true
				break
			}
		}
		if !found {
			logProwlarr("Prowlarr: WARNING default indexer %q not found", name)
		}
	}
	type result struct {
		name   string
		status string // "disabled", "kept", "error"
	}

	ch := make(chan result, len(indexers))

	for _, idx := range indexers {
		shouldEnable := isDefault(idx.Name)
		if idx.Enable && !shouldEnable {
			go func() {
				warn := time.AfterFunc(20*time.Second, func() {
					logProwlarr("Prowlarr: still waiting for %s...", idx.Name)
				})
				err := setIndexerEnabled(idx.ID, false)
				warn.Stop()
				if err != nil {
					logError("Prowlarr: ERROR disabling %s — %v", idx.Name, err)
					ch <- result{idx.Name, "error"}
				} else {
					ch <- result{idx.Name, "disabled"}
				}
			}()
		} else if shouldEnable {
			ch <- result{idx.Name, "kept"}
		} else {
			ch <- result{idx.Name, "skip"}
		}
	}

	var disabled, keptOn, errored []string
	for range indexers {
		r := <-ch
		switch r.status {
		case "disabled":
			disabled = append(disabled, r.name)
		case "kept":
			keptOn = append(keptOn, r.name)
		case "error":
			errored = append(errored, r.name)
			// "skip": already disabled and not a default — nothing to do
		}
	}

	summary := fmt.Sprintf("Prowlarr: %s off again", plural(len(disabled), "indexer"))
	if len(errored) == 0 {
		summary += ", defaults restored"
	}
	logProwlarrDebug("Prowlarr: turned off: %s | kept on: %s", joinOrNone(disabled), joinOrNone(keptOn))
	if len(errored) > 0 {
		summary += fmt.Sprintf(" | FAILED: %s", strings.Join(errored, ", "))
	}
	logProwlarr("%s", summary)
	if len(errored) > 0 {
		return fmt.Errorf("failed to disable: %s", strings.Join(errored, ", "))
	}
	return nil
}

// restoreIfLeftOn turns extra indexers back off when controllarr finds them on
// at connect time. The restore after a window is a timer in memory, so a
// restart during the window (as on 2026-12-20) would leave every indexer on.
// Nothing is active yet when this runs: a window starts only once connected.
func restoreIfLeftOn(indexers []IndexerResponse) {
	var on []string
	for _, idx := range indexers {
		if idx.Enable && !isDefault(idx.Name) {
			on = append(on, idx.Name)
		}
	}
	if len(on) == 0 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if active {
		return
	}
	logProwlarr("Prowlarr: found %s still on from an earlier window — restoring defaults", strings.Join(on, ", "))
	withRetry("Prowlarr: restore", logProwlarr, func() error {
		return restoreDefaultIndexersOnce()
	})
}

func prowlarrSyncApps() {
	body := strings.NewReader(`{"name":"ApplicationIndexerSync"}`)
	req, err := http.NewRequest("POST", conf().ProwlarrURL+"/api/v1/command", body)
	if err != nil {
		logError("Prowlarr: ERROR building sync request — %v", err)
		return
	}
	req.Header.Set("X-Api-Key", conf().ProwlarrAPIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		logError("Prowlarr: ERROR syncing apps — %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		logError("Prowlarr: ERROR syncing apps — status %d", resp.StatusCode)
		return
	}
	logProwlarrDebug("Prowlarr: apps synced")
}

func triggerEnable() {
	mu.Lock()
	defer mu.Unlock()
	if active {
		timer.Reset(conf().EnableDuration)
		logProwlarr("Prowlarr: already active — timer reset to %s", formatDuration(conf().EnableDuration))
		return
	}
	if !prowlarrOK.Load() {
		logProwlarr("Prowlarr: not connected — skipping indexer enable")
		return
	}
	logProwlarrDebug("Prowlarr: triggered — enabling all indexers...")
	var enableErr error
	withRetry("Prowlarr: enable", logProwlarr, func() error {
		enableErr = enableAllIndexers()
		return enableErr
	})
	if enableErr != nil {
		return
	}
	prowlarrSyncApps()
	active = true
	timer = time.AfterFunc(conf().EnableDuration, func() {
		mu.Lock()
		defer mu.Unlock()
		withRetry("Prowlarr: restore", logProwlarr, func() error {
			return restoreDefaultIndexersOnce()
		})
		active = false
	})
}

func handleEnableProwlarr(w http.ResponseWriter, r *http.Request) {
	if conf().ProwlarrURL == "" {
		http.Error(w, "Prowlarr is off: prowlarr.url isn't set in settings.json", http.StatusServiceUnavailable)
		return
	}
	go triggerEnable()
	fmt.Fprint(w, "OK")
}

func startProwlarrReconnect() {
	failCount := 1 // the failure that triggered this loop
	alerted := false
	for attempt := 0; ; attempt++ {
		wait := reconnectDelay(attempt)
		logProwlarr("Prowlarr: retrying in %s...", formatDuration(wait))
		time.Sleep(wait)
		if indexers, err := getIndexers(); err != nil {
			failCount++
			logProwlarr("Prowlarr: retry failed — %v", err)
			if !alerted && failCount >= alertAfterFailures {
				alerted = true
				notifyError(fmt.Sprintf("Prowlarr: connection to %s FAILED — %v", conf().ProwlarrURL, err))
			}
		} else {
			prowlarrOK.Store(true)
			logProwlarr("Prowlarr: connected — found %s | default: %s | window: %s",
				plural(len(indexers), "indexer"), strings.Join(conf().DefaultIndexerNames, ", "), formatDuration(conf().EnableDuration))
			restoreIfLeftOn(indexers)
			if alerted {
				notifyRecovered(fmt.Sprintf("Prowlarr: connection to %s restored", conf().ProwlarrURL))
			}
			return
		}
	}
}
