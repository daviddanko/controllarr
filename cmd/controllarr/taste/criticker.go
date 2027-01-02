package taste

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Criticker allowed this for one person's own predictions. Keep it gentle:
// one page per title, and a title without a prediction is retried weekly.
// Criticker is fine with this for a few people's own predictions. Keep it gentle:
// one page per title, and a title without a prediction is retried weekly.
const critHome = "https://www.criticker.com/"

var (
	psiRe    = regexp.MustCompile(`class='psipsi[^>]*>\s*(\d{1,3}|\?)\s*<`)
	pctileRe = regexp.MustCompile(`class='psicard_percentile[^>]*>\s*(\d{1,3})(?:st|nd|rd|th)\b`)
)

type Criticker struct{ *session }

func newCriticker(file string, log logFunc) *Criticker {
	return &Criticker{newSession("Criticker", "www.criticker.com", file, log)}
}

// sendLink makes Criticker email you a one-time sign-in link.
func (c *Criticker) sendLink(user string) error {
	if c.SignedIn() { // a form sent twice must not end a working session
		return nil
	}
	if user == "" {
		return errors.New("fill in your Criticker name")
	}
	c.forget()
	r, _ := http.NewRequest("GET", critHome+"ajax/loginlink.php?"+url.Values{"type": {"signin"}, "id": {user}}.Encode(), nil)
	body, err := c.do(r)
	if err != nil {
		return err
	}
	var a struct{ Status, Errmsg string }
	if json.Unmarshal([]byte(body), &a) != nil {
		return errors.New("Criticker gave an unexpected answer")
	}
	if a.Status == "err" {
		return errors.New("Criticker: " + a.Errmsg)
	}
	return nil
}

// useLink signs in with the emailed link.
func (c *Criticker) useLink(link string) error {
	if c.SignedIn() { // a form sent twice must not end a working session
		return nil
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || !strings.Contains(u.Host, ".") {
		return errors.New("paste the whole link from Criticker's email")
	}
	r, _ := http.NewRequest("GET", link, nil)
	if _, err := c.do(r); err != nil {
		return err
	}
	return c.confirm("that link did not sign in; it works only once, so ask for a new one and copy it without opening it")
}

// signIn uses the Criticker name (not the email address) and password.
func (c *Criticker) signIn(user, pass string) error {
	if c.SignedIn() { // a form sent twice must not end a working session
		return nil
	}
	if user == "" || pass == "" {
		return errors.New("fill in the Criticker name and password")
	}
	c.forget()
	r, _ := http.NewRequest("POST", critHome+"ajax/signin.php", strings.NewReader(url.Values{"username": {user}, "password": {pass}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, err := c.do(r)
	if err != nil {
		return err
	}
	var a struct{ Status, Errmsg string }
	if json.Unmarshal([]byte(body), &a) != nil || a.Status != "ok" {
		if a.Errmsg != "" {
			return errors.New("Criticker: " + a.Errmsg)
		}
		return errors.New("Criticker did not accept the sign-in")
	}
	return c.confirm("Criticker accepted the password but did not sign in")
}

// confirm checks that the session is really signed in, then saves it.
func (c *Criticker) confirm(failed string) error {
	r, _ := http.NewRequest("GET", critHome, nil)
	body, err := c.do(r)
	if err != nil {
		return err
	}
	if strings.Contains(body, "class='crheader_signin'") || !strings.Contains(body, "crheader_profile") {
		return errors.New(failed)
	}
	return c.saved()
}

// lookup gets your predicted score for an IMDb id.
func (c *Criticker) lookup(id string) (score, pctile *int, err error) {
	if !c.SignedIn() {
		return nil, nil, errSignedOut
	}
	r, _ := http.NewRequest("GET", critHome+"?type=all&search="+url.QueryEscape(id), nil)
	body, err := c.do(r)
	if err != nil {
		return nil, nil, err
	}
	if score, pctile, err = parsePSI(body, id); err == errSignedOut {
		c.log("Criticker ended the session, sign in again")
		c.forget()
	} else {
		c.keep() // the session may have been renewed
	}
	return score, pctile, err
}

func parsePSI(body, id string) (score, pctile *int, err error) {
	// Signed out, the page shows a score that is not personal: never use it.
	if strings.Contains(body, "class='crheader_signin'") {
		return nil, nil, errSignedOut
	}
	if !strings.Contains(body, "imdb.com/title/"+id+"/") {
		return nil, nil, errNoData
	}
	_, card, ok := strings.Cut(body, "class='psicard_contents'")
	if !ok {
		return nil, nil, errors.New("no predicted score on Criticker's page")
	}
	card = card[:min(len(card), 3000)]
	if strings.Contains(card, "Not yet personalized") {
		return nil, nil, errNoData
	}
	m := psiRe.FindStringSubmatch(card)
	if m == nil || !strings.Contains(card, "Your probable score") {
		return nil, nil, errors.New("could not read Criticker's page")
	}
	if m[1] == "?" {
		return nil, nil, errNoData
	}
	n, _ := strconv.Atoi(m[1])
	if n > 100 {
		return nil, nil, errors.New("could not read Criticker's page")
	}
	if p := pctileRe.FindStringSubmatch(card); p != nil {
		if k, _ := strconv.Atoi(p[1]); k <= 100 {
			pctile = &k
		}
	}
	return &n, pctile, nil
}
