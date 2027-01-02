package taste

import (
	"net/http"
	"net/url"
	"strings"
)

// Path is where the page lives.
const Path = "/taste"

// Handler answers the page and its forms; render writes the page.
func (a *App) Handler(render func(http.ResponseWriter, View)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v := View{Q: strings.TrimSpace(r.URL.Query().Get("q"))}
		switch {
		case r.Method == http.MethodPost:
			if !samePage(r) {
				http.Error(w, "not from this page", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 21<<20)
			to, err := a.act(r)
			if err == nil {
				http.Redirect(w, r, Path+to, http.StatusSeeOther) // so a refresh does not send the form again
				return
			}
			v.Error, v.LinkSent = err.Error(), r.PostFormValue("do") == "uselink"
		case v.Q != "":
			if err := a.look(&v); err != nil {
				v.Error = err.Error()
			}
		case r.URL.Query().Get("sent") != "" && !a.crit.SignedIn():
			v.LinkSent = true
			v.Note = "Criticker is emailing you a link. Copy it without opening it, and paste it below."
		case r.URL.Query().Get("uploaded") != "":
			v.Note = "Ratings updated."
		}
		a.results(&v)
		render(w, v)
	}
}

// act does what a form asks, and says where to go next.
func (a *App) act(r *http.Request) (string, error) {
	get := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	switch get("do") {
	case "movielens":
		if err := a.ml.signIn(get("user"), r.PostFormValue("pass")); err != nil {
			return "", err
		}
		go a.fillMovieLens()
	case "criticker":
		if err := a.crit.signIn(get("user"), r.PostFormValue("pass")); err != nil {
			return "", err
		}
		go a.fillCriticker()
	case "sendlink":
		return "?sent=1", a.crit.sendLink(get("user"))
	case "uselink":
		if err := a.crit.useLink(get("link")); err != nil {
			return "", err
		}
		go a.fillCriticker()
	default:
		f, _, err := r.FormFile("file")
		if err != nil {
			return "", errNoFile
		}
		defer f.Close()
		return "?uploaded=1", a.upload(f)
	}
	return "", nil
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
