package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ── Weekly reminders ──────────────────────────────────────────────────────────
//
// For the Seerr users in seerr.reminder_emails: an email about what they
// requested and haven't started a week after it was downloaded, and every week
// after that until they do; for a movie only in weeks 1, 2 and 4. It goes out
// at the first midday once the week is up (a lot is downloaded at night), and
// what is due the same day is one email.
//
// What Cleanup is going to delete gets a last one reminderLastDays before,
// saying until when it's there. What is kept in Cleanup gets none.
//
// Whatever they did start is in their Continue Watching, so it's left out. For
// a show that goes by episode: those that arrived after they last watched it
// count, so someone who was up to date is told about the new ones.
//
// Titles they're ticked for as "Also interested" (see interested.go) count like
// requests, but only what arrived since they were ticked.
//
// Plex's watch history only has what was watched to the end, so "started" is
// read as the user themselves (their own token): Plex then says how far they
// got in each movie and episode. The cleanup's shared user has no Plex account
// of their own and is looked up on the shared account.
//
// Sent as Seerr, like the new-episode emails, but whatever the user's Request
// Available setting there: that one is about arrivals, which some get from Plex
// instead, and being in seerr.reminder_emails is what asks for these.

const (
	reminderHour     = 12
	reminderMaxShown = 10
	reminderLastDays = 3 // the last one is this long before the title is deleted
	reminderLastGap  = 4 // and replaces any other in the days before it
)

// reminderMovieWeeks are the weeks after the download a movie has one in.
var reminderMovieWeeks = []int{1, 2, 4}

func remindersOn(c *Config) bool {
	return len(c.SeerrReminderEmails) > 0 && c.SeerrURL != "" && c.SeerrAPIKey != "" && c.PlexURL != "" && c.PlexToken != ""
}

// reminderSlot is the latest midday at or before t.
func reminderSlot(t time.Time) time.Time {
	y, m, d := t.Date()
	slot := time.Date(y, m, d, reminderHour, 0, 0, 0, t.Location())
	if slot.After(t) {
		slot = slot.AddDate(0, 0, -1)
	}
	return slot
}

// reminderNext is the first reminder after from for something added then: at
// the first midday once it's a week old, and every 7 days from there. Zero if
// it's a movie that has had them all.
func reminderNext(added, from time.Time, movie bool) time.Time {
	week := added.AddDate(0, 0, 7)
	slot := reminderSlot(week)
	if slot.Before(week) {
		slot = slot.AddDate(0, 0, 1)
	}
	n := 1
	for !slot.After(from) || movie && !slices.Contains(reminderMovieWeeks, n) {
		if movie && n >= slices.Max(reminderMovieWeeks) {
			return time.Time{}
		}
		slot, n = slot.AddDate(0, 0, 7), n+1
	}
	return slot
}

// remindFate is what Cleanup has in store for a movie or season.
type remindFate struct {
	Kept   bool
	Leaves time.Time // the run that deletes it; zero: it isn't going
	Last   time.Time // its last reminder; zero: no time for one
}

// lastReminder is the midday reminderLastDays before leaves, or the first one
// after it was queued if that's later.
func lastReminder(queued, leaves time.Time) time.Time {
	slot := reminderSlot(leaves).AddDate(0, 0, -reminderLastDays)
	for slot.Before(queued) {
		slot = slot.AddDate(0, 0, 1)
	}
	if !slot.Before(leaves) {
		return time.Time{}
	}
	return slot
}

// covers: a reminder at that time is left to the last one, or comes after it.
func (f remindFate) covers(at time.Time) bool {
	return !f.Last.IsZero() && at.After(f.Last.AddDate(0, 0, -reminderLastGap))
}

// remindFates are Cleanup's plans by Plex rating key.
func remindFates() map[string]remindFate {
	out := map[string]remindFate{}
	if !cleanupOn {
		return out
	}
	cleanupMu.Lock()
	defer cleanupMu.Unlock()
	if conf().CleanupDelete {
		for _, col := range cleanupCols {
			for key, e := range cleanupState.Collections[col.ID] {
				// from when it was queued, not now: overdue, it would move every day
				leaves := cleanupRunFor(dueAt(e, col), e.Added).Local()
				out[key] = remindFate{Leaves: leaves, Last: lastReminder(e.Added, leaves)}
			}
		}
	}
	for key := range cleanupState.Excluded {
		out[key] = remindFate{Kept: true}
	}
	return out
}

// fateOf is that of a title with these keys (more than one if it's in several
// libraries): it's only gone once the last copy is.
func fateOf(fates map[string]remindFate, keys []string) remindFate {
	var out remindFate
	going := len(keys) > 0
	for _, k := range keys {
		f := fates[k]
		if f.Kept {
			return f
		}
		going = going && !f.Leaves.IsZero()
		if f.Leaves.After(out.Leaves) {
			out = f
		}
	}
	if !going {
		return remindFate{}
	}
	return out
}

// reminderState is up to when each user (by name, lower case) was dealt with.
type reminderState map[string]time.Time

// due brings the state in line with the setting and returns who to look at
// now: those not dealt with since the last midday. Someone just added starts
// from now.
func (st reminderState) due(names []string, now time.Time) []string {
	listed := map[string]bool{}
	var out []string
	for _, n := range names {
		k := strings.ToLower(n)
		if listed[k] {
			continue
		}
		listed[k] = true
		if last, known := st[k]; !known {
			st[k] = now
		} else if last.Before(reminderSlot(now)) {
			out = append(out, n)
		}
	}
	for k := range st {
		if !listed[k] {
			delete(st, k)
		}
	}
	return out
}

func startReminders() {
	path := filepath.Join("config", "reminder-emails.json")
	if logFilePath != "" {
		path = filepath.Join(filepath.Dir(logFilePath), "reminder-emails.json")
	}
	st := reminderState{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &st); err != nil || st == nil {
			logError("Seerr email: ERROR reading %s — %v (starting it afresh)", path, err)
			st = reminderState{}
		}
	}
	var saved []byte
	save := func() {
		raw, _ := json.MarshalIndent(st, "", "  ")
		if bytes.Equal(raw, saved) || len(st) == 0 && saved == nil {
			return
		}
		tmp := path + ".tmp"
		err := os.WriteFile(tmp, raw, 0644)
		if err == nil {
			err = os.Rename(tmp, path)
		}
		if err != nil {
			logError("Seerr email: ERROR writing %s — %v", path, err)
			return
		}
		saved = raw
	}
	for {
		changed := settingsChanged()
		wait := time.Until(reminderSlot(time.Now()).AddDate(0, 0, 1))
		if remindersOn(conf()) {
			now := time.Now()
			due := st.due(conf().SeerrReminderEmails, now)
			save()
			if len(due) > 0 {
				err := sendReminders(due, st, now, func(name string) {
					st[strings.ToLower(name)] = now
					save() // at once: a restart halfway doesn't email anyone twice
				})
				if err != nil {
					wait = epEmailRetry
					logError("Seerr email: ERROR sending the weekly reminders — %v (trying again in %s)", err, formatDuration(epEmailRetry))
				}
			}
		} else {
			clear(st) // switched on again later, they start from then
			save()
		}
		select {
		case <-time.After(wait):
		case <-changed:
		}
	}
}

// ── What they haven't started ─────────────────────────────────────────────────

// remindItem is a movie or an episode in Plex, as one user sees it.
type remindItem struct {
	Title        string `json:"title"`
	Year         int    `json:"year"`
	Show         string `json:"grandparentTitle"`
	Season       int    `json:"parentIndex"`
	Key          string `json:"ratingKey"`
	SeasonKey    string `json:"parentRatingKey"`
	Episode      int    `json:"index"`
	AddedAt      int64  `json:"addedAt"`
	ViewCount    int    `json:"viewCount"`
	ViewOffset   int64  `json:"viewOffset"` // how far they got, ms
	LastViewedAt int64  `json:"lastViewedAt"`
}

func (i remindItem) started() bool { return i.ViewCount > 0 || i.ViewOffset > 0 }

type remindTitle struct {
	Name  string // as Plex has it
	TV    bool
	Tmdb  int
	Key   string // Plex's rating key, and a movie's year: for its poster
	Year  int
	What  string // "Movie", "Season 2" or "S03E05–E06"
	Added time.Time
	// ticked as "Also interested", not requested
	Interested bool
	At         time.Time // when the reminder goes out
	Leaves     time.Time // it's the last one: when Cleanup deletes the title
}

// until is the last day it's there: deleted in the morning, that's the day before.
func (t remindTitle) until() string {
	return t.Leaves.Add(-12 * time.Hour).Format("Monday 2 January")
}

// waitingSeason is what of a season someone hasn't started.
type waitingSeason struct {
	What  string // "Season 2" or "S03E05–E06"
	Added time.Time
	Keys  []string // the season's in Plex
}

// waitingEpisodes are the episodes of the requested seasons, and those added
// from since on if they're ticked for the show (zero: they aren't), they haven't
// started and that arrived after they last watched the show; what was there
// before that is in their Continue Watching. Added is the first one's, so the
// ones after it don't each bring an email of their own.
func waitingEpisodes(eps []remindItem, requested map[int]bool, since time.Time) []waitingSeason {
	var lastView int64
	inPlex := map[int]int{}
	keys := map[int][]string{}
	for _, e := range eps {
		lastView = max(lastView, e.LastViewedAt)
		inPlex[e.Season]++
		if e.SeasonKey != "" && !slices.Contains(keys[e.Season], e.SeasonKey) {
			keys[e.Season] = append(keys[e.Season], e.SeasonKey)
		}
	}
	waiting := map[int][]epImport{}
	added := map[int]time.Time{}
	for _, e := range eps {
		wanted := requested[e.Season] || !since.IsZero() && e.AddedAt >= since.Unix()
		if !wanted || e.started() || e.AddedAt <= lastView {
			continue
		}
		waiting[e.Season] = append(waiting[e.Season], epImport{Season: e.Season, Episode: e.Episode})
		if at := time.Unix(e.AddedAt, 0); added[e.Season].IsZero() || at.Before(added[e.Season]) {
			added[e.Season] = at
		}
	}
	var out []waitingSeason
	for _, n := range slices.Sorted(maps.Keys(waiting)) {
		w := waitingSeason{Added: added[n], Keys: keys[n]}
		switch {
		case len(waiting[n]) < inPlex[n]:
			slices.SortFunc(waiting[n], func(a, b epImport) int { return a.Episode - b.Episode })
			w.What = epCodes(waiting[n])
		case n == 0:
			w.What = "Specials"
		default:
			w.What = fmt.Sprintf("Season %d", n)
		}
		out = append(out, w)
	}
	return out
}

// seasonReminders are the show's reminders after from: the weekly one, about
// every season that isn't near its last, and the last ones. Seasons that go
// together share theirs.
func seasonReminders(show remindTitle, seasons []waitingSeason, fates map[string]remindFate, from time.Time) []remindTitle {
	join := func(list []waitingSeason) remindTitle {
		t := show
		var parts []string
		for _, w := range list {
			parts = append(parts, w.What)
			if t.Added.IsZero() || w.Added.Before(t.Added) {
				t.Added = w.Added
			}
		}
		t.What = strings.Join(parts, ", ")
		return t
	}
	var weekly []waitingSeason
	last := map[time.Time][]waitingSeason{} // by when they're deleted
	lastAt := map[time.Time]time.Time{}
	for _, w := range seasons {
		f := fateOf(fates, w.Keys)
		if f.Kept {
			continue
		}
		weekly = append(weekly, w)
		if f.Last.After(from) {
			last[f.Leaves] = append(last[f.Leaves], w)
			lastAt[f.Leaves] = f.Last
		}
	}
	var out []remindTitle
	for len(weekly) > 0 {
		t := join(weekly)
		t.At = reminderNext(t.Added, from, false)
		left := slices.DeleteFunc(slices.Clone(weekly), func(w waitingSeason) bool { return fateOf(fates, w.Keys).covers(t.At) })
		if len(left) == len(weekly) {
			out = append(out, t)
			break
		}
		weekly = left // the others may go by a later download
	}
	for leaves, list := range last {
		t := join(list)
		t.At, t.Leaves = lastAt[leaves], leaves
		out = append(out, t)
	}
	return out
}

// remindLibrary is where each title is in Plex: "movie:<tmdb>", "tv:<tmdb>"
// or "tvdb:<tvdb>" → rating keys (more than one if it's in several libraries).
type remindLibrary map[string][]string

func readRemindLibrary() (remindLibrary, error) {
	sections, err := plexSections()
	if err != nil {
		return nil, err
	}
	lib := remindLibrary{}
	for _, sec := range sections {
		typ, kind := "", ""
		switch sec.Type {
		case "movie":
			typ, kind = "1", "movie:"
		case "show":
			typ, kind = "2", "tv:"
		default:
			continue
		}
		items, err := plexPaged[plexLibItem]("/library/sections/" + sec.Key + "/all?includeGuids=1&type=" + typ)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if id := guidID(it.Guid, "tmdb"); id != 0 {
				lib[kind+fmt.Sprint(id)] = append(lib[kind+fmt.Sprint(id)], it.RatingKey)
			}
			if id := guidID(it.Guid, "tvdb"); id != 0 && kind == "tv:" {
				lib["tvdb:"+fmt.Sprint(id)] = append(lib["tvdb:"+fmt.Sprint(id)], it.RatingKey)
			}
		}
	}
	return lib, nil
}

// showTmdb is the TMDB id of a show in Plex, 0 if it isn't known.
func (lib remindLibrary) showTmdb(tvdb int, requests []seerrTVReq) int {
	for _, k := range lib[fmt.Sprintf("tvdb:%d", tvdb)] {
		for key, keys := range lib {
			if id, ok := strings.CutPrefix(key, "tv:"); ok && slices.Contains(keys, k) {
				n, _ := strconv.Atoi(id)
				return n
			}
		}
	}
	for _, r := range requests {
		if r.Type == "tv" && r.Media.TvdbID == tvdb {
			return r.Media.TmdbID
		}
	}
	return 0
}

// waitingTitles are what the user requested or is ticked for (ticked: since
// when, by interestShow / interestMovie), hasn't started and has a reminder
// for in (from, to]: the last ones first, then the newest.
// get reads a Plex list as that user.
func waitingTitles(requests []seerrTVReq, user int, ticked map[string]time.Time, fates map[string]remindFate, lib remindLibrary, get func(path string) ([]remindItem, error), from, to time.Time) ([]remindTitle, error) {
	type want struct {
		title   remindTitle
		keys    []string
		seasons map[int]bool
		since   time.Time // ticked; zero: not
	}
	wants := map[string]*want{}
	var order []string
	for _, r := range requests {
		if r.RequestedBy.ID != user || r.Is4k || r.Status == 1 || r.Status == 3 || r.Media.TmdbID == 0 { // pending, declined
			continue
		}
		key := fmt.Sprintf("%s:%d", r.Type, r.Media.TmdbID)
		w := wants[key]
		if w == nil {
			keys := lib[key]
			if len(keys) == 0 && r.Type == "tv" && r.Media.TvdbID != 0 {
				keys = lib[fmt.Sprintf("tvdb:%d", r.Media.TvdbID)]
			}
			w = &want{title: remindTitle{TV: r.Type == "tv", Tmdb: r.Media.TmdbID}, keys: keys, seasons: map[int]bool{}}
			wants[key] = w
			order = append(order, key)
		}
		for _, s := range r.Seasons {
			w.seasons[s.SeasonNumber] = true
		}
	}
	for _, k := range slices.Sorted(maps.Keys(ticked)) {
		kind, num, _ := strings.Cut(k, ":")
		id, _ := strconv.Atoi(num)
		tmdb := id
		if kind == "tv" { // ticked by TVDB id
			tmdb = lib.showTmdb(id, requests)
		}
		if tmdb == 0 {
			continue
		}
		key := fmt.Sprintf("%s:%d", kind, tmdb)
		w := wants[key]
		if w == nil {
			keys := lib[key]
			if len(keys) == 0 && kind == "tv" {
				keys = lib[fmt.Sprintf("tvdb:%d", id)]
			}
			w = &want{title: remindTitle{TV: kind == "tv", Tmdb: tmdb, Interested: true}, keys: keys}
			wants[key] = w
			order = append(order, key)
		}
		w.since = ticked[k]
	}

	var out []remindTitle
	for _, key := range order {
		w := wants[key]
		var items []remindItem
		for _, k := range w.keys {
			path := "/library/metadata/" + k
			if w.title.TV {
				path += "/allLeaves"
			}
			got, err := get(path)
			if gone(err) {
				continue // a library that isn't shared with them
			}
			if err != nil {
				return nil, err
			}
			if w.title.Key == "" && len(got) > 0 {
				w.title.Key = k
			}
			items = append(items, got...)
		}
		if len(items) == 0 {
			continue // not in Plex (yet, or any more)
		}
		w.title.Name = items[0].Title
		var found []remindTitle
		if w.title.TV {
			w.title.Name = items[0].Show
			found = seasonReminders(w.title, waitingEpisodes(items, w.seasons, w.since), fates, from)
		} else {
			if slices.ContainsFunc(items, remindItem.started) {
				continue
			}
			first := slices.MinFunc(items, func(a, b remindItem) int { return int(a.AddedAt - b.AddedAt) })
			w.title.Year = items[0].Year
			if w.title.Interested && first.AddedAt < w.since.Unix() {
				continue // there already when they were ticked
			}
			var keys []string
			for _, i := range items {
				keys = append(keys, i.Key)
			}
			f := fateOf(fates, keys)
			if f.Kept {
				continue
			}
			t := w.title
			t.What, t.Added = "Movie", time.Unix(first.AddedAt, 0)
			if t.At = reminderNext(t.Added, from, true); !t.At.IsZero() && !f.covers(t.At) {
				found = append(found, t)
			}
			if f.Last.After(from) {
				t.At, t.Leaves = f.Last, f.Leaves
				found = append(found, t)
			}
		}
		for _, t := range found {
			if !t.At.After(to) {
				out = append(out, t)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b remindTitle) int {
		if a.Leaves.IsZero() != b.Leaves.IsZero() {
			if b.Leaves.IsZero() {
				return -1
			}
			return 1
		}
		if c := a.Leaves.Compare(b.Leaves); c != 0 {
			return c
		}
		return b.Added.Compare(a.Added)
	})
	return out, nil
}

// remindAccount is the id of the Plex account the user watches on; "" if
// they have none here. names is from plexUserNames.
func remindAccount(u seerrUser, rules cleanupRuleSettings, names map[int64]string) string {
	watches := u.PlexUsername
	if rules.SharedUser != "" && rules.Owner != "" && u.is(rules.SharedUser) {
		watches = rules.Owner
	}
	for id, n := range names {
		if watches != "" && strings.EqualFold(n, watches) {
			return fmt.Sprint(id)
		}
	}
	return ""
}

// ── Sending ───────────────────────────────────────────────────────────────────

// sendReminders emails each of names, and calls done for each one that is
// finished with: emailed, or with nothing to email. since is up to when each
// was dealt with before.
func sendReminders(names []string, since reminderState, now time.Time, done func(name string)) error {
	mailer, err := seerrMailer()
	if err != nil {
		return err
	}
	if mailer == nil {
		logSeerr("Seerr email: weekly reminders not sent — the email agent is off in Seerr")
		for _, n := range names {
			done(n)
		}
		return nil
	}
	requests, err := seerrFullRequests("")
	if err != nil {
		return err
	}
	accounts, _, err := plexUserNames()
	if err != nil {
		return err
	}
	lib, err := readRemindLibrary()
	if err != nil {
		return err
	}
	plex := &trackKeeper{plexTV: "https://plex.tv"} // for reading as each user
	var failed []error
	for _, n := range names {
		if err := sendReminder(mailer, n, requests, accounts, lib, plex, since[strings.ToLower(n)], now); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", n, err))
			continue
		}
		done(n)
	}
	return errors.Join(failed...)
}

// userReminders are the titles name has a reminder for in (from, to]. With
// none because they can't get any, why says so.
func userReminders(name string, requests []seerrTVReq, accounts map[int64]string, lib remindLibrary, plex *trackKeeper, from, to time.Time) (u seerrUser, titles []remindTitle, why string, err error) {
	i := slices.IndexFunc(requests, func(r seerrTVReq) bool { return r.RequestedBy.is(name) })
	if i >= 0 {
		u = requests[i].RequestedBy
	} else { // no requests, but they may be ticked for something
		users, err := seerrUsersByID()
		if err != nil {
			return seerrUser{DisplayName: name}, nil, "", err
		}
		for _, x := range users {
			if x.is(name) {
				u = x
			}
		}
		if u.ID == 0 {
			return seerrUser{DisplayName: name}, nil, "they aren't a user in Seerr", nil
		}
	}
	account := remindAccount(u, conf().CleanupRules, accounts)
	if account == "" {
		return u, nil, "they have no Plex account here, so what they started isn't known", nil
	}
	titles, err = waitingTitles(requests, u.ID, interestsOf(u.ID), remindFates(), lib, func(path string) ([]remindItem, error) {
		var page struct {
			MediaContainer struct {
				Metadata []remindItem `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		err := plex.request("GET", account, path, &page)
		return page.MediaContainer.Metadata, err
	}, from, to)
	if err != nil {
		return u, nil, "", fmt.Errorf("reading Plex as them — %w", err)
	}
	return u, titles, "", nil
}

func sendReminder(mailer *seerrMail, name string, requests []seerrTVReq, accounts map[int64]string, lib remindLibrary, plex *trackKeeper, from, now time.Time) error {
	u, titles, why, err := userReminders(name, requests, accounts, lib, plex, from, now)
	if err != nil {
		return err
	}
	if why != "" {
		logSeerrDebug("Seerr email: no reminder for %s — %s", u.name(), why)
		return nil
	}
	if len(titles) == 0 {
		logSeerrDebug("Seerr email: no reminder for %s — nothing they requested or are interested in is due one", u.name())
		return nil
	}
	if _, err := mail.ParseAddress(u.Email); err != nil {
		logError("Seerr email: no reminder for %s — no valid email address in Seerr", u.name())
		return nil
	}
	var shows []*seerrShow
	for _, t := range titles[:min(len(titles), reminderMaxShown)] {
		var s *seerrShow
		if t.TV {
			s, err = seerrTVShow(t.Tmdb, nil, 0)
		} else {
			s, _, err = seerrMovie(t.Tmdb)
		}
		if err != nil {
			return err
		}
		shows = append(shows, s)
	}
	msg := buildReminderEmail(mailer, u, titles, shows)
	if err := epSendMail(mailer, u.Email, msg); err != nil {
		return err
	}
	keepSentReminder(u.name(), titles, now)
	var list []string
	for i, s := range shows {
		if titles[i].TV {
			list = append(list, s.Name+" ("+titles[i].What+")")
		} else {
			list = append(list, s.Name)
		}
	}
	if more := len(titles) - len(shows); more > 0 {
		list = append(list, fmt.Sprintf("and %d more", more))
	}
	logSeerr("Seerr email: reminder sent to %s <%s> — %s: %s", u.name(), u.Email, plural(len(titles), "title"), strings.Join(list, ", "))
	return nil
}

// In the new-episode email's style, a card per title.
var reminderEmailTmpl = template.Must(template.New("reminder").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="x-apple-disable-message-reformatting"><meta name="format-detection" content="telephone=no, date=no, address=no, email=no"><meta name="color-scheme" content="dark"><meta name="supported-color-schemes" content="dark"><title>{{.Subject}}</title></head>
<body style="margin: 0; padding: 0; background-color: #14161c;">
<div style="display: none; max-height: 0; overflow: hidden; opacity: 0;">{{.Preheader}}</div>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" bgcolor="#14161c" style="background-color: #14161c;"><tr><td align="center" style="padding: 32px 16px;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width: 460px; font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Inter, Roboto, Helvetica, Arial, sans-serif; color: #e8eaef;">
<tr><td style="padding: 0 4px 18px; font-size: 16px; line-height: 1.5; color: #e8eaef;">{{if .Greeting}}Hi {{.Greeting}},<br>{{end}}{{.Intro}}</td></tr>
{{range .Titles}}<tr><td bgcolor="#1c1f27" style="background-color: #1c1f27; border-radius: 16px; padding: 14px;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tr>
{{if .ImageURL}}<td width="64" valign="middle" style="width: 64px; padding-right: 16px;"><img src="{{.ImageURL}}" width="64" alt="" style="display: block; width: 64px; height: auto; border: 0; border-radius: 8px;"></td>{{end}}
<td valign="middle">
<div style="font-size: 11px; font-weight: 700; letter-spacing: .09em; text-transform: uppercase; color: #c395fc;">{{.What}}</div>
<div style="margin-top: 4px; font-size: 18px; font-weight: 700; line-height: 1.25; color: #ffffff;">{{.Name}}</div>
{{if .Year}}<div style="margin-top: 2px; font-size: 13px; color: #6b7280;">{{.Year}}</div>{{end}}
{{if .Until}}<div style="margin-top: 6px; font-size: 13px; font-weight: 600; color: #ff8a5b;">Available until {{.Until}}</div>{{end}}
</td></tr></table>
</td></tr>
<tr><td height="10" style="height: 10px; font-size: 0; line-height: 0;">&nbsp;</td></tr>
{{end}}{{if .More}}<tr><td align="center" style="padding: 4px 8px 0; font-size: 14px; color: #e8eaef;">and {{.More}} more</td></tr>
{{end}}<tr><td align="center" style="padding: 12px 8px 0; font-size: 12px; line-height: 1.5; color: #6b7280;">{{.Footer}}</td></tr>
</table>
</td></tr></table>
</body></html>`))

// buildReminderEmail: shows are the details of the first titles; the rest are
// only counted.
func buildReminderEmail(m *seerrMail, u seerrUser, titles []remindTitle, shows []*seerrShow) epEmail {
	type card struct {
		What, Name, Year, Until string
		ImageURL                template.URL
	}
	var v struct {
		Subject, Preheader, Greeting, Intro, Footer string
		Titles                                      []card
		More                                        int
	}
	interested := slices.ContainsFunc(titles, func(t remindTitle) bool { return t.Interested })
	last := 0
	for _, t := range titles {
		if !t.Leaves.IsZero() {
			last++
		}
	}
	if len(titles) == 1 {
		name := shows[0].Name
		if titles[0].TV {
			name += " (" + titles[0].What + ")"
		}
		v.Subject = fmt.Sprintf("Reminder: %s is ready to watch", name)
		v.Intro = "You haven't started watching this yet:"
		if last > 0 {
			v.Subject = "Last chance to watch " + name
			v.Intro = fmt.Sprintf("Last chance to watch this, it's there until %s:", titles[0].until())
		}
	} else {
		yours := " you requested"
		if interested {
			yours = ""
		}
		v.Subject = fmt.Sprintf("Reminder: %d titles%s are ready to watch", len(titles), yours)
		v.Intro = "You haven't started watching these yet:"
		switch {
		case last == len(titles):
			v.Subject = fmt.Sprintf("Last chance to watch %d titles%s", last, yours)
			v.Intro = "Last chance to watch these:"
		case last > 0:
			v.Subject += fmt.Sprintf(", %d leaving soon", last)
		}
	}
	if n := u.name(); n != u.Email {
		v.Greeting = n
	}
	v.Preheader = v.Intro
	v.Footer = fmt.Sprintf("You get this because something you requested on %s isn't started.", m.appTitle)
	if interested {
		v.Footer = fmt.Sprintf("You get this because something you requested or are marked as interested in on %s isn't started.", m.appTitle)
	}
	v.More = len(titles) - len(shows)

	var images []emailImage
	var text strings.Builder
	if v.Greeting != "" {
		fmt.Fprintf(&text, "Hi %s,\n", v.Greeting)
	}
	fmt.Fprintf(&text, "%s\n\n", v.Intro)
	for i, s := range shows {
		c := card{What: titles[i].What, Name: s.Name, Year: s.Year}
		until := ""
		if len(titles) > 1 && !titles[i].Leaves.IsZero() { // or it's at the top
			c.Until = titles[i].until()
			until = ", available until " + c.Until
		}
		switch {
		case !m.embedPoster:
		case len(s.PosterJPEG) > 0:
			img := emailImage{CID: fmt.Sprintf("poster%d@controllarr", i+1), JPEG: s.PosterJPEG}
			images = append(images, img)
			c.ImageURL = template.URL("cid:" + img.CID)
		default:
			c.ImageURL = template.URL(s.Poster)
		}
		v.Titles = append(v.Titles, c)
		fmt.Fprintf(&text, "%s (%s)%s\n", c.Name, c.What, until)
	}
	if v.More > 0 {
		fmt.Fprintf(&text, "and %d more\n", v.More)
	}
	fmt.Fprintf(&text, "\n%s\n", v.Footer)
	var html bytes.Buffer
	reminderEmailTmpl.Execute(&html, v)
	return epEmail{Subject: v.Subject, HTML: html.String(), Text: text.String(), Images: images}
}
