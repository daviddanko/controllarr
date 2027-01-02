package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/controllarr/controllarr/cmd/controllarr/taste"
)

func TestTastePage(t *testing.T) {
	s, c := 3.6, 60
	row := taste.Row{Check: taste.Check{ID: "tt0000001", Name: "A <b>", Year: 2026, Taste: .45, Stars: &s, Criticker: &c}}
	w := httptest.NewRecorder()
	renderTaste(w, taste.View{Rated: 60, Waiting: []taste.Row{row}})
	for _, want := range []string{"A &lt;b&gt;", "Maybe", "45%", "7.2", "</html>"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("no %q", want)
		}
	}
	w = httptest.NewRecorder()
	renderTaste(w, taste.View{}) // not in use so far: only the upload
	if b := w.Body.String(); !strings.Contains(b, `type="file"`) || strings.Contains(b, "password") || strings.Contains(b, `name="q"`) {
		t.Error("the empty page shows more than the upload")
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("POST", "http://host/taste", nil)
	r.Header.Set("Origin", "http://elsewhere")
	if tasteApp.Handler(renderTaste)(w, r); w.Code != 403 {
		t.Error("a form from another site:", w.Code)
	}
}
