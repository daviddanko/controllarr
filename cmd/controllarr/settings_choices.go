package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// ── /settings/choices/<list>: what the pickers on /settings offer ─────────────

type settingChoice struct {
	ID    int    `json:"id"`    // Seerr users only
	Value string `json:"value"` // what the setting keeps
	Name  string `json:"name"`  // what the picker shows
	Sub   string `json:"sub"`   // a second line, e.g. the username when it isn't the display name
	Note  string `json:"note"`  // Seerr users: why they'd get no email, if so
	// the note is about Request Available emails, which only the new-episode emails need
	ArrivalsOnly bool `json:"arrivals_only"`
}

var errNotSetUp = errors.New("not set up")

var settingChoices = map[string]func() ([]settingChoice, error){
	"seerr-users": func() ([]settingChoice, error) {
		if conf().SeerrURL == "" || conf().SeerrAPIKey == "" {
			return nil, errNotSetUp
		}
		return seerrUserChoices()
	},
	// by plex.tv username: what Cleanup's watch history uses. Shown by their
	// Seerr display name, as the Seerr pickers do.
	"plex-users": func() ([]settingChoice, error) {
		if conf().PlexURL == "" || conf().PlexToken == "" {
			return nil, errNotSetUp
		}
		names, order, err := plexUserNames()
		if err != nil {
			return nil, err
		}
		var list []string
		for _, id := range order {
			list = append(list, names[id])
		}
		return withSeerrNames(namedChoices(list), func(username string) string { return username }), nil
	},
	// by the server's own name for them: what a playing stream carries. Also
	// shown by their Seerr display name.
	"plex-accounts": func() ([]settingChoice, error) {
		if conf().PlexURL == "" || conf().PlexToken == "" {
			return nil, errNotSetUp
		}
		var accts struct {
			MediaContainer struct {
				Account []struct {
					ID   int64  `json:"id"`
					Name string `json:"name"`
				} `json:"Account"`
			} `json:"MediaContainer"`
		}
		if err := plexGetJSON("/accounts", &accts); err != nil {
			return nil, err
		}
		var list []string
		ids := map[string]int64{}
		for _, a := range accts.MediaContainer.Account {
			if a.ID != 0 {
				list = append(list, a.Name)
				ids[strings.TrimSpace(a.Name)] = a.ID
			}
		}
		choices := namedChoices(list)
		if conf().SeerrURL == "" || conf().SeerrAPIKey == "" {
			return choices, nil
		}
		// without plex.tv the picker still works, by the plain names
		usernames, _, err := plexUserNames()
		if err != nil {
			logError("Settings: usernames of the Plex users — %v", err)
		}
		return withSeerrNames(choices, func(account string) string {
			if n := usernames[ids[account]]; n != "" {
				return n
			}
			return account
		}), nil
	},
	"indexers": func() ([]settingChoice, error) {
		if conf().ProwlarrURL == "" || conf().ProwlarrAPIKey == "" {
			return nil, errNotSetUp
		}
		indexers, err := getIndexers()
		if err != nil {
			return nil, err
		}
		var list []string
		for _, i := range indexers {
			list = append(list, i.Name)
		}
		return namedChoices(list), nil
	},
}

// namedChoices are plain names, sorted, each once.
func namedChoices(names []string) []settingChoice {
	out := []settingChoice{}
	seen := map[string]bool{}
	for _, n := range names {
		if n = strings.TrimSpace(n); n == "" || seen[strings.ToLower(n)] {
			continue
		}
		seen[strings.ToLower(n)] = true
		out = append(out, settingChoice{Value: n, Name: n})
	}
	sortChoices(out)
	return out
}

// withSeerrNames is seerrNamedChoices with Seerr's current users. Without Seerr
// the accounts keep their plain names.
func withSeerrNames(accounts []settingChoice, username func(string) string) []settingChoice {
	if conf().SeerrURL == "" || conf().SeerrAPIKey == "" {
		return accounts
	}
	users, err := seerrUsersByID()
	if err != nil {
		logError("Settings: Seerr's names for the Plex users — %v", err)
		return accounts
	}
	return seerrNamedChoices(accounts, username, users)
}

// seerrNamedChoices shows Plex accounts by the Seerr display name of the user
// with the same plex.tv username, that username below it. What the setting
// keeps stays the account's own name.
func seerrNamedChoices(accounts []settingChoice, username func(string) string, users map[int]seerrUser) []settingChoice {
	for i := range accounts {
		c := &accounts[i]
		n := username(c.Value)
		for _, u := range users {
			if u.PlexUsername == "" || !strings.EqualFold(u.PlexUsername, n) {
				continue
			}
			c.Name = u.name()
			if !strings.EqualFold(c.Name, n) {
				c.Sub = n
			}
			break
		}
	}
	sortChoices(accounts)
	return accounts
}

func sortChoices(cs []settingChoice) {
	sort.SliceStable(cs, func(i, j int) bool { return strings.ToLower(cs[i].Name) < strings.ToLower(cs[j].Name) })
}

// seerrUserChoices are Seerr's users, for the pickers on /settings.
func seerrUserChoices() ([]settingChoice, error) {
	var page struct {
		Results []seerrUser `json:"results"`
	}
	if err := seerrGet("/user?take=500&sort=displayname", &page); err != nil {
		return nil, err
	}
	agentOn := true
	var agent struct {
		Enabled bool `json:"enabled"`
	}
	if seerrGet("/settings/notifications/email", &agent) == nil {
		agentOn = agent.Enabled
	}
	out := []settingChoice{}
	for _, u := range page.Results {
		c := settingChoice{ID: u.ID, Name: u.name()}
		for _, n := range []string{u.PlexUsername, u.JellyfinUsername, u.Username, u.DisplayName} {
			if n != "" {
				c.Value = n
				break
			}
		}
		if c.Value == "" {
			continue
		}
		if !strings.EqualFold(c.Value, c.Name) {
			c.Sub = c.Value
		}
		switch {
		case !agentOn:
			c.Note = "Email is off in Seerr"
		case u.Email == "":
			c.Note = "No email address in Seerr"
		default:
			if ok, err := seerrWantsAvailableEmails(u.ID); err == nil && !ok {
				c.Note, c.ArrivalsOnly = "Request Available emails are off in their Seerr settings", true
			}
		}
		out = append(out, c)
	}
	sortChoices(out)
	return out, nil
}

// Each list is kept for a few minutes, or until settings are saved: asking
// Plex, plex.tv and Seerr on every visit takes up to a second. Errors aren't kept.
const choicesKept = 5 * time.Minute

type keptChoices struct {
	at    time.Time
	saved <-chan struct{} // settingsChanged at the time
	list  []settingChoice
}

var (
	choicesMu  sync.Mutex
	choicesGot = map[string]keptChoices{}
)

func choicesFor(name string, list func() ([]settingChoice, error)) ([]settingChoice, error) {
	now, saved := time.Now(), settingsChanged()
	choicesMu.Lock()
	k, ok := choicesGot[name]
	choicesMu.Unlock()
	if ok && k.saved == saved && now.Sub(k.at) < choicesKept {
		return k.list, nil
	}
	got, err := list()
	if err == nil {
		choicesMu.Lock()
		choicesGot[name] = keptChoices{now, saved, got}
		choicesMu.Unlock()
	}
	return got, err
}

func handleSettingsChoices(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/settings/choices/")
	list, ok := settingChoices[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	choices, err := choicesFor(name, list)
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, errNotSetUp) {
			code = http.StatusServiceUnavailable
		}
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(choices)
}
