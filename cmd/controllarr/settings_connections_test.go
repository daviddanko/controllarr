package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConnectionCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/health":
		case r.URL.Path == "/library/sections":
			w.WriteHeader(500)
		case r.Header.Get("X-Api-Key") != "right":
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()
	gone := httptest.NewServer(nil)
	gone.Close()
	c := &Config{SonarrURL: srv.URL, SonarrAPIKey: "right", RadarrURL: srv.URL, RadarrAPIKey: "wrong", PlexURL: srv.URL, PlexToken: "x", SeerrURL: gone.URL, NtfyURL: srv.URL + "/topic"}
	want := map[string]string{"sonarr.url": "", "radarr.url": "Radarr does not accept RADARR_API_KEY", "plex.url": "Plex answers with an error (500)", "seerr.url": "Seerr does not answer", "ntfy.url": ""}
	n := 0
	for _, x := range connections(c) {
		if x.url == "" {
			continue
		}
		n++
		got := x.check(context.Background())
		if got != want[x.key] || strings.Contains(got, "wrong") || strings.Contains(got, "127.0.0.1") {
			t.Errorf("%s: %q", x.key, got)
		}
	}
	if n != len(want) {
		t.Error("checked", n)
	}
}
