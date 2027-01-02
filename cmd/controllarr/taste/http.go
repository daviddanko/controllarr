package taste

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Path is where the page lives.
const Path = "/taste"

// Handler answers the page and its delete buttons; render writes the page.
func (a *App) Handler(render func(http.ResponseWriter, View)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v := View{Q: strings.TrimSpace(r.URL.Query().Get("q"))}
		switch {
		case r.Method == http.MethodPost:
			if !samePage(r) {
				http.Error(w, "not from this page", http.StatusForbidden)
				return
			}
			a.remove(r.PostFormValue("id"))
			http.Redirect(w, r, Path, http.StatusSeeOther)
			return
		case v.Q != "":
			if err := a.look(&v); err != nil {
				v.Error = err.Error()
			}
		}
		a.results(&v)
		render(w, v)
	}
}

// Accounts is where it all comes from, as Settings shows it.
type Accounts struct {
	Rated                int    // ratings learned from
	MovieLens, Criticker bool   // signed in
	Err                  string // what went wrong, at Site
	Site                 string
	LinkSent             bool // Criticker is emailing a sign-in link
}

func (a *App) Accounts() Accounts {
	return Accounts{Rated: a.Rated(), MovieLens: a.ml.SignedIn(), Criticker: a.crit.SignedIn()}
}

// AccountsHandler takes the IMDb export, and signs in and out. It goes back to the address back, or has
// show write the page with what went wrong.
func (a *App) AccountsHandler(back string, show func(http.ResponseWriter, *http.Request, Accounts)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		if !samePage(r) {
			http.Error(w, "not from this page", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 21<<20)
		do := r.PostFormValue("do")
		var err error
		if do == "upload" {
			err = errNoFile
			if f, _, e := r.FormFile("file"); e == nil {
				err = a.upload(f)
				f.Close()
			}
		} else {
			err = a.account(do, strings.TrimSpace(r.PostFormValue("user")), r.PostFormValue("pass"), strings.TrimSpace(r.PostFormValue("link")))
		}
		if err == nil && do != "sendlink" {
			http.Redirect(w, r, back, http.StatusSeeOther)
			return
		}
		acc := a.Accounts()
		if acc.Site = "Criticker"; strings.HasPrefix(do, "movielens") {
			acc.Site = "MovieLens"
		} else if do == "upload" {
			acc.Site = "IMDb"
		}
		if acc.LinkSent = do == "sendlink" || do == "uselink"; err != nil {
			acc.Err = err.Error()
		}
		show(w, r, acc)
	}
}

func (a *App) account(do, user, pass, link string) error {
	switch do {
	case "movielens":
		if err := a.ml.signIn(user, pass); err != nil {
			return err
		}
		go a.fillMovieLens()
	case "criticker":
		if err := a.crit.signIn(user, pass); err != nil {
			return err
		}
		go a.fillCriticker()
	case "sendlink":
		return a.crit.sendLink(user)
	case "uselink":
		if err := a.crit.useLink(link); err != nil {
			return err
		}
		go a.fillCriticker()
	case "movielens-out":
		a.ml.forget()
	case "criticker-out":
		a.crit.forget()
	default:
		return errors.New("unknown form")
	}
	return nil
}

// samePage refuses forms sent from another website.
func samePage(r *http.Request) bool {
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" {
		return s == "same-origin"
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return true // not a browser
	}
	u, err := url.Parse(o)
	return err == nil && u.Host != "" && (u.Host == r.Host || u.Host == r.Header.Get("X-Forwarded-Host"))
}
