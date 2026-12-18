package main

import (
	_ "embed"
	"net/http"
)

// Inter (variable weight, SIL OFL, see assets/Inter-LICENSE.txt) is bundled
// so the pages need nothing from a font CDN: Latin, plus Latin Extended for
// names like Šťastný, which the browser only fetches when a page needs it.

//go:embed assets/inter-latin.woff2
var interLatin []byte

//go:embed assets/inter-latin-ext.woff2
var interLatinExt []byte

func handleFont(b []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "font/woff2")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Write(b)
	}
}

// fontPreload goes in every page's <head>, before its <style>: the font is
// asked for at once, so text is drawn in Inter from the first paint instead of
// switching over a moment later.
const fontPreload = `<link rel="preload" href="/fonts/inter-latin.woff2?v=5.3.2" as="font" type="font/woff2" crossorigin>
`

// fontCSS goes into every page's <style>, before its own rules.
const fontCSS = `
@font-face {
  font-family: "Inter"; font-style: normal; font-weight: 100 900; font-display: swap;
  src: url(/fonts/inter-latin.woff2?v=5.3.2) format("woff2");
  unicode-range: U+0000-00FF, U+0131, U+0152-0153, U+02BB-02BC, U+02C6, U+02DA, U+02DC, U+0304, U+0308, U+0329, U+2000-206F, U+20AC, U+2122, U+2191, U+2193, U+2212, U+2215, U+FEFF, U+FFFD;
}
@font-face {
  font-family: "Inter"; font-style: normal; font-weight: 100 900; font-display: swap;
  src: url(/fonts/inter-latin-ext.woff2?v=5.3.2) format("woff2");
  unicode-range: U+0100-02BA, U+02BD-02C5, U+02C7-02CC, U+02CE-02D7, U+02DD-02FF, U+0304, U+0308, U+0329, U+1D00-1DBF, U+1E00-1E9F, U+1EF2-1EFF, U+2020, U+20A0-20AB, U+20AD-20C0, U+2113, U+2C60-2C7F, U+A720-A7FF;
}
`
