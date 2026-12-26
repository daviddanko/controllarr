package main

import (
	"encoding/base64"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

// Firefox and Zen stretch the tab icon over a square new-tab tile.
func TestTabIconIsSquare(t *testing.T) {
	for page := range dialColors {
		b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(faviconURL(page), "data:image/svg+xml;base64,"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `viewBox="7 11 78 78"`) || !strings.Contains(string(b), "min-width") {
			t.Errorf("%q: %s", page, b)
		}
		d := xml.NewDecoder(strings.NewReader(string(b)))
		for err == nil {
			_, err = d.Token()
		}
		if err != io.EOF {
			t.Errorf("%q: %v", page, err)
		}
	}
}
