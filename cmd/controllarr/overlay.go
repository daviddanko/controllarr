package main

// Poster overlays: "N DAYS LEFT" drawn at the bottom of a Plex poster, the way
// Maintainerr does it, but with a fainter fade and a thin dark outline round
// the letters so they stay readable on white posters too.
//
// cleanup_overlay.go puts it on the Plex posters of queued items.

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"math"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

//go:embed assets/Inter-Bold.ttf
var interBold []byte

var (
	overlayFontOnce sync.Once
	overlayFont     *opentype.Font
	overlayFontErr  error
)

// The look, as fractions of the poster so any size comes out the same.
const (
	ovFadeHeight  = 0.24 // fade covers the bottom quarter
	ovFadeAlpha   = 0.36 // darkest point of the fade, at the very bottom
	ovTextSize    = 0.042
	ovTextBottom  = 0.024 // gap from the baseline to the bottom edge
	ovTracking    = 0.04  // letter spacing, as a fraction of the text size
	ovOutline     = 0.11  // outline width, as a fraction of the text size
	ovOutlineSoft = 0.6   // outline opacity
	ovRefHeight   = 3000  // letters and outline are drawn at least this tall, then scaled to the poster
)

// overlayText is what the poster says for the days left.
func overlayText(days int) string {
	switch {
	case days <= 0:
		return "LEAVING TODAY"
	case days == 1:
		return "1 DAY LEFT"
	default:
		return fmt.Sprintf("%d DAYS LEFT", days)
	}
}

// renderOverlay draws the overlay onto a poster (JPEG or PNG) and returns it as JPEG.
func renderOverlay(poster []byte, text string) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(poster))
	if err != nil {
		return nil, fmt.Errorf("decode poster: %w", err)
	}
	overlayFontOnce.Do(func() { overlayFont, overlayFontErr = opentype.Parse(interBold) })
	if overlayFontErr != nil {
		return nil, overlayFontErr
	}
	b := src.Bounds()
	img := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(img, img.Bounds(), src, b.Min, draw.Src)
	w, h := img.Bounds().Dx(), img.Bounds().Dy()

	// Fade: transparent at the top of the band, easing to ovFadeAlpha black.
	top := int(float64(h) * (1 - ovFadeHeight))
	for y := top; y < h; y++ {
		t := float64(y-top) / float64(h-top)
		a := ovFadeAlpha * t * t * (3 - 2*t) // smoothstep
		k := 1 - a
		row := img.Pix[y*img.Stride : y*img.Stride+w*4]
		for x := 0; x < len(row); x += 4 {
			row[x] = uint8(float64(row[x]) * k)
			row[x+1] = uint8(float64(row[x+1]) * k)
			row[x+2] = uint8(float64(row[x+2]) * k)
		}
	}

	// Letters and outline are drawn on a canvas at least ovRefHeight tall and
	// scaled down to the poster, so a small poster gets the same outline as a
	// big one (drawn straight onto a small poster, the 1px soft edge eats it).
	sc := math.Max(1, ovRefHeight/float64(h))
	W, H := int(math.Round(float64(w)*sc)), int(math.Round(float64(h)*sc))
	mask, grown, err := overlayMasks(text, W, H)
	if err != nil {
		return nil, err
	}
	if sc > 1 {
		mask, grown = shrinkAlpha(mask, w, h), shrinkAlpha(grown, w, h)
	}
	blend(img, grown, color.RGBA{0, 0, 0, 255}, ovOutlineSoft)
	blend(img, mask, color.RGBA{255, 255, 255, 255}, 1)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// overlayMasks draws the text (centred, with a little tracking) and its
// outline (the text grown by a disc) as masks on a w×h canvas.
func overlayMasks(text string, w, h int) (mask, grown *image.Alpha, err error) {
	size := float64(h) * ovTextSize
	face, err := opentype.NewFace(overlayFont, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return nil, nil, err
	}
	defer face.Close()
	track := fixed.Int26_6(size * ovTracking * 64)
	var adv fixed.Int26_6
	for i, r := range text {
		a, _ := face.GlyphAdvance(r)
		adv += a
		if i > 0 {
			adv += track
		}
	}
	base := h - int(float64(h)*ovTextBottom)
	mask = image.NewAlpha(image.Rect(0, 0, w, h))
	d := font.Drawer{Dst: mask, Src: image.Opaque, Face: face,
		Dot: fixed.Point26_6{X: fixed.I(w)/2 - adv/2, Y: fixed.I(base)}}
	for i, r := range text {
		if i > 0 {
			d.Dot.X += track
		}
		d.DrawString(string(r))
	}
	m := face.Metrics()
	area := image.Rect(0, base-m.Ascent.Ceil(), w, base+m.Descent.Ceil())
	return mask, dilate(mask, area, size*ovOutline), nil
}

// shrinkAlpha scales a mask down to w×h.
func shrinkAlpha(src *image.Alpha, w, h int) *image.Alpha {
	dst := image.NewAlpha(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	return dst
}

// dilate grows a mask by radius r (a disc, with a soft edge) inside area.
func dilate(src *image.Alpha, area image.Rectangle, r float64) *image.Alpha {
	out := image.NewAlpha(src.Bounds())
	ri := int(math.Ceil(r))
	area = area.Inset(-ri - 1).Intersect(src.Bounds())
	type off struct {
		dx, dy int
		k      float64
	}
	var disc []off
	for dy := -ri; dy <= ri; dy++ {
		for dx := -ri; dx <= ri; dx++ {
			dist := math.Hypot(float64(dx), float64(dy))
			if k := math.Min(1, r+0.5-dist); k > 0 {
				disc = append(disc, off{dx, dy, k})
			}
		}
	}
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			a := src.Pix[src.PixOffset(x, y)]
			if a == 0 {
				continue
			}
			for _, o := range disc {
				px, py := x+o.dx, y+o.dy
				if !(image.Point{px, py}.In(area)) {
					continue
				}
				v := uint8(float64(a) * o.k)
				i := out.PixOffset(px, py)
				if v > out.Pix[i] {
					out.Pix[i] = v
				}
			}
		}
	}
	return out
}

// blend paints c onto img through mask at the given opacity.
func blend(img *image.RGBA, mask *image.Alpha, c color.RGBA, opacity float64) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		mrow := mask.Pix[y*mask.Stride : y*mask.Stride+b.Dx()]
		for x, a := range mrow {
			if a == 0 {
				continue
			}
			k := float64(a) / 255 * opacity
			i := y*img.Stride + x*4
			img.Pix[i] = uint8(float64(img.Pix[i])*(1-k) + float64(c.R)*k)
			img.Pix[i+1] = uint8(float64(img.Pix[i+1])*(1-k) + float64(c.G)*k)
			img.Pix[i+2] = uint8(float64(img.Pix[i+2])*(1-k) + float64(c.B)*k)
		}
	}
}
