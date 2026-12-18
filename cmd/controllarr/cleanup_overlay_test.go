package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePlexPosters is one item (key 50) with an agent poster, and the poster
// list Plex keeps for it.
type fakePlexPosters struct {
	mu       sync.Mutex
	orig     []byte
	uploads  map[string][]byte // sha1 → image
	selected string            // ratingKey of the selected poster
}

func (f *fakePlexPosters) current() []byte {
	if f.selected == "metadata://posters/agent" {
		return f.orig
	}
	return f.uploads[f.selected[len("upload://posters/"):]]
}

func (f *fakePlexPosters) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == "GET" && r.URL.Path == "/library/metadata/50":
		fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"thumb":"/library/metadata/50/thumb/1"}]}}`)
	case r.Method == "GET" && r.URL.Path == "/library/metadata/50/thumb/1":
		w.Write(f.current())
	case r.Method == "GET" && r.URL.Path == "/library/metadata/50/posters":
		fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"metadata://posters/agent","selected":%v}`, f.selected == "metadata://posters/agent")
		for h := range f.uploads {
			fmt.Fprintf(w, `,{"ratingKey":"upload://posters/%s","selected":%v}`, h, f.selected == "upload://posters/"+h)
		}
		fmt.Fprint(w, `]}}`)
	case r.Method == "POST" && r.URL.Path == "/library/metadata/50/posters":
		b, _ := io.ReadAll(r.Body)
		s := sha1.Sum(b)
		h := hex.EncodeToString(s[:])
		f.uploads[h] = b
		// like Plex, the upload isn't selected here until asked
	case r.Method == "PUT" && r.URL.Path == "/library/metadata/50/poster":
		f.selected = r.URL.Query().Get("url")
	default:
		http.NotFound(w, r)
	}
}

func TestOverlaySyncPutsAndRestores(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 200, 300))
	draw.Draw(src, src.Bounds(), image.NewUniform(color.RGBA{40, 90, 160, 255}), image.Point{}, draw.Src)
	var orig bytes.Buffer
	jpeg.Encode(&orig, src, nil)
	f := &fakePlexPosters{orig: orig.Bytes(), uploads: map[string][]byte{}, selected: "metadata://posters/agent"}
	srv := httptest.NewServer(f)
	defer srv.Close()

	old := *conf()
	oldDir, oldState, oldCols, oldOv := cleanupDir, cleanupState, cleanupCols, overlayState
	t.Cleanup(func() {
		setConf(old)
		cleanupDir, cleanupState, cleanupCols, overlayState = oldDir, oldState, oldCols, oldOv
	})
	c := old
	c.PlexURL, c.PlexToken, c.NtfyURL, c.CleanupOverlays = srv.URL, "p", "", true
	setConf(c)
	cleanupDir = t.TempDir()
	os.MkdirAll(overlayDir(), 0755)
	overlayState = map[string]*overlayEntry{}
	col := &cleanupCollection{ID: "movies", Name: "Movies", DeleteAfterDays: 30}
	cleanupCols = []*cleanupCollection{col}
	cleanupState = cleanupStateFile{
		Collections: map[string]map[string]*cleanupEntry{"movies": {"50": {Added: time.Now().Add(-24 * time.Hour), Title: "Dune (2021)"}}},
		Excluded:    map[string]*cleanupExclusion{}, Handled: map[string]*cleanupHandled{}}

	overlaySync()
	if f.selected == "metadata://posters/agent" || len(f.uploads) != 1 {
		t.Fatalf("overlay not uploaded and selected: %q, %d uploads", f.selected, len(f.uploads))
	}
	if e := overlayState["50"]; e == nil || e.Text != "29 DAYS LEFT" || e.Orig != "metadata://posters/agent" {
		t.Fatalf("state = %+v", e)
	}
	if b, ok := overlayOriginal("50"); !ok || !bytes.Equal(b, f.orig) {
		t.Fatal("original not saved for the pages")
	}

	// same text: nothing new uploaded
	overlaySync()
	if len(f.uploads) != 1 {
		t.Fatalf("re-uploaded an unchanged poster")
	}

	// a day on: drawn again on the original, not on the overlay
	cleanupState.Collections["movies"]["50"].Added = time.Now().Add(-48 * time.Hour)
	overlaySync()
	if overlayState["50"].Text != "28 DAYS LEFT" || len(f.uploads) != 2 {
		t.Fatalf("not updated: %+v, %d uploads", overlayState["50"], len(f.uploads))
	}

	// kept: the original comes back and the saved copy goes
	cleanupState.Excluded["50"] = &cleanupExclusion{Title: "Dune (2021)"}
	overlaySync()
	if f.selected != "metadata://posters/agent" || overlayState["50"] != nil {
		t.Fatalf("not restored: %q, %+v", f.selected, overlayState["50"])
	}
	if _, ok := overlayOriginal("50"); ok {
		t.Fatal("saved original left behind")
	}
}

func TestOverlayPurge(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 200, 300))
	var orig bytes.Buffer
	jpeg.Encode(&orig, src, nil)
	f := &fakePlexPosters{orig: orig.Bytes(), uploads: map[string][]byte{}, selected: "metadata://posters/agent"}
	srv := httptest.NewServer(f)
	defer srv.Close()

	old := *conf()
	oldDir, oldState, oldCols, oldOv, oldOn := cleanupDir, cleanupState, cleanupCols, overlayState, cleanupOn
	oldPath, oldDef, oldOver := settingsPath, settingsDefaults, settingsOver
	t.Cleanup(func() {
		setConf(old)
		cleanupDir, cleanupState, cleanupCols, overlayState, cleanupOn = oldDir, oldState, oldCols, oldOv, oldOn
		settingsPath, settingsDefaults, settingsOver = oldPath, oldDef, oldOver
	})
	c := old
	c.PlexURL, c.PlexToken, c.NtfyURL, c.CleanupOverlays = srv.URL, "p", "", true
	setConf(c)
	cleanupOn = true
	cleanupDir = t.TempDir()
	settingsPath = cleanupDir + "/settings.json"
	settingsDefaults, settingsOver = map[string]string{"CLEANUP_OVERLAYS": "true"}, map[string]string{}
	os.MkdirAll(overlayDir(), 0755)
	overlayState = map[string]*overlayEntry{}
	col := &cleanupCollection{ID: "movies", Name: "Movies", DeleteAfterDays: 30}
	cleanupCols = []*cleanupCollection{col}
	cleanupState = cleanupStateFile{
		Collections: map[string]map[string]*cleanupEntry{"movies": {"50": {Added: time.Now(), Title: "Dune (2021)"}}},
		Excluded:    map[string]*cleanupExclusion{}, Handled: map[string]*cleanupHandled{}}

	overlaySync()
	if overlayCount() != 1 || f.selected == "metadata://posters/agent" {
		t.Fatal("no overlay to purge")
	}
	msg := overlayPurge()
	if f.selected != "metadata://posters/agent" || overlayCount() != 0 {
		t.Fatalf("not purged: %q (%s)", f.selected, msg)
	}
	if conf().CleanupOverlays {
		t.Fatal("Days-left posters still on, the next run would draw them again")
	}
	// and the next sync leaves the original alone
	overlaySync()
	if f.selected != "metadata://posters/agent" {
		t.Fatal("overlay came back after the purge")
	}
	if !strings.Contains(msg, "1 poster back") {
		t.Errorf("msg = %q", msg)
	}
}
