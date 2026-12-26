package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const cardMovieJSON = `{"id":7,"title":"Some <Long> Movie","imdbId":"tt7","tmdbId":70,"year":2026,"overview":"A plot.","runtime":134,"genres":["Comedy","Drama"],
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
	handleCalendarCard(w, httptest.NewRequest("GET", "/calendar/card?"+id, nil))
	return w
}

func TestMovieCard(t *testing.T) {
	down := fakeRadarr(t, true)
	w := getCard("movie=7")
	body := w.Body.String()
	for _, want := range []string{"Some &lt;Long&gt; Movie", "2026 · 2h 14m · Comedy, Drama", "7.8", "86%", "The Director", "First Actor, Second Actor",
		"2160p WEB-DL<", "English, Czech<", "Slovak, English<", "http://radarr.example/movie/7",
		"https://www.imdb.com/title/tt7/", "https://www.rottentomatoes.com/search?search=Some"} {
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
	if w := getCard("movie=7"); w.Code != 200 || !strings.Contains(w.Body.String(), "The Director") {
		t.Errorf("stale card: status %d", w.Code)
	}
	if w := getCard("movie=8"); w.Code != http.StatusBadGateway {
		t.Errorf("unknown movie: status %d", w.Code)
	}
	if w := getCard("movie=7/../x"); w.Code != http.StatusBadRequest {
		t.Errorf("bad id: status %d", w.Code)
	}
}

func TestMovieCardWithoutCredits(t *testing.T) {
	fakeRadarr(t, false)
	if w := getCard("movie=7"); w.Code != 200 || strings.Contains(w.Body.String(), "Director") {
		t.Errorf("status %d, body %s", w.Code, w.Body.String())
	}
}

func TestMovieCardNotDownloaded(t *testing.T) {
	if c := buildMovieCard(radarrMovie{Title: "X"}, nil, "", time.Now()); len(c.Rows) != 0 || c.IMDb != "" || c.Tomatoes != "" {
		t.Errorf("%+v", c)
	}
}

func TestShowCard(t *testing.T) {
	series := `"series":{"title":"Some Show (2026)","year":2026,"overview":"Show plot.","runtime":50,"genres":["Drama"],"network":"HBO","imdbId":"tt123","titleSlug":"some-show","tmdbId":99,"ratings":{"votes":5,"value":8.14}}`
	ep1 := `{"title":"Pilot","seasonNumber":1,"episodeNumber":1,"airDateUtc":"2026-01-02T20:00:00Z","overview":"Episode plot.",` + series +
		`,"episodeFile":{"dateAdded":"2026-01-02T22:00:00Z","quality":{"quality":{"name":"WEBDL-1080p"}},"mediaInfo":{"audioLanguages":"eng","subtitles":"slo"}}}`
	ep2 := `{"title":"Second","seasonNumber":1,"episodeNumber":2,"finaleType":"season","airDateUtc":"2026-01-02T21:00:00Z","overview":"Other plot.",` + series + `}`
	sonarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api/v3/episode" || q.Get("includeSeries") != "true" || q.Get("includeEpisodeFile") != "true" {
			w.WriteHeader(404)
			return
		}
		switch strings.Join(q["episodeIds"], ",") {
		case "1":
			w.Write([]byte("[" + ep1 + "]"))
		case "1,2":
			w.Write([]byte("[" + ep2 + "," + ep1 + "]"))
		default:
			w.Write([]byte("[]"))
		}
	}))
	defer sonarr.Close()
	seerr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/tv/99":
			w.Write([]byte(`{"createdBy":[{"name":"The Creator"}],"credits":{"cast":[{"name":"Second Actor","order":1},{"name":"First Actor","order":0}]}}`))
		case "/api/v1/tv/99/ratings":
			w.Write([]byte(`{"criticsScore":91,"url":"https://www.rottentomatoes.com/tv/some_show"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer seerr.Close()
	old := *conf()
	extrasCache = map[int]showExtras{}
	t.Cleanup(func() { setConf(old); extrasCache = map[int]showExtras{} })
	c := old
	c.SonarrURL, c.SonarrPublicURL, c.SeerrURL, c.SeerrAPIKey = sonarr.URL, "http://sonarr.example", "", ""
	setConf(c)

	check := func(query string, want, not []string) {
		t.Helper()
		body := getCard(query).Body.String()
		for _, s := range want {
			if !strings.Contains(body, s) {
				t.Errorf("%s lacks %q:\n%s", query, s, body)
			}
		}
		for _, s := range not {
			if strings.Contains(body, s) {
				t.Errorf("%s shouldn't have %q", query, s)
			}
		}
	}
	// without Seerr: everything but the people and the tomatoes
	check("eps=1", []string{"Some Show<", "2026 · 50m · Drama · HBO", `<b class="imdb">IMDb</b>8.1`, "1x01", "Pilot", "Episode plot.", `href="https://www.imdb.com/title/tt123/"`, "1080p WEB-DL", "Slovak", "http://sonarr.example/series/some-show"},
		[]string{"Aired", "Cast", "🍅", "Show plot.", "episodes"})
	c.SeerrURL, c.SeerrAPIKey = seerr.URL, "k"
	setConf(c)
	check("eps=1,2", []string{`<b class="premiere">1x01</b>Pilot`, `<b class="finale">1x02</b>Second`, "91%", "https://www.rottentomatoes.com/tv/some_show", "The Creator", "First Actor, Second Actor", "Pilot", "Second", "Show plot.", "1 of 2 episodes"}, []string{"Episode plot."})

	for q, code := range map[string]int{"eps=3": 502, "eps=1,x": 400, "eps=": 400, "": 400} {
		if w := getCard(q); w.Code != code {
			t.Errorf("%q: status %d, want %d", q, w.Code, code)
		}
	}
}

func TestMergedEpisodesShareACard(t *testing.T) {
	got := collapseItems([]calItemView{{Source: "tv", Title: "A", Card: "eps=1"}, {Source: "movie", Title: "A", Card: "movie=5"}, {Source: "tv", Title: "A", Card: "eps=2"}})
	if len(got) != 2 || got[0].Card != "eps=1,2" || got[1].Card != "movie=5" {
		t.Errorf("%+v", got)
	}
}

func TestMovieTomatoesPage(t *testing.T) {
	seerr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/movie/70/ratings" {
			w.Write([]byte(`{"criticsScore":86,"url":"https://www.rottentomatoes.com/m/some_movie"}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer seerr.Close()
	fakeRadarr(t, true)
	c := *conf()
	c.SeerrURL, c.SeerrAPIKey = seerr.URL, "k"
	setConf(c)
	for i := 0; i < 100 && moviePage(70) == ""; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if body := getCard("movie=7").Body.String(); !strings.Contains(body, "https://www.rottentomatoes.com/m/some_movie") {
		t.Errorf("no link to the movie's page:\n%s", body)
	}
	if got := tomatoesLink("javascript:alert(1)", "A & B"); got != "https://www.rottentomatoes.com/search?search=A+%26+B" {
		t.Error(got)
	}
}
