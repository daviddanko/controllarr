package main

import (
	"fmt"
	"net/mail"
	"slices"
	"strconv"
)

// ── Transcode emails ──────────────────────────────────────────────────────────
//
// For the Seerr users in seerr.transcode_emails: an email when their own
// stream starts transcoding video, and one when it no longer does. The same
// moments as the ntfy messages (transcode.go), whether or not those are on.
//
// Sent as Seerr, like the other emails, whatever the user's Request Available
// setting there: being in seerr.transcode_emails is what asks for these. The
// cleanup's shared user is emailed about the shared account's streams.

func transcodeEmailsOn(c *Config) bool {
	return len(c.SeerrTranscodeEmails) > 0 && c.SeerrURL != "" && c.SeerrAPIKey != "" && c.PlexURL != "" && c.PlexToken != ""
}

type transcodeMail struct {
	session PlexSession
	on      bool
}

// transcodeMails are sent one by one, so "no longer transcoding" can't
// overtake the email before it, and the watcher doesn't wait for them.
var transcodeMails = make(chan transcodeMail, 32)

func queueTranscodeEmail(s PlexSession, on bool) {
	if !transcodeEmailsOn(conf()) {
		return
	}
	select {
	case transcodeMails <- transcodeMail{s, on}:
	default:
		logError("Seerr email: transcode email for %s dropped — too many are waiting", s.User.Title)
	}
}

func startTranscodeEmails() {
	if len(conf().SeerrTranscodeEmails) > 0 {
		if transcodeEmailsOn(conf()) {
			logSeerr("Seerr email: transcode emails on")
		} else {
			logError("Seerr email: not configured — seerr.transcode_emails needs seerr.url and plex.url (and SEERR_API_KEY and PLEX_TOKEN), no transcode emails")
		}
	}
	for m := range transcodeMails {
		if err := sendTranscodeEmails(m.session, m.on); err != nil {
			logError("Seerr email: ERROR sending the transcode email for %s — %v", m.session.User.Title, err)
		}
	}
}

// transcodeRecipients are the users in names who watch on the stream's Plex
// account. accounts is from plexUserNames.
func transcodeRecipients(s PlexSession, users map[int]seerrUser, names []string, rules cleanupRuleSettings, accounts map[int64]string) []seerrUser {
	var out []seerrUser
	for _, u := range users {
		if slices.ContainsFunc(names, u.is) && s.User.ID != "" && remindAccount(u, rules, accounts) == string(s.User.ID) {
			out = append(out, u)
		}
	}
	slices.SortFunc(out, func(a, b seerrUser) int { return a.ID - b.ID })
	return out
}

func sendTranscodeEmails(s PlexSession, on bool) error {
	c := conf()
	if !transcodeEmailsOn(c) {
		return nil // switched off since
	}
	users, err := seerrUsersByID()
	if err != nil {
		return err
	}
	accounts, _, err := plexUserNames()
	if err != nil {
		// plex.tv is down: the stream's own name for the account will do
		logSeerrDebug("Seerr email: couldn't read the Plex accounts — %v", err)
		accounts = map[int64]string{}
		if id, err := strconv.ParseInt(string(s.User.ID), 10, 64); err == nil {
			accounts[id] = s.User.Title
		}
	}
	recips := transcodeRecipients(s, users, c.SeerrTranscodeEmails, c.CleanupRules, accounts)
	if len(recips) == 0 {
		logSeerrDebug("Seerr email: no transcode email — %s isn't in seerr.transcode_emails", s.User.Title)
		return nil
	}
	mailer, err := seerrMailer()
	if err != nil {
		return err
	}
	if mailer == nil {
		logSeerr("Seerr email: transcode email not sent — the email agent is off in Seerr")
		return nil
	}
	show := transcodeShow(s)
	for _, u := range recips {
		if _, err := mail.ParseAddress(u.Email); err != nil {
			logError("Seerr email: no transcode email for %s — no valid email address in Seerr", u.name())
			continue
		}
		msg := buildTranscodeEmail(mailer, show, u, s, on)
		if err := epSendMail(mailer, u.Email, msg); err != nil {
			logError("Seerr email: ERROR sending to %s <%s> — %q: %v", u.name(), u.Email, msg.Subject, err)
			continue
		}
		logSeerr("Seerr email: sent to %s <%s> — %q", u.name(), u.Email, msg.Subject)
	}
	return nil
}

// transcodeShow is the movie or show being played with TMDB's poster (Plex's
// may have days left on it), or just its name if that can't be had.
func transcodeShow(s PlexSession) *seerrShow {
	plain := &seerrShow{Name: s.Title}
	key, tv := s.RatingKey, s.Type == "episode"
	if tv {
		plain.Name, key = s.GrandparentTitle, s.GrandparentKey
	} else if s.Year > 0 {
		plain.Year = strconv.Itoa(s.Year)
	}
	if plain.Name == "" {
		plain.Name = s.mediaLabel()
	}
	if key == "" || !tv && s.Type != "movie" {
		return plain
	}
	var page struct {
		MediaContainer struct {
			Metadata []plexLibItem `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	err := plexGetJSON("/library/metadata/"+key+"?includeGuids=1", &page)
	var show *seerrShow
	if err == nil {
		tmdb := 0
		if l := page.MediaContainer.Metadata; len(l) > 0 {
			tmdb = guidID(l[0].Guid, "tmdb")
		}
		switch {
		case tmdb == 0:
			err = fmt.Errorf("no TMDB id in Plex")
		case tv:
			show, err = seerrTVShow(tmdb, nil, 0)
		default:
			show, _, err = seerrMovie(tmdb)
		}
	}
	if err != nil {
		logSeerrDebug("Seerr email: %s — no TMDB details (%v), emailing without a poster", plain.Name, err)
		return plain
	}
	return show
}

// buildTranscodeEmail is in the new-episode email's style: the card has the
// episode and the player.
func buildTranscodeEmail(m *seerrMail, show *seerrShow, u seerrUser, s PlexSession, on bool) epEmail {
	v := epEmailView{Footer: "You get this because transcode emails are on for you."}
	what := show.Name
	if s.Type == "episode" {
		e := epImport{Season: s.ParentIndex, Episode: s.Index, Title: s.Title}
		what += " " + e.code()
		v.Episodes = append(v.Episodes, epEmailEpisode{e.code(), epTitle(e)})
	}
	v.Episodes = append(v.Episodes, epEmailEpisode{"On", s.playerLabel()})
	if on {
		v.Label = "Transcoding"
		v.Subject = what + " is transcoding"
		v.Intro = "Plex is converting the video of your stream, so you aren't getting the original quality. Setting the video quality to Original (or Maximum) in the Plex app usually fixes it."
	} else {
		v.Label = "No longer transcoding"
		v.Subject = what + " is no longer transcoding"
		v.Intro = "Your stream is no longer transcoding: the video is playing in its original quality."
	}
	return finishEmail(m, show, epRecipient{ID: u.ID, Name: u.name(), Email: u.Email}, v)
}
