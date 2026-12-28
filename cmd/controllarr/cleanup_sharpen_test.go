package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func testPoster(w, h int, flip bool) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint8(x * 255 / w)
			if flip {
				v = 255 - v
			}
			img.Set(x, y, color.RGBA{v, uint8(y * 255 / h), 90, 255})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, nil)
	return b.Bytes()
}

// a small original is replaced by the same picture in full size, never by
// another picture; a big one is left alone.
func TestOverlaySharpen(t *testing.T) {
	same, other := testPoster(1000, 1500, false), testPoster(2000, 3000, true)
	posters := `{"key":"/art/other","ratingKey":"metadata://other"},{"key":"/art/same","ratingKey":"metadata://same"},{"key":"/art/same","ratingKey":"upload://posters/x","selected":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/photo/:/transcode" {
			p = r.URL.Query().Get("url")
		}
		switch p {
		case "/library/metadata/50/posters":
			fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[%s]}}`, posters)
		case "/art/same":
			w.Write(same)
		case "/art/other":
			w.Write(other)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old, oldDir := *conf(), cleanupDir
	t.Cleanup(func() { setConf(old); cleanupDir = oldDir })
	c := old
	c.PlexURL, c.PlexToken = srv.URL, "p"
	setConf(c)
	cleanupDir = t.TempDir()
	os.MkdirAll(overlayDir(), 0755)

	small := testPoster(225, 338, false)
	cur := &overlayEntry{Title: "Dune (2021)", Orig: "metadata://small"}
	if got := overlaySharpen("50", cur, small); !bytes.Equal(got, same) || cur.Orig != "metadata://same" {
		t.Fatalf("not sharpened: %d bytes, orig %q", len(got), cur.Orig)
	}
	if b, _ := overlayOriginal("50"); !bytes.Equal(b, same) {
		t.Fatal("saved original not replaced")
	}
	if overlaySharpen("50", cur, same) != nil {
		t.Fatal("a big original was replaced")
	}
	posters = `{"key":"/art/other","ratingKey":"metadata://other"}`
	cur.Orig = "metadata://small"
	if overlaySharpen("50", cur, small) != nil || cur.Orig != "metadata://small" {
		t.Fatal("replaced by another picture")
	}
}
