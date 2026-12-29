package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSettingsChoices(t *testing.T) {
	old := *conf()
	defer setConf(old)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/indexer":
			w.Write([]byte(`[{"id":2,"name":"zeta"},{"id":1,"name":"Alpha","enable":true}]`))
		case "/accounts":
			w.Write([]byte(`{"MediaContainer":{"Account":[{"id":0,"name":""},{"id":1,"name":"own"},{"id":5,"name":"Kid"}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := old
	c.ProwlarrURL, c.ProwlarrAPIKey, c.PlexURL, c.PlexToken, c.SeerrURL = srv.URL, "k", srv.URL, "x", ""
	setConf(c)

	get := func(list string) (int, []string) {
		rec := httptest.NewRecorder()
		handleSettingsChoices(rec, httptest.NewRequest("GET", "/settings/choices/"+list, nil))
		var cs []settingChoice
		json.Unmarshal(rec.Body.Bytes(), &cs)
		var names []string
		for _, c := range cs {
			names = append(names, c.Value)
		}
		return rec.Code, names
	}
	for list, want := range map[string][2]string{"indexers": {"Alpha", "zeta"}, "plex-accounts": {"Kid", "own"}} {
		if code, got := get(list); code != 200 || len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("%s: %d %v, want %v", list, code, got, want)
		}
	}
	if code, _ := get("seerr-users"); code != http.StatusServiceUnavailable {
		t.Errorf("Seerr not set up: %d", code)
	}
	if code, _ := get("nope"); code != http.StatusNotFound {
		t.Errorf("unknown list: %d", code)
	}
}

// Every picker's list exists.
func TestPickersHaveLists(t *testing.T) {
	for _, s := range settingsList {
		if s.Kind == "pick" && settingChoices[s.Pick] == nil {
			t.Errorf("%s: no list %q", s.Key, s.Pick)
		}
	}
}

// Plex accounts show by their Seerr name, but the setting keeps the account's.
func TestSeerrNamedChoices(t *testing.T) {
	usernames := map[string]string{"Full Name": "fulln", "own": "own", "guest": "guest", "same": "same"}
	users := map[int]seerrUser{
		1: {ID: 1, DisplayName: "Zoe", PlexUsername: "own"},
		2: {ID: 2, DisplayName: "Ann", PlexUsername: "fulln"},
		3: {ID: 3, DisplayName: "same", PlexUsername: "same"},
		4: {ID: 4, DisplayName: "guest"}, // no Plex account of their own
	}
	got := seerrNamedChoices(namedChoices([]string{"Full Name", "own", "guest", "same"}),
		func(a string) string { return usernames[a] }, users)
	want := []settingChoice{
		{Value: "Full Name", Name: "Ann", Sub: "fulln"},
		{Value: "guest", Name: "guest"},
		{Value: "same", Name: "same"},
		{Value: "own", Name: "Zoe", Sub: "own"},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %+v, want %+v", i, got[i], want[i])
		}
	}
}
