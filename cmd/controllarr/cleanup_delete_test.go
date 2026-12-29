package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeArrs stands in for Radarr, Sonarr, Seerr and Plex, records every call
// and answers from small tables.
type fakeArrs struct {
	mu    sync.Mutex
	calls []string
	puts  []string // bodies of PUTs
	// Sonarr: episode files per series; Seerr: the tv mediaInfo
	files      []map[string]int
	showFiles  int // episodeFileCount after the season is gone
	tvMedia    string
	movieMedia string
	status     string // the show's, in Sonarr ("": ended)
	requests   string // Seerr's /request results
}

func (f *fakeArrs) server(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		call := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			call += "?" + r.URL.RawQuery
		}
		f.calls = append(f.calls, call)
		if r.Method == "PUT" {
			b, _ := io.ReadAll(r.Body)
			f.puts = append(f.puts, string(b))
		}
		p := r.URL.Path
		switch {
		// Radarr
		case r.Method == "GET" && p == "/radarr/api/v3/movie":
			io.WriteString(w, `[{"id":77,"title":"Dune"}]`)
		// Sonarr
		case r.Method == "GET" && p == "/sonarr/api/v3/series":
			io.WriteString(w, `[{"id":9}]`)
		case r.Method == "GET" && p == "/sonarr/api/v3/series/9":
			if f.countCalls("PUT /sonarr/api/v3/series/9") == 0 {
				io.WriteString(w, `{"id":9,"title":"The Wire","status":"ended","qualityProfileId":4,"seasons":[{"seasonNumber":1,"monitored":true},{"seasonNumber":2,"monitored":true}]}`)
			} else {
				json.NewEncoder(w).Encode(map[string]interface{}{"id": 9, "title": "The Wire", "status": cmp.Or(f.status, "ended"),
					"statistics": map[string]int{"episodeFileCount": f.showFiles}})
			}
		case r.Method == "GET" && p == "/sonarr/api/v3/episodefile":
			json.NewEncoder(w).Encode(f.files)
		// Seerr
		case r.Method == "GET" && p == "/seerr/api/v1/request" && f.requests == "error":
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == "GET" && p == "/seerr/api/v1/request":
			io.WriteString(w, `{"pageInfo":{"pages":1,"page":1},"results":[`+f.requests+`]}`)
		case r.Method == "GET" && strings.HasPrefix(p, "/seerr/api/v1/tv/"):
			io.WriteString(w, f.tvMedia)
		case r.Method == "GET" && strings.HasPrefix(p, "/seerr/api/v1/movie/"):
			io.WriteString(w, f.movieMedia)
		// Plex
		case r.Method == "GET" && p == "/plex/library/metadata/42":
			io.WriteString(w, `{"MediaContainer":{"librarySectionID":3,"Metadata":[{"Media":[{"Part":[{"file":"/movies/Dune (2021)/Dune.mkv"}]}]}]}}`)
		case r.Method == "GET" && p == "/plex/library/metadata/500":
			io.WriteString(w, `{"MediaContainer":{"librarySectionID":5,"Metadata":[{"Location":[{"path":"/tv/The Wire"}]}]}}`)
		case r.Method == "PUT", r.Method == "DELETE", strings.HasSuffix(p, "/refresh"),
			r.Method == "DELETE" && strings.HasPrefix(p, "/seerr/api/v1/media/") && strings.HasSuffix(p, "/file"):
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected call %s", call)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// countCalls; the caller holds f.mu.
func (f *fakeArrs) countCalls(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeArrs) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

func setupDeleteTest(t *testing.T, f *fakeArrs) {
	srv := f.server(t)
	t.Cleanup(srv.Close)
	old := *conf()
	oldDir, oldState := cleanupDir, cleanupState
	t.Cleanup(func() { setConf(old); cleanupDir, cleanupState = oldDir, oldState })
	c := old
	c.RadarrURL, c.RadarrAPIKey = srv.URL+"/radarr", "r"
	c.SonarrURL, c.SonarrAPIKey = srv.URL+"/sonarr", "s"
	c.SeerrURL, c.SeerrAPIKey = srv.URL+"/seerr", "o"
	c.PlexURL, c.PlexToken = srv.URL+"/plex", "p"
	c.NtfyURL = ""
	setConf(c)
	cleanupDir = t.TempDir()
	cleanupState = cleanupStateFile{Collections: map[string]map[string]*cleanupEntry{}, Excluded: map[string]*cleanupExclusion{},
		Handled: map[string]*cleanupHandled{}}
}

func TestDeleteMovieLikeMaintainerr(t *testing.T) {
	f := &fakeArrs{movieMedia: `{"mediaInfo":{"id":12,"requests":[{"id":5,"status":5}]}}`}
	setupDeleteTest(t, f)
	col := &cleanupCollection{ID: "movies", Name: "Movies", Action: "delete"}
	cleanupState.Collections["movies"] = map[string]*cleanupEntry{"42": {Title: "Dune (2021)"}}
	it := &cleanupItem{Key: "42", Kind: "movie", Title: "Dune", Year: 2021, TMDB: 438631}
	if err := cleanupDeleteOne(col, it, "test"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"DELETE /radarr/api/v3/movie/77?deleteFiles=true&addImportExclusion=false",
		// the record and its request stay, marked deleted: Seerr's trash bin,
		// as with Maintainerr
		"DELETE /seerr/api/v1/media/12/file",
		"GET /plex/library/sections/3/refresh?path=%2Fmovies%2FDune+%282021%29",
	}
	got := f.writes() // the Plex rescan is a GET, checked below
	if strings.Join(got, "\n") != strings.Join(want[:2], "\n") {
		t.Errorf("writes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if f.countCalls("GET /plex/library/sections/3/refresh?path=%2Fmovies%2FDune+%282021%29") != 1 {
		t.Errorf("no Plex rescan of the movie folder: %v", f.calls)
	}
	if cleanupState.Collections["movies"]["42"] != nil || cleanupState.Handled["42"] == nil {
		t.Errorf("not moved from the collection to handled: %+v", cleanupState)
	}
}

func TestDeleteSeasonEndedShowGoesWhenEmpty(t *testing.T) {
	f := &fakeArrs{
		files: []map[string]int{{"id": 1, "seasonNumber": 1}, {"id": 2, "seasonNumber": 2}, {"id": 3, "seasonNumber": 2}},
		// one request for season 2 only, already available otherwise
		tvMedia: `{"mediaInfo":{"id":30,"seasons":[{"seasonNumber":1,"status":7},{"seasonNumber":2,"status":5}],
			"requests":[{"id":801,"status":2,"seasons":[{"seasonNumber":2,"status":5}]}]}}`,
	}
	setupDeleteTest(t, f)
	col := &cleanupCollection{ID: "tv", Name: "TV shows", Seasons: true, Action: "delete-show-if-empty"}
	it := &cleanupItem{Key: "502", Kind: "season", Title: "The Wire", Season: 2, ShowKey: "500", TVDB: 79126, TMDB: 1438,
		Facts: itemFacts{SonarrStatus: "ended"}}
	if err := cleanupDeleteOne(col, it, "test"); err != nil {
		t.Fatal(err)
	}
	got := f.writes()
	want := []string{
		"PUT /sonarr/api/v3/series/9",
		"DELETE /sonarr/api/v3/episodefile/2",
		"DELETE /sonarr/api/v3/episodefile/3",
		"DELETE /sonarr/api/v3/series/9?deleteFiles=true&addImportListExclusion=false",
		"DELETE /seerr/api/v1/media/30/file",
		"GET /plex/library/sections/5/refresh?path=%2Ftv%2FThe+Wire",
	}
	if len(got) < 5 || strings.Join(got[:5], "\n") != strings.Join(want[:5], "\n") {
		t.Errorf("writes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// only season 2 unmonitored, everything else sent back as it was
	var sent struct {
		QualityProfileID int `json:"qualityProfileId"`
		Seasons          []struct {
			SeasonNumber int  `json:"seasonNumber"`
			Monitored    bool `json:"monitored"`
		} `json:"seasons"`
	}
	json.Unmarshal([]byte(f.puts[0]), &sent)
	if sent.QualityProfileID != 4 || !sent.Seasons[0].Monitored || sent.Seasons[1].Monitored {
		t.Errorf("PUT body: %s", f.puts[0])
	}
}

func TestDeleteSeasonKeepsShowWithOtherRequestOpen(t *testing.T) {
	f := &fakeArrs{
		files: []map[string]int{{"id": 2, "seasonNumber": 2}},
		// season 3 is still being fetched for someone: the show stays, and the
		// request covering seasons 2 and 3 stays too
		tvMedia: `{"mediaInfo":{"id":30,"seasons":[{"seasonNumber":2,"status":5},{"seasonNumber":3,"status":3}],
			"requests":[{"id":801,"status":2,"seasons":[{"seasonNumber":2,"status":5},{"seasonNumber":3,"status":2}]}]}}`,
	}
	setupDeleteTest(t, f)
	col := &cleanupCollection{ID: "tv", Name: "TV shows", Seasons: true, Action: "delete-show-if-empty"}
	it := &cleanupItem{Key: "502", Kind: "season", Title: "The Wire", Season: 2, ShowKey: "500", TVDB: 79126, TMDB: 1438,
		Facts: itemFacts{SonarrStatus: "ended"}}
	if err := cleanupDeleteOne(col, it, "test"); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.writes() {
		if strings.HasPrefix(c, "DELETE /sonarr/api/v3/series/") || strings.HasPrefix(c, "DELETE /seerr/") {
			t.Errorf("should not have: %s", c)
		}
	}
}

func TestDeleteFailsClosedWhenNotInRadarr(t *testing.T) {
	f := &fakeArrs{}
	setupDeleteTest(t, f)
	c := *conf()
	c.RadarrURL = ""
	setConf(c)
	cleanupState.Collections["movies"] = map[string]*cleanupEntry{"42": {Title: "Dune"}}
	col := &cleanupCollection{ID: "movies", Name: "Movies", Action: "delete"}
	if err := cleanupDeleteOne(col, &cleanupItem{Key: "42", Kind: "movie", Title: "Dune", TMDB: 1}, "test"); err == nil {
		t.Fatal("deleted without Radarr")
	}
	if cleanupState.Collections["movies"]["42"] == nil {
		t.Error("a failed delete must leave the item queued")
	}
	if w := f.writes(); len(w) != 0 {
		t.Errorf("nothing should be written: %v", w)
	}
}

func TestDueItemsSkipWhatTheRulesNoLongerBack(t *testing.T) {
	oldCols, oldState := cleanupCols, cleanupState
	t.Cleanup(func() { cleanupCols, cleanupState = oldCols, oldState })
	now := time.Now()
	col := &cleanupCollection{ID: "movies", Name: "Movies", DeleteAfterDays: 30}
	cleanupCols = []*cleanupCollection{col}
	old := now.AddDate(0, 0, -40)
	cleanupState = cleanupStateFile{Collections: map[string]map[string]*cleanupEntry{"movies": {
		"1": {Added: old},                    // due, matches
		"2": {Added: old},                    // due, but a value couldn't be read
		"3": {Added: old, Manual: true},      // due, added by hand: goes anyway
		"4": {Added: now.AddDate(0, 0, -10)}, // not due yet
		"5": {Added: old.Add(-time.Hour)},    // due earliest
	}}}
	snap := &cleanupSnapshot{}
	for _, k := range []string{"1", "2", "3", "4", "5"} {
		snap.Movies = append(snap.Movies, &cleanupItem{Key: k, Kind: "movie"})
	}
	run := &cleanupRun{Snap: snap, Evals: map[string]map[string]evalResult{"movies": {
		"1": {Match: true}, "2": {Match: false, Transient: true}, "3": {Match: false}, "4": {Match: true}, "5": {Match: true},
	}}}
	var got []string
	for _, d := range cleanupDueItems(run, now) {
		got = append(got, d.it.Key)
	}
	if strings.Join(got, ",") != "5,1,3" && strings.Join(got, ",") != "5,3,1" {
		t.Errorf("due = %v, want 5 first, then 1 and 3", got)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "1,3,5" {
		t.Errorf("due = %v", got)
	}
}

// a delete asks Plex to clean bundles a while later, so the deleted item's
// uploaded posters go the same day; several deletes ask once
func TestDeleteCleansPlexBundles(t *testing.T) {
	f := &fakeArrs{movieMedia: `{"mediaInfo":{"id":12}}`}
	setupDeleteTest(t, f)
	col := &cleanupCollection{ID: "movies", Name: "Movies", Action: "delete"}
	cleanupState.Collections["movies"] = map[string]*cleanupEntry{"42": {Title: "Dune (2021)"}}
	it := &cleanupItem{Key: "42", Kind: "movie", Title: "Dune", Year: 2021, TMDB: 438631}
	if err := cleanupDeleteOne(col, it, "test"); err != nil {
		t.Fatal(err)
	}
	plexCleanMu.Lock()
	armed := plexCleanTimer != nil && plexCleanTimer.Stop()
	plexCleanTimer = nil
	plexCleanMu.Unlock()
	if !armed {
		t.Fatal("no bundle clean asked for after a delete")
	}
	if f.countCalls("PUT /plex/library/clean/bundles") != 0 {
		t.Fatal("bundles cleaned at once, before the rescan dropped the item")
	}
	if err := plexCleanBundles(); err != nil {
		t.Fatal(err)
	}
	if f.countCalls("PUT /plex/library/clean/bundles?async=1") != 1 {
		t.Errorf("calls: %v", f.calls)
	}
}

// A show with another season on disk keeps the series, and Seerr is left alone: its
// availability sync marks the season deleted, as with Maintainerr.
func TestDeleteSeasonOfKeptShowLeavesSeerr(t *testing.T) {
	f := &fakeArrs{
		files:     []map[string]int{{"id": 2, "seasonNumber": 2}, {"id": 3, "seasonNumber": 3}},
		tvMedia:   `{"mediaInfo":{"id":30,"requests":[{"id":801,"status":5,"seasons":[{"seasonNumber":2,"status":5}]}]}}`,
		status:    "continuing",
		showFiles: 1,
	}
	setupDeleteTest(t, f)
	col := &cleanupCollection{ID: "tv", Name: "TV shows", Seasons: true, Action: "delete-show-if-empty"}
	it := &cleanupItem{Key: "502", Kind: "season", Title: "The Wire", Season: 2, ShowKey: "500", TVDB: 79126, TMDB: 1438,
		Facts: itemFacts{SonarrStatus: "continuing"}}
	if err := cleanupDeleteOne(col, it, "test"); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.writes() {
		if strings.Contains(c, "/seerr/") || strings.HasPrefix(c, "DELETE /sonarr/api/v3/series/") {
			t.Errorf("should not have: %s", c)
		}
	}
}

// Delete in Test media works on a title no collection holds, the way the
// named collection deletes, and only once.
func TestDeleteNowFromTestMedia(t *testing.T) {
	f := &fakeArrs{movieMedia: `{"mediaInfo":{"id":12}}`}
	setupDeleteTest(t, f)
	c := *conf()
	c.CleanupDelete = true
	setConf(c)
	oldCols, oldLast := cleanupCols, cleanupLast
	t.Cleanup(func() { cleanupCols, cleanupLast = oldCols, oldLast })
	cleanupCols = []*cleanupCollection{{ID: "movies", Name: "Movies", Action: "delete"}}
	cleanupState.Collections["movies"] = map[string]*cleanupEntry{}
	it := &cleanupItem{Key: "42", Kind: "movie", Title: "Dune", Year: 2021, TMDB: 438631}
	cleanupLast = &cleanupRun{Snap: &cleanupSnapshot{Movies: []*cleanupItem{it}}}

	if msg := cleanupDeleteNow("42", "movies", false); !strings.Contains(msg, "isn't in the collection") {
		t.Errorf("without any: %q", msg)
	}
	if msg := cleanupDeleteNow("42", "movies", true); !strings.HasPrefix(msg, "Deleted ") {
		t.Fatalf("with any: %q", msg)
	}
	if f.countCalls("DELETE /radarr/api/v3/movie/77") != 1 || f.countCalls("DELETE /seerr/api/v1/media/12/file") != 1 {
		t.Errorf("calls: %v", f.calls)
	}
	if msg := cleanupDeleteNow("42", "movies", true); !strings.Contains(msg, "gone already") {
		t.Errorf("second time: %q", msg)
	}
}

// Delete show takes the whole show: series deleted from Sonarr with its files,
// marked deleted in Seerr, Plex rescanned, and every season handled.
func TestDeleteShow(t *testing.T) {
	f := &fakeArrs{tvMedia: `{"mediaInfo":{"id":30,"requests":[{"id":801,"status":5,"seasons":[{"seasonNumber":1,"status":5}]}]}}`}
	setupDeleteTest(t, f)
	oldLast := cleanupLast
	t.Cleanup(func() { cleanupLast = oldLast })
	s1 := &cleanupItem{Key: "501", Kind: "season", Title: "The Wire", Year: 2002, Season: 1, ShowKey: "500", TVDB: 79126, TMDB: 1438, Size: 1 << 30}
	s2 := &cleanupItem{Key: "502", Kind: "season", Title: "The Wire", Year: 2002, Season: 2, ShowKey: "500", TVDB: 79126, TMDB: 1438, Size: 1 << 30}
	other := &cleanupItem{Key: "601", Kind: "season", Title: "Scrubs", Season: 1, ShowKey: "600"}
	cleanupLast = &cleanupRun{Snap: &cleanupSnapshot{Seasons: []*cleanupItem{s1, s2, other}}}
	cleanupState.Collections["tv"] = map[string]*cleanupEntry{"501": {Title: "The Wire S1"}, "601": {Title: "Scrubs S1"}}

	if msg := cleanupDeleteShow("500"); !strings.HasPrefix(msg, "Deleted The Wire (2002), the whole show") {
		t.Fatalf("msg: %q", msg)
	}
	want := []string{
		"DELETE /sonarr/api/v3/series/9?deleteFiles=true&addImportListExclusion=false",
		"DELETE /seerr/api/v1/media/30/file",
		"GET /plex/library/sections/5/refresh?path=%2Ftv%2FThe+Wire",
	}
	got := f.writes()
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("writes: %v", got)
	}
	f.mu.Lock()
	if f.countCalls(want[2]) != 1 || f.countCalls("PUT ") != 0 {
		t.Errorf("calls: %v", f.calls)
	}
	f.mu.Unlock()
	if cleanupState.Handled["501"] == nil || cleanupState.Handled["502"] == nil || cleanupState.Collections["tv"]["501"] != nil {
		t.Errorf("seasons not handled: %+v", cleanupState)
	}
	if cleanupState.Collections["tv"]["601"] == nil || cleanupState.Handled["601"] != nil {
		t.Error("another show was touched")
	}
	if msg := cleanupDeleteShow("500"); !strings.Contains(msg, "gone already") {
		t.Errorf("second time: %q", msg)
	}
}

// An emptied show that's still running leaves Sonarr too, unless
// someone in cleanup.new_seasons_for requested it.
func TestDeleteLastSeasonOfRunningShow(t *testing.T) {
	req := func(user string, status int) string {
		return fmt.Sprintf(`{"id":%d,"type":"tv","status":%d,"media":{"tmdbId":1438},"requestedBy":{"plexUsername":%q},"seasons":[{"seasonNumber":2}]}`, len(user), status, user)
	}
	open := `{"mediaInfo":{"id":30,"requests":[{"id":801,"status":2,"seasons":[{"seasonNumber":3,"status":2}]}]}}`
	done := `{"mediaInfo":{"id":30,"requests":[{"id":801,"status":5,"seasons":[{"seasonNumber":2,"status":5}]}]}}`
	cases := []struct {
		name, media, requests string
		list                  []string
		left                  int
		gone                  bool
	}{
		{"someone else's", done, req("friend", 5), []string{"owner"}, 0, true},
		{"on the list", done, req("Owner", 5), []string{"owner"}, 0, false},
		{"both requested it", done, req("friend", 5) + "," + req("owner", 5), []string{"owner"}, 0, false},
		{"the owner's was declined", done, req("friend", 5) + "," + req("owner", 3), []string{"owner"}, 0, true},
		{"nobody requested it", done, "", []string{"owner"}, 0, false},
		{"nobody requested it, empty list", done, "", nil, 0, true},
		{"requester without a name", done, req("", 5), []string{"owner"}, 0, true},
		{"empty list", done, req("friend", 5), nil, 0, true},
		{"another season on disk", done, req("friend", 5), []string{"owner"}, 8, false},
		{"next season already requested", open, req("friend", 2), []string{"owner"}, 0, false},
		{"Seerr can't say who", done, "error", []string{"owner"}, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeArrs{files: []map[string]int{{"id": 2, "seasonNumber": 2}}, showFiles: tc.left,
				tvMedia: tc.media, status: "continuing", requests: tc.requests}
			setupDeleteTest(t, f)
			c := *conf()
			c.CleanupNewSeasonsFor = tc.list
			setConf(c)
			col := &cleanupCollection{ID: "tv", Name: "TV shows", Seasons: true, Action: "delete-show-if-empty"}
			it := &cleanupItem{Key: "502", Kind: "season", Title: "The Wire", Season: 2, ShowKey: "500", TVDB: 79126, TMDB: 1438,
				Facts: itemFacts{SonarrStatus: "continuing"}}
			if err := cleanupDeleteOne(col, it, "test"); err != nil {
				t.Fatal(err)
			}
			w := strings.Join(f.writes(), "\n")
			if got := strings.Contains(w, "DELETE /sonarr/api/v3/series/9"); got != tc.gone {
				t.Errorf("show deleted = %v, want %v\n%s", got, tc.gone, w)
			}
			if got := strings.Contains(w, "DELETE /seerr/api/v1/media/30/file"); got != tc.gone {
				t.Errorf("marked deleted in Seerr = %v, want %v\n%s", got, tc.gone, w)
			}
		})
	}
}
