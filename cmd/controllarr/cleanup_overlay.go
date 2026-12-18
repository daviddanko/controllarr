package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── Cleanup: "N DAYS LEFT" on the Plex posters ────────────────────────────────
//
// Everything queued in a collection gets its Plex poster swapped for one with
// the days left written at the bottom (overlay.go draws it), the way
// Maintainerr did. The original is saved to <log dir>/overlays first, and put
// back once the item leaves (kept, taken out, no longer matching) or the
// switch (CLEANUP_OVERLAYS, or Days-left posters on /settings) goes off.
//
// The posters are brought up to date after every cleanup run, after a change
// on the page or on /settings, and at 02:00, after every count went
// down by one. Not on start.
// controllarr's own pages keep showing the saved original.

type overlayEntry struct {
	Title string    `json:"title"`
	Text  string    `json:"text"`           // what the poster in Plex says now
	Orig  string    `json:"orig,omitempty"` // the original poster's Plex url, to select it again
	At    time.Time `json:"at"`
}

var (
	overlayMu     sync.Mutex // guards overlayState and the files
	overlayState  = map[string]*overlayEntry{}
	overlayKickCh = make(chan struct{}, 1)
	overlayFailed bool // the last sync failed; alert again only after one works
)

func overlayDir() string       { return filepath.Join(cleanupDir, "overlays") }
func overlayStatePath() string { return filepath.Join(cleanupDir, "overlays.json") }
func overlayOrigPath(key string) string {
	return filepath.Join(overlayDir(), key+".jpg")
}

func setupOverlays() {
	if err := os.MkdirAll(overlayDir(), 0755); err != nil {
		logError("Cleanup: ERROR creating %s — days-left posters off (%v)", overlayDir(), err)
		return
	}
	if raw, err := os.ReadFile(overlayStatePath()); err == nil {
		if err := json.Unmarshal(raw, &overlayState); err != nil {
			logError("Cleanup: ERROR reading %s — %v", overlayStatePath(), err)
		}
	}
	if overlayState == nil {
		overlayState = map[string]*overlayEntry{}
	}
	go overlayLoop()
}

// overlayKick asks for the posters to be brought up to date.
func overlayKick() {
	select {
	case overlayKickCh <- struct{}{}:
	default:
	}
}

// Not on start: the state on disk says what Plex shows, and the next cleanup
// run brings it up to date.
func overlayLoop() {
	for {
		now := time.Now()
		y, m, d := now.Date()
		next := time.Date(y, m, d, 2, 0, 0, 0, now.Location())
		if !next.After(now) {
			next = next.AddDate(0, 0, 1)
		}
		select {
		case <-overlayKickCh:
		case <-time.After(time.Until(next)):
		case <-settingsChanged():
		}
		overlaySync()
	}
}

// overlayWanted is what every queued item's poster should say: key → title,
// text. Empty when the switch is off. Takes cleanupMu.
func overlayWanted(now time.Time) map[string][2]string {
	out := map[string][2]string{}
	if !conf().CleanupOverlays {
		return out
	}
	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	days := map[string]int{}
	for _, col := range cleanupCols {
		for key, e := range cleanupState.Collections[col.ID] {
			if cleanupState.Excluded[key] != nil || cleanupState.Handled[key] != nil {
				continue
			}
			n := cuDaysLeft(dueAt(e, col), now)
			if old, ok := days[key]; !ok || n < old {
				days[key] = n
				out[key] = [2]string{e.Title, overlayText(n)}
			}
		}
	}
	return out
}

func overlaySync() {
	want := overlayWanted(time.Now())
	overlayMu.Lock()
	defer overlayMu.Unlock()

	var keys []string
	for k := range want {
		keys = append(keys, k)
	}
	for k := range overlayState {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	var fails []string
	put, restored := 0, 0
	for _, key := range keys {
		w, wanted := want[key]
		cur := overlayState[key]
		switch {
		case wanted && (cur == nil || cur.Text != w[1]):
			if err := overlayPut(key, w[0], w[1]); err != nil {
				fails = append(fails, fmt.Sprintf("%s: %v", w[0], err))
				continue
			}
			put++
			logCleanupDebug("Cleanup: days-left poster — %s: %s", w[0], w[1])
		case !wanted && cur != nil:
			if err := overlayRestore(key, cur); err != nil {
				fails = append(fails, fmt.Sprintf("%s: %v", cur.Title, err))
				continue
			}
			restored++
			logCleanupDebug("Cleanup: days-left poster — %s: back to the original", cur.Title)
		}
	}
	overlaySave()
	if put+restored > 0 {
		logCleanupDebug("Cleanup: days-left posters — %d updated, %d back to the original", put, restored)
	}
	switch {
	case len(fails) > 0 && !overlayFailed:
		overlayFailed = true
		logError("Cleanup: ERROR with %s in Plex — %s", plural(len(fails), "days-left poster"), strings.Join(fails, "; "))
	case len(fails) > 0:
		logCleanup("Cleanup: still failing with %s in Plex — %s", plural(len(fails), "days-left poster"), strings.Join(fails, "; "))
	case overlayFailed:
		overlayFailed = false
		logCleanup("Cleanup: days-left posters in Plex up to date again")
	}
}

// overlayPurge turns Days-left posters off (saved like a change on
// /settings, so they stay off) and puts every original back now. Returns a
// line for the page.
func overlayPurge() string {
	if errs, _ := saveSettings(func(key string) (string, bool) {
		return "false", key == "CLEANUP_OVERLAYS"
	}); len(errs) > 0 {
		return "Couldn't turn Days-left posters off."
	}
	overlayMu.Lock()
	defer overlayMu.Unlock()
	var keys []string
	for k := range overlayState {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var fails []string
	for _, k := range keys {
		cur := overlayState[k]
		if err := overlayRestore(k, cur); err != nil {
			fails = append(fails, fmt.Sprintf("%s: %v", cur.Title, err))
		}
	}
	overlaySave()
	done := len(keys) - len(fails)
	logCleanup("Cleanup: days-left posters purged on the settings page — %d back to the original, switched off", done)
	msg := fmt.Sprintf("Purged: %s back to the original, and Days-left posters switched off.", plural(done, "poster"))
	if len(fails) > 0 {
		logError("Cleanup: ERROR putting %s back — %s", plural(len(fails), "original poster"), strings.Join(fails, "; "))
		msg += fmt.Sprintf(" %d failed, tried again at the next run: %s", len(fails), strings.Join(fails, "; "))
	}
	return msg
}

// overlayCount is how many Plex posters have days left on them now.
func overlayCount() int {
	overlayMu.Lock()
	defer overlayMu.Unlock()
	return len(overlayState)
}

// overlaySave writes the state; the caller holds overlayMu.
func overlaySave() {
	raw, _ := json.MarshalIndent(overlayState, "", "  ")
	tmp := overlayStatePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		logError("Cleanup: ERROR saving %s — %v", overlayStatePath(), err)
		return
	}
	os.Rename(tmp, overlayStatePath())
}

// overlayPut writes text onto the item's poster in Plex. The first time, the
// original is saved and remembered. The caller holds overlayMu.
func overlayPut(key, title, text string) error {
	cur := overlayState[key]
	orig, err := os.ReadFile(overlayOrigPath(key))
	if cur == nil || err != nil {
		if cur != nil {
			// the saved original is gone: Plex shows an overlay now, so go
			// back to the original there before reading it again
			if err := plexSelectPoster(key, cur.Orig); err != nil {
				return fmt.Errorf("original poster lost: %w", err)
			}
		}
		sel, img, err := plexCurrentPoster(key)
		if err != nil {
			return err
		}
		// saved before anything changes in Plex, so the pages never show the overlay
		if err := os.WriteFile(overlayOrigPath(key), img, 0644); err != nil {
			return err
		}
		orig = img
		cur = &overlayEntry{Title: title, Orig: sel}
		overlayState[key] = cur
	}
	img, err := renderOverlay(orig, text)
	if err != nil {
		return err
	}
	if err := plexUploadPoster(key, img); err != nil {
		return err
	}
	cur.Title, cur.Text, cur.At = title, text, time.Now()
	return nil
}

// overlayRestore puts the original poster back. The caller holds overlayMu.
func overlayRestore(key string, cur *overlayEntry) error {
	err := plexSelectPoster(key, cur.Orig)
	if err != nil && !errorsIsGone(err) {
		if orig, rerr := os.ReadFile(overlayOrigPath(key)); rerr == nil {
			err = plexUploadPoster(key, orig)
		} else if cur.Orig == "" {
			err = fmt.Errorf("no saved original")
		} // else: keep Plex's answer to the select
	}
	if err != nil && !errorsIsGone(err) {
		return err
	}
	delete(overlayState, key)
	os.Remove(overlayOrigPath(key))
	return nil
}

// overlayOriginal is the saved original poster of an item that has a
// days-left poster in Plex, so the pages can show that instead.
func overlayOriginal(key string) ([]byte, bool) {
	if cleanupDir == "" || !isAllDigits(key) {
		return nil, false
	}
	b, err := os.ReadFile(overlayOrigPath(key))
	return b, err == nil
}

// ── Plex ──────────────────────────────────────────────────────────────────────

type plexGoneError struct{ status int }

func (e plexGoneError) Error() string { return fmt.Sprintf("not in Plex (status %d)", e.status) }

func errorsIsGone(err error) bool { _, ok := err.(plexGoneError); return ok }

func plexSend(method, path string, body []byte) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, conf().PlexURL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	req.Header.Set("X-Plex-Client-Identifier", "controllarr")
	req.Header.Set("X-Plex-Product", "controllarr")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "image/jpeg")
	}
	return http.DefaultClient.Do(req)
}

func plexCheck(resp *http.Response, err error) error {
	if err != nil {
		return err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return plexGoneError{resp.StatusCode}
	case resp.StatusCode >= 300:
		return fmt.Errorf("Plex said %d", resp.StatusCode)
	}
	return nil
}

type plexPosterChoice struct {
	RatingKey string `json:"ratingKey"` // the url to select it by
	Selected  bool   `json:"selected"`
}

func plexPosterList(key string) ([]plexPosterChoice, error) {
	var list struct {
		MediaContainer struct {
			Metadata []plexPosterChoice `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	err := plexGetJSON("/library/metadata/"+key+"/posters", &list)
	return list.MediaContainer.Metadata, err
}

// plexCurrentPoster returns the item's poster in full size, and the url of
// the selected one in its poster list ("" if it has none of its own, as a
// season showing its show's poster).
func plexCurrentPoster(key string) (string, []byte, error) {
	var meta struct {
		MediaContainer struct {
			Metadata []struct {
				Thumb       string `json:"thumb"`
				ParentThumb string `json:"parentThumb"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := plexGetJSON("/library/metadata/"+key, &meta); err != nil {
		return "", nil, err
	}
	if len(meta.MediaContainer.Metadata) == 0 {
		return "", nil, plexGoneError{http.StatusNotFound}
	}
	m := meta.MediaContainer.Metadata[0]
	thumb := m.Thumb
	if thumb == "" {
		thumb = m.ParentThumb
	}
	if thumb == "" {
		return "", nil, fmt.Errorf("no poster")
	}
	req, _ := http.NewRequest("GET", conf().PlexURL+thumb, nil)
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	img, err := fetchBytes(req)
	if err != nil {
		return "", nil, fmt.Errorf("poster: %w", err)
	}
	sel := ""
	if list, err := plexPosterList(key); err == nil {
		for _, p := range list {
			if p.Selected {
				sel = p.RatingKey
			}
		}
	}
	return sel, img, nil
}

// plexUploadPoster uploads img as the item's poster and makes sure it is the
// one selected.
func plexUploadPoster(key string, img []byte) error {
	if err := plexCheck(plexSend("POST", "/library/metadata/"+key+"/posters", img)); err != nil {
		return err
	}
	// Plex names an upload by its sha1; select it if Plex didn't on its own.
	sum := sha1.Sum(img)
	h := hex.EncodeToString(sum[:])
	if list, err := plexPosterList(key); err == nil {
		for _, p := range list {
			if strings.HasSuffix(p.RatingKey, h) && !p.Selected {
				return plexSelectPoster(key, p.RatingKey)
			}
		}
	}
	return nil
}

func plexSelectPoster(key, u string) error {
	if u == "" {
		return fmt.Errorf("no original to select")
	}
	return plexCheck(plexSend("PUT", "/library/metadata/"+key+"/poster?url="+url.QueryEscape(u), nil))
}
