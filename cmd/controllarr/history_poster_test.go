package main

import (
	"bytes"
	"image"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// History posters are saved big and served at the asked size; the ones from
// before a version bump are only used while there is no new one.
func TestHistoryPosterSizes(t *testing.T) {
	oldPath, oldDir, oldConf := historyPath, posterDir, conf()
	defer func() { historyPath, posterDir = oldPath, oldDir; setConf(*oldConf) }()
	setConf(Config{})
	historyPath = filepath.Join(t.TempDir(), "plays.jsonl")
	dir := filepath.Join(filepath.Dir(historyPath), "posters")
	os.MkdirAll(dir, 0755)
	os.WriteFile(filepath.Join(dir, "VERSION"), []byte("2\n"), 0644)
	posterDir = dir
	ck := posterCacheKey("", "", "Digger", "2026")
	os.WriteFile(posterFile(ck), testPoster(96, 144, false), 0644)
	setupPosterStore()

	width := func(w string) int {
		rec := httptest.NewRecorder()
		handleHistoryPoster(rec, httptest.NewRequest("GET", "/history/poster?movie=Digger&year=2026"+w, nil))
		c, _, err := image.DecodeConfig(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("%q: %v", w, err)
		}
		return c.Width
	}
	if got := width("&w=156"); got != 96 {
		t.Errorf("old copy: %d px wide, want 96", got)
	}
	big, err := shrinkPoster(testPoster(1000, 1500, false))
	if err != nil {
		t.Fatal(err)
	}
	posterSave(ck, big)
	for w, want := range map[string]int{"": 300, "&w=156": 156, "&w=9999": 300, "&w=-5": 300} {
		if got := width(w); got != want {
			t.Errorf("%q: %d px wide, want %d", w, got, want)
		}
	}
	if _, ok := posterOld(ck); ok {
		t.Error("the old copy is still there")
	}
	if set := string(posterSet("/p?a=1", 78)); !strings.Contains(set, "/p?a=1&w=156 2x") {
		t.Error(set)
	}
}
