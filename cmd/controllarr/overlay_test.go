package main

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"strings"
	"testing"
)

func TestOverlayText(t *testing.T) {
	for days, want := range map[int]string{-2: "LEAVING TODAY", 0: "LEAVING TODAY", 1: "1 DAY LEFT", 29: "29 DAYS LEFT"} {
		if got := overlayText(days); got != want {
			t.Errorf("overlayText(%d) = %q, want %q", days, got, want)
		}
	}
}

// A white poster must come back the same size, with dark outline pixels and
// white letter pixels near the bottom: the case the outline is for.
func TestRenderOverlayWhitePoster(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 400, 600))
	draw.Draw(src, src.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	var in bytes.Buffer
	jpeg.Encode(&in, src, nil)
	out, err := renderOverlay(in.Bytes(), overlayText(29))
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != src.Bounds() {
		t.Fatalf("size changed: %v", img.Bounds())
	}
	var dark int
	for y := 540; y < 590; y++ {
		for x := 0; x < 400; x++ {
			if r, _, _, _ := img.At(x, y).RGBA(); r < 0x5000 {
				dark++
			}
		}
	}
	if dark < 200 {
		t.Errorf("only %d dark outline pixels at the bottom", dark)
	}
	if r, _, _, _ := img.At(200, 100).RGBA(); r < 0xf000 {
		t.Errorf("top of the poster changed")
	}
}

// OVERLAY_PREVIEW=in.jpg,out.jpg,29 go test -run TestOverlayPreview renders a real poster.
func TestOverlayPreview(t *testing.T) {
	p := strings.Split(os.Getenv("OVERLAY_PREVIEW"), ",")
	if len(p) != 3 {
		t.Skip("set OVERLAY_PREVIEW=in,out,days")
	}
	in, err := os.ReadFile(p[0])
	if err != nil {
		t.Fatal(err)
	}
	var days int
	for _, c := range p[2] {
		days = days*10 + int(c-'0')
	}
	out, err := renderOverlay(in, overlayText(days))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p[1], out, 0o644); err != nil {
		t.Fatal(err)
	}
}
