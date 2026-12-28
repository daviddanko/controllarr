package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"
)

// ── Cleanup: sharp originals ──────────────────────────────────────────────────
//
// For a new film Plex sometimes only has a tiny poster (225×338) at first, and
// that is the one saved as the original. Plex gets the same artwork in full
// size later on, but it stays unused, as the days-left poster is the selected
// one. So a small original is looked up among the item's posters in Plex, and
// the biggest copy of the same picture takes its place: on the pages, under
// the days left, and when the original goes back.

const (
	sharpMinW    = 500 // an original narrower than this is worth replacing
	sharpMaxDiff = 6.0 // mean difference per colour value (0–255) still the same picture
)

// overlaySharpenAll does it for every saved original, on start. Plex's
// posters aren't touched: the next cleanup run draws them again anyway.
func overlaySharpenAll() {
	if conf().PlexURL == "" || conf().PlexToken == "" {
		return
	}
	overlayMu.Lock()
	defer overlayMu.Unlock()
	changed := false
	for key, cur := range overlayState {
		if orig, err := os.ReadFile(overlayOrigPath(key)); err == nil && overlaySharpen(key, cur, orig) != nil {
			changed = true
		}
	}
	if changed {
		overlaySave()
	}
}

// overlaySharpen replaces a small saved original by a sharp copy of the same
// picture and returns it; nil if it is big enough or there is none. The
// caller holds overlayMu.
func overlaySharpen(key string, cur *overlayEntry, orig []byte) []byte {
	c, _, err := image.DecodeConfig(bytes.NewReader(orig))
	if err != nil || c.Width >= sharpMinW {
		return nil
	}
	sel, img := sharperPoster(key, orig, c.Width)
	if img == nil {
		return nil
	}
	tmp := overlayOrigPath(key) + ".tmp"
	if os.WriteFile(tmp, img, 0644) != nil || os.Rename(tmp, overlayOrigPath(key)) != nil {
		return nil
	}
	cur.Orig = sel
	bigPosterMu.Lock()
	delete(bigPosters, key)
	bigPosterMu.Unlock()
	logCleanupDebug("Cleanup: %s — small poster (%d px wide) replaced by a sharp copy", cur.Title, c.Width)
	return img
}

// sharperPoster finds the picture in orig among the item's posters in Plex,
// at least sharpMinW wide: its url to select it by, and the image.
func sharperPoster(key string, orig []byte, width int) (string, []byte) {
	want, err := posterPrint(orig)
	if err != nil {
		return "", nil
	}
	list, err := plexPosterList(key)
	if err != nil {
		return "", nil
	}
	type match struct {
		p    plexPosterChoice
		diff float64
	}
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		slots   = make(chan struct{}, 4)
		matches []match
	)
	for _, p := range list {
		if p.Key == "" || strings.HasPrefix(p.RatingKey, "upload://") { // uploads: our own days-left posters
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			// small ones to compare, scaled by Plex
			raw, err := fetchPlexArt(conf().PlexURL + "/photo/:/transcode?width=120&height=180&minSize=1&url=" + url.QueryEscape(p.Key))
			if err != nil {
				return
			}
			got, err := posterPrint(raw)
			if err != nil {
				return
			}
			if d := printDiff(want, got); d <= sharpMaxDiff {
				mu.Lock()
				matches = append(matches, match{p, d})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	sort.Slice(matches, func(i, j int) bool { return matches[i].diff < matches[j].diff })
	for _, m := range matches {
		src := m.p.Key
		if strings.HasPrefix(src, "/") {
			src = conf().PlexURL + src
		}
		img, err := fetchPlexArt(src)
		if err != nil {
			continue
		}
		if c, _, err := image.DecodeConfig(bytes.NewReader(img)); err == nil && c.Width >= sharpMinW && c.Width > width {
			return m.p.RatingKey, img
		}
	}
	return "", nil
}

// fetchPlexArt gets an image, with the token only if it is Plex's own.
func fetchPlexArt(src string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", src, nil)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(src, conf().PlexURL+"/") {
		req.Header.Set("X-Plex-Token", conf().PlexToken)
	}
	return fetchBytes(req)
}

// posterPrint is a poster at 24×36, to tell whether two are the same picture.
func posterPrint(raw []byte) (*image.RGBA, error) {
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if src.Bounds().Empty() {
		return nil, fmt.Errorf("empty image")
	}
	dst := image.NewRGBA(image.Rect(0, 0, 24, 36))
	xdraw.BiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	return dst, nil
}

func printDiff(a, b *image.RGBA) float64 {
	sum, n := 0.0, 0
	for i := range a.Pix {
		if i%4 != 3 {
			sum += math.Abs(float64(a.Pix[i]) - float64(b.Pix[i]))
			n++
		}
	}
	return sum / float64(n)
}
