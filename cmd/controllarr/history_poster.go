package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"
)

// ── /history/poster — artwork for history rows ────────────────────────────────
//
// Posters are saved once to /config/history/posters (~50 KB each) and kept, so they
// survive the item being removed from Plex. Episodes share their show's
// poster. Lookup order: Plex (by ratingKey), then Sonarr/Radarr's lookup
// search, which knows the TVDB/TMDB artwork even for titles no longer in the
// library. Each is saved bigger than it is shown, and scaled here to the size
// the page asks for (&w=), as on the calendar. The token and API keys never
// reach the browser.

// posterVersion is in every poster link and saved next to the posters. Bump it
// to fetch them all again, e.g. once Maintainerr's "days left" overlays (which
// Plex served as the poster) were taken off: the saved ones and the browsers'
// copies would otherwise keep them. The old ones stay as .old until there is a
// new one, for titles that can't be found any more.
const posterVersion = "3"

const (
	posterW, posterH = 300, 450
	posterSharpen    = .6
	posterRetryAfter = 6 * time.Hour // after a miss, don't look again for this long
)

var (
	posterDir      string // empty = keep posters in memory only
	posterMemMu    sync.Mutex
	posterMem      = map[string][]byte{}    // used when there is no posterDir
	posterMiss     = map[string]time.Time{} // recent misses
	posterLocks    sync.Map                 // cache key → *sync.Mutex, one lookup at a time per poster
	posterYearRe   = regexp.MustCompile(`\((\d{4})\)$`)
	posterInFlight = make(chan struct{}, 4) // at most 4 lookups against Plex/arr at once
)

func setupPosterStore() {
	if historyPath == "" {
		return
	}
	dir := filepath.Join(filepath.Dir(historyPath), "posters")
	if err := os.MkdirAll(dir, 0755); err != nil {
		logPlex("Plex history: posters kept in memory only (%v)", err)
		return
	}
	posterDir = dir
	stamp := filepath.Join(dir, "VERSION")
	if b, _ := os.ReadFile(stamp); strings.TrimSpace(string(b)) != posterVersion {
		old, _ := filepath.Glob(filepath.Join(dir, "*.jpg"))
		for _, f := range old {
			os.Rename(f, strings.TrimSuffix(f, ".jpg")+".old")
		}
		os.WriteFile(stamp, []byte(posterVersion+"\n"), 0644)
		if len(old) > 0 {
			logPlexDebug("Plex history: %s set aside, fetched again as they're needed", plural(len(old), "saved poster"))
		}
	}
}

// posterURL is the row's poster link: the show for an episode, the film
// (with its year) for a movie.
func posterURL(r playRecord) string {
	v := url.Values{}
	if isAllDigits(r.RatingKey) {
		v.Set("key", r.RatingKey)
	}
	switch r.Type {
	case "episode":
		show := r.Show
		if show == "" {
			show, _, _ = strings.Cut(r.Media, " · ")
		}
		v.Set("show", show)
	case "movie":
		v.Set("movie", r.Title)
		if m := posterYearRe.FindStringSubmatch(r.Media); m != nil {
			v.Set("year", m[1])
		}
	}
	if len(v) == 0 {
		return ""
	}
	v.Set("v", posterVersion)
	return "/history/poster?" + v.Encode()
}

func posterCacheKey(key, show, movie, year string) string {
	switch {
	case show != "":
		return "show|" + strings.ToLower(show)
	case movie != "":
		return "movie|" + strings.ToLower(movie) + "|" + year
	}
	return "key|" + key
}

func posterLoad(ck string) ([]byte, bool) {
	if posterDir == "" {
		posterMemMu.Lock()
		defer posterMemMu.Unlock()
		b, ok := posterMem[ck]
		return b, ok
	}
	b, err := os.ReadFile(posterFile(ck))
	return b, err == nil
}

func posterSave(ck string, img []byte) {
	if posterDir == "" {
		posterMemMu.Lock()
		if len(posterMem) > 300 {
			posterMem = map[string][]byte{}
		}
		posterMem[ck] = img
		posterMemMu.Unlock()
		return
	}
	tmp := posterFile(ck) + ".tmp"
	if os.WriteFile(tmp, img, 0644) == nil {
		os.Rename(tmp, posterFile(ck))
		os.Remove(posterOldFile(ck))
	}
}

// posterOld is the copy saved before the last posterVersion bump, if any.
func posterOld(ck string) ([]byte, bool) {
	if posterDir == "" {
		return nil, false
	}
	b, err := os.ReadFile(posterOldFile(ck))
	return b, err == nil
}

func posterOldFile(ck string) string { return strings.TrimSuffix(posterFile(ck), ".jpg") + ".old" }

// posterSet is the srcset for a history poster shown w CSS pixels wide.
func posterSet(link string, w int) template.Srcset {
	var out []string
	for _, d := range calPosterDensities {
		out = append(out, fmt.Sprintf("%s&w=%d %gx", link, (w*d+50)/100, float64(d)/100))
	}
	return template.Srcset(strings.Join(out, ", "))
}

// posterAt is a saved poster scaled to w pixels wide; as it is if w is 0, or
// no smaller than what was saved.
func posterAt(img []byte, w int) []byte {
	if w <= 0 {
		return img
	}
	src, _, err := image.Decode(bytes.NewReader(img))
	if err != nil || w >= src.Bounds().Dx() {
		return img
	}
	out, err := scalePoster(src, w, w*posterH/posterW, posterSharpen)
	if err != nil {
		return img
	}
	return out
}

func posterFile(ck string) string {
	h := sha1.Sum([]byte(ck))
	return filepath.Join(posterDir, hex.EncodeToString(h[:])+".jpg")
}

// shrinkPoster scales any poster down to posterW×posterH.
func shrinkPoster(raw []byte) ([]byte, error) { return resizePoster(raw, posterW, posterH) }

// resizePoster scales a poster to w×h (cropped around the centre to that
// shape) and re-encodes it as JPEG.
func resizePoster(raw []byte, w, h int) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return scalePoster(src, w, h, 0)
}

// scalePoster also sharpens by the given amount (0 = not), which gives back
// the crispness a small copy loses.
func scalePoster(src image.Image, w, h int, sharpen float64) ([]byte, error) {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw == 0 || sh == 0 {
		return nil, fmt.Errorf("empty image")
	}
	cw, ch := sw, sw*h/w
	if ch > sh {
		ch, cw = sh, sh*w/h
	}
	crop := image.Rect(0, 0, cw, ch).Add(b.Min).Add(image.Pt((sw-cw)/2, (sh-ch)/2))
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, xdraw.Src, nil)
	if sharpen > 0 {
		dst = sharpenImage(dst, sharpen)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// sharpenImage is an unsharp mask: each pixel moves away from the soft (1-2-1)
// average around it.
func sharpenImage(src *image.RGBA, amount float64) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(b)
	at := func(x, y, c int) float64 {
		x, y = min(max(x, 0), w-1), min(max(y, 0), h-1)
		return float64(src.Pix[y*src.Stride+x*4+c])
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*dst.Stride + x*4
			for c := 0; c < 3; c++ {
				v := at(x, y, c)
				soft := (4*v + 2*(at(x-1, y, c)+at(x+1, y, c)+at(x, y-1, c)+at(x, y+1, c)) +
					at(x-1, y-1, c) + at(x+1, y-1, c) + at(x-1, y+1, c) + at(x+1, y+1, c)) / 16
				dst.Pix[i+c] = uint8(min(max(v+amount*(v-soft)+.5, 0), 255))
			}
			dst.Pix[i+3] = 255
		}
	}
	return dst
}

func fetchBytes(req *http.Request) ([]byte, error) {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

// plexPoster asks Plex for the item's poster (its show's, for an episode).
func plexPoster(key string) ([]byte, error) {
	if key == "" || conf().PlexURL == "" || conf().PlexToken == "" {
		return nil, fmt.Errorf("no key")
	}
	if orig, ok := overlayOriginal(key); ok {
		return orig, nil // Plex shows it with "N DAYS LEFT" on it
	}
	resp, err := plexRequest("GET", "/library/metadata/"+key)
	if err != nil {
		return nil, err
	}
	var meta struct {
		MediaContainer struct {
			Metadata []struct {
				Type             string `json:"type"`
				Thumb            string `json:"thumb"`
				ParentThumb      string `json:"parentThumb"`
				GrandparentThumb string `json:"grandparentThumb"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	err = json.NewDecoder(resp.Body).Decode(&meta)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || len(meta.MediaContainer.Metadata) == 0 {
		return nil, fmt.Errorf("not in Plex (status %d)", resp.StatusCode)
	}
	m := meta.MediaContainer.Metadata[0]
	thumb := m.Thumb
	switch {
	case m.Type == "episode" && m.GrandparentThumb != "":
		thumb = m.GrandparentThumb
	case m.Type == "track" && m.ParentThumb != "":
		thumb = m.ParentThumb
	}
	if thumb == "" {
		return nil, fmt.Errorf("no artwork")
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("%s/photo/:/transcode?width=%d&height=%d&minSize=1&upscale=1&url=%s",
		conf().PlexURL, posterW, posterH, url.QueryEscape(thumb)), nil)
	req.Header.Set("X-Plex-Token", conf().PlexToken)
	return fetchBytes(req)
}

type arrLookup struct {
	Title        string `json:"title"`
	Year         int    `json:"year"`
	RemotePoster string `json:"remotePoster"`
	Images       []struct {
		CoverType string `json:"coverType"`
		RemoteURL string `json:"remoteUrl"`
	} `json:"images"`
}

// arrPoster finds the poster through Sonarr's or Radarr's lookup search (the
// same one their "add new" screen uses), so it works for anything TVDB/TMDB
// know, in the library or not.
func arrPoster(show, movie, year string) ([]byte, error) {
	base, key, term := conf().SonarrURL, conf().SonarrAPIKey, show
	path := "/api/v3/series/lookup?term="
	if show == "" {
		base, key, term = conf().RadarrURL, conf().RadarrAPIKey, strings.TrimSpace(movie+" "+year)
		path = "/api/v3/movie/lookup?term="
	}
	if base == "" || strings.TrimSpace(term) == "" {
		return nil, fmt.Errorf("no arr configured")
	}
	resp, err := arrRequest(base, key, path+url.QueryEscape(term))
	if err != nil {
		return nil, err
	}
	var results []arrLookup
	err = json.NewDecoder(resp.Body).Decode(&results)
	resp.Body.Close()
	if err != nil || len(results) == 0 {
		return nil, fmt.Errorf("no lookup result")
	}
	pick := results[0]
	name := strings.ToLower(show + movie)
	for _, r := range results { // prefer an exact title (and year) match
		if strings.ToLower(r.Title) == name && (year == "" || fmt.Sprint(r.Year) == year) {
			pick = r
			break
		}
	}
	src := pick.RemotePoster
	for _, im := range pick.Images {
		if src == "" && im.CoverType == "poster" {
			src = im.RemoteURL
		}
	}
	if src == "" {
		return nil, fmt.Errorf("no poster")
	}
	src = strings.Replace(src, "/t/p/original/", "/t/p/w500/", 1) // TMDB: big enough
	req, err := http.NewRequest("GET", src, nil)
	if err != nil {
		return nil, err
	}
	return fetchBytes(req)
}

func findPoster(key, show, movie, year string) ([]byte, error) {
	raw, err := plexPoster(key)
	if err != nil {
		raw, err = arrPoster(show, movie, year)
	}
	if err != nil {
		return nil, err
	}
	return shrinkPoster(raw)
}

func handleHistoryPoster(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key, show, movie, year := q.Get("key"), q.Get("show"), q.Get("movie"), q.Get("year")
	if (key != "" && !isAllDigits(key)) || (year != "" && !isAllDigits(year)) || (key == "" && show == "" && movie == "") {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ck := posterCacheKey(key, show, movie, year)
	img, ok := posterLoad(ck)
	if !ok {
		mu, _ := posterLocks.LoadOrStore(ck, &sync.Mutex{})
		mu.(*sync.Mutex).Lock()
		if img, ok = posterLoad(ck); !ok {
			posterMemMu.Lock()
			missed, recent := posterMiss[ck]
			posterMemMu.Unlock()
			if !recent || time.Since(missed) > posterRetryAfter {
				posterInFlight <- struct{}{}
				found, err := findPoster(key, show, movie, year)
				<-posterInFlight
				if err == nil {
					posterSave(ck, found)
					img, ok = found, true
				} else {
					logPlexDebug("Plex history: no poster for %s: %v", ck, err)
					posterMemMu.Lock()
					posterMiss[ck] = time.Now()
					posterMemMu.Unlock()
				}
			}
		}
		mu.(*sync.Mutex).Unlock()
	}
	maxAge := 2592000
	if !ok {
		img, ok = posterOld(ck)
		maxAge = 600 // the new one may still be found
	}
	if ok {
		pw, _ := strconv.Atoi(q.Get("w"))
		img = posterAt(img, pw)
		w.Header().Set("Content-Type", http.DetectContentType(img))
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", maxAge))
		w.Write(img)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=600")
	w.Write([]byte(posterPlaceholder))
}

// ── Runtimes ──────────────────────────────────────────────────────────────────
// Records saved before plays kept their runtime don't know it; the popup's
// "unwatched" needs it. It is asked of Plex once per item in the background
// and remembered in memory, so it shows from the next refresh on.

var (
	runtimeMu    sync.Mutex
	runtimeCache = map[string]int64{} // ratingKey → ms; 0 = asked, unknown
)

// runtimeOf is the record's runtime in ms, or 0 while it isn't known yet.
func runtimeOf(r playRecord) int64 {
	if r.Runtime > 0 || r.RatingKey == "" || conf().PlexURL == "" || conf().PlexToken == "" {
		return r.Runtime
	}
	runtimeMu.Lock()
	ms, asked := runtimeCache[r.RatingKey]
	if !asked {
		runtimeCache[r.RatingKey] = 0
	}
	runtimeMu.Unlock()
	if !asked {
		go func(key string) {
			posterInFlight <- struct{}{}
			defer func() { <-posterInFlight }()
			resp, err := plexRequest("GET", "/library/metadata/"+key)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var meta struct {
				MediaContainer struct {
					Metadata []struct {
						Duration int64 `json:"duration"`
					} `json:"Metadata"`
				} `json:"MediaContainer"`
			}
			if json.NewDecoder(resp.Body).Decode(&meta) == nil && len(meta.MediaContainer.Metadata) > 0 {
				runtimeMu.Lock()
				runtimeCache[key] = meta.MediaContainer.Metadata[0].Duration
				runtimeMu.Unlock()
			}
		}(r.RatingKey)
	}
	return ms
}
