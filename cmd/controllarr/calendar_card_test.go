package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const cardMovieJSON = `{"id":7,"title":"Some <Long> Movie","year":2026,"overview":"A plot.","runtime":134,"genres":["Comedy","Drama"],
"digitalRelease":"2026-12-23T00:00:00Z","titleSlug":"7","hasFile":true,
"ratings":{"imdb":{"votes":10,"value":7.84,"type":"user"},"rottenTomatoes":{"votes":0,"value":86,"type":"critic"}},
"movieFile":{"size":19756849561,"dateAdded":"2026-12-23T08:12:00Z","quality":{"quality":{"name":"WEBDL-2160p"}},
"languages":[{"name":"English"}],"mediaInfo":{"audioLanguages":"eng/cze/eng","subtitles":"eng/slo/xyz"}}}`

const cardCreditsJSON = `[{"personName":"Second Actor","order":1,"type":"cast"},{"personName":"First Actor","order":0,"type":"cast"},
{"personName":"The Director","job":"Director","type":"crew"},{"personName":"A Writer","job":"Writer","type":"crew"}]`

func fakeRadarr(t *testing.T, creditsOK bool) *bool {
	down := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case down:
			w.WriteHeader(500)
		case r.URL.Path == "/api/v3/movie/7":
			w.Write([]byte(cardMovieJSON))
		case r.URL.Path == "/api/v3/credit" && r.URL.Query().Get("movieId") == "7" && creditsOK:
			w.Write([]byte(cardCreditsJSON))
		default:
			w.WriteHeader(404)
		}
	}))
	old := *conf()
	c := old
	c.RadarrURL, c.RadarrPublicURL = srv.URL, "http://radarr.example"
	setConf(c)
	cardCache = map[string]cachedMovie{}
	t.Cleanup(func() { srv.Close(); setConf(old); cardCache = map[string]cachedMovie{} })
	return &down
}

func getCard(id string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handleCalendarMovie(w, httptest.NewRequest("GET", "/calendar/movie?id="+id, nil))
	return w
}

func TestMovieCard(t *testing.T) {
	down := fakeRadarr(t, true)
	w := getCard("7")
	body := w.Body.String()
	for _, want := range []string{"Some &lt;Long&gt; Movie", "2h 14m · Comedy, Drama", "7.8", "86%", "The Director", "First Actor, Second Actor",
		"2160p WEB-DL · 18.4 GB", "English, Czech<", "English, Slovak, XYZ", "http://radarr.example/movie/7"} {
		if !strings.Contains(body, want) {
			t.Errorf("card lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "A Writer") {
		t.Error("only directors belong on the card")
	}

	// Radarr gone and the copy too old: the old copy still shows
	*down = true
	c := cardCache["7"]
	c.at = time.Now().Add(-time.Hour)
	cardCache["7"] = c
	if w := getCard("7"); w.Code != 200 || !strings.Contains(w.Body.String(), "The Director") {
		t.Errorf("stale card: status %d", w.Code)
	}
	if w := getCard("8"); w.Code != http.StatusBadGateway {
		t.Errorf("unknown movie: status %d", w.Code)
	}
	if w := getCard("7/../x"); w.Code != http.StatusBadRequest {
		t.Errorf("bad id: status %d", w.Code)
	}
}

func TestMovieCardWithoutCredits(t *testing.T) {
	fakeRadarr(t, false)
	if w := getCard("7"); w.Code != 200 || strings.Contains(w.Body.String(), "Director") {
		t.Errorf("status %d, body %s", w.Code, w.Body.String())
	}
}

func TestMovieCardNotDownloaded(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.Local)
	c := buildMovieCard(radarrMovie{Title: "X", DigitalRelease: "2026-12-24T00:00:00Z"}, nil, now)
	if c.HasFile || c.IMDb != "" || c.Tomatoes != "" || c.ReleasedAs != "Releases" || c.Released != "Tomorrow" {
		t.Errorf("%+v", c)
	}
}
