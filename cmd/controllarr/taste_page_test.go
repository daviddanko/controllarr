package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/controllarr/controllarr/cmd/controllarr/taste"
)

func TestTastePage(t *testing.T) {
	s, c := 3.6, 60
	row := taste.Row{Check: taste.Check{ID: "tt0000001", Name: "A <b>", Year: 2026, Taste: .45, Stars: &s, Criticker: &c, Why: []taste.Reason{{What: "TV Series"}}}}
	w := httptest.NewRecorder()
	renderTaste(w, taste.View{Rated: 60, Waiting: []taste.Row{row}})
	for _, want := range []string{"A &lt;b&gt;", "it&#39;s a show", "They disagree", "Could go either way", "45%", "7.2", "</html>"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("no %q", want)
		}
	}
	w = httptest.NewRecorder()
	renderTaste(w, taste.View{}) // not in use so far
	if b := w.Body.String(); !strings.Contains(b, "/settings#taste") || strings.Contains(b, `name="q"`) || strings.Contains(b, `type="file"`) {
		t.Error("the empty page does not just point to Settings")
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("POST", "http://host/taste", nil)
	r.Header.Set("Origin", "http://elsewhere")
	if tasteApp.Handler(renderTaste)(w, r); w.Code != 403 {
		t.Error("a form from another site:", w.Code)
	}
}

func TestTasteSignInsOnSettings(t *testing.T) {
	h := tasteApp.AccountsHandler("/settings#taste", showTasteAccounts)
	post := func(body string) *httptest.ResponseRecorder {
		w, r := httptest.NewRecorder(), httptest.NewRequest("POST", "http://host/settings/taste", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		h(w, r)
		return w
	}
	b := post("do=movielens&user=&pass=secret1").Body.String() // refused before anything is sent
	if !strings.Contains(b, "fill in the MovieLens name and password") || strings.Contains(b, "secret1") || !strings.Contains(b, "</html>") {
		t.Error("a failed sign-in does not say so on Settings")
	}
	if b := post("do=upload").Body.String(); !strings.Contains(b, "choose the CSV file first") {
		t.Error("an upload without a file")
	}
	if w := post("do=criticker-out"); w.Code != 303 || w.Header().Get("Location") != "/settings#taste" {
		t.Error("sign out:", w.Code)
	}
	w := httptest.NewRecorder()
	renderTaste(w, taste.View{Rated: 60, MLIn: true})
	if strings.Contains(w.Body.String(), "password") {
		t.Error("the Taste page still has a sign-in")
	}
	// Settings' own form has none of the sign-in boxes: they belong to others
	w = httptest.NewRecorder()
	showTasteAccounts(w, httptest.NewRequest("POST", "/settings/taste", nil), taste.Accounts{MovieLens: true})
	if b := w.Body.String(); strings.Count(b, `name="pass" form="t-criticker"`) != 1 || strings.Contains(b, `name="pass" form="t-movielens"`) {
		t.Error("the wrong sign-ins show")
	}
}

func TestMixTitles(t *testing.T) {
	m := []taste.Title{{ID: "tt0000001", Name: "Severance Pay"}, {ID: "", Name: "No id"}, {ID: "tt0000002", Name: "Severance"}}
	s := []taste.Title{{ID: "tt0000003", Name: "Severance"}, {ID: "tt0000004", Name: "Other"}}
	got := ""
	for _, x := range mixTitles("severance", m, s) {
		got += x.ID[8:]
	}
	if got != "3214" {
		t.Error("order:", got)
	}
}

func TestTasteShow(t *testing.T) {
	x := tasteShow(sonarrCardSeries{ImdbID: "tt0000003", Title: "Some Show (2026)", Year: 2026, Genres: []string{"Drama", "Mini-Series"}, Ratings: radarrRating{Value: 8.1, Votes: 5000},
		Images: []arrImage{{"banner", "https://artworks.thetvdb.com/b.jpg"}, {"poster", "https://artworks.thetvdb.com/p.jpg"}}})
	if x.Name != "Some Show" || x.Type != "TV Mini Series" || x.Votes != 5000 || taste.Art(x.Poster) != "https://artworks.thetvdb.com/p_t.jpg" {
		t.Errorf("%+v", x)
	}
}
