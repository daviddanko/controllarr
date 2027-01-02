package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// ── /settings/connections: which of the links answer right now ────────────────

type connection struct {
	key, name, url string // key: the setting
	path           string // something only the right key may read
	header, secret string
	env            string // where the secret is set
}

func connections(c *Config) []connection {
	ntfy := ""
	if u, err := url.Parse(c.NtfyURL); err == nil && u.Host != "" {
		ntfy = u.Scheme + "://" + u.Host // the topic itself may be write-only
	}
	return []connection{
		{"sonarr.url", "Sonarr", c.SonarrURL, "/api/v3/system/status", "X-Api-Key", c.SonarrAPIKey, "SONARR_API_KEY"},
		{"radarr.url", "Radarr", c.RadarrURL, "/api/v3/system/status", "X-Api-Key", c.RadarrAPIKey, "RADARR_API_KEY"},
		{"prowlarr.url", "Prowlarr", c.ProwlarrURL, "/api/v1/system/status", "X-Api-Key", c.ProwlarrAPIKey, "PROWLARR_API_KEY"},
		{"seerr.url", "Seerr", c.SeerrURL, "/api/v1/auth/me", "X-Api-Key", c.SeerrAPIKey, "SEERR_API_KEY"},
		{"plex.url", "Plex", c.PlexURL, "/library/sections", "X-Plex-Token", c.PlexToken, "PLEX_TOKEN"},
		{"qbittorrent.url", "qBittorrent", c.QbitURL, "/api/v2/app/version", "Authorization", "Bearer " + c.QbitAPIKey, "QBIT_API_KEY"},
		{"ntfy.url", "ntfy", ntfy, "/v1/health", "", "", ""},
	}
}

// check is "" when the service answers, or what is wrong in a few words. It
// never has the link or the secret in it.
func (n connection) check(ctx context.Context) string {
	req, err := http.NewRequestWithContext(ctx, "GET", n.url+n.path, nil)
	if err != nil {
		return n.name + " does not answer"
	}
	if n.header != "" {
		req.Header.Set(n.header, n.secret)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return n.name + " does not answer"
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
		return ""
	case n.secret != "" && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden):
		return fmt.Sprintf("%s does not accept %s", n.name, n.env)
	}
	return fmt.Sprintf("%s answers with an error (%d)", n.name, resp.StatusCode)
}

// handleConnections tells for each link in use whether it works. One that was
// changed and waits for a restart is left out.
func handleConnections(w http.ResponseWriter, r *http.Request) {
	c := conf()
	saved := map[string]string{}
	settingsMu.Lock()
	for _, s := range settingsList {
		if s.Kind == "link" {
			saved[s.Key] = s.get(c)
		}
	}
	settingsMu.Unlock()
	running := map[string]string{"sonarr.url": c.SonarrURL, "radarr.url": c.RadarrURL, "prowlarr.url": c.ProwlarrURL, "seerr.url": c.SeerrURL,
		"plex.url": c.PlexURL, "qbittorrent.url": c.QbitURL, "ntfy.url": c.NtfyURL}

	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	out := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range connections(c) {
		if n.url == "" || trimURL(running[n.key]) != trimURL(saved[n.key]) {
			continue
		}
		wg.Go(func() {
			bad := n.check(ctx)
			mu.Lock()
			out[n.key] = bad
			mu.Unlock()
		})
	}
	wg.Wait()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}
